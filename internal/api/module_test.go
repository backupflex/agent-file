package api_test

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"

	internalapi "github.com/backupflex/agent-file/internal/api"
	internalsource "github.com/backupflex/agent-file/internal/source"
	internalstorage "github.com/backupflex/agent-file/internal/storage"
	agentapi "github.com/backupflex/agent-file/pkg/agentcore/api"
	"github.com/backupflex/agent-file/pkg/agentcore/source"
	agentstorage "github.com/backupflex/agent-file/pkg/agentcore/storage"
	"github.com/go-core-fx/fiberfx/handler"
	"github.com/go-core-fx/validatorfx"
	"go.uber.org/fx"
	"go.uber.org/fx/fxtest"
	"go.uber.org/zap"
)

// fakeStoreURL is a valid s3 URL over a fake local endpoint; the S3
// client is built lazily (no network call at construction).
const fakeStoreURL = "s3://backups?endpoint=" +
	"http%3A%2F%2F127.0.0.1%3A9000" +
	"&region=us-east-1&force_path_style=true&tls=false" +
	"&access_key_id=test-id&secret_access_key=test-secret"

// captureStore is an in-memory storage.Store recording manifests,
// used to prove the api module's toolVersion reaches job manifests.
type captureStore struct {
	mu        sync.Mutex
	manifests []source.Manifest
}

func (c *captureStore) PutObject(
	_ context.Context, _ string, r io.Reader, _ agentstorage.PutOptions,
) (agentstorage.ObjectMeta, error) {
	n, err := io.Copy(io.Discard, r)
	if err != nil {
		return agentstorage.ObjectMeta{}, err
	}
	return agentstorage.ObjectMeta{Key: "k", SizeBytes: n, ObjectSHA256: "x"}, nil
}

func (c *captureStore) WriteManifest(_ context.Context, _ string, m source.Manifest) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.manifests = append(c.manifests, m)
	return nil
}

// fileTaskSource builds an opaque file SourceConfig for service tests.
func fileTaskSource(path string) source.SourceConfig {
	raw, _ := json.Marshal(struct {
		Path string `json:"path"`
	}{Path: path})
	return source.SourceConfig{Type: "file", Config: raw}
}

// testApp builds the split modules plus the server handler
// registration exactly as serve does, over a fake storage.Config.
func testApp(t *testing.T, version string) (*fxtest.App, *agentapi.Handler, agentapi.Service) {
	t.Helper()

	var h *agentapi.Handler
	var svc agentapi.Service
	app := fxtest.New(t,
		fx.Provide(zap.NewNop),
		fx.Supply(agentstorage.Config{URL: fakeStoreURL}),
		validatorfx.Module(),
		internalstorage.Module(),
		internalsource.Module(),
		internalapi.Module(internalapi.WithToolVersion(version)),
		fx.Provide(fx.Annotate(agentapi.NewHandler, fx.ResultTags(`group:"handlers"`))),
		fx.Invoke(fx.Annotate(func(hs []handler.Handler) {
			for _, x := range hs {
				if hh, ok := x.(*agentapi.Handler); ok {
					h = hh
				}
			}
		}, fx.ParamTags(`group:"handlers"`))),
		fx.Invoke(func(s agentapi.Service) { svc = s }),
	)
	t.Cleanup(app.RequireStop)

	return app, h, svc
}

func TestModuleProvidesServiceAndHandler(t *testing.T) {
	t.Parallel()

	app, h, svc := testApp(t, "v-test-1")
	_ = app.RequireStart()
	if h == nil {
		t.Fatal("handler group did not yield *api.Handler")
	}
	if svc == nil {
		t.Fatal("service was not provided")
	}

	// Invariant: fresh service has no tasks/jobs; unknown ids error.
	if got := svc.ListTasks(); len(got) != 0 {
		t.Fatalf("want 0 tasks, got %d", len(got))
	}
	if _, err := svc.GetTask("nope"); err == nil {
		t.Fatal("want error for unknown task")
	}
	if _, err := svc.GetJob("nope"); err == nil {
		t.Fatal("want error for unknown job")
	}
}

func TestHandlerGroup(t *testing.T) {
	t.Parallel()

	var groupLen int
	var found bool

	app := fxtest.New(t,
		fx.Provide(zap.NewNop),
		fx.Supply(agentstorage.Config{URL: fakeStoreURL}),
		validatorfx.Module(),
		internalstorage.Module(),
		internalsource.Module(),
		internalapi.Module(internalapi.WithToolVersion("v-probe")),
		fx.Provide(fx.Annotate(agentapi.NewHandler, fx.ResultTags(`group:"handlers"`))),
		fx.Invoke(fx.Annotate(func(hs []handler.Handler) {
			groupLen = len(hs)
			for _, x := range hs {
				if _, ok := x.(*agentapi.Handler); ok {
					found = true
				}
			}
		}, fx.ParamTags(`group:"handlers"`))),
	)
	t.Cleanup(app.RequireStop)

	app.RequireStart()

	if groupLen != 1 {
		t.Fatalf("want handler group size 1, got %d", groupLen)
	}
	if !found {
		t.Fatal("handler group did not yield *api.Handler")
	}
	t.Logf("handler group size=%d dynamic_type=*api.Handler", groupLen)
}

func TestModuleServiceFileSource(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.md"), []byte("# notes"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, _, svc := testApp(t, "v-roundtrip")
	// Unknown source type is rejected by the service (registry check).
	if _, err := svc.CreateTask(
		agentapi.Task{
			ID:     "t1",
			Source: source.SourceConfig{Type: "bogus", Config: json.RawMessage(`{"path":"` + dir + `"}`)},
		},
	); err == nil {
		t.Fatal("want unknown-source rejection")
	}
	created, createErr := svc.CreateTask(agentapi.Task{ID: "t1", Source: fileTaskSource(dir)})
	if createErr != nil {
		t.Fatalf("create file task: %v", createErr)
	}
	if created.ID != "t1" || created.Source.Type != "file" {
		t.Fatalf("unexpected task: %+v", created)
	}
	// Duplicate id invariant.
	if _, derr := svc.CreateTask(created); derr == nil {
		t.Fatal("want duplicate-id error")
	}
	// Empty-id generation.
	gen, genErr := svc.CreateTask(agentapi.Task{Source: fileTaskSource(dir)})
	if genErr != nil || gen.ID == "" || gen.ID == "t1" {
		t.Fatalf("want generated id, got %+v err=%v", gen, genErr)
	}
	if _, gerr := svc.GetTask("missing"); gerr == nil {
		t.Fatal("want error for missing task")
	}
	// Boundary: empty path and path-with-slash id are invalid.
	if _, perr := svc.CreateTask(
		agentapi.Task{Source: source.SourceConfig{Type: "file", Config: json.RawMessage(`{}`)}},
	); perr == nil {
		t.Fatal("want error for empty path")
	}
	if _, serr := svc.CreateTask(
		agentapi.Task{ID: "a/b", Source: fileTaskSource(dir)},
	); serr == nil {
		t.Fatal("want error for slash id")
	}
}

func TestModuleToolVersionRecorded(t *testing.T) {
	t.Parallel()

	// The api module's WithToolVersion option must reach job
	// manifests. Build the full graph but decorate storage.Store
	// with a capture store so no network is needed, then run a job
	// and inspect the recorded manifest.
	captured := &captureStore{}

	var svc agentapi.Service
	app := fxtest.New(t,
		fx.Provide(zap.NewNop),
		fx.Supply(agentstorage.Config{URL: fakeStoreURL}),
		validatorfx.Module(),
		internalstorage.Module(),
		internalsource.Module(),
		fx.Decorate(func(agentstorage.Store) agentstorage.Store { return captured }),
		internalapi.Module(internalapi.WithToolVersion("v-tool-test")),
		fx.Invoke(func(s agentapi.Service) { svc = s }),
	)
	t.Cleanup(app.RequireStop)

	app.RequireStart()

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}

	task, err := svc.CreateTask(agentapi.Task{ID: "t-tool", Source: fileTaskSource(dir)})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	job, err := svc.StartRun(task)
	if err != nil {
		t.Fatalf("start run: %v", err)
	}
	svc.Wait()

	got, gerr := svc.GetJob(job.ID)
	if gerr != nil {
		t.Fatalf("get job: %v", gerr)
	}
	if got.Status != agentapi.StatusReady {
		t.Fatalf("want ready job, got %+v", got)
	}

	captured.mu.Lock()
	manifests := append([]source.Manifest(nil), captured.manifests...)
	captured.mu.Unlock()

	if len(manifests) != 1 {
		t.Fatalf("want 1 manifest, got %d", len(manifests))
	}
	if manifests[0].ToolVersion != "v-tool-test" {
		t.Fatalf("want tool_version v-tool-test, got %q", manifests[0].ToolVersion)
	}
}
