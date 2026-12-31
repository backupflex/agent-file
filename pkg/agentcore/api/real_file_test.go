package api_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
	"github.com/go-core-fx/fiberfx/validation"
	"github.com/go-playground/validator/v10"
	"github.com/gofiber/fiber/v3"
	"go.uber.org/zap"

	"github.com/backupflex/agent-file/pkg/agentcore/agent"
	"github.com/backupflex/agent-file/pkg/agentcore/api"
	contract "github.com/backupflex/agent-file/pkg/agentcore/source"
	"github.com/backupflex/agent-file/pkg/agentcore/storage"

	internalsource "github.com/backupflex/agent-file/internal/source"
)

// e2eStore is a minimal storage.Store recording the uploaded object.
type e2eStore struct {
	mu       sync.Mutex
	object   []byte
	manifest contract.Manifest
}

func (s *e2eStore) PutObject(
	_ context.Context, _ string, r io.Reader, _ storage.PutOptions,
) (storage.ObjectMeta, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return storage.ObjectMeta{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.object = data
	sum := sha256.Sum256(data)

	return storage.ObjectMeta{
		Key: "", SizeBytes: int64(len(data)), ObjectSHA256: hex.EncodeToString(sum[:]),
	}, nil
}

func (s *e2eStore) WriteManifest(_ context.Context, _ string, m contract.Manifest) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.manifest = m

	return nil
}

func (s *e2eStore) snapshot() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]byte(nil), s.object...)
}

// TestRunRealFileSource is the G1-shaped end-to-end: a real FileSource
// tar stream through the runner into a recording store.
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

	st := &e2eStore{}
	mem := agent.NewMemoryStore()
	svc := agent.NewService(
		internalsource.NewFileSourceWithLogger(
			zap.NewNop(),
		),
		st,
		mem,
		zap.NewNop(),
		agent.Config{ToolVersion: "test-version"},
	)
	h := api.NewHandler(svc, validator.New(), zap.NewNop())
	app := fiber.New(fiber.Config{ErrorHandler: fiberfx.NewJSONErrorHandler(zap.NewNop())})
	v1 := app.Group("/api/v1")
	v1.Use(validation.Middleware)
	h.Register(v1)

	do := func(method, path, body string) (int, []byte) {
		t.Helper()

		var rdr io.Reader
		if body != "" {
			rdr = strings.NewReader(body)
		}
		req := httptest.NewRequest(method, path, rdr)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, rerr := app.Test(req, fiber.TestConfig{Timeout: 10 * time.Second})
		if rerr != nil {
			t.Fatalf("%s %s: %v", method, path, rerr)
		}
		defer func() { _ = resp.Body.Close() }()
		data, derr := io.ReadAll(resp.Body)
		if derr != nil {
			t.Fatalf("read body: %v", derr)
		}

		return resp.StatusCode, data
	}

	payload, _ := json.Marshal(map[string]any{"id": "demo", "source": map[string]any{
		"type": "file", "config": map[string]any{"path": dir, "includes": []string{"*"}, "excludes": []string{}},
	}})
	code, body := do(http.MethodPost, "/api/v1/tasks", string(payload))
	if code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, body)
	}

	code, body = do(http.MethodPost, "/api/v1/tasks/demo/run", "")
	if code != http.StatusAccepted {
		t.Fatalf("run: %d %s", code, body)
	}
	var runResp struct {
		JobID string `json:"job_id"`
	}
	if err := json.Unmarshal(body, &runResp); err != nil {
		t.Fatalf("decode run: %v", err)
	}

	deadline := time.Now().Add(10 * time.Second)
	var job struct {
		Status    string `json:"status"`
		SHA256    string `json:"sha256"`
		SizeBytes int64  `json:"size_bytes"`
	}
	for {
		code, body = do(http.MethodGet, "/api/v1/jobs/"+runResp.JobID, "")
		if code != http.StatusOK {
			t.Fatalf("poll job: %d %s", code, body)
		}
		if err := json.Unmarshal(body, &job); err != nil {
			t.Fatalf("decode job: %v", err)
		}
		if job.Status == agent.StatusReady || job.Status == agent.StatusFailed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("job never terminal: %s", body)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if job.Status != agent.StatusReady {
		t.Fatalf("real run job: %s", body)
	}

	obj := st.snapshot()
	sum := sha256.Sum256(obj)
	if job.SHA256 != hex.EncodeToString(sum[:]) || job.SizeBytes != int64(len(obj)) {
		t.Fatalf("real sha/size mismatch job=%+v objlen=%d", job, len(obj))
	}
}
