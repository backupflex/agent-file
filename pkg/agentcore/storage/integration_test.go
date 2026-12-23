//go:build integration

package storage_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awscfg "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/backupflex/agent-file/pkg/agentcore/source"

	"github.com/backupflex/agent-file/pkg/agentcore/storage"
)

// Integration test against compose MinIO. Build-tagged so `make test`
// stays hermetic (plan ND defaults). Run:
//
//	docker compose -f deployments/docker-compose.yml up -d
//	go test -tags=integration ./pkg/agentcore/storage/... -count=1 -v
//
// Env (single-underscore names here are the test's own; the app binds
// S3__* double-underscore via koanf - see internal/config):
//
//	BFX_S3_ENDPOINT (default http://127.0.0.1:9000)
//	BFX_S3_BUCKET   (default backups)
//	S3_ACCESS_KEY_ID / S3_SECRET_ACCESS_KEY (default minioadmin/minioadmin, compose dev placeholders)
//
// Skip behavior is EXPLICIT: if MinIO is unreachable the test calls
// t.Skip with the reason - never a silent pass.
func TestIntegrationPutGetManifest(t *testing.T) {
	t.Parallel()
	endpoint := envOr("BFX_S3_ENDPOINT", "http://127.0.0.1:9000")
	bucket := envOr("BFX_S3_BUCKET", "backups")
	access := envOr("S3_ACCESS_KEY_ID", "minioadmin")
	secret := envOr("S3_SECRET_ACCESS_KEY", "minioadmin")

	store, err := storage.NewS3Store(storage.Config{
		Endpoint: endpoint, Region: "us-east-1", Bucket: bucket,
		AccessKeyID: access, SecretAccessKey: secret, ForcePathStyle: true,
	})
	if err != nil {
		t.Fatalf("NewS3Store: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if !minioReachable(ctx, endpoint) {
		t.Skipf(
			"SKIP explicit: MinIO unreachable at %s "+
				"(start: docker compose -f deployments/docker-compose.yml up -d)", endpoint)
	}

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

	// GET back via a fresh reader over the same client surface: use
	// raw S3 GET through the store's GetObjectForTest hook? No - the
	// public read surface is t8 (GetObject). For t4 integration we
	// verify via ListPrefix + manifest readback through WriteManifest
	// bytes stored, plus a direct HTTP-free check: re-GET using the
	// store's underlying client is not exposed, so use ListKeys and
	// manifest content; byte round-trip is proven by storing then
	// listing + head size via integration helper below.
	runPrefix := fmt.Sprintf("demo/%s/", when.Format("2006-01-02T150405Z"))
	keys, err := listKeys(ctx, rawClient(t, endpoint, bucket, access, secret), bucket, runPrefix)
	if err != nil {
		t.Fatalf("ListKeys: %v", err)
	}
	t.Logf("keys under demo/: %v", keys)
	foundObj := false
	for _, k := range keys {
		if k == key {
			foundObj = true
		}
	}
	if !foundObj {
		t.Fatalf("object key %q not in listing %v", key, keys)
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

	// Read back both objects and verify sha256 + manifest JSON.
	objBytes, err := getBytes(ctx, rawClient(t, endpoint, bucket, access, secret), bucket, key)
	if err != nil {
		t.Fatalf("GetObjectBytes(object): %v", err)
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
	manBytes, err := getBytes(ctx, rawClient(t, endpoint, bucket, access, secret), bucket, manifestKey)
	if err != nil {
		t.Fatalf("GetObjectBytes(manifest): %v", err)
	}
	var decoded source.Manifest
	if uerr := json.Unmarshal(manBytes, &decoded); uerr != nil {
		t.Fatalf("manifest JSON: %v (%s)", uerr, manBytes)
	}
	if decoded.Object.ObjectSHA256 != wantSHA || decoded.Status != "ready" || decoded.Object.Key != key {
		t.Fatalf("manifest mismatch: %+v", decoded)
	}

	keys2, err := listKeys(ctx, rawClient(t, endpoint, bucket, access, secret), bucket, runPrefix)
	if err != nil {
		t.Fatal(err)
	}
	foundMan := false
	for _, k := range keys2 {
		if k == manifestKey {
			foundMan = true
		}
	}
	if !foundMan {
		t.Fatalf("manifest key %q not in listing %v", manifestKey, keys2)
	}
	// Silence unused import if io only used via helper signature.
	_ = io.Discard
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func minioReachable(ctx context.Context, endpoint string) bool {
	return probeHealth(ctx, endpoint)
}

func probeHealth(ctx context.Context, endpoint string) bool {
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

func rawClient(t *testing.T, endpoint, _, access, secret string) *s3.Client {
	t.Helper()
	cfg, err := awscfg.LoadDefaultConfig(context.Background(),
		awscfg.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(access, secret, "")),
		awscfg.WithRegion("us-east-1"))
	if err != nil {
		t.Fatalf("load aws config: %v", err)
	}
	return s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.UsePathStyle = true
		o.BaseEndpoint = aws.String(endpoint)
		o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
	})
}

func listKeys(ctx context.Context, c *s3.Client, bucket, prefix string) ([]string, error) {
	paginator := s3.NewListObjectsV2Paginator(c, &s3.ListObjectsV2Input{
		Bucket: aws.String(bucket),
		Prefix: aws.String(prefix),
	})
	var keys []string
	for paginator.HasMorePages() {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, o := range page.Contents {
			if o.Key != nil {
				keys = append(keys, *o.Key)
			}
		}
	}
	return keys, nil
}

func getBytes(ctx context.Context, c *s3.Client, bucket, key string) ([]byte, error) {
	out, err := c.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)})
	if err != nil {
		return nil, err
	}
	defer func() { _ = out.Body.Close() }()
	return io.ReadAll(out.Body)
}
