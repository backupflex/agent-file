package storage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/backupflex/agent-file/pkg/agentcore/source"
)

// Config lives in config.go: the public URL string plus the parsed,
// credential-resolved state stored by Validate.

// ClientOptions is the inspectable effective client configuration.
type ClientOptions struct {
	Endpoint       string
	KeyPrefix      string
	Region         string
	Bucket         string
	ForcePathStyle bool
	TLS            bool
}

// minioClient is the subset of the minio-go v7 client this store uses.
// *minio.Client satisfies it; tests inject an httptest-backed fake via
// NewS3StoreWithClient. Defined locally (not a test seam for the
// domain): it keeps the streaming adapter verifiable without MinIO.
type minioClient interface {
	PutObject(
		ctx context.Context,
		bucketName string,
		objectName string,
		reader io.Reader,
		size int64,
		opts minio.PutObjectOptions,
	) (minio.UploadInfo, error)
}

// S3Store is the Store over minio-go v7. PutObject streams the reader
// with unknown size (-1); minio-go handles internal multipart at its
// default part size (16 MiB, minPartSize in constants.go) for unknown
// sizes. Callers depend only on the Store interface.
type S3Store struct {
	cfg    Config
	client minioClient
}

// Compile-time assertion that *S3Store implements Store.
var _ Store = (*S3Store)(nil)

// NewS3Store builds an S3Store from cfg. It resolves cfg first
// (the same resolution Validate runs, kept on its own copy) and
// builds the minio client from that state: resolved static
// credentials via credentials.NewStaticV4, endpoint host with scheme
// stripped and Secure from the parsed TLS flag, path-style bucket
// lookup when force_path_style is set. An empty Region is allowed:
// minio-go auto-locates the bucket region (GetBucketLocation) on
// first use. This constructor call is the startup fail-fast point
// (fx DI construction at serve startup, before listening).
func NewS3Store(cfg Config) (*S3Store, error) {
	resolved, err := cfg.resolve()
	if err != nil {
		return nil, err
	}
	cfg.resolved = resolved
	host, err := endpointHost(resolved.endpoint)
	if err != nil {
		return nil, err
	}
	lookup := minio.BucketLookupAuto
	if resolved.forcePathStyle {
		lookup = minio.BucketLookupPath
	}
	client, err := minio.New(host, &minio.Options{
		Creds:        credentials.NewStaticV4(resolved.accessKeyID, resolved.secretAccessKey, resolved.sessionToken),
		Secure:       resolved.tls,
		Region:       resolved.region,
		BucketLookup: lookup,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: new minio client: %w", ErrInvalidConfig, err)
	}
	return &S3Store{cfg: cfg, client: client}, nil
}

// NewS3StoreWithClient builds a store over a fake minioClient (unit
// tests). It validates cfg first, exactly like NewS3Store, and
// returns the wrapped error without building anything on failure.
// Production code must use NewS3Store.
func NewS3StoreWithClient(cfg Config, client minioClient) (*S3Store, error) {
	resolved, err := cfg.resolve()
	if err != nil {
		return nil, err
	}
	cfg.resolved = resolved
	return &S3Store{cfg: cfg, client: client}, nil
}

// ClientOptions returns the effective client options (no secrets).
func (s *S3Store) ClientOptions() ClientOptions {
	resolved := s.cfg.resolved
	if resolved == nil {
		return ClientOptions{}
	}
	return ClientOptions{
		Endpoint:       resolved.endpoint,
		KeyPrefix:      resolved.keyPrefix,
		Region:         resolved.region,
		Bucket:         resolved.bucket,
		ForcePathStyle: resolved.forcePathStyle,
		TLS:            resolved.tls,
	}
}

// prefixedKey prepends the configured endpoint key prefix (if any)
// to a logical object key. ObjectMeta.Key and Manifest.Object.Key
// always carry the logical (unprefixed) key; only the object written
// to the bucket is prefixed.
func (s *S3Store) prefixedKey(key string) string {
	if s.cfg.resolved == nil || s.cfg.resolved.keyPrefix == "" {
		return key
	}

	return s.cfg.resolved.keyPrefix + "/" + key
}

// endpointHost strips the scheme and path from a configured
// endpoint like "http://host:port/base" for minio.New, which takes a
// bare host:port and derives the scheme from Options.Secure. The
// path becomes the object key prefix (see prefixedKey), never part
// of the HTTP endpoint.
func endpointHost(endpoint string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("%w: malformed endpoint", ErrInvalidConfig)
	}
	return u.Host, nil
}

// countingHasher wraps a reader, counting bytes read and hashing them
// as they stream to the client (minio-go TestSeeker wrapper semantics:
// PutObject reads via this reader, so size+sha256 cover exactly the
// bytes uploaded with no temp file).
type countingHasher struct {
	r     io.Reader
	hash  hash.Hash
	count int64
}

// Read counts and hashes bytes as they pass through. The [io.EOF]
// sentinel is returned unwrapped because minio-go multipart branches
// on err == [io.EOF] identity; any other read error is wrapped, and
// minio-go surfaces it from PutObject where PutObject wraps it in
// ErrPutObject.
func (c *countingHasher) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 {
		c.count += int64(n)
		_, _ = c.hash.Write(p[:n])
	}
	if errors.Is(err, io.EOF) {
		return n, io.EOF
	}
	if err != nil {
		return n, fmt.Errorf("stream read: %w", err)
	}
	return n, nil
}

// PutObject streams r to key with size -1 (unknown), computing size
// and sha256 of the stored bytes while streaming (no temp file
// and no outer buffering; minio-go chunks internally at its default
// 16 MiB part size for unknown sizes). Unless meta.AllowOverwrite is
// set, the PUT carries If-None-Match: * (SetMatchETagExcept("*")) so
// an existing key fails atomically with ErrObjectExists (ND-keypath
// same-second collision policy) - no check-then-put race.
func (s *S3Store) PutObject(ctx context.Context, key string, r io.Reader, meta PutOptions) (ObjectMeta, error) {
	if err := validateObjectKey(key); err != nil {
		return ObjectMeta{}, err
	}
	if r == nil {
		return ObjectMeta{}, fmt.Errorf("%w: reader is nil", ErrInvalidKey)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ObjectMeta{}, fmt.Errorf("put object: %w", ctxErr)
	}
	stream := &countingHasher{r: r, hash: sha256.New(), count: 0}
	opts := minio.PutObjectOptions{}
	if !meta.AllowOverwrite {
		opts.SetMatchETagExcept("*")
	}
	_, err := s.client.PutObject(ctx, s.cfg.resolved.bucket, s.prefixedKey(key), stream, -1, opts)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ObjectMeta{}, fmt.Errorf("put object: %w", ctxErr)
		}
		if isPreconditionFailed(err) {
			return ObjectMeta{}, fmt.Errorf("%w: %q", ErrObjectExists, key)
		}
		return ObjectMeta{}, fmt.Errorf("%w: put %q: %w", ErrPutObject, key, err)
	}
	return ObjectMeta{
		Key:          key,
		SizeBytes:    stream.count,
		ObjectSHA256: hex.EncodeToString(stream.hash.Sum(nil)),
	}, nil
}

// WriteManifest marshals the enriched Manifest and PUTs it beside the
// object at key. Call only after a successful PutObject. The manifest
// itself is never enriched here.
func (s *S3Store) WriteManifest(ctx context.Context, key string, m source.Manifest) error {
	manifestKey, err := ManifestKey(key)
	if err != nil {
		return err
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("write manifest: %w", ctxErr)
	}
	data, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("%w: marshal manifest: %w", ErrWriteManifest, err)
	}
	_, err = s.client.PutObject(
		ctx, s.cfg.resolved.bucket, s.prefixedKey(manifestKey),
		strings.NewReader(string(data)), int64(len(data)),
		minio.PutObjectOptions{ContentType: "application/json"})
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("write manifest: %w", ctxErr)
		}
		if isPreconditionFailed(err) {
			return fmt.Errorf("%w: %q", ErrObjectExists, manifestKey)
		}
		return fmt.Errorf("%w: put %q: %w", ErrWriteManifest, manifestKey, err)
	}
	return nil
}

// isPreconditionFailed reports whether err is MinIO's failed-precondition
// rejection of a conditional PUT (HTTP 412 / code PreconditionFailed),
// via minio.ToErrorResponse structured fields only - never substring
// matching on the message, which would also fire on unrelated errors
// that merely mention 412 (e.g. in a request id).
func isPreconditionFailed(err error) bool {
	resp := minio.ToErrorResponse(err)
	if resp.Code == "PreconditionFailed" {
		return true
	}
	return resp.StatusCode == http.StatusPreconditionFailed
}
