package source_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/backupflex/agent-file/internal/source"
	contract "github.com/backupflex/agent-file/pkg/agentcore/source"
	"go.uber.org/fx"
	"go.uber.org/fx/fxtest"
	"go.uber.org/zap"
)

func TestModuleProvidesRegistryWithFileSource(t *testing.T) {
	t.Parallel()

	var reg *contract.Registry

	app := fxtest.New(t,
		fx.Provide(zap.NewNop),
		source.Module(),
		fx.Invoke(func(r *contract.Registry) { reg = r }),
	)
	t.Cleanup(app.RequireStop)

	app.RequireStart()

	if reg == nil {
		t.Fatal("registry was not provided")
	}

	// Invariant: registry resolves "file" and rejects others.
	src, err := reg.Get("file")
	if err != nil {
		t.Fatalf("registry file lookup: %v", err)
	}
	if src.Type() != "file" {
		t.Fatalf("want file source type, got %q", src.Type())
	}
	if _, berr := reg.Get("bogus"); berr == nil {
		t.Fatal("want registry error for bogus type")
	}

	// The registered file source streams a readable tar with the
	// task's origin.
	dir := t.TempDir()
	if werr := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello"), 0o600); werr != nil {
		t.Fatal(werr)
	}
	if werr := os.WriteFile(filepath.Join(dir, "b.md"), []byte("# notes"), 0o600); werr != nil {
		t.Fatal(werr)
	}

	var buf bytes.Buffer
	rawCfg, _ := json.Marshal(source.Config{Path: dir})
	manifest, err := src.Run(context.Background(), contract.TaskConfig{
		ID: "t1", Source: contract.SourceConfig{Type: "file", Config: rawCfg},
	}, &buf)
	if err != nil {
		t.Fatalf("file source run: %v", err)
	}
	var mcfg source.Config
	if manifest.Source.Type != "file" || json.Unmarshal(manifest.Source.Config, &mcfg) != nil || mcfg.Path != dir {
		t.Fatalf("unexpected manifest source: %+v", manifest.Source)
	}
	if buf.Len() == 0 {
		t.Fatal("want non-empty tar stream")
	}
}
