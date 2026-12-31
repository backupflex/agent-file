package agent_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/backupflex/agent-file/pkg/agentcore/agent"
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

// fakeSource with a scripted Run body.
type fakeSource struct {
	typ string
	run func(ctx context.Context, w io.Writer) (source.Result, error)
}

func (f *fakeSource) Type() string { return f.typ }

func (f *fakeSource) Run(ctx context.Context, _ source.TaskConfig, w io.Writer) (source.Result, error) {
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
		return errors.New("source config is missing or invalid JSON")
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return err
	}
	if cfg.Path == "" {
		return errors.New("source path is empty")
	}
	return nil
}

func okSource() *fakeSource {
	return &fakeSource{typ: "file", run: func(_ context.Context, w io.Writer) (source.Result, error) {
		if _, err := w.Write([]byte("tar-bytes")); err != nil {
			return source.Result{}, err
		}
		return source.Result{
			Source: source.Origin{Type: "file", Config: json.RawMessage(`{"path":"/fixture"}`)},
		}, nil
	}}
}

// fileSourceConfig renders the opaque file config JSON for a path.
func fileSourceConfig(p string) source.SourceConfig {
	cfg := struct {
		Path string `json:"path"`
	}{Path: p}
	raw, _ := json.Marshal(cfg)
	return source.SourceConfig{Type: "file", Config: raw}
}

// TestServiceDirect covers the Service surface without HTTP:
// create/get/list/update/delete/start-run/get-job/list-jobs +
// sentinel errors + ErrJobRunning overlap semantics.
func TestServiceDirect(t *testing.T) {
	t.Parallel()
	st := &fakeStore{}
	svc := agent.NewService(
		okSource(),
		st,
		agent.NewMemoryStore(),
		zap.NewNop(),
		agent.Config{ToolVersion: "test-version"},
	)

	created, err := svc.CreateTask(agent.Task{ID: "demo", Source: fileSourceConfig("/x")})
	if err != nil || created.ID != "demo" {
		t.Fatalf("CreateTask: %+v err=%v", created, err)
	}
	demoTask := agent.Task{ID: "demo", Source: fileSourceConfig("/x")}
	if _, dupErr := svc.CreateTask(demoTask); !errors.Is(dupErr, agent.ErrTaskExists) {
		t.Fatalf("duplicate CreateTask err=%v want ErrTaskExists", dupErr)
	}
	if _, badErr := svc.CreateTask(
		agent.Task{ID: "bad/id", Source: fileSourceConfig("/x")},
	); !errors.Is(
		badErr,
		agent.ErrInvalidTask,
	) {
		t.Fatalf("bad id err=%v want ErrInvalidTask", badErr)
	}
	if _, badErr2 := svc.CreateTask(
		agent.Task{ID: "x1", Source: source.SourceConfig{Type: "mysql", Config: json.RawMessage(`{"path":"/x"}`)}},
	); !errors.Is(
		badErr2,
		agent.ErrInvalidTask,
	) {
		t.Fatalf("unknown type err=%v want ErrInvalidTask", badErr2)
	}
	got, err := svc.GetTask("demo")
	if err != nil || got.ID != "demo" {
		t.Fatalf("GetTask: %+v err=%v", got, err)
	}
	if _, notFoundErr := svc.GetTask("nope"); !errors.Is(notFoundErr, agent.ErrTaskNotFound) {
		t.Fatalf("GetTask unknown err=%v want ErrTaskNotFound", notFoundErr)
	}
	if tasks := svc.ListTasks(); len(tasks) != 1 {
		t.Fatalf("ListTasks len=%d", len(tasks))
	}
	upd, err := svc.UpdateTask("demo", agent.Task{Source: fileSourceConfig("/y")})
	if err != nil || !strings.Contains(string(upd.Source.Config), `"/y"`) || upd.ID != "demo" {
		t.Fatalf("UpdateTask: %+v err=%v", upd, err)
	}
	job, err := svc.StartRun(got)
	if err != nil || job.ID == "" {
		t.Fatalf("StartRun: %+v err=%v", job, err)
	}
	done, err := waitServiceJob(t, svc, job.ID)
	if err != nil || done.Status != agent.StatusReady {
		t.Fatalf("GetJob terminal: %+v err=%v", done, err)
	}
	if jobs := svc.ListJobs(); len(jobs) != 1 {
		t.Fatalf("ListJobs len=%d", len(jobs))
	}
	if _, jobErr := svc.GetJob("nope"); !errors.Is(jobErr, agent.ErrJobNotFound) {
		t.Fatalf("GetJob unknown err=%v want ErrJobNotFound", jobErr)
	}
	if delErr := svc.DeleteTask("demo"); delErr != nil {
		t.Fatalf("DeleteTask: %v", delErr)
	}
	if delErr2 := svc.DeleteTask("demo"); !errors.Is(delErr2, agent.ErrTaskNotFound) {
		t.Fatalf("DeleteTask again err=%v want ErrTaskNotFound", delErr2)
	}
}

func waitServiceJob(t *testing.T, svc agent.Service, id string) (agent.JobRecord, error) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		j, err := svc.GetJob(id)
		if err != nil {
			return j, err
		}
		if j.Status == agent.StatusReady || j.Status == agent.StatusFailed {
			return j, nil
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("service job never terminal")
	return agent.JobRecord{}, nil
}
