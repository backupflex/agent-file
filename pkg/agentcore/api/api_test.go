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
	"path"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-core-fx/fiberfx"
	"github.com/go-core-fx/fiberfx/validation"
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

// ValidateConfig models the file impl hook: decode + path/filter checks.
func (f *fakeSource) ValidateConfig(raw json.RawMessage) error {
	var cfg struct {
		Path     string   `json:"path"`
		Includes []string `json:"includes"`
		Excludes []string `json:"excludes"`
	}
	if len(raw) == 0 || !json.Valid(raw) {
		return fmt.Errorf("%w: source config is missing or invalid JSON", source.ErrInvalidConfig)
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return fmt.Errorf("%w: decode file config: %w", source.ErrInvalidConfig, err)
	}
	if cfg.Path == "" {
		return fmt.Errorf("%w: source path is empty", source.ErrInvalidConfig)
	}
	for _, pat := range append(append([]string{}, cfg.Includes...), cfg.Excludes...) {
		if pat == "" {
			return fmt.Errorf("%w: empty pattern", source.ErrInvalidFilter)
		}
		if _, err := pathMatch(pat); err != nil {
			return fmt.Errorf("%w: pattern %q: %w", source.ErrInvalidFilter, pat, err)
		}
	}
	return nil
}

func pathMatch(p string) (bool, error) { return path.Match(p, "") }

func okSource() *fakeSource {
	return &fakeSource{typ: "file", run: func(_ context.Context, w io.Writer) (source.Manifest, error) {
		if _, err := w.Write([]byte("tar-bytes")); err != nil {
			return source.Manifest{}, err
		}
		return source.Manifest{
			SchemaVersion: source.SchemaVersionV1,
			Source:        source.Origin{Type: "file", Config: json.RawMessage(`{"path":"/fixture"}`)},
		}, nil
	}}
}

func newTestApp(reg *source.Registry, st *fakeStore) *fiber.App {
	svc := api.NewService(reg, st, api.NewMemoryStore(), zap.NewNop(), "test-version")
	h := api.NewHandler(svc, nil, zap.NewNop())
	app := fiber.New(fiber.Config{ErrorHandler: fiberfx.NewJSONErrorHandler(zap.NewNop())})
	v1 := app.Group("/api/v1")
	// Mirror production wiring (internal/server): validation errors
	// lifted to 400 ErrorResponse{details} by the middleware.
	v1.Use(validation.Middleware)
	h.Register(v1)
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
	ID       string              `json:"id"`
	Source   source.SourceConfig `json:"source"`
	Schedule string              `json:"schedule,omitempty"`
}

// fileSourceConfig renders the opaque file config JSON for a path.
func fileSourceConfig(path string) source.SourceConfig {
	cfg := struct {
		Path string `json:"path"`
	}{Path: path}
	raw, _ := json.Marshal(cfg)
	return source.SourceConfig{Type: "file", Config: raw}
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
		`{"id":"demo","source":{"type":"file","config":{"path":"/tmp/bfx-fixture","includes":["*"],"excludes":[]}}}`)
	if code != http.StatusCreated {
		t.Fatalf("create: code=%d body=%s", code, body)
	}
	var created taskJSON
	if err := json.Unmarshal(
		body,
		&created,
	); err != nil || created.ID != "demo" ||
		!strings.Contains(string(created.Source.Config), `"/tmp/bfx-fixture"`) {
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
		`{"source":{"type":"file","config":{"path":"/tmp/other","includes":["*.txt"]}}}`)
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
		{"generated id", `{"source":{"type":"file","config":{"path":"rel/dir"}}}`},
		{"schedule carried", `{"id":"sched","source":{"type":"file","config":{"path":"/x"}},"schedule":"* * * * *"}`},
		{"root path", `{"id":"rootp","source":{"type":"file","config":{"path":"/"}}}`},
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
		{"missing path", `{"id":"a","source":{"type":"file","config":{}}}`, "POST", "/api/v1/tasks", 400},
		{"empty path", `{"id":"a","source":{"type":"file","config":{"path":""}}}`, "POST", "/api/v1/tasks", 400},
		{
			"old flattened payload rejected",
			`{"id":"a","source":{"type":"file","path":"/x","includes":["*"]}}`,
			"POST",
			"/api/v1/tasks",
			400,
		},
		{"missing config", `{"id":"a","source":{"type":"file"}}`, "POST", "/api/v1/tasks", 400},
		{"missing type", `{"id":"a","source":{"config":{"path":"/x"}}}`, "POST", "/api/v1/tasks", 400},
		{
			"unknown type mysql",
			`{"id":"a","source":{"type":"mysql","config":{"path":"/x"}}}`,
			"POST",
			"/api/v1/tasks",
			400,
		},
		{
			"unknown type empty-ish",
			`{"id":"a","source":{"type":"FILE","config":{"path":"/x"}}}`,
			"POST",
			"/api/v1/tasks",
			400,
		},
		{"slash id", `{"id":"a/b","source":{"type":"file","config":{"path":"/x"}}}`, "POST", "/api/v1/tasks", 400},
		{"dotdot id", `{"id":"..","source":{"type":"file","config":{"path":"/x"}}}`, "POST", "/api/v1/tasks", 400},
		{"malformed json", `{`, "POST", "/api/v1/tasks", 400},
		{"get unknown", ``, "GET", "/api/v1/tasks/nope", 404},
		{"update unknown", `{"source":{"type":"file","config":{"path":"/x"}}}`, "PUT", "/api/v1/tasks/nope", 404},
		{"delete unknown", ``, "DELETE", "/api/v1/tasks/nope", 404},
		{"run unknown task", ``, "POST", "/api/v1/tasks/nope/run", 404},
		{"get unknown job", ``, "GET", "/api/v1/jobs/nope", 404},
	}
	for _, tc := range cases {
		code, body := doReq(t, app, tc.method, tc.path, tc.payload)
		if code != tc.want {
			t.Errorf("%s: code=%d want %d body=%s", tc.name, code, tc.want, body)
		}
		if tc.want >= 400 {
			assertErrorResponse(t, tc.name, body, code)
		}
	}
	// Duplicate id -> 409.
	doReq(t, app, http.MethodPost, "/api/v1/tasks", `{"id":"dup","source":{"type":"file","config":{"path":"/x"}}}`)
	code, body := doReq(
		t,
		app,
		http.MethodPost,
		"/api/v1/tasks",
		`{"id":"dup","source":{"type":"file","config":{"path":"/x"}}}`,
	)
	if code != http.StatusConflict {
		t.Errorf("duplicate: code=%d body=%s want 409", code, body)
	}
	assertErrorResponse(t, "duplicate", body, http.StatusConflict)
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
		`{"id":"demo","source":{"type":"file","config":{"path":"/tmp/bfx-fixture","includes":["*"]}}}`,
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
	bad = bad || m.ToolVersion != "test-version" || !strings.Contains(string(m.Source.Config), `"/fixture"`) ||
		m.SchemaVersion != 1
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
	doReq(t, app, http.MethodPost, "/api/v1/tasks", `{"id":"demo","source":{"type":"file","config":{"path":"/x"}}}`)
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
		doReq(t, app, http.MethodPost, "/api/v1/tasks", `{"id":"demo","source":{"type":"file","config":{"path":"/x"}}}`)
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
		return source.Manifest{
			SchemaVersion: 1,
			Source:        source.Origin{Type: "file", Config: json.RawMessage(`{"path":"/x"}`)},
		}, nil
	}}
	app := newTestApp(source.NewRegistry(blocker), &fakeStore{})
	doReq(t, app, http.MethodPost, "/api/v1/tasks", `{"id":"demo","source":{"type":"file","config":{"path":"/x"}}}`)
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
	assertErrorResponse(t, "overlap", body, http.StatusConflict)
	close(release)
	j := waitJob(t, app, runResp.JobID)
	if j.Status != api.StatusReady {
		t.Fatalf("first job after release: %+v", j)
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
		return source.Manifest{
			SchemaVersion: 1,
			Source:        source.Origin{Type: "file", Config: json.RawMessage(`{"path":"/x"}`)},
		}, nil
	}}
	app := newTestApp(source.NewRegistry(blocker), &fakeStore{})
	doReq(t, app, http.MethodPost, "/api/v1/tasks", `{"id":"demo","source":{"type":"file","config":{"path":"/x"}}}`)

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
		return source.Manifest{
			SchemaVersion: 1,
			Source:        source.Origin{Type: "file", Config: json.RawMessage(`{"path":"/x"}`)},
		}, nil
	}}
	st := &fakeStore{nonDrainingErr: errors.New("refused without reading")}
	app := newTestApp(source.NewRegistry(big), st)
	doReq(t, app, http.MethodPost, "/api/v1/tasks", `{"id":"demo","source":{"type":"file","config":{"path":"/x"}}}`)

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

// assertErrorResponse verifies the fiberfx ErrorResponse envelope:
// message always present (non-empty), code present and equal to the
// HTTP status for handler-produced errors, details omitted (never
// null) when nil. Validation errors are code 400 (middleware or
// handler) - caller passes code to assert.
func assertErrorResponse(t *testing.T, label string, body []byte, wantCode int) {
	t.Helper()
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Errorf("%s: error body not JSON object: %s (%v)", label, body, err)
		return
	}
	msgRaw, ok := raw["message"]
	if !ok {
		t.Errorf("%s: error body lacks message field: %s", label, body)
		return
	}
	var msg string
	if err := json.Unmarshal(msgRaw, &msg); err != nil || msg == "" {
		t.Errorf("%s: message empty/not string: %s", label, body)
	}
	if codeRaw, hasCode := raw["code"]; hasCode {
		var code int
		if err := json.Unmarshal(codeRaw, &code); err != nil || code != wantCode {
			t.Errorf("%s: code=%s want %d body=%s", label, codeRaw, wantCode, body)
		}
	} else {
		t.Errorf("%s: error body lacks code field (want %d): %s", label, wantCode, body)
	}
	if detRaw, hasDetails := raw["details"]; hasDetails && string(detRaw) == "null" {
		t.Errorf("%s: details must be omitted when nil, never null: %s", label, body)
	}
}

// TestErrorResponseShapeValidationDetails: invalid bodies (missing
// fields, malformed JSON, bad filter pattern) -> 400 ErrorResponse
// with details carrying validation info; no Bind-level raw leaks.
func TestErrorResponseShapeValidationDetails(t *testing.T) {
	t.Parallel()
	app := newTestApp(source.NewRegistry(okSource()), &fakeStore{})
	cases := []struct{ name, payload string }{
		{"missing source entirely", `{}`},
		{"missing path", `{"id":"a","source":{"type":"file","config":{}}}`},
		{"old flattened payload rejected", `{"id":"a","source":{"type":"file","path":"/x"}}`},
		{"missing config", `{"id":"a","source":{"type":"file"}}`},
		{"missing type", `{"id":"a","source":{"config":{"path":"/x"}}}`},
		{"malformed json", `{`},
		{"empty pattern", `{"id":"a","source":{"type":"file","config":{"path":"/x","includes":[""]}}}`},
		{"bad glob pattern", `{"id":"a","source":{"type":"file","config":{"path":"/x","includes":["["]}}}`},
		{"bad exclude glob", `{"id":"a","source":{"type":"file","config":{"path":"/x","excludes":["a["]}}}`},
	}
	for _, tc := range cases {
		code, body := doReq(t, app, http.MethodPost, "/api/v1/tasks", tc.payload)
		if code != http.StatusBadRequest {
			t.Errorf("%s: code=%d want 400 body=%s", tc.name, code, body)
			continue
		}
		assertErrorResponse(t, tc.name, body, http.StatusBadRequest)
	}
}

// TestRunSourceErrorAttributionF2: when the source fails AND the
// store surfaces the pipe read error as a put error, the job error
// must attribute the SOURCE failure (stat/path wording) and must
// NOT be led by "put object" wrapping the source message.
func TestRunSourceErrorAttributionF2(t *testing.T) {
	t.Parallel()
	srcErr := errors.New(`stat source path /nonexistent-bfx: stat /nonexistent-bfx: no such file or directory`)
	src := &fakeSource{typ: "file", run: func(_ context.Context, w io.Writer) (source.Manifest, error) {
		// Write a little then fail like the real file source stat path:
		// error reaches the store reader via the pipe.
		_, _ = w.Write([]byte("partial"))
		return source.Manifest{}, srcErr
	}}
	// Store mimics real storage: io.ReadAll surfaces the pipe error,
	// wrapped as a put error (like s3.go ErrPutObject wrapping).
	st := &fakeStore{putErr: nil}
	_ = st
	app := newTestApp(source.NewRegistry(src), st)
	doReq(
		t,
		app,
		http.MethodPost,
		"/api/v1/tasks",
		`{"id":"demo","source":{"type":"file","config":{"path":"/nonexistent-bfx"}}}`,
	)
	code, body := doReq(t, app, http.MethodPost, "/api/v1/tasks/demo/run", "")
	if code != http.StatusAccepted {
		t.Fatalf("run: code=%d body=%s", code, body)
	}
	var runResp struct {
		JobID string `json:"job_id"`
	}
	if err := json.Unmarshal(body, &runResp); err != nil {
		t.Fatalf("decode run: %v body=%s", err, body)
	}
	j := waitJob(t, app, runResp.JobID)
	if j.Status != api.StatusFailed {
		t.Fatalf("job=%+v want failed", j)
	}
	if !strings.Contains(j.Error, "stat source path") {
		t.Fatalf("F2: job error must attribute source/stat failure, got %q", j.Error)
	}
	if strings.HasPrefix(j.Error, "put object") {
		t.Fatalf("F2: job error must not be led by put-object wrap: %q", j.Error)
	}
}

// TestValidateMethods covers Validate() on source config / TaskConfig
// / DTO-level rules: boundaries (empty, ok) and error-path wrapping.
func TestValidateMethods(t *testing.T) {
	t.Parallel()
	// Core TaskConfig.Validate checks type + opaque config presence only.
	if err := (source.TaskConfig{ID: "demo", Source: fileSourceConfig("/x")}).Validate(); err != nil {
		t.Errorf("valid TaskConfig: %v", err)
	}
	for _, tc := range []struct {
		name string
		cfg  source.TaskConfig
	}{
		{"empty type", source.TaskConfig{ID: "d", Source: source.SourceConfig{Config: json.RawMessage(`{"path":"/x"}`)}}},
		{"missing config", source.TaskConfig{ID: "d", Source: source.SourceConfig{Type: "file"}}},
		{"invalid config json", source.TaskConfig{ID: "d", Source: source.SourceConfig{Type: "file", Config: json.RawMessage(`{`)}}},
	} {
		if err := tc.cfg.Validate(); err == nil {
			t.Errorf("%s: Validate() = nil want error", tc.name)
		} else if !errors.Is(err, source.ErrInvalidConfig) {
			t.Errorf("%s: Validate() = %v want ErrInvalidConfig wrap", tc.name, err)
		}
	}
	// Unknown type is NOT a Validate failure (registry/runtime check).
	if err := (source.TaskConfig{ID: "d", Source: source.SourceConfig{Type: "mysql", Config: json.RawMessage(`{"path":"/x"}`)}}).Validate(); err != nil {
		t.Errorf("unknown type must pass Validate (registry check), got %v", err)
	}
	// Opaque config round-trip: unknown type config bytes preserved raw.
	raw := json.RawMessage(`{"custom":123,"nested":{"a":1}}`)
	tc := source.TaskConfig{ID: "d", Source: source.SourceConfig{Type: "future", Config: raw}}
	b, merr := json.Marshal(tc)
	if merr != nil {
		t.Fatalf("marshal opaque: %v", merr)
	}
	if !strings.Contains(string(b), `"config":{"custom":123,"nested":{"a":1}}`) {
		t.Fatalf("opaque config not preserved raw: %s", b)
	}
	var back source.TaskConfig
	if uerr := json.Unmarshal(b, &back); uerr != nil {
		t.Fatalf("unmarshal opaque: %v", uerr)
	}
	if string(back.Source.Config) != string(raw) || back.Source.Type != "future" {
		t.Fatalf("round trip opaque = %+v", back.Source)
	}
}

// TestServiceDirect covers the Service surface without HTTP:
// create/get/list/update/delete/start-run/get-job/list-jobs +
// sentinel errors + ErrJobRunning overlap semantics.
func TestServiceDirect(t *testing.T) {
	t.Parallel()
	reg := source.NewRegistry(okSource())
	st := &fakeStore{}
	svc := api.NewService(reg, st, api.NewMemoryStore(), zap.NewNop(), "test-version")

	created, err := svc.CreateTask(api.Task{ID: "demo", Source: fileSourceConfig("/x")})
	if err != nil || created.ID != "demo" {
		t.Fatalf("CreateTask: %+v err=%v", created, err)
	}
	demoTask := api.Task{ID: "demo", Source: fileSourceConfig("/x")}
	if _, dupErr := svc.CreateTask(demoTask); !errors.Is(dupErr, api.ErrTaskExists) {
		t.Fatalf("duplicate CreateTask err=%v want ErrTaskExists", dupErr)
	}
	if _, badErr := svc.CreateTask(
		api.Task{ID: "bad/id", Source: fileSourceConfig("/x")},
	); !errors.Is(
		badErr,
		api.ErrInvalidTask,
	) {
		t.Fatalf("bad id err=%v want ErrInvalidTask", badErr)
	}
	if _, badErr2 := svc.CreateTask(
		api.Task{ID: "x1", Source: source.SourceConfig{Type: "mysql", Config: json.RawMessage(`{"path":"/x"}`)}},
	); !errors.Is(
		badErr2,
		api.ErrInvalidTask,
	) {
		t.Fatalf("unknown type err=%v want ErrInvalidTask", badErr2)
	}
	got, err := svc.GetTask("demo")
	if err != nil || got.ID != "demo" {
		t.Fatalf("GetTask: %+v err=%v", got, err)
	}
	if _, notFoundErr := svc.GetTask("nope"); !errors.Is(notFoundErr, api.ErrTaskNotFound) {
		t.Fatalf("GetTask unknown err=%v want ErrTaskNotFound", notFoundErr)
	}
	if tasks := svc.ListTasks(); len(tasks) != 1 {
		t.Fatalf("ListTasks len=%d", len(tasks))
	}
	upd, err := svc.UpdateTask("demo", api.Task{Source: fileSourceConfig("/y")})
	if err != nil || !strings.Contains(string(upd.Source.Config), `"/y"`) || upd.ID != "demo" {
		t.Fatalf("UpdateTask: %+v err=%v", upd, err)
	}
	job, err := svc.StartRun(got)
	if err != nil || job.ID == "" {
		t.Fatalf("StartRun: %+v err=%v", job, err)
	}
	done, err := waitServiceJob(t, svc, job.ID)
	if err != nil || done.Status != api.StatusReady {
		t.Fatalf("GetJob terminal: %+v err=%v", done, err)
	}
	if jobs := svc.ListJobs(); len(jobs) != 1 {
		t.Fatalf("ListJobs len=%d", len(jobs))
	}
	if _, jobErr := svc.GetJob("nope"); !errors.Is(jobErr, api.ErrJobNotFound) {
		t.Fatalf("GetJob unknown err=%v want ErrJobNotFound", jobErr)
	}
	if delErr := svc.DeleteTask("demo"); delErr != nil {
		t.Fatalf("DeleteTask: %v", delErr)
	}
	if delErr2 := svc.DeleteTask("demo"); !errors.Is(delErr2, api.ErrTaskNotFound) {
		t.Fatalf("DeleteTask again err=%v want ErrTaskNotFound", delErr2)
	}
}

func waitServiceJob(t *testing.T, svc api.Service, id string) (api.JobRecord, error) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		j, err := svc.GetJob(id)
		if err != nil {
			return j, err
		}
		if j.Status == api.StatusReady || j.Status == api.StatusFailed {
			return j, nil
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("service job never terminal")
	return api.JobRecord{}, nil
}
