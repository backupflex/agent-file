//go:build integration

package storage_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/backupflex/agent-file/pkg/agentcore/source"
	"github.com/backupflex/agent-file/pkg/agentcore/storage"
)

// Integration test against compose MinIO. Build-tagged so `make test`
// stays hermetic. Run:
//
//	docker compose -f deployments/docker-compose.yml up -d
//	go test -tags=integration ./pkg/agentcore/storage/... -run Integration -count=1 -v
//
// Endpoint and credentials below are the compose dev placeholders
// (deployments/docker-compose.yml defaults) - test-only, never real secrets.
//
// Skip behavior is EXPLICIT: if MinIO is unreachable the test calls
// t.Skip with the reason - never a silent pass.
// Not parallel: clearAWSEnv mutates the process env via t.Setenv
// (panics in parallel tests) to isolate ambient AWS_* credentials
// that would otherwise win over the URL pair in NewS3Store.
//
//nolint:paralleltest // env-isolated via clearAWSEnv; t.Setenv panics in parallel tests.
func TestIntegrationPutGetManifest(t *testing.T) {
	clearAWSEnv(t)
	const endpoint = "http://127.0.0.1:9000"
	const bucket = "backups"
	access := os.Getenv("S3_ACCESS_KEY_ID")
	if access == "" {
		access = "minioadmin"
	}
	secret := os.Getenv("S3_SECRET_ACCESS_KEY")
	if secret == "" {
		secret = "minioadmin"
	}

	// url.Values.Encode escapes credential values (+/= etc.) that
	// raw concatenation would corrupt.
	q := url.Values{}
	q.Set("endpoint", endpoint)
	q.Set("region", "us-east-1")
	q.Set("force_path_style", "true")
	q.Set("tls", "false")
	q.Set("access_key_id", access)
	q.Set("secret_access_key", secret)
	store, err := storage.NewS3Store(storage.Config{URL: "s3://" + bucket + "?" + q.Encode()})
	if err != nil {
		t.Fatalf("NewS3Store: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	if !minioReachable(ctx, endpoint) {
		t.Skipf(
			"SKIP explicit: MinIO unreachable at %s "+
				"(start: docker compose -f deployments/docker-compose.yml up -d)", endpoint)
	}

	raw := rawClient(t, endpoint, access, secret)

	when := time.Now().UTC().Truncate(time.Second)
	key, err := storage.ObjectKey("demo", when, storage.ArchiveNone)
	if err != nil {
		t.Fatalf("ObjectKey: %v", err)
	}
	payload := "bfx-t4-integration-payload\x00\x01\x02" + strings.Repeat("data-", 512)
	meta, err := store.PutObject(ctx, key, strings.NewReader(payload), storage.PutOptions{})
	if err != nil {
		t.Fatalf("PutObject: %v", err)
	}
	sum := sha256.Sum256([]byte(payload))
	wantSHA := hex.EncodeToString(sum[:])
	if meta.ObjectSHA256 != wantSHA || meta.SizeBytes != int64(len(payload)) {
		t.Fatalf("meta mismatch: %+v want sha=%s size=%d", meta, wantSHA, len(payload))
	}

	// Second PUT same key, AllowOverwrite=false -> ErrObjectExists.
	if _, err := store.PutObject(
		ctx,
		key,
		strings.NewReader("second"),
		storage.PutOptions{},
	); !errors.Is(
		err,
		storage.ErrObjectExists,
	) {
		t.Fatalf("second PUT want ErrObjectExists, got %v", err)
	}
	// Overwrite explicitly allowed succeeds.
	if _, err := store.PutObject(
		ctx,
		key,
		strings.NewReader(payload),
		storage.PutOptions{AllowOverwrite: true},
	); err != nil {
		t.Fatalf("overwrite PUT: %v", err)
	}

	m := source.Manifest{
		SchemaVersion: source.SchemaVersionV1,
		TaskID:        "demo",
		JobID:         "job-t4-integration",
		Status:        "ready",
		Method:        source.Method{},
		Object:        source.Object{Key: meta.Key, SizeBytes: meta.SizeBytes, ObjectSHA256: meta.ObjectSHA256},
	}
	if werr := store.WriteManifest(ctx, key, m); werr != nil {
		t.Fatalf("WriteManifest: %v", werr)
	}

	// GET back via test-only raw minio client; sha256 must match.
	objBytes, err := getBytes(ctx, raw, bucket, key)
	if err != nil {
		t.Fatalf("GetObject(object): %v", err)
	}
	gotSum := sha256.Sum256(objBytes)
	if hex.EncodeToString(gotSum[:]) != wantSHA {
		t.Fatalf("GET sha mismatch: got %s want %s", hex.EncodeToString(gotSum[:]), wantSHA)
	}
	if string(objBytes) != payload {
		t.Fatalf("GET bytes mismatch len=%d want %d", len(objBytes), len(payload))
	}

	manifestKey, err := storage.ManifestKey(key)
	if err != nil {
		t.Fatal(err)
	}
	manBytes, err := getBytes(ctx, raw, bucket, manifestKey)
	if err != nil {
		t.Fatalf("GetObject(manifest): %v", err)
	}
	var decoded source.Manifest
	if uerr := json.Unmarshal(manBytes, &decoded); uerr != nil {
		t.Fatalf("manifest JSON: %v (%s)", uerr, manBytes)
	}
	if decoded.Object.ObjectSHA256 != wantSHA || decoded.Status != "ready" || decoded.Object.Key != key {
		t.Fatalf("manifest mismatch: %+v", decoded)
	}
}

func minioReachable(ctx context.Context, endpoint string) bool {
	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		strings.TrimRight(endpoint, "/")+"/minio/health/live",
		nil,
	)
	if err != nil {
		return false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode == http.StatusOK
}

func rawClient(t *testing.T, endpoint, access, secret string) *minio.Client {
	t.Helper()
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" {
		t.Fatalf("bad endpoint %q", endpoint)
	}
	cl, err := minio.New(u.Host, &minio.Options{
		Creds:        credentials.NewStaticV4(access, secret, ""),
		Secure:       u.Scheme == "https",
		Region:       "us-east-1",
		BucketLookup: minio.BucketLookupPath,
	})
	if err != nil {
		t.Fatalf("raw minio client: %v", err)
	}
	return cl
}

func getBytes(ctx context.Context, c *minio.Client, bucket, key string) ([]byte, error) {
	obj, err := c.GetObject(ctx, bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, err
	}
	defer func() { _ = obj.Close() }()
	return io.ReadAll(obj)
}
