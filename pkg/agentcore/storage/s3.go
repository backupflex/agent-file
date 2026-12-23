package storage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awscfg "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/backupflex/agent-file/pkg/agentcore/source"
)

// Config mirrors internal/config S3Config (t2) field-for-field so the
// app can pass it through without storage importing internal/config.
// Env binding (S3__* double-underscore via koanf) lives in
// internal/config; values arrive here already resolved. Credentials
// are never logged.
type Config struct {
	Endpoint        string
	Region          string
	Bucket          string
	AccessKeyID     string
	SecretAccessKey string
	ForcePathStyle  bool
}

// ClientOptions is the inspectable effective client configuration.
type ClientOptions struct {
	Endpoint       string
	Region         string
	Bucket         string
	ForcePathStyle bool
}

// s3API is the subset of the AWS SDK v2 S3 client this store uses.
// *s3.Client satisfies it; tests inject a fake via NewS3StoreWithClient.
// Defined locally (not a test seam for the domain): it keeps the
// single-PUT adapter testable without MinIO.
type s3API interface {
	PutObject(ctx context.Context, in *s3.PutObjectInput, optFns ...func(*s3.Options)) (*s3.PutObjectOutput, error)
	HeadObject(ctx context.Context, in *s3.HeadObjectInput, optFns ...func(*s3.Options)) (*s3.HeadObjectOutput, error)
}

// S3Store is the W1 single-PUT Store over AWS SDK Go v2 (ND-s3).
// PutObject is the documented adapter-to-be over t8 OpenObject
// multipart: callers depend only on the Store interface.
type S3Store struct {
	cfg    Config
	client s3API
}

// Compile-time assertion that *S3Store implements Store.
var _ Store = (*S3Store)(nil)

// NewS3Store builds an S3Store from cfg (endpoint override +
// force_path_style per ND-s3). Empty Endpoint uses the AWS default
// resolver. Static credentials are used when both key fields are set;
// otherwise the SDK default chain applies. Checksums are
// WHEN_REQUIRED so MinIO single-PUTs are not forced into CRC32 trailer
// mode the fixture may reject.
func NewS3Store(cfg Config) (*S3Store, error) {
	if err := validateConfig(cfg); err != nil {
		return nil, err
	}
	region := cfg.Region
	opts := []func(*awscfg.LoadOptions) error{}
	if cfg.AccessKeyID != "" && cfg.SecretAccessKey != "" {
		opts = append(opts, awscfg.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(cfg.AccessKeyID, cfg.SecretAccessKey, ""),
		))
	}
	awsCfg, err := awscfg.LoadDefaultConfig(context.Background(), opts...)
	if err != nil {
		return nil, fmt.Errorf("%w: load aws config: %w", ErrInvalidConfig, err)
	}
	awsCfg.Region = region
	client := s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		o.UsePathStyle = cfg.ForcePathStyle
		o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
		if cfg.Endpoint != "" {
			endpoint := cfg.Endpoint
			o.BaseEndpoint = aws.String(endpoint)
		}
	})
	return &S3Store{cfg: cfg, client: client}, nil
}

// NewS3StoreWithClient builds a store over a fake s3API (unit tests).
// Production code must use NewS3Store.
func NewS3StoreWithClient(cfg Config, client s3API) *S3Store {
	return &S3Store{cfg: cfg, client: client}
}

// ClientOptions returns the effective client options (no secrets).
func (s *S3Store) ClientOptions() ClientOptions {
	return ClientOptions{
		Endpoint:       s.cfg.Endpoint,
		Region:         s.cfg.Region,
		Bucket:         s.cfg.Bucket,
		ForcePathStyle: s.cfg.ForcePathStyle,
	}
}

func validateConfig(cfg Config) error {
	if strings.TrimSpace(cfg.Bucket) == "" {
		return fmt.Errorf("%w: bucket is empty", ErrInvalidConfig)
	}
	if strings.TrimSpace(cfg.Region) == "" {
		return fmt.Errorf("%w: region is empty", ErrInvalidConfig)
	}
	if cfg.Endpoint != "" {
		u, err := url.Parse(cfg.Endpoint)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return fmt.Errorf("%w: endpoint %q is malformed", ErrInvalidConfig, cfg.Endpoint)
		}
	}
	return nil
}

// PutObject streams r to key with a single PUT, computing size and
// sha256 of the stored bytes while streaming (no full-object
// buffering in memory beyond the SDK's own chunking). Unless
// meta.AllowOverwrite is set, an existing key fails fast with
// ErrObjectExists (ND-keypath same-second collision policy).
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
	if !meta.AllowOverwrite {
		exists, err := s.head(ctx, key)
		if err != nil {
			return ObjectMeta{}, fmt.Errorf("%w: head %q: %w", ErrPutObject, key, err)
		}
		if exists {
			return ObjectMeta{}, fmt.Errorf("%w: %q", ErrObjectExists, key)
		}
	}
	// The v2 signer must seek the body to compute the payload hash,
	// so a non-seekable stream cannot be PUT directly. Spool to a
	// temp file (disk, never whole-object memory), hashing while
	// spooling; removed after the PUT. t8 multipart removes the spool.
	tmp, err := os.CreateTemp("", "bfx-put-*")
	if err != nil {
		return ObjectMeta{}, fmt.Errorf("%w: spool %q: %w", ErrPutObject, key, err)
	}
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
	}()
	hash := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(tmp, hash), r)
	if copyErr != nil {
		return ObjectMeta{}, fmt.Errorf("%w: read %q: %w", ErrPutObject, key, copyErr)
	}
	if _, serr := tmp.Seek(0, io.SeekStart); serr != nil {
		return ObjectMeta{}, fmt.Errorf("%w: spool %q: %w", ErrPutObject, key, serr)
	}
	putIn := &s3.PutObjectInput{
		Bucket: aws.String(s.cfg.Bucket),
		Key:    aws.String(key),
		Body:   tmp,
	}
	if !meta.AllowOverwrite {
		// Authoritative no-overwrite: the head check above is only a
		// fast fail; this conditional PUT closes the check-then-put race.
		putIn.IfNoneMatch = aws.String("*")
	}
	_, err = s.client.PutObject(ctx, putIn)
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
		SizeBytes:    n,
		ObjectSHA256: hex.EncodeToString(hash.Sum(nil)),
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
	_, err = s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:      aws.String(s.cfg.Bucket),
		Key:         aws.String(manifestKey),
		Body:        bytes.NewReader(data),
		ContentType: aws.String("application/json"),
	})
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("write manifest: %w", ctxErr)
		}
		return fmt.Errorf("%w: put %q: %w", ErrWriteManifest, manifestKey, err)
	}
	return nil
}

// isPreconditionFailed reports whether err is S3's failed-precondition
// rejection of a conditional PUT (HTTP 412 / code PreconditionFailed).
// The SDK surfaces it as a generic smithy API error, not a typed struct;
// match the structured code or status only - substring matching on the
// message would also fire on unrelated errors that merely mention 412
// (e.g. in a request id).
func isPreconditionFailed(err error) bool {
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) && apiErr.ErrorCode() == "PreconditionFailed" {
		return true
	}
	var respErr *smithyhttp.ResponseError
	return errors.As(err, &respErr) && respErr.HTTPStatusCode() == 412
}

func (s *S3Store) head(ctx context.Context, key string) (bool, error) {
	_, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(s.cfg.Bucket),
		Key:    aws.String(key),
	})
	if err == nil {
		return true, nil
	}
	var notFound *types.NotFound
	var noSuchKey *types.NoSuchKey
	if errors.As(err, &notFound) || errors.As(err, &noSuchKey) {
		return false, nil
	}
	msg := err.Error()
	if strings.Contains(msg, "404") || strings.Contains(msg, "NotFound") || strings.Contains(msg, "NoSuchKey") {
		return false, nil
	}
	return false, fmt.Errorf("head %q: %w", key, err)
}
