package source_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/backupflex/agent-file/pkg/agentcore/source"
)

func fileConfig(path string, includes, excludes []string) source.TaskConfig {
	cfg := struct {
		Path     string   `json:"path,omitempty"`
		Includes []string `json:"includes,omitempty"`
		Excludes []string `json:"excludes,omitempty"`
	}{Path: path, Includes: includes, Excludes: excludes}
	raw, _ := json.Marshal(cfg)
	return source.TaskConfig{
		ID:     "demo",
		Source: source.SourceConfig{Type: source.TypeFile, Config: raw},
	}
}

// stubSource is a minimal contract Source for registry tests.
type stubSource struct{ typ string }

func (s stubSource) Type() string { return s.typ }

func (s stubSource) Run(context.Context, source.TaskConfig, io.Writer) (source.Manifest, error) {
	return source.Manifest{SchemaVersion: source.SchemaVersionV1}, nil
}

func TestManifestJSON_RoundTripAndGolden(t *testing.T) {
	t.Parallel()

	m := source.Manifest{
		SchemaVersion: source.SchemaVersionV1,
		TaskID:        "demo",
		JobID:         "job-1",
		Source: source.Origin{
			Type:   source.TypeFile,
			Config: json.RawMessage(`{"path":"/tmp/bfx-fixture","includes":["*"],"excludes":["*.log"]}`),
		},
		ToolVersion:   "0.0.0",
		Method:        source.Method{Compress: true, Encrypt: false},
		ContentSHA256: "abc",
		Object:        source.Object{Key: "demo/20260101/backup.tar.zst", SizeBytes: 42, ObjectSHA256: "def"},
		Status:        "ready",
	}

	b, merr := json.Marshal(m)
	if merr != nil {
		t.Fatalf("marshal: %v", merr)
	}
	if !strings.HasPrefix(string(b), `{"schema_version":1,`) {
		t.Fatalf("schema_version must be first: %s", b)
	}
	for _, want := range []string{
		`"task_id":"demo"`, `"job_id":"job-1"`, `"source":{"type":"file","config":{"path":"/tmp/bfx-fixture","includes":["*"],"excludes":["*.log"]}}`, `"method":{"compress":true,"encrypt":false}`,
		`"object":{"key":"demo/20260101/backup.tar.zst","size_bytes":42,"object_sha256":"def"`,
		`"status":"ready"`,
	} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("json %s missing %s", b, want)
		}
	}

	var back source.Manifest
	if uerr := json.Unmarshal(b, &back); uerr != nil {
		t.Fatalf("unmarshal: %v", uerr)
	}
	if back.SchemaVersion != m.SchemaVersion || back.TaskID != m.TaskID || back.JobID != m.JobID ||
		back.Source.Type != m.Source.Type || string(back.Source.Config) != string(m.Source.Config) ||
		back.ToolVersion != m.ToolVersion || back.Method != m.Method ||
		back.ContentSHA256 != m.ContentSHA256 || back.Object.Key != m.Object.Key ||
		back.Object.SizeBytes != m.Object.SizeBytes || back.Object.ObjectSHA256 != m.Object.ObjectSHA256 ||
		back.Status != m.Status {
		t.Fatalf("round trip mismatch:\n got %+v\nwant %+v", back, m)
	}
	if !strings.Contains(string(back.Source.Config), `"includes":["*"]`) ||
		!strings.Contains(string(back.Source.Config), `"excludes":["*.log"]`) {
		t.Fatalf("round trip config = %s", back.Source.Config)
	}
}

func TestRegistry(t *testing.T) {
	t.Parallel()

	reg := source.NewRegistry(stubSource{typ: source.TypeFile})

	got, gerr := reg.Get(source.TypeFile)
	if gerr != nil {
		t.Fatalf("get file: %v", gerr)
	}
	if got.Type() != source.TypeFile {
		t.Fatalf("type = %q", got.Type())
	}

	if _, gerr2 := reg.Get("nope"); !errors.Is(gerr2, source.ErrUnknownSource) {
		t.Fatalf("unknown err = %v, want ErrUnknownSource", gerr2)
	}
	if rerr := reg.Register(stubSource{typ: source.TypeFile}); !errors.Is(rerr, source.ErrDuplicateSource) {
		t.Fatalf("duplicate err = %v, want ErrDuplicateSource", rerr)
	}
	if rerr2 := reg.Register(nil); !errors.Is(rerr2, source.ErrInvalidConfig) {
		t.Fatalf("nil err = %v, want ErrInvalidConfig", rerr2)
	}
	if rerr3 := reg.Register(stubSource{typ: ""}); !errors.Is(rerr3, source.ErrInvalidConfig) {
		t.Fatalf("empty type err = %v, want ErrInvalidConfig", rerr3)
	}
	if _, gerr3 := source.NewRegistry().Get(source.TypeFile); !errors.Is(gerr3, source.ErrUnknownSource) {
		t.Fatalf("empty registry err = %v, want ErrUnknownSource", gerr3)
	}
}

func TestTaskConfig_JSON(t *testing.T) {
	t.Parallel()

	cfg := fileConfig("/tmp/x", []string{"*"}, nil)
	cfg.Schedule = "* * * * *"

	b, merr := json.Marshal(cfg)
	if merr != nil {
		t.Fatalf("marshal: %v", merr)
	}
	want := `{"id":"demo","source":{"type":"file","config":{"path":"/tmp/x","includes":["*"]}},"schedule":"* * * * *"}`
	if string(b) != want {
		t.Fatalf("json = %s, want %s", b, want)
	}
}
