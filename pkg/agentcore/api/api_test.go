package api_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-core-fx/fiberfx"
	"github.com/gofiber/fiber/v3"
	"go.uber.org/zap"

	"github.com/backupflex/agent-file/pkg/agentcore/api"
	"github.com/backupflex/agent-file/pkg/agentcore/source"
	"github.com/backupflex/agent-file/pkg/agentcore/storage"
)

// fakeStore records call order and stored bytes/manifest.
type fakeStore struct {
	mu             sync.Mutex
	order          []string
	object         []byte
	manifest       source.Manifest
	hasManifest    bool
	putErr         error
	manifestErr    error
	nonDrainingErr error // when set, PutObject refuses without reading r
}

func (f *fakeStore) PutObject(
	_ context.Context,
	key string,
	r io.Reader,
	_ storage.PutOptions,
) (storage.ObjectMeta, error) {
	if f.nonDrainingErr != nil {
		return storage.ObjectMeta{}, f.nonDrainingErr
	}
	data, err := io.ReadAll(r)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.order = append(f.order, "put")
	if f.putErr != nil {
		return storage.ObjectMeta{}, f.putErr
	}
	if err != nil {
		return storage.ObjectMeta{}, err
	}
	f.object = data
	sum := sha256.Sum256(data)
	return storage.ObjectMeta{Key: key, SizeBytes: int64(len(data)), ObjectSHA256: hex.EncodeToString(sum[:])}, nil
}

func (f *fakeStore) WriteManifest(_ context.Context, _ string, m source.Manifest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.order = append(f.order, "manifest")
	if f.manifestErr != nil {
		return f.manifestErr
	}
	f.manifest = m
	f.hasManifest = true
	return nil
}

func (f *fakeStore) snapshot() ([]string, source.Manifest, bool, []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.order...), f.manifest, f.hasManifest, append([]byte(nil), f.object...)
}

// fakeSource with a scripted Run body.
type fakeSource struct {
	typ string
	run func(ctx context.Context, w io.Writer) (source.Manifest, error)
}

func (f *fakeSource) Type() string { return f.typ }

func (f *fakeSource) Run(ctx context.Context, _ source.TaskConfig, w io.Writer) (source.Manifest, error) {
	return f.run(ctx, w)
}

func okSource() *fakeSource {
	return &fakeSource{typ: "file", run: func(_ context.Context, w io.Writer) (source.Manifest, error) {
		if _, err := w.Write([]byte("tar-bytes")); err != nil {
			return source.Manifest{}, err
		}
		return source.Manifest{
			SchemaVersion: source.SchemaVersionV1,
			Source:        source.Origin{Type: "file", Path: "/fixture"},
		}, nil
	}}
}

func newTestApp(reg *source.Registry, st *fakeStore) *fiber.App {
	mem := api.NewMemoryStore()
	runner := api.NewRunner(reg, st, mem, zap.NewNop(), "test-version")
	h := api.NewHandler(mem, runner, reg, nil, zap.NewNop())
	app := fiber.New(fiber.Config{ErrorHandler: fiberfx.NewJSONErrorHandler(zap.NewNop())})
	h.Register(app.Group("/api/v1"))
	return app
}

func doReq(t *testing.T, app *fiber.App, method, path, body string) (int, []byte) {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rdr)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := app.Test(req, fiber.TestConfig{Timeout: 10 * time.Second})
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, data
}

type taskJSON struct {
	ID     string `json:"id"`
	Source struct {
		Type     string   `json:"type"`
		Path     string   `json:"path"`
		Includes []string `json:"includes"`
	} `json:"source"`
	Schedule string `json:"schedule,omitempty"`
}

type jobJSON struct {
	ID            string `json:"id"`
	TaskID        string `json:"task_id"`
	Trigger       string `json:"trigger"`
	Status        string `json:"status"`
	SizeBytes     int64  `json:"size_bytes"`
	SHA256        string `json:"sha256"`
	ContentSHA256 string `json:"content_sha256"`
	ObjectSHA256  string `json:"object_sha256"`
	Error         string `json:"error"`
	StartedAt     string `json:"started_at"`
	FinishedAt    string `json:"finished_at"`
}

func decodeJob(t *testing.T, data []byte) jobJSON {
	t.Helper()
	var j jobJSON
	if err := json.Unmarshal(data, &j); err != nil {
		t.Fatalf("decode job %s: %v", data, err)
	}
	return j
}

func waitJob(t *testing.T, app *fiber.App, id string) jobJSON {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		code, data := doReq(t, app, http.MethodGet, "/api/v1/jobs/"+id, "")
		if code != http.StatusOK {
			t.Fatalf("poll job: code %d body %s", code, data)
		}
		j := decodeJob(t, data)
		if j.Status == api.StatusReady || j.Status == api.StatusFailed {
			return j
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("job %s never terminal", id)
	return jobJSON{}
}

// Happy-path CRUD incl. G1 payload shape (id + flattened includes/excludes).
func TestTasksCRUD(t *testing.T) {
	t.Parallel()
	app := newTestApp(source.NewRegistry(okSource()), &fakeStore{})

	code, body := doReq(t, app, http.MethodPost, "/api/v1/tasks",
		`{"id":"demo","source":{"type":"file","path":"/tmp/bfx-fixture","includes":["*"],"excludes":[]}}`)
	if code != http.StatusCreated {
		t.Fatalf("create: code=%d body=%s", code, body)
	}
	var created taskJSON
	if err := json.Unmarshal(
		body,
		&created,
	); err != nil || created.ID != "demo" ||
		created.Source.Path != "/tmp/bfx-fixture" {
		t.Fatalf("create body: %s err=%v", body, err)
	}

	code, body = doReq(t, app, http.MethodGet, "/api/v1/tasks/demo", "")
	if code != http.StatusOK || !strings.Contains(string(body), `"demo"`) {
		t.Fatalf("get: code=%d body=%s", code, body)
	}

	code, body = doReq(t, app, http.MethodGet, "/api/v1/tasks", "")
	if code != http.StatusOK || !strings.Contains(string(body), `"demo"`) {
		t.Fatalf("list: code=%d body=%s", code, body)
	}

	// Update: change path.
	code, body = doReq(t, app, http.MethodPut, "/api/v1/tasks/demo",
		`{"source":{"type":"file","path":"/tmp/other","includes":["*.txt"]}}`)
	if code != http.StatusOK || !strings.Contains(string(body), "/tmp/other") {
		t.Fatalf("update: code=%d body=%s", code, body)
	}

	code, _ = doReq(t, app, http.MethodDelete, "/api/v1/tasks/demo", "")
	if code != http.StatusNoContent {
		t.Fatalf("delete: code=%d", code)
	}
	code, _ = doReq(t, app, http.MethodGet, "/api/v1/tasks/demo", "")
	if code != http.StatusNotFound {
		t.Fatalf("get after delete: code=%d want 404", code)
	}
}

// Input variations: generated id, relative path, schedule carried.
func TestCreateGeneratedIDAndVariations(t *testing.T) {
	t.Parallel()
	app := newTestApp(source.NewRegistry(okSource()), &fakeStore{})
	for _, tc := range []struct{ name, payload string }{
		{"generated id", `{"source":{"type":"file","path":"rel/dir"}}`},
		{"schedule carried", `{"id":"sched","source":{"type":"file","path":"/x"},"schedule":"* * * * *"}`},
		{"root path", `{"id":"rootp","source":{"type":"file","path":"/"}}`},
	} {
		code, body := doReq(t, app, http.MethodPost, "/api/v1/tasks", tc.payload)
		if code != http.StatusCreated {
			t.Errorf("%s: code=%d body=%s", tc.name, code, body)
		}
		var got taskJSON
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("%s: decode response %s: %v", tc.name, body, err)
		}
		if got.ID == "" {
			t.Errorf("%s: empty id in %s", tc.name, body)
		}
	}
}

// Validation / boundary / error-path table.
func TestTaskValidationErrors(t *testing.T) {
	t.Parallel()
	app := newTestApp(source.NewRegistry(okSource()), &fakeStore{})
	cases := []struct {
		name, payload string
		method, path  string
		want          int
	}{
		{"missing path", `{"id":"a","source":{"type":"file"}}`, "POST", "/api/v1/tasks", 400},
		{"empty path", `{"id":"a","source":{"type":"file","path":""}}`, "POST", "/api/v1/tasks", 400},
		{"missing type", `{"id":"a","source":{"path":"/x"}}`, "POST", "/api/v1/tasks", 400},
		{"unknown type mysql", `{"id":"a","source":{"type":"mysql","path":"/x"}}`, "POST", "/api/v1/tasks", 400},
		{"unknown type empty-ish", `{"id":"a","source":{"type":"FILE","path":"/x"}}`, "POST", "/api/v1/tasks", 400},
		{"slash id", `{"id":"a/b","source":{"type":"file","path":"/x"}}`, "POST", "/api/v1/tasks", 400},
		{"dotdot id", `{"id":"..","source":{"type":"file","path":"/x"}}`, "POST", "/api/v1/tasks", 400},
		{"malformed json", `{`, "POST", "/api/v1/tasks", 400},
		{"get unknown", ``, "GET", "/api/v1/tasks/nope", 404},
		{"update unknown", `{"source":{"type":"file","path":"/x"}}`, "PUT", "/api/v1/tasks/nope", 404},
		{"delete unknown", ``, "DELETE", "/api/v1/tasks/nope", 404},
		{"run unknown task", ``, "POST", "/api/v1/tasks/nope/run", 404},
		{"get unknown job", ``, "GET", "/api/v1/jobs/nope", 404},
	}
	for _, tc := range cases {
		code, body := doReq(t, app, tc.method, tc.path, tc.payload)
		if code != tc.want {
			t.Errorf("%s: code=%d want %d body=%s", tc.name, code, tc.want, body)
		}
		if tc.want >= 400 && !strings.Contains(string(body), "message") {
			t.Errorf("%s: error body lacks message field: %s", tc.name, body)
		}
	}
	// Duplicate id -> 409.
	doReq(t, app, http.MethodPost, "/api/v1/tasks", `{"id":"dup","source":{"type":"file","path":"/x"}}`)
	code, body := doReq(t, app, http.MethodPost, "/api/v1/tasks", `{"id":"dup","source":{"type":"file","path":"/x"}}`)
	if code != http.StatusConflict {
		t.Errorf("duplicate: code=%d body=%s want 409", code, body)
	}
	// Empty lists are 200 arrays, not errors.
	app2 := newTestApp(source.NewRegistry(okSource()), &fakeStore{})
	for _, p := range []string{"/api/v1/tasks", "/api/v1/jobs"} {
		code, body = doReq(t, app2, http.MethodGet, p, "")
		if code != http.StatusOK || strings.TrimSpace(string(body)) != "[]" {
			t.Errorf("empty list %s: code=%d body=%s", p, code, body)
		}
	}
}

// Run lifecycle: 202, poll ready, sha chain, manifest enrichment after PUT.
func TestRunReadyManifestOrder(t *testing.T) {
	t.Parallel()
	st := &fakeStore{}
	app := newTestApp(source.NewRegistry(okSource()), st)
	doReq(
		t,
		app,
		http.MethodPost,
		"/api/v1/tasks",
		`{"id":"demo","source":{"type":"file","path":"/tmp/bfx-fixture","includes":["*"]}}`,
	)

	code, body := doReq(t, app, http.MethodPost, "/api/v1/tasks/demo/run", "")
	if code != http.StatusAccepted {
		t.Fatalf("run: code=%d body=%s want 202", code, body)
	}
	var runResp struct {
		JobID string `json:"job_id"`
	}
	if err := json.Unmarshal(body, &runResp); err != nil || runResp.JobID == "" {
		t.Fatalf("run body: %s err=%v", body, err)
	}
	j := waitJob(t, app, runResp.JobID)
	if j.Status != api.StatusReady || j.SizeBytes == 0 || j.SHA256 == "" {
		t.Fatalf("job not ready: %+v", j)
	}
	sum := sha256.Sum256([]byte("tar-bytes"))
	wantSHA := hex.EncodeToString(sum[:])
	if j.SHA256 != wantSHA || j.ObjectSHA256 != wantSHA || j.ContentSHA256 != wantSHA {
		t.Fatalf("sha mismatch job=%+v want %s", j, wantSHA)
	}
	if j.TaskID != "demo" || j.Trigger != "manual" || j.StartedAt == "" || j.FinishedAt == "" {
		t.Fatalf("job fields: %+v", j)
	}
	order, m, hasManifest, obj := st.snapshot()
	if !hasManifest || len(order) != 2 || order[0] != "put" || order[1] != "manifest" {
		t.Fatalf("order=%v hasManifest=%v", order, hasManifest)
	}
	if string(obj) != "tar-bytes" {
		t.Fatalf("object bytes = %q", obj)
	}
	assertManifest(t, m, wantSHA, runResp.JobID, int64(len(obj)))
	// Jobs list contains it.
	code, body = doReq(t, app, http.MethodGet, "/api/v1/jobs", "")
	if code != http.StatusOK || !strings.Contains(string(body), runResp.JobID) {
		t.Fatalf("jobs list: code=%d body=%s", code, body)
	}
}

func assertManifest(t *testing.T, m source.Manifest, wantSHA, jobID string, size int64) {
	t.Helper()
	bad := m.Object.ObjectSHA256 != wantSHA
	bad = bad || m.ContentSHA256 != wantSHA
	bad = bad || m.Status != "ready"
	bad = bad || m.Method.Compress || m.Method.Encrypt
	bad = bad || m.TaskID != "demo" || m.JobID != jobID
	bad = bad || m.ToolVersion != "test-version" || m.Source.Path != "/fixture" || m.SchemaVersion != 1
	bad = bad || m.Object.Key != fmt.Sprintf("demo/%s/backup.tar", m.CreatedAt.UTC().Format("2006-01-02T150405Z"))
	bad = bad || m.Object.SizeBytes != size
	if bad {
		t.Fatalf("manifest enrichment wrong: %+v", m)
	}
}

// Invariant: W1 raw method => content_sha == object_sha on every run (3 runs).
func TestRunSHAInvariantThreeRuns(t *testing.T) {
	t.Parallel()
	st := &fakeStore{}
	app := newTestApp(source.NewRegistry(okSource()), st)
	doReq(t, app, http.MethodPost, "/api/v1/tasks", `{"id":"demo","source":{"type":"file","path":"/x"}}`)
	for i := range 3 {
		_, body := doReq(t, app, http.MethodPost, "/api/v1/tasks/demo/run", "")
		var runResp struct {
			JobID string `json:"job_id"`
		}
		if err := json.Unmarshal(body, &runResp); err != nil {
			t.Fatalf("iter %d: %v %s", i, err, body)
		}
		j := waitJob(t, app, runResp.JobID)
		if j.Status != api.StatusReady || j.SHA256 == "" || j.ObjectSHA256 == "" || j.ContentSHA256 == "" {
			t.Fatalf("iter %d job not ready: %+v", i, j)
		}
		if j.SHA256 != j.ObjectSHA256 || j.ObjectSHA256 != j.ContentSHA256 {
			t.Fatalf("iter %d sha skew: %+v", i, j)
		}
	}
}

// Failure paths: source error and PUT error -> failed job, no manifest.
func TestRunFailuresNoManifest(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		src  *fakeSource
		st   *fakeStore
	}{
		{"source error", &fakeSource{typ: "file", run: func(_ context.Context, w io.Writer) (source.Manifest, error) {
			_, _ = w.Write([]byte("partial"))
			return source.Manifest{}, errors.New("boom source")
		}}, &fakeStore{}},
		{"put error", okSource(), &fakeStore{putErr: errors.New("boom put")}},
		{"manifest error", okSource(), &fakeStore{manifestErr: errors.New("boom manifest")}},
	}
	for _, tc := range cases {
		app := newTestApp(source.NewRegistry(tc.src), tc.st)
		doReq(t, app, http.MethodPost, "/api/v1/tasks", `{"id":"demo","source":{"type":"file","path":"/x"}}`)
		code, body := doReq(t, app, http.MethodPost, "/api/v1/tasks/demo/run", "")
		if code != http.StatusAccepted {
			t.Fatalf("%s run: %d %s", tc.name, code, body)
		}
		var runResp struct {
			JobID string `json:"job_id"`
		}
		_ = json.Unmarshal(body, &runResp)
		j := waitJob(t, app, runResp.JobID)
		if j.Status != api.StatusFailed || j.Error == "" {
			t.Errorf("%s: job=%+v want failed+error", tc.name, j)
		}
		_, _, hasManifest, _ := tc.st.snapshot()
		if tc.name != "manifest error" && hasManifest {
			t.Errorf("%s: manifest written on failure", tc.name)
		}
	}
}

// Overlap: second manual run while running -> 409 + running job id (ND-overlap).
func TestRunOverlapConflict(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	blocker := &fakeSource{typ: "file", run: func(ctx context.Context, w io.Writer) (source.Manifest, error) {
		once.Do(func() { close(started) })
		select {
		case <-release:
		case <-ctx.Done():
			return source.Manifest{}, ctx.Err()
		}
		_, _ = w.Write([]byte("tar-bytes"))
		return source.Manifest{SchemaVersion: 1, Source: source.Origin{Type: "file", Path: "/x"}}, nil
	}}
	app := newTestApp(source.NewRegistry(blocker), &fakeStore{})
	doReq(t, app, http.MethodPost, "/api/v1/tasks", `{"id":"demo","source":{"type":"file","path":"/x"}}`)
	_, body := doReq(t, app, http.MethodPost, "/api/v1/tasks/demo/run", "")
	var runResp struct {
		JobID string `json:"job_id"`
	}
	_ = json.Unmarshal(body, &runResp)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("source never started")
	}
	code, body := doReq(t, app, http.MethodPost, "/api/v1/tasks/demo/run", "")
	if code != http.StatusConflict {
		t.Fatalf("overlap: code=%d body=%s want 409", code, body)
	}
	if !strings.Contains(string(body), runResp.JobID) {
		t.Fatalf("overlap body lacks running job id %s: %s", runResp.JobID, body)
	}
	close(release)
	j := waitJob(t, app, runResp.JobID)
	if j.Status != api.StatusReady {
		t.Fatalf("first job after release: %+v", j)
	}
}

// Real FileSource end-to-end (G1 shape with tmp fixture).
func TestRunRealFileSource(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("alpha"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sub", "b.txt"), []byte("beta"), 0o600); err != nil {
		t.Fatal(err)
	}
	st := &fakeStore{}
	app := newTestApp(source.NewRegistry(source.NewFileSource()), st)
	payload, _ := json.Marshal(map[string]any{"id": "demo", "source": map[string]any{
		"type": "file", "path": dir, "includes": []string{"*"}, "excludes": []string{},
	}})
	code, body := doReq(t, app, http.MethodPost, "/api/v1/tasks", string(payload))
	if code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, body)
	}
	_, body = doReq(t, app, http.MethodPost, "/api/v1/tasks/demo/run", "")
	var runResp struct {
		JobID string `json:"job_id"`
	}
	_ = json.Unmarshal(body, &runResp)
	j := waitJob(t, app, runResp.JobID)
	if j.Status != api.StatusReady {
		t.Fatalf("real run job: %+v", j)
	}
	_, _, _, obj := st.snapshot()
	sum := sha256.Sum256(obj)
	if j.SHA256 != hex.EncodeToString(sum[:]) || j.SizeBytes != int64(len(obj)) {
		t.Fatalf("real sha/size mismatch job=%+v objlen=%d", j, len(obj))
	}
}

// Concurrent admission: exactly one run wins; the rest get 409.
func TestRunConcurrentAdmissionSingleWinner(t *testing.T) {
	t.Parallel()

	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	blocker := &fakeSource{typ: "file", run: func(ctx context.Context, w io.Writer) (source.Manifest, error) {
		once.Do(func() { close(started) })
		select {
		case <-release:
		case <-ctx.Done():
			return source.Manifest{}, ctx.Err()
		}
		_, _ = w.Write([]byte("tar-bytes"))
		return source.Manifest{SchemaVersion: 1, Source: source.Origin{Type: "file", Path: "/x"}}, nil
	}}
	app := newTestApp(source.NewRegistry(blocker), &fakeStore{})
	doReq(t, app, http.MethodPost, "/api/v1/tasks", `{"id":"demo","source":{"type":"file","path":"/x"}}`)

	const racers = 8
	codes := make(chan int, racers)
	var wg sync.WaitGroup
	wg.Add(racers)
	for range racers {
		go func() {
			defer wg.Done()
			code, _ := doReq(t, app, http.MethodPost, "/api/v1/tasks/demo/run", "")
			codes <- code
		}()
	}
	wg.Wait()
	close(codes)
	wins, conflicts := 0, 0
	for code := range codes {
		switch code {
		case http.StatusAccepted:
			wins++
		case http.StatusConflict:
			conflicts++
		default:
			t.Fatalf("unexpected code %d", code)
		}
	}
	if wins != 1 || conflicts != racers-1 {
		t.Fatalf("wins=%d conflicts=%d want 1/%d", wins, conflicts, racers-1)
	}
	close(release)
}

// Regression: a store that refuses before reading the pipe must not
// deadlock the runner; the job must reach failed and the task reusable.
func TestRunNonDrainingStoreFailsJob(t *testing.T) {
	t.Parallel()

	big := &fakeSource{typ: "file", run: func(_ context.Context, w io.Writer) (source.Manifest, error) {
		chunk := make([]byte, 8192)
		for i := range 64 {
			if _, err := w.Write(chunk); err != nil {
				return source.Manifest{}, err
			}
			_ = i
		}
		return source.Manifest{SchemaVersion: 1, Source: source.Origin{Type: "file", Path: "/x"}}, nil
	}}
	st := &fakeStore{nonDrainingErr: errors.New("refused without reading")}
	app := newTestApp(source.NewRegistry(big), st)
	doReq(t, app, http.MethodPost, "/api/v1/tasks", `{"id":"demo","source":{"type":"file","path":"/x"}}`)

	code, body := doReq(t, app, http.MethodPost, "/api/v1/tasks/demo/run", "")
	if code != http.StatusAccepted {
		t.Fatalf("run: code=%d body=%s want 202", code, body)
	}
	var runResp struct {
		JobID string `json:"job_id"`
	}
	if err := json.Unmarshal(body, &runResp); err != nil {
		t.Fatalf("run body: %s err=%v", body, err)
	}
	j := waitJob(t, app, runResp.JobID)
	if j.Status != api.StatusFailed || j.Error == "" {
		t.Fatalf("job=%+v want failed+error", j)
	}
	// Task is reusable: a second run is admitted (202), not stuck at 409.
	code, body = doReq(t, app, http.MethodPost, "/api/v1/tasks/demo/run", "")
	if code != http.StatusAccepted {
		t.Fatalf("second run after failure: code=%d body=%s want 202", code, body)
	}
}

// Loopback enforcement (ND-rest R1): >=3 distinct values each side.
func TestCheckBindLoopback(t *testing.T) {
	t.Parallel()
	allowed := []string{"127.0.0.1:3000", "localhost:3000", "[::1]:3000", "127.0.0.2:8080"}
	for _, addr := range allowed {
		if err := api.CheckBind(addr, false); err != nil {
			t.Errorf("CheckBind(%q) = %v want nil", addr, err)
		}
	}
	denied := []string{"0.0.0.0:3000", "192.168.1.5:3000", ":3000", "[::]:3000", "example.com:3000", ""}
	for _, addr := range denied {
		if err := api.CheckBind(addr, false); err == nil {
			t.Errorf("CheckBind(%q) = nil want error", addr)
		}
	}
	for _, addr := range denied[:3] {
		if err := api.CheckBind(addr, true); err != nil {
			t.Errorf("CheckBind(%q, allowRemote) = %v want nil", addr, err)
		}
	}
}
