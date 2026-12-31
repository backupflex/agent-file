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

	var provided contract.Source

	app := fxtest.New(t,
		fx.Provide(zap.NewNop),
		source.Module(),
		fx.Invoke(func(s contract.Source) { provided = s }),
	)
	t.Cleanup(app.RequireStop)

	app.RequireStart()

	if provided == nil {
		t.Fatal("source was not provided")
	}

	// Invariant: the provided single source is the "file" source.
	src := provided
	if src.Type() != "file" {
		t.Fatalf("want file source type, got %q", src.Type())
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
		t.Fatalf("unexpected result source: %+v", manifest.Source)
	}
	if buf.Len() == 0 {
		t.Fatal("want non-empty tar stream")
	}
}
