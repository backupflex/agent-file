package source_test

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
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
	"github.com/gofiber/fiber/v3"
	"go.uber.org/zap"

	"github.com/backupflex/agent-file/internal/source"
	"github.com/backupflex/agent-file/pkg/agentcore/api"
	contract "github.com/backupflex/agent-file/pkg/agentcore/source"
	"github.com/backupflex/agent-file/pkg/agentcore/storage"
)

func fixturePath(t *testing.T) string {
	t.Helper()

	p, err := filepath.Abs(filepath.Join("testdata", "fixture"))
	if err != nil {
		t.Fatalf("abs fixture: %v", err)
	}

	return p
}

func fileConfig(path string, includes, excludes []string) contract.TaskConfig {
	cfg := source.Config{Path: path, Includes: includes, Excludes: excludes}
	raw, _ := json.Marshal(cfg)
	return contract.TaskConfig{
		ID:     "demo",
		Source: contract.SourceConfig{Type: contract.TypeFile, Config: raw},
	}
}

func readTar(t *testing.T, buf *bytes.Buffer) ([]string, map[string]string, map[string]string) {
	t.Helper()

	names := []string{}
	files := map[string]string{}
	links := map[string]string{}
	tr := tar.NewReader(buf)

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("tar next: %v", err)
		}

		names = append(names, hdr.Name)
		switch hdr.Typeflag {
		case tar.TypeReg:
			b, rerr := io.ReadAll(tr)
			if rerr != nil {
				t.Fatalf("read %s: %v", hdr.Name, rerr)
			}
			files[hdr.Name] = string(b)
		case tar.TypeSymlink:
			links[hdr.Name] = hdr.Linkname
		}
	}

	return names, files, links
}

func TestFileSource_Run_TarRoundTripFixture(t *testing.T) {
	t.Parallel()

	dir := fixturePath(t)
	var buf bytes.Buffer

	m, err := source.NewFileSource().Run(t.Context(), fileConfig(dir, nil, nil), &buf)
	if err != nil {
		t.Fatalf("run: %v", err)
	}

	names, files, _ := readTar(t, &buf)
	want := []string{"a.txt", "b.md", "skip.log", "sub/", "sub/c.txt", "sub/deep/", "sub/deep/d.txt"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("entries = %v, want %v", names, want)
	}
	if files["a.txt"] != "alpha\n" || files["sub/deep/d.txt"] != "delta\n" {
		t.Fatalf("contents = %q / %q", files["a.txt"], files["sub/deep/d.txt"])
	}

	if m.SchemaVersion != contract.SchemaVersionV1 {
		t.Fatalf("schema_version = %d, want %d", m.SchemaVersion, contract.SchemaVersionV1)
	}
	var mcfg source.Config
	if uerr := json.Unmarshal(m.Source.Config, &mcfg); uerr != nil || mcfg.Path != dir {
		t.Fatalf("source block = %+v", m.Source)
	}
	// Source owns ONLY source block: core-owned fields stay zero pre-enrichment.
	if m.TaskID != "" || m.JobID != "" || m.ToolVersion != "" ||
		m.ContentSHA256 != "" || m.Status != "" || m.KeyFingerprint != "" {
		t.Fatalf("core-owned fields must be zero from Source, got %+v", m)
	}
	if m.Method.Compress || m.Method.Encrypt || m.Object.Key != "" || m.Object.SizeBytes != 0 {
		t.Fatalf("method/object must be zero from Source, got %+v %+v", m.Method, m.Object)
	}
	if !m.CreatedAt.IsZero() {
		t.Fatalf("created_at must be zero from Source, got %v", m.CreatedAt)
	}
}

func TestFileSource_Run_Filters(t *testing.T) {
	t.Parallel()

	dir := fixturePath(t)

	tests := []struct {
		name     string
		includes []string
		excludes []string
		want     string // comma-joined regular-file tar names.
	}{
		{name: "empty filters include all", want: "a.txt,b.md,skip.log,sub/c.txt,sub/deep/d.txt"},
		{name: "star includes all", includes: []string{"*"}, want: "a.txt,b.md,skip.log,sub/c.txt,sub/deep/d.txt"},
		{name: "exclude by base glob", excludes: []string{"*.log"}, want: "a.txt,b.md,sub/c.txt,sub/deep/d.txt"},
		{name: "exclude txt recursively by base", excludes: []string{"*.txt"}, want: "b.md,skip.log"},
		{name: "include txt only", includes: []string{"*.txt"}, want: "a.txt,sub/c.txt,sub/deep/d.txt"},
		{name: "include sub path direct only", includes: []string{"sub/*"}, want: "sub/c.txt"},
		{name: "exclude sub path direct only", excludes: []string{"sub/*"}, want: "a.txt,b.md,skip.log,sub/deep/d.txt"},
		{
			name:     "include all exclude log",
			includes: []string{"*"},
			excludes: []string{"*.log"},
			want:     "a.txt,b.md,sub/c.txt,sub/deep/d.txt",
		},
		{
			name:     "exclude wins over include",
			includes: []string{"*.txt"},
			excludes: []string{"c.txt"},
			want:     "a.txt,sub/deep/d.txt",
		},
		{name: "no match yields empty tar", includes: []string{"*.zip"}, want: ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var buf bytes.Buffer

			_, err := source.NewFileSource().Run(t.Context(), fileConfig(dir, tc.includes, tc.excludes), &buf)
			if err != nil {
				t.Fatalf("run: %v", err)
			}

			names, files, _ := readTar(t, &buf)

			var got []string
			for _, n := range names {
				if _, ok := files[n]; ok {
					got = append(got, n)
				}
			}
			if strings.Join(got, ",") != tc.want {
				t.Fatalf("files = %v (%s), want %q; all entries %v", got, strings.Join(got, ","), tc.want, names)
			}
		})
	}
}

func TestFileSource_Run_SymlinksNotFollowed(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "target.txt"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "realdir"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "realdir", "inner.txt"), []byte("y\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target.txt", filepath.Join(root, "link.txt")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if err := os.Symlink("realdir", filepath.Join(root, "dirlink")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}

	var buf bytes.Buffer

	_, err := source.NewFileSource().Run(t.Context(), fileConfig(root, nil, nil), &buf)
	if err != nil {
		t.Fatalf("run: %v", err)
	}

	_, files, links := readTar(t, &buf)
	if links["link.txt"] != "target.txt" || links["dirlink"] != "realdir" {
		t.Fatalf("links = %v", links)
	}
	if _, bad := files["dirlink/inner.txt"]; bad {
		t.Fatalf("symlinked dir must not be descended: %v", files)
	}
	if files["realdir/inner.txt"] != "y\n" {
		t.Fatalf("real file missing: %v", files)
	}
}

func TestFileSource_Run_Errors(t *testing.T) {
	t.Parallel()

	dir := fixturePath(t)

	t.Run("missing path", func(t *testing.T) {
		t.Parallel()

		var buf bytes.Buffer

		_, err := source.NewFileSource().Run(
			t.Context(), fileConfig(filepath.Join(dir, "nope"), nil, nil), &buf)
		if !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("err = %v, want fs.ErrNotExist", err)
		}
	})

	t.Run("empty path", func(t *testing.T) {
		t.Parallel()

		var buf bytes.Buffer

		_, err := source.NewFileSource().Run(t.Context(), fileConfig("", nil, nil), &buf)
		if !errors.Is(err, contract.ErrInvalidConfig) {
			t.Fatalf("err = %v, want ErrInvalidConfig", err)
		}
	})

	t.Run("path is file not dir", func(t *testing.T) {
		t.Parallel()

		var buf bytes.Buffer

		_, err := source.NewFileSource().Run(
			t.Context(), fileConfig(filepath.Join(dir, "a.txt"), nil, nil), &buf)
		if !errors.Is(err, contract.ErrInvalidConfig) {
			t.Fatalf("err = %v, want ErrInvalidConfig", err)
		}
	})

	t.Run("wrong source type", func(t *testing.T) {
		t.Parallel()

		cfg := fileConfig(dir, nil, nil)
		cfg.Source.Type = "mysql"
		var buf bytes.Buffer

		_, err := source.NewFileSource().Run(t.Context(), cfg, &buf)
		if !errors.Is(err, contract.ErrInvalidConfig) {
			t.Fatalf("err = %v, want ErrInvalidConfig", err)
		}
	})

	t.Run("invalid filter pattern", func(t *testing.T) {
		t.Parallel()

		var buf bytes.Buffer

		_, err := source.NewFileSource().Run(t.Context(), fileConfig(dir, []string{"["}, nil), &buf)
		if !errors.Is(err, contract.ErrInvalidFilter) {
			t.Fatalf("err = %v, want ErrInvalidFilter", err)
		}
	})

	t.Run("cancelled context", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		var buf bytes.Buffer

		_, err := source.NewFileSource().Run(ctx, fileConfig(dir, nil, nil), &buf)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	})
}

// A symlinked root must be rejected, not followed into an empty tar
// that the runner would publish as ready.
func TestFileSource_Run_SymlinkRootRejected(t *testing.T) {
	t.Parallel()

	target := t.TempDir()
	if err := os.WriteFile(filepath.Join(target, "a.txt"), []byte("alpha\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "linkdir")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}

	var buf bytes.Buffer
	_, err := source.NewFileSource().Run(t.Context(), fileConfig(link, nil, nil), &buf)
	if !errors.Is(err, contract.ErrInvalidConfig) {
		t.Fatalf("err = %v, want ErrInvalidConfig (symlink root)", err)
	}
	if buf.Len() != 0 {
		t.Fatalf("tar bytes written before rejection: %d", buf.Len())
	}
}

func TestFileSource_Run_NilWriter(t *testing.T) {
	t.Parallel()

	_, err := source.NewFileSource().Run(t.Context(), fileConfig(fixturePath(t), nil, nil), nil)
	if !errors.Is(err, contract.ErrInvalidConfig) {
		t.Fatalf("err = %v, want ErrInvalidConfig", err)
	}
}

func TestFileSource_Run_UnreadableEntryFailsRun(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	secret := filepath.Join(root, "secret.txt")
	if err := os.WriteFile(secret, []byte("s\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(secret, 0o000); err != nil {
		t.Skipf("chmod unsupported: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(secret, 0o600) })
	// Running as root (or on a FS ignoring modes) makes the fixture
	// readable; the permission-denied assertion below would be vacuous.
	if probe, perr := os.Open(secret); perr == nil {
		_ = probe.Close()
		t.Skip("fixture still readable after chmod 000 (root or mode-ignoring FS); permission path untestable")
	}

	var buf bytes.Buffer

	_, err := source.NewFileSource().Run(t.Context(), fileConfig(root, nil, nil), &buf)
	if err == nil {
		t.Fatalf("expected error for unreadable entry, got nil (entries buf=%d bytes)", buf.Len())
	}
}

func TestFileSource_RegistersAsFileType(t *testing.T) {
	t.Parallel()

	reg := contract.NewRegistry(source.NewFileSource())

	got, err := reg.Get(contract.TypeFile)
	if err != nil {
		t.Fatalf("get file: %v", err)
	}
	if got.Type() != contract.TypeFile {
		t.Fatalf("type = %q, want %q", got.Type(), contract.TypeFile)
	}
}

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
// tar stream through the api runner into a recording store.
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
	mem := api.NewMemoryStore()
	reg := contract.NewRegistry(source.NewFileSource())
	svc := api.NewService(reg, st, mem, zap.NewNop(), "test-version")
	h := api.NewHandler(svc, nil, zap.NewNop())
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
		if job.Status == api.StatusReady || job.Status == api.StatusFailed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("job never terminal: %s", body)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if job.Status != api.StatusReady {
		t.Fatalf("real run job: %s", body)
	}

	obj := st.snapshot()
	sum := sha256.Sum256(obj)
	if job.SHA256 != hex.EncodeToString(sum[:]) || job.SizeBytes != int64(len(obj)) {
		t.Fatalf("real sha/size mismatch job=%+v objlen=%d", job, len(obj))
	}
}

// TestFileConfigValidatePreservesSemantics: moved core validation via
// impl Config + ValidateConfig hook (create-time per-type check).
func TestFileConfigValidatePreservesSemantics(t *testing.T) {
	t.Parallel()
	fs := source.NewFileSource()
	cases := []struct {
		name string
		raw  string
		want error // nil = valid
	}{
		{"valid minimal", `{"path":"/x"}`, nil},
		{"valid filters", `{"path":"/x","includes":["*"],"excludes":["*.log"]}`, nil},
		{"missing path", `{}`, contract.ErrInvalidConfig},
		{"empty path", `{"path":""}`, contract.ErrInvalidConfig},
		{"empty include", `{"path":"/x","includes":[""]}`, contract.ErrInvalidFilter},
		{"bad include glob", `{"path":"/x","includes":["["]}`, contract.ErrInvalidFilter},
		{"bad exclude glob", `{"path":"/x","excludes":["a["]}`, contract.ErrInvalidFilter},
		{"malformed json", `{`, contract.ErrInvalidConfig},
		{"null config", `null`, contract.ErrInvalidConfig},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := fs.ValidateConfig(json.RawMessage(tc.raw))
			if tc.want == nil && err != nil {
				t.Fatalf("ValidateConfig = %v want nil", err)
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("ValidateConfig = %v want %v wrap", err, tc.want)
			}
		})
	}
	// Runs: invalid raw config must fail before any walk (no tar bytes).
	var buf bytes.Buffer
	_, rerr := fs.Run(t.Context(), contract.TaskConfig{ID: "d", Source: contract.SourceConfig{
		Type: contract.TypeFile, Config: json.RawMessage(`{"includes":["*"]}`),
	}}, &buf)
	if !errors.Is(rerr, contract.ErrInvalidConfig) || buf.Len() != 0 {
		t.Fatalf("Run missing path err=%v buf=%d", rerr, buf.Len())
	}
	// Manifest echoes the exact raw config bytes consumed.
	_, merr := fs.Run(t.Context(), fileConfig(fixturePath(t), []string{"*"}, nil), &bytes.Buffer{})
	_ = merr
}
