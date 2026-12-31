package storage_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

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

// --- httptest fake-MinIO unit tests (no MinIO) ---

// fakeMinIO is a minimal in-memory S3 fake speaking just enough of the
// wire protocol minio-go uses for unknown-size PUT (multipart):
// bucket-location GET, HEAD bucket probe, initiate/upload/complete
// multipart, abort DELETE, and known-size single PUT (manifest).
// Conditional semantics: initiate and single PUT honor
// If-None-Match: * against existing keys (412), matching real MinIO
// create-only behavior the store relies on.
type fakeMinIO struct {
	mu        sync.Mutex
	puts      map[string][]byte
	parts     map[string]map[int][]byte
	lastCond  string // If-None-Match seen on the most recent object PUT ("" = unset)
	fail      bool
	precond   bool // when true, every conditional PUT returns 412
	forceErr  bool // when true, every PUT returns SlowDown with 412 in RequestId
	sawUpload bool
}

func newFakeMinIO() *fakeMinIO {
	return &fakeMinIO{puts: map[string][]byte{}, parts: map[string]map[int][]byte{}}
}

// putGateLocked records the conditional header and returns the error to
// emit (status, code) or ok=false when the PUT may proceed. Caller holds mu.
func (f *fakeMinIO) putGateLocked(key string, cond string) (int, string, bool) {
	if cond == "*" {
		f.lastCond = "*"
	} else {
		f.lastCond = ""
	}
	if f.forceErr {
		return http.StatusBadRequest, "SlowDown", false
	}
	if f.fail {
		return http.StatusBadRequest, "InternalError", false
	}
	_, exists := f.puts[key]
	if f.precond && cond == "*" || (cond == "*" && exists) {
		return http.StatusPreconditionFailed, "PreconditionFailed", false
	}
	return 0, "", true
}

func (f *fakeMinIO) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		// Bucket region: GET /backups?location=
		if r.Method == http.MethodGet && r.URL.Query().Has("location") {
			w.Header().Set("Content-Type", "application/xml")
			locXML := `<?xml version="1.0" encoding="UTF-8"?>` +
				`<LocationConstraint xmlns="http://s3.amazonaws.com/doc/2006-03-01/">us-east-1</LocationConstraint>`
			_, _ = w.Write([]byte(locXML))
			return
		}
		// HEAD bucket (region probe) -> 200
		if r.Method == http.MethodHead {
			w.Header().Set("X-Amz-Bucket-Region", "us-east-1")
			w.WriteHeader(http.StatusOK)
			return
		}
		// Abort multipart: DELETE /backups/<key>?uploadId=
		if r.Method == http.MethodDelete && r.URL.Query().Has("uploadId") {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		key := strings.TrimPrefix(r.URL.Path, "/backups/")
		// Initiate multipart: POST /backups/<key>?uploads=
		if r.Method == http.MethodPost && r.URL.Query().Has("uploads") {
			if status, code, ok := f.putGateLocked(key, r.Header.Get("If-None-Match")); !ok {
				msg, reqID := fakeErrText(code)
				writeS3Err(w, status, code, msg, reqID)
				return
			}
			_, _ = io.ReadAll(r.Body)
			f.sawUpload = true
			w.Header().Set("Content-Type", "application/xml")
			initXML := `<?xml version="1.0" encoding="UTF-8"?>` +
				`<InitiateMultipartUploadResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">` +
				`<Bucket>backups</Bucket><Key>` + xmlEsc(key) +
				`</Key><UploadId>fake-upload-id</UploadId></InitiateMultipartUploadResult>`
			_, _ = w.Write([]byte(initXML))
			return
		}
		// Complete multipart: POST /backups/<key>?uploadId=
		if r.Method == http.MethodPost && r.URL.Query().Has("uploadId") {
			_, _ = io.ReadAll(r.Body)
			b := []byte{}
			for i := 1; ; i++ {
				part, ok := f.parts[key][i]
				if !ok {
					break
				}
				b = append(b, part...)
			}
			f.puts[key] = b
			w.Header().Set("Content-Type", "application/xml")
			compXML := `<?xml version="1.0" encoding="UTF-8"?>` +
				`<CompleteMultipartUploadResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">` +
				`<Location>http://example/backups/` + xmlEsc(key) + `</Location>` +
				`<Bucket>backups</Bucket><Key>` + xmlEsc(key) +
				`</Key><ETag>"fake-etag"</ETag></CompleteMultipartUploadResult>`
			_, _ = w.Write([]byte(compXML))
			return
		}
		// PUT part: PUT /backups/<key>?partNumber=&uploadId=
		if r.Method == http.MethodPut && r.URL.Query().Has("partNumber") {
			body, _ := io.ReadAll(r.Body)
			if strings.Contains(r.Header.Get("Content-Encoding"), "aws-chunked") {
				body = dechunkAWS(body)
			}
			n, _ := strconv.Atoi(r.URL.Query().Get("partNumber"))
			if f.parts[key] == nil {
				f.parts[key] = map[int][]byte{}
			}
			f.parts[key][n] = body
			w.Header().Set("ETag", `"part-etag"`)
			w.WriteHeader(http.StatusOK)
			return
		}
		// Single PUT object: PUT /backups/<key>
		if r.Method == http.MethodPut {
			f.singlePut(w, r, key)
			return
		}
		writeS3Err(w, http.StatusNotImplemented, "NotImplemented", "fake: unsupported", "REQ0")
	})
}

// dechunkAWS strips aws-chunked streaming-signature framing that
// minio-go sends on part/single PUTs ("<hexlen>;chunk-signature=<hex>\r\n"
// per chunk, terminated by "0;chunk-signature=<hex>\r\n\r\n"). Real
// MinIO dechunks server-side; httptest does not.
func dechunkAWS(body []byte) []byte {
	var out []byte
	for len(body) > 0 {
		nl := indexCRLF(body)
		if nl < 0 {
			return out
		}
		line := string(body[:nl])
		sizeStr, _, found := strings.Cut(line, ";")
		if !found {
			return out
		}
		size, err := strconv.ParseInt(strings.TrimSpace(sizeStr), 16, 64)
		if err != nil {
			return out
		}
		body = body[nl+2:]
		if size == 0 {
			return out
		}
		if int64(len(body)) < size {
			return append(out, body...)
		}
		out = append(out, body[:size]...)
		body = body[size+2:] // skip chunk + trailing CRLF
	}
	return out
}

func indexCRLF(b []byte) int {
	for i := 0; i+1 < len(b); i++ {
		if b[i] == '\r' && b[i+1] == '\n' {
			return i
		}
	}
	return -1
}

// fakeErrText maps fake error codes to (message, requestID) wire text.
func fakeErrText(code string) (string, string) {
	switch code {
	case "SlowDown":
		return "Please reduce your request rate.", "ABC412DEF"
	case "PreconditionFailed":
		return "precondition failed", "REQ2"
	default:
		return "fake put failure", "REQ1"
	}
}

// singlePut handles a known-size single PUT (manifest): conditional
// gate, aws-chunked dechunking, store.
func (f *fakeMinIO) singlePut(w http.ResponseWriter, r *http.Request, key string) {
	body, _ := io.ReadAll(r.Body)
	if strings.Contains(r.Header.Get("Content-Encoding"), "aws-chunked") {
		body = dechunkAWS(body)
	}
	if status, code, ok := f.putGateLocked(key, r.Header.Get("If-None-Match")); !ok {
		msg, reqID := fakeErrText(code)
		writeS3Err(w, status, code, msg, reqID)
		return
	}
	f.puts[key] = body
	w.Header().Set("ETag", `"fake-etag"`)
	w.WriteHeader(http.StatusOK)
}

func xmlEsc(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	return r.Replace(s)
}

func writeS3Err(w http.ResponseWriter, status int, code, msg, reqID string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><Error><Code>` + code +
		`</Code><Message>` + msg + `</Message><RequestId>` + reqID + `</RequestId><HostId>host</HostId></Error>`))
}

// newFakeStore wires the REAL minio-go client (via NewS3Store) to the
// httptest fake, so the hermetic tests exercise the production code
// path end to end over HTTP.
func newFakeStore(t *testing.T) (*storage.S3Store, *fakeMinIO) {
	t.Helper()
	clearAWSEnv(t)
	fake := newFakeMinIO()
	srv := httptest.NewServer(fake.handler())
	t.Cleanup(srv.Close)
	cfg := storage.Config{URL: "s3://backups?endpoint=" + url.QueryEscape(srv.URL) +
		"&region=us-east-1&force_path_style=true&tls=false" +
		"&access_key_id=minioadmin&secret_access_key=minioadmin"}
	store, err := storage.NewS3Store(cfg)
	if err != nil {
		t.Fatalf("NewS3Store: %v", err)
	}
	return store, fake
}

// Not parallel: env-isolated via clearAWSEnv in newFakeStore (t.Setenv panics in parallel tests).
//
//nolint:paralleltest // env-isolated via clearAWSEnv; t.Setenv panics in parallel tests.
func TestPutObject_EndpointPathKeyPrefix(t *testing.T) {
	clearAWSEnv(t)
	fake := newFakeMinIO()
	srv := httptest.NewServer(fake.handler())
	t.Cleanup(srv.Close)
	cfg := storage.Config{URL: "s3://backups?endpoint=" + url.QueryEscape(srv.URL+"/base") +
		"&region=us-east-1&force_path_style=true&tls=false" +
		"&access_key_id=minioadmin&secret_access_key=minioadmin"}
	store, err := storage.NewS3Store(cfg)
	if err != nil {
		t.Fatalf("NewS3Store: %v", err)
	}
	if got := store.ClientOptions().KeyPrefix; got != "base" {
		t.Fatalf("KeyPrefix = %q, want base", got)
	}

	ctx := context.Background()
	key := "demo/2026-12-22T103045Z/backup.tar"
	meta, err := store.PutObject(ctx, key, strings.NewReader("payload"), storage.PutOptions{})
	if err != nil {
		t.Fatalf("PutObject: %v", err)
	}
	if meta.Key != key {
		t.Fatalf("ObjectMeta.Key = %q, want logical key %q", meta.Key, key)
	}
	if string(fake.puts["base/"+key]) != "payload" {
		t.Fatalf("object not stored under prefixed key; keys=%v", fake.puts)
	}
	if _, ok := fake.puts[key]; ok {
		t.Fatalf("object stored under unprefixed key; keys=%v", fake.puts)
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
	if _, ok := fake.puts["base/demo/2026-12-22T103045Z/manifest.json"]; !ok {
		t.Fatalf("manifest not stored under prefixed key; keys=%v", fake.puts)
	}
	// Physical key is prefixed; logical Object.Key must stay the
	// unprefixed argument key (meta.Key == key asserted above).
	rawManifest, ok := fake.puts["base/demo/2026-12-22T103045Z/manifest.json"]
	if !ok {
		t.Fatal("manifest bytes missing after existence check")
	}
	var decoded source.Manifest
	if uerr := json.Unmarshal(rawManifest, &decoded); uerr != nil {
		t.Fatalf("decode stored manifest: %v (%s)", uerr, rawManifest)
	}
	if decoded.Object.Key != key {
		t.Fatalf("manifest Object.Key = %q, want logical key %q", decoded.Object.Key, key)
	}
	if decoded.Object.ObjectSHA256 != meta.ObjectSHA256 {
		t.Fatalf(
			"manifest ObjectSHA256 = %q, want %q",
			decoded.Object.ObjectSHA256, meta.ObjectSHA256)
	}
}

//nolint:paralleltest // env-isolated via clearAWSEnv in newFakeStore; t.Setenv panics in parallel tests.
func TestPutObject_StreamingSHAAndSize(t *testing.T) {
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

//nolint:paralleltest // env-isolated via clearAWSEnv in newFakeStore; t.Setenv panics in parallel tests.
func TestPutObject_Errors(t *testing.T) {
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

//nolint:paralleltest // env-isolated via clearAWSEnv in newFakeStore; t.Setenv panics in parallel tests.
func TestPutObject_ConditionalPUT(t *testing.T) {
	ctx := context.Background()
	key := "demo/2026-12-22T103045Z/backup.tar"

	// Overwrite disabled: PUT must carry If-None-Match: *.
	store, fake := newFakeStore(t)
	if _, err := store.PutObject(ctx, key, strings.NewReader("x"), storage.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	if fake.lastCond != "*" {
		t.Fatalf("IfNoneMatch=%q want \"*\"", fake.lastCond)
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
	if fake.lastCond != "" {
		t.Fatalf("IfNoneMatch=%q want unset for overwrite PUT", fake.lastCond)
	}

	// PreconditionFailed maps to ErrObjectExists.
	store2, fake2 := newFakeStore(t)
	fake2.precond = true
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

	// An unrelated failure whose RequestId merely contains "412" must
	// not be misclassified as a precondition failure.
	store3, fake3 := newFakeStore(t)
	fake3.forceErr = true
	if _, err := store3.PutObject(
		ctx,
		key,
		strings.NewReader("x"),
		storage.PutOptions{},
	); errors.Is(err, storage.ErrObjectExists) || !errors.Is(err, storage.ErrPutObject) {
		t.Fatalf("slowdown with 412 in request id: want ErrPutObject, got %v", err)
	}
}

//nolint:paralleltest // env-isolated via clearAWSEnv in newFakeStore; t.Setenv panics in parallel tests.
func TestPutObject_ReadError(t *testing.T) {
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

//nolint:paralleltest // env-isolated via clearAWSEnv in newFakeStore; t.Setenv panics in parallel tests.
func TestWriteManifest_AfterPut_BesideObject(t *testing.T) {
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

//nolint:paralleltest,tparallel // env-isolated via clearAWSEnv; t.Setenv panics in parallel tests.
func TestNewS3Store_ConfigValidation(t *testing.T) {
	clearAWSEnv(t)

	// Hermeticity: ambient AWS_* values are cleared above, so every
	// case resolves credentials from its URL alone. Ambient complete
	// env pairs would otherwise win over the URL pair, and partial
	// env (e.g. AWS_SESSION_TOKEN alone) would reject even complete
	// URL credentials.
	bad := []struct {
		name string
		cfg  storage.Config
	}{
		{"wrapped empty bucket", storage.Config{URL: "s3://?endpoint=" +
			url.QueryEscape("http://127.0.0.1:9000") +
			"&region=us-east-1&access_key_id=minioadmin&secret_access_key=minioadmin"}},
		{"wrapped empty endpoint", storage.Config{URL: "s3://backups?region=us-east-1" +
			"&access_key_id=minioadmin&secret_access_key=minioadmin"}},
		{"wrapped unknown query key", storage.Config{URL: "s3://backups?endpoint=" +
			url.QueryEscape("http://127.0.0.1:9000") +
			"&region=us-east-1&bogus=1&access_key_id=minioadmin&secret_access_key=minioadmin"}},
		{"atypical bad endpoint", storage.Config{URL: "s3://backups?endpoint=" +
			url.QueryEscape("://bad") +
			"&region=us-east-1&access_key_id=minioadmin&secret_access_key=minioadmin"}},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := storage.NewS3Store(tc.cfg); !errors.Is(err, storage.ErrInvalidConfig) {
				t.Fatalf("want ErrInvalidConfig, got %v", err)
			}
		})
	}
	// Empty region is NOW VALID (auto-locate); explicit region too.
	valid := []struct {
		cfg           storage.Config
		wantEndpoint  string
		wantRegion    string
		wantTLS       bool
		wantForcePath bool
	}{
		{storage.Config{URL: "s3://backups?endpoint=" +
			url.QueryEscape("http://127.0.0.1:9000") +
			"&force_path_style=true&tls=false&access_key_id=minioadmin&secret_access_key=minioadmin"},
			"http://127.0.0.1:9000", "", false, true},
		{storage.Config{URL: "s3://backups?endpoint=" +
			url.QueryEscape("http://127.0.0.1:9000") +
			"&region=us-east-1&force_path_style=true&tls=false&access_key_id=minioadmin&secret_access_key=minioadmin"},
			"http://127.0.0.1:9000", "us-east-1", false, true},
		{storage.Config{URL: "s3://backups?endpoint=" +
			url.QueryEscape("https://127.0.0.1:9443") +
			"&tls=true&access_key_id=id&secret_access_key=secret&session_token=tok&force_path_style=true"},
			"https://127.0.0.1:9443", "", true, true},
	}
	for _, tc := range valid {
		t.Run(tc.wantEndpoint+tc.wantRegion, func(t *testing.T) {
			s, err := storage.NewS3Store(tc.cfg)
			if err != nil {
				t.Fatalf("valid config: %v", err)
			}
			if s == nil {
				t.Fatal("nil store")
			}
			opts := s.ClientOptions()
			if !opts.ForcePathStyle || opts.ForcePathStyle != tc.wantForcePath ||
				opts.Endpoint != tc.wantEndpoint ||
				opts.Bucket != "backups" || opts.Region != tc.wantRegion || opts.TLS != tc.wantTLS {
				t.Fatalf("client options mismatch: %+v (want endpoint %q region %q tls %v forcePathStyle %v)",
					opts, tc.wantEndpoint, tc.wantRegion, tc.wantTLS, tc.wantForcePath)
			}
		})
	}
}
