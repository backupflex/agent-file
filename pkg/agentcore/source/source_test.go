package source_test

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/backupflex/agent-file/pkg/agentcore/source"
)

func fixturePath(t *testing.T) string {
	t.Helper()

	p, err := filepath.Abs(filepath.Join("testdata", "fixture"))
	if err != nil {
		t.Fatalf("abs fixture: %v", err)
	}

	return p
}

func fileConfig(path string, includes, excludes []string) source.TaskConfig {
	return source.TaskConfig{
		ID: "demo",
		Source: source.Config{
			Type:     source.TypeFile,
			Path:     path,
			Includes: includes,
			Excludes: excludes,
		},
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

	if m.SchemaVersion != source.SchemaVersionV1 {
		t.Fatalf("schema_version = %d, want %d", m.SchemaVersion, source.SchemaVersionV1)
	}
	if m.Source.Type != source.TypeFile || m.Source.Path != dir {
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
		if !errors.Is(err, source.ErrInvalidConfig) {
			t.Fatalf("err = %v, want ErrInvalidConfig", err)
		}
	})

	t.Run("path is file not dir", func(t *testing.T) {
		t.Parallel()

		var buf bytes.Buffer

		_, err := source.NewFileSource().Run(
			t.Context(), fileConfig(filepath.Join(dir, "a.txt"), nil, nil), &buf)
		if !errors.Is(err, source.ErrInvalidConfig) {
			t.Fatalf("err = %v, want ErrInvalidConfig", err)
		}
	})

	t.Run("wrong source type", func(t *testing.T) {
		t.Parallel()

		cfg := fileConfig(dir, nil, nil)
		cfg.Source.Type = "mysql"
		var buf bytes.Buffer

		_, err := source.NewFileSource().Run(t.Context(), cfg, &buf)
		if !errors.Is(err, source.ErrInvalidConfig) {
			t.Fatalf("err = %v, want ErrInvalidConfig", err)
		}
	})

	t.Run("invalid filter pattern", func(t *testing.T) {
		t.Parallel()

		var buf bytes.Buffer

		_, err := source.NewFileSource().Run(t.Context(), fileConfig(dir, []string{"["}, nil), &buf)
		if !errors.Is(err, source.ErrInvalidFilter) {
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
	if !errors.Is(err, source.ErrInvalidConfig) {
		t.Fatalf("err = %v, want ErrInvalidConfig (symlink root)", err)
	}
	if buf.Len() != 0 {
		t.Fatalf("tar bytes written before rejection: %d", buf.Len())
	}
}

func TestFileSource_Run_NilWriter(t *testing.T) {
	t.Parallel()

	_, err := source.NewFileSource().Run(t.Context(), fileConfig(fixturePath(t), nil, nil), nil)
	if !errors.Is(err, source.ErrInvalidConfig) {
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

func TestManifestJSON_RoundTripAndGolden(t *testing.T) {
	t.Parallel()

	m := source.Manifest{
		SchemaVersion: source.SchemaVersionV1,
		TaskID:        "demo",
		JobID:         "job-1",
		Source: source.Origin{
			Type: source.TypeFile,
			Path: "/tmp/bfx-fixture",
			Filters: source.Filters{
				Includes: []string{"*"},
				Excludes: []string{"*.log"},
			},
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
		`"task_id":"demo"`, `"job_id":"job-1"`, `"source":{"type":"file","path":"/tmp/bfx-fixture"`,
		`"filters":{"includes":["*"],"excludes":["*.log"]}`, `"method":{"compress":true,"encrypt":false}`,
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
		back.Source.Type != m.Source.Type || back.Source.Path != m.Source.Path ||
		back.ToolVersion != m.ToolVersion || back.Method != m.Method ||
		back.ContentSHA256 != m.ContentSHA256 || back.Object.Key != m.Object.Key ||
		back.Object.SizeBytes != m.Object.SizeBytes || back.Object.ObjectSHA256 != m.Object.ObjectSHA256 ||
		back.Status != m.Status {
		t.Fatalf("round trip mismatch:\n got %+v\nwant %+v", back, m)
	}
	if len(back.Source.Filters.Includes) != 1 || back.Source.Filters.Includes[0] != "*" ||
		len(back.Source.Filters.Excludes) != 1 || back.Source.Filters.Excludes[0] != "*.log" {
		t.Fatalf("round trip filters = %+v", back.Source.Filters)
	}
}

func TestRegistry(t *testing.T) {
	t.Parallel()

	reg := source.NewRegistry(source.NewFileSource())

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
	if rerr := reg.Register(source.NewFileSource()); !errors.Is(rerr, source.ErrDuplicateSource) {
		t.Fatalf("duplicate err = %v, want ErrDuplicateSource", rerr)
	}
	if rerr2 := reg.Register(nil); !errors.Is(rerr2, source.ErrInvalidConfig) {
		t.Fatalf("nil err = %v, want ErrInvalidConfig", rerr2)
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
	want := `{"id":"demo","source":{"type":"file","path":"/tmp/x","includes":["*"]},"schedule":"* * * * *"}`
	if string(b) != want {
		t.Fatalf("json = %s, want %s", b, want)
	}
}
