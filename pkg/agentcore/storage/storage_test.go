package storage_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"

	"github.com/backupflex/agent-file/pkg/agentcore/source"
	"github.com/backupflex/agent-file/pkg/agentcore/storage"
)

func testTime() time.Time {
	return time.Date(2026, time.December, 22, 10, 30, 45, 0, time.UTC)
}

func TestObjectKey_Scheme(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		task string
		when time.Time
		arch string
		want string
	}{
		{"raw", "demo", testTime(), storage.ArchiveNone, "demo/2026-12-22T103045Z/backup.tar"},
		{"zstd", "demo", testTime(), storage.ArchiveZstd, "demo/2026-12-22T103045Z/backup.tar.zst"},
		{"zstd-enc", "demo", testTime(), storage.ArchiveZstdEnc, "demo/2026-12-22T103045Z/backup.tar.zst.enc"},
		{"non-utc same instant", "task-1", testTime().In(time.FixedZone("X", 3*3600)), storage.ArchiveNone,
			"task-1/2026-12-22T103045Z/backup.tar"},
		{"subsecond truncated", "demo", testTime().Add(999 * time.Millisecond), storage.ArchiveNone,
			"demo/2026-12-22T103045Z/backup.tar"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := storage.ObjectKey(tc.task, tc.when, tc.arch)
			if err != nil {
				t.Fatalf("ObjectKey: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %q want %q", got, tc.want)
			}
			if !regexp.MustCompile(`^[^/]+/\d{4}-\d{2}-\d{2}T\d{6}Z/.*$`).MatchString(got) {
				t.Fatalf("key does not match scheme: %q", got)
			}
		})
	}
}

func TestObjectKey_Errors(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		task string
		arch string
	}{
		{"atypical empty task", "", storage.ArchiveNone},
		{"atypical slash task", "a/b", storage.ArchiveNone},
		{"atypical dotdot task", "..", storage.ArchiveNone},
		{"atypical space task", "a b", storage.ArchiveNone},
		{"extreme unknown archive", "demo", "backup.zip"},
		{"empty archive", "demo", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := storage.ObjectKey(tc.task, testTime(), tc.arch); !errors.Is(err, storage.ErrInvalidKey) {
				t.Fatalf("want ErrInvalidKey, got %v", err)
			}
		})
	}
}

func TestManifestKey_BesideObject(t *testing.T) {
	t.Parallel()

	cases := []string{"demo/2026-12-22T103045Z/backup.tar", "demo/2026-12-22T103045Z/backup.tar.zst", "a/b/c.tar"}
	wants := []string{
		"demo/2026-12-22T103045Z/manifest.json",
		"demo/2026-12-22T103045Z/manifest.json",
		"a/b/manifest.json",
	}
	for i, key := range cases {
		got, err := storage.ManifestKey(key)
		if err != nil {
			t.Fatalf("ManifestKey(%q): %v", key, err)
		}
		if got != wants[i] {
			t.Fatalf("ManifestKey(%q)=%q want %q", key, got, wants[i])
		}
	}
	for _, bad := range []string{"", "noslash", "/backup.tar", "demo//backup.tar"} {
		if _, err := storage.ManifestKey(bad); !errors.Is(err, storage.ErrInvalidKey) {
			t.Fatalf("ManifestKey(%q) want ErrInvalidKey, got %v", bad, err)
		}
	}
}

// Task IDs containing ".." as a substring (e.g. "a..b") are valid single
// segments; only literal "." / ".." segments are traversal.
func TestObjectKey_DotDotSubstringTaskID(t *testing.T) {
	t.Parallel()

	key, kerr := storage.ObjectKey("a..b", testTime(), storage.ArchiveNone)
	if kerr != nil {
		t.Fatalf("a..b key: %v", kerr)
	}
	if want := "a..b/2026-12-22T103045Z/backup.tar"; key != want {
		t.Fatalf("key=%q want %q", key, want)
	}
	if _, merr := storage.ManifestKey(key); merr != nil {
		t.Fatalf("ManifestKey(%q): %v", key, merr)
	}
	if _, derr := storage.ObjectKey("..", testTime(), storage.ArchiveNone); !errors.Is(derr, storage.ErrInvalidKey) {
		t.Fatalf("dotdot task: want ErrInvalidKey, got %v", derr)
	}
	// Traversal segments inside a key are rejected by ManifestKey.
	for _, bad := range []string{"a/../b.tar", "a/./b.tar", "../backup.tar", "a//b.tar", "/abs/backup.tar"} {
		if _, merr := storage.ManifestKey(bad); !errors.Is(merr, storage.ErrInvalidKey) {
			t.Fatalf("ManifestKey(%q) want ErrInvalidKey, got %v", bad, merr)
		}
	}
}

func TestArchiveNameForMethod_AndPrefix(t *testing.T) {
	t.Parallel()

	if got := storage.ArchiveNameForMethod(source.Method{}); got != storage.ArchiveNone {
		t.Fatalf("none: got %q", got)
	}
	if got := storage.ArchiveNameForMethod(source.Method{Compress: true}); got != storage.ArchiveZstd {
		t.Fatalf("zstd: got %q", got)
	}
	// Documented rule: encrypt without compress still maps to zst.enc per NEW-4 pinned names.
	if got := storage.ArchiveNameForMethod(source.Method{Encrypt: true}); got != storage.ArchiveZstdEnc {
		t.Fatalf("enc-only: got %q", got)
	}
	if got := storage.ArchiveNameForMethod(
		source.Method{Compress: true, Encrypt: true}); got != storage.ArchiveZstdEnc {
		t.Fatalf("zstd+enc: got %q", got)
	}
	if got, err := storage.Prefix("demo", testTime()); err != nil || got != "demo/2026-12-22T103045Z/" {
		t.Fatalf("Prefix=%q err=%v", got, err)
	}
}

// --- fake-backed unit tests (no MinIO) ---

type fakeS3 struct {
	puts        map[string][]byte
	fail        bool
	lastPutCond string // IfNoneMatch seen on the most recent PUT ("" = unset)
	precondFail bool   // when true, every PUT returns PreconditionFailed
	putErr      error  // when set, every PUT returns this error
}

func (f *fakeS3) PutObject(
	ctx context.Context, in *s3.PutObjectInput, _ ...func(*s3.Options),
) (*s3.PutObjectOutput, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if in.IfNoneMatch != nil {
		f.lastPutCond = *in.IfNoneMatch
	} else {
		f.lastPutCond = ""
	}
	if f.precondFail {
		return nil, &smithy.GenericAPIError{
			Code:    "PreconditionFailed",
			Message: "precondition failed",
			Fault:   smithy.FaultClient,
		}
	}
	if f.putErr != nil {
		return nil, f.putErr
	}
	if f.fail {
		return nil, errors.New("fake put failure")
	}
	b, err := io.ReadAll(in.Body)
	if err != nil {
		return nil, err
	}
	if f.puts == nil {
		f.puts = map[string][]byte{}
	}
	f.puts[*in.Key] = b
	return &s3.PutObjectOutput{}, nil
}

func (f *fakeS3) HeadObject(
	ctx context.Context, in *s3.HeadObjectInput, _ ...func(*s3.Options),
) (*s3.HeadObjectOutput, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if _, ok := f.puts[*in.Key]; ok {
		return &s3.HeadObjectOutput{}, nil
	}
	return nil, &types.NotFound{}
}

func (f *fakeS3) ListObjectsV2(
	ctx context.Context, in *s3.ListObjectsV2Input, _ ...func(*s3.Options),
) (*s3.ListObjectsV2Output, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	out := &s3.ListObjectsV2Output{}
	prefix := ""
	if in.Prefix != nil {
		prefix = *in.Prefix
	}
	for k := range f.puts {
		if strings.HasPrefix(k, prefix) {
			key := k
			out.Contents = append(out.Contents, types.Object{Key: &key})
		}
	}
	return out, nil
}

func (f *fakeS3) GetObject(
	ctx context.Context, in *s3.GetObjectInput, _ ...func(*s3.Options),
) (*s3.GetObjectOutput, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	b, ok := f.puts[*in.Key]
	if !ok {
		return nil, &types.NoSuchKey{}
	}
	return &s3.GetObjectOutput{Body: io.NopCloser(strings.NewReader(string(b)))}, nil
}

func newFakeStore(t *testing.T) (*storage.S3Store, *fakeS3) {
	t.Helper()
	f := &fakeS3{}
	cfg := storage.Config{Bucket: "backups", Region: "us-east-1", ForcePathStyle: true}
	return storage.NewS3StoreWithClient(cfg, f), f
}

func TestPutObject_StreamingSHAAndSize(t *testing.T) {
	t.Parallel()

	for _, payload := range []string{"", "hello", strings.Repeat("x", 100000)} {
		store, fake := newFakeStore(t)
		key := "demo/2026-12-22T103045Z/backup.tar"
		meta, err := store.PutObject(context.Background(), key, strings.NewReader(payload), storage.PutOptions{})
		if err != nil {
			t.Fatalf("PutObject(len=%d): %v", len(payload), err)
		}
		sum := sha256.Sum256([]byte(payload))
		wantSHA := hex.EncodeToString(sum[:])
		if meta.Key != key || meta.SizeBytes != int64(len(payload)) || meta.ObjectSHA256 != wantSHA {
			t.Fatalf("meta=%+v want key=%q size=%d sha=%q", meta, key, len(payload), wantSHA)
		}
		if string(fake.puts[key]) != payload {
			t.Fatalf("stored bytes mismatch len=%d", len(payload))
		}
	}
	// Idempotency / state-transition: second PUT to same key fails fast (ND-keypath).
	store, _ := newFakeStore(t)
	ctx := context.Background()
	key := "demo/2026-12-22T103045Z/backup.tar"
	if _, err := store.PutObject(ctx, key, strings.NewReader("a"), storage.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.PutObject(
		ctx,
		key,
		strings.NewReader("b"),
		storage.PutOptions{},
	); !errors.Is(
		err,
		storage.ErrObjectExists,
	) {
		t.Fatalf("second PUT want ErrObjectExists, got %v", err)
	}
	// Fail-fast disabled only when explicitly requested.
	if _, err := store.PutObject(
		ctx,
		key,
		strings.NewReader("b"),
		storage.PutOptions{AllowOverwrite: true},
	); err != nil {
		t.Fatalf("overwrite PUT: %v", err)
	}
}

func TestPutObject_Errors(t *testing.T) {
	t.Parallel()

	store, fake := newFakeStore(t)
	ctx := context.Background()
	if _, err := store.PutObject(
		ctx,
		"",
		strings.NewReader("x"),
		storage.PutOptions{},
	); !errors.Is(
		err,
		storage.ErrInvalidKey,
	) {
		t.Fatalf("empty key: %v", err)
	}
	if _, err := store.PutObject(
		ctx,
		"/abs",
		strings.NewReader("x"),
		storage.PutOptions{},
	); !errors.Is(
		err,
		storage.ErrInvalidKey,
	) {
		t.Fatalf("abs key: %v", err)
	}
	if _, err := store.PutObject(ctx, "demo/x.tar", nil, storage.PutOptions{}); !errors.Is(err, storage.ErrInvalidKey) {
		t.Fatalf("nil reader: %v", err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := store.PutObject(
		cancelled,
		"demo/x.tar",
		strings.NewReader("x"),
		storage.PutOptions{},
	); !errors.Is(
		err,
		context.Canceled,
	) {
		t.Fatalf("cancelled ctx: %v", err)
	}
	fake.fail = true
	if _, err := store.PutObject(
		ctx,
		"demo/y.tar",
		strings.NewReader("x"),
		storage.PutOptions{},
	); !errors.Is(
		err,
		storage.ErrPutObject,
	) {
		t.Fatalf("backend failure: %v", err)
	}
}

func errReader() io.Reader { return &failingReader{} }

type failingReader struct{}

func (*failingReader) Read([]byte) (int, error) { return 0, errors.New("read boom") }

func TestPutObject_ConditionalPUT(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	key := "demo/2026-12-22T103045Z/backup.tar"

	// Overwrite disabled: PUT must carry If-None-Match: *.
	store, fake := newFakeStore(t)
	if _, err := store.PutObject(ctx, key, strings.NewReader("x"), storage.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	if fake.lastPutCond != "*" {
		t.Fatalf("IfNoneMatch=%q want \"*\"", fake.lastPutCond)
	}

	// Overwrite enabled: PUT must be unconditional.
	if _, err := store.PutObject(
		ctx,
		key,
		strings.NewReader("y"),
		storage.PutOptions{AllowOverwrite: true},
	); err != nil {
		t.Fatal(err)
	}
	if fake.lastPutCond != "" {
		t.Fatalf("IfNoneMatch=%q want unset for overwrite PUT", fake.lastPutCond)
	}

	// PreconditionFailed maps to ErrObjectExists.
	store2, fake2 := newFakeStore(t)
	fake2.precondFail = true
	if _, err := store2.PutObject(
		ctx,
		key,
		strings.NewReader("x"),
		storage.PutOptions{},
	); !errors.Is(
		err,
		storage.ErrObjectExists,
	) {
		t.Fatalf("precondition failed: want ErrObjectExists, got %v", err)
	}

	// An unrelated failure whose message merely contains "412" (here in a
	// request id) must not be misclassified as a precondition failure.
	store3, fake3 := newFakeStore(t)
	fake3.putErr = &smithy.GenericAPIError{
		Code:    "SlowDown",
		Message: "Please reduce your request rate. RequestID: ABC412DEF",
		Fault:   smithy.FaultServer,
	}
	if _, err := store3.PutObject(
		ctx,
		key,
		strings.NewReader("x"),
		storage.PutOptions{},
	); errors.Is(err, storage.ErrObjectExists) || !errors.Is(err, storage.ErrPutObject) {
		t.Fatalf("slowdown with 412 in request id: want ErrPutObject, got %v", err)
	}
}

func TestPutObject_ReadError(t *testing.T) {
	t.Parallel()

	store, _ := newFakeStore(t)
	if _, err := store.PutObject(
		context.Background(),
		"demo/z.tar",
		errReader(),
		storage.PutOptions{},
	); !errors.Is(
		err,
		storage.ErrPutObject,
	) {
		t.Fatalf("want ErrPutObject, got %v", err)
	}
}

func TestWriteManifest_AfterPut_BesideObject(t *testing.T) {
	t.Parallel()

	store, fake := newFakeStore(t)
	ctx := context.Background()
	key := "demo/2026-12-22T103045Z/backup.tar"
	meta, err := store.PutObject(ctx, key, strings.NewReader("payload"), storage.PutOptions{})
	if err != nil {
		t.Fatal(err)
	}
	m := source.Manifest{
		SchemaVersion: source.SchemaVersionV1,
		TaskID:        "demo",
		JobID:         "job-1",
		Status:        "ready",
		Object:        source.Object{Key: meta.Key, SizeBytes: meta.SizeBytes, ObjectSHA256: meta.ObjectSHA256},
	}
	if werr := store.WriteManifest(ctx, key, m); werr != nil {
		t.Fatalf("WriteManifest: %v", werr)
	}
	raw, ok := fake.puts["demo/2026-12-22T103045Z/manifest.json"]
	if !ok {
		t.Fatalf("manifest not beside object; keys=%v", fake.puts)
	}
	if !strings.Contains(string(raw), `"object_sha256":"`+meta.ObjectSHA256+`"`) {
		t.Fatalf("manifest missing sha: %s", raw)
	}
	if !strings.Contains(string(raw), `"status":"ready"`) {
		t.Fatalf("manifest missing status: %s", raw)
	}
	// Errors: bad key, cancelled ctx.
	if werr := store.WriteManifest(ctx, "", m); !errors.Is(werr, storage.ErrInvalidKey) {
		t.Fatalf("empty key: %v", werr)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if werr := store.WriteManifest(cancelled, key, m); !errors.Is(werr, context.Canceled) {
		t.Fatalf("cancelled: %v", werr)
	}
}

func TestNewS3Store_ConfigValidation(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		cfg  storage.Config
	}{
		{"empty bucket", storage.Config{Region: "us-east-1"}},
		{"empty region", storage.Config{Bucket: "backups"}},
		{"atypical bad endpoint", storage.Config{Bucket: "backups", Region: "us-east-1", Endpoint: "://bad"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := storage.NewS3Store(tc.cfg); !errors.Is(err, storage.ErrInvalidConfig) {
				t.Fatalf("want ErrInvalidConfig, got %v", err)
			}
		})
	}
	// Valid config incl. empty endpoint (AWS default) and placeholder creds.
	s, err := storage.NewS3Store(storage.Config{
		Bucket: "backups", Region: "us-east-1", Endpoint: "http://127.0.0.1:9000",
		AccessKeyID: "minioadmin", SecretAccessKey: "minioadmin", ForcePathStyle: true,
	})
	if err != nil {
		t.Fatalf("valid config: %v", err)
	}
	if s == nil {
		t.Fatal("nil store")
	}
	opts := s.ClientOptions()
	if !opts.ForcePathStyle || opts.Endpoint != "http://127.0.0.1:9000" || opts.Bucket != "backups" ||
		opts.Region != "us-east-1" {
		t.Fatalf("client options mismatch: %+v", opts)
	}
}
