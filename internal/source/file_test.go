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
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/backupflex/agent-file/internal/source"
	contract "github.com/backupflex/agent-file/pkg/agentcore/source"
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

	var mcfg source.Config
	if m.Source.Type != contract.TypeFile {
		t.Fatalf("source type = %q, want %q", m.Source.Type, contract.TypeFile)
	}
	if uerr := json.Unmarshal(m.Source.Config, &mcfg); uerr != nil || mcfg.Path != dir {
		t.Fatalf("source block = %+v", m.Source)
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

// TestFileSource_Run_AncestorSymlinkEscapeRejected is the directory-
// level analogue of the existing symlink-not-followed test: the walk
// collects rels under a real subdir, but replacing the collected
// ancestor with a symlink to a directory OUTSIDE the root before the
// stream phase would, via [os.Open], archive outside content. Opening
// through [os.OpenRoot] must reject the escape. The swap is performed
// by a delayed writer: Run streams entries in sorted order, so the
// writer swaps sub/ for a symlink after the first header is written
// (no timing race: the tar writer is the synchronization point).
func TestFileSource_Run_AncestorSymlinkEscapeRejected(t *testing.T) {
	t.Parallel()

	root, outside := symlinkEscapeFixture(t)

	swap := &swapAfterFirstHeaderWriter{root: root, outside: outside}
	_, err := source.NewFileSource().Run(
		t.Context(), fileConfig(root, nil, nil), swap)
	if err == nil {
		t.Fatalf("expected error on ancestor symlink escape, got nil (swap=%v)", swap.swapped)
	}
	if swap.setupErr != nil {
		t.Fatalf("swap fixture setup failed: %v", swap.setupErr)
	}
	if !swap.swapped {
		t.Fatal("fixture swap never fired; test is vacuous")
	}
}

// symlinkEscapeFixture builds root/aaa.txt + root/sub/inner.txt and an
// outside dir holding inner.txt with a shellout marker. Entries sort
// aaa.txt before sub/... so the writer swap lands mid-stream.
func symlinkEscapeFixture(t *testing.T) (string, string) {
	t.Helper()

	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "aaa.txt"), []byte("aaa\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", "inner.txt"), []byte("inside\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "inner.txt"), []byte("OUTSIDE\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	return root, outside
}

// swapAfterFirstHeaderWriter replaces root/sub with a symlink to
// outside on its first Write that contains a tar header block.
// [tar.Writer] flushes headers in 512-byte blocks; the first Write
// from Run is the aaa.txt header+content region, before sub/inner.txt
// is opened. This is deterministic: Run is single-threaded.
type swapAfterFirstHeaderWriter struct {
	root     string
	outside  string
	swapped  bool
	setupErr error
	buf      bytes.Buffer
}

func (w *swapAfterFirstHeaderWriter) Write(p []byte) (int, error) {
	if !w.swapped {
		sub := filepath.Join(w.root, "sub")
		if err := os.RemoveAll(sub); err != nil {
			w.setupErr = err

			return 0, err
		}
		if err := os.Symlink(w.outside, sub); err != nil {
			w.setupErr = err

			return 0, err
		}
		w.swapped = true
	}

	return w.buf.Write(p)
}

// Root with a symlink component followed by ".." is rejected loudly:
// [filepath.WalkDir] cleans such a root before walking, while
// [os.OpenRoot] resolves it differently, so enumeration and reads
// could silently diverge (nested files missing from the archive).
func TestFileSource_Run_SymlinkDotDotRootRejected(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	linkTarget := filepath.Join(base, "elsewhere")
	if err := os.Mkdir(linkTarget, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(linkTarget, filepath.Join(base, "link")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	realDir := filepath.Join(base, "real")
	nested := filepath.Join(realDir, "sub")
	if err := os.MkdirAll(nested, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, "inner.txt"), []byte("inner\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	root := base + string(filepath.Separator) + "link" + string(filepath.Separator) +
		".." + string(filepath.Separator) + "real"
	var buf bytes.Buffer

	_, err := source.NewFileSource().Run(t.Context(), fileConfig(root, nil, nil), &buf)
	if !errors.Is(err, contract.ErrInvalidConfig) {
		t.Fatalf("err = %v, want ErrInvalidConfig (symlink/.. root)", err)
	}
	if buf.Len() != 0 {
		t.Fatalf("tar bytes written before rejection: %d", buf.Len())
	}
}

// A regular file present at walk time that is replaced by a FIFO before
// the content open must fail fast, not hang in a blocking open.
func TestFileSource_Run_FifoSwapDoesNotHang(t *testing.T) {
	t.Parallel()

	if _, lookErr := exec.LookPath("mkfifo"); lookErr != nil {
		t.Skip("mkfifo unavailable")
	}

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "aaa.txt"), []byte("aaa\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bbb.txt"), []byte("bbb\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	swap := &swapFileForFifoWriter{root: root}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		_, err := source.NewFileSource().Run(ctx, fileConfig(root, nil, nil), swap)
		done <- err
	}()

	select {
	case err := <-done:
		if err == nil {
			t.Fatalf("expected error on FIFO swap, got nil (swap=%v)", swap.swapped)
		}
		if swap.setupErr != nil {
			t.Fatalf("swap fixture setup failed: %v", swap.setupErr)
		}
		if !swap.swapped {
			t.Fatal("fixture swap never fired; test is vacuous")
		}
	case <-ctx.Done():
		t.Fatalf("run did not return before timeout: hang on FIFO swap (swap=%v setupErr=%v)",
			swap.swapped, swap.setupErr)
	}
}

// swapFileForFifoWriter replaces root/bbb.txt (a regular file) with a
// FIFO when bbb.txt's tar header is written: writeEntry writes the
// header after its Lstat type check and before opening the file, so
// the swap lands deterministically between the check and the open.
type swapFileForFifoWriter struct {
	root     string
	swapped  bool
	setupErr error
	buf      bytes.Buffer
}

func (w *swapFileForFifoWriter) Write(p []byte) (int, error) {
	if !w.swapped && bytes.Contains(p, []byte("bbb.txt")) {
		target := filepath.Join(w.root, "bbb.txt")
		if err := os.Remove(target); err != nil {
			w.setupErr = err

			return 0, err
		}
		if err := exec.Command("mkfifo", target).Run(); err != nil {
			w.setupErr = err

			return 0, err
		}
		w.swapped = true
	}

	return w.buf.Write(p)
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

	got := source.NewFileSource()

	if got.Type() != contract.TypeFile {
		t.Fatalf("type = %q, want %q", got.Type(), contract.TypeFile)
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
		{
			name: "dot-dot root", raw: `{"path":"/tmp/a/../b"}`, want: contract.ErrInvalidConfig,
		},
		{
			name: "symlink dot-dot root",
			raw:  `{"path":"/tmp/base/link/../real"}`,
			want: contract.ErrInvalidConfig,
		},
		{"trailing slash ok", `{"path":"/tmp/x/"}`, nil},
		{"dot element ok", `{"path":"/tmp/./x"}`, nil},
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
	// Result echoes the exact raw config bytes consumed, includes
	// and all: retain both values and compare the full raw config.
	rawCfg := fileConfig(fixturePath(t), []string{"*"}, nil)
	result, merr := fs.Run(t.Context(), rawCfg, &bytes.Buffer{})
	if merr != nil {
		t.Fatalf("Run result config: %v", merr)
	}
	if !bytes.Equal(result.Source.Config, rawCfg.Source.Config) {
		t.Fatalf("result config = %s, want exact raw %s", result.Source.Config, rawCfg.Source.Config)
	}
}

// TestFileSource_ValidateConfig_DotDotCreateTime pins create-time
// rejection: Config.Validate (via ValidateConfig) must fail dot-dot
// roots with the same sentinel as the Run-time rejection, while
// ordinary roots still validate. Config.Validate is also exercised
// directly below.
func TestFileSource_ValidateConfig_DotDotCreateTime(t *testing.T) {
	t.Parallel()

	fs := source.NewFileSource()
	rejected := []string{"/tmp/a/../b", "a/../b", "/tmp/base/link/../real"}
	for _, p := range rejected {
		raw, err := json.Marshal(source.Config{Path: p})
		if err != nil {
			t.Fatalf("marshal %q: %v", p, err)
		}
		if verr := fs.ValidateConfig(raw); !errors.Is(verr, contract.ErrInvalidConfig) {
			t.Fatalf("ValidateConfig(%q) = %v, want ErrInvalidConfig wrap", p, verr)
		}
		if verr := (source.Config{Path: p}).Validate(); !errors.Is(verr, contract.ErrInvalidConfig) {
			t.Fatalf("Config.Validate(%q) = %v, want ErrInvalidConfig wrap", p, verr)
		}
	}
	accepted := []string{"/tmp/x", "/tmp/x/", "/tmp/./x", "x"}
	for _, p := range accepted {
		if verr := (source.Config{Path: p}).Validate(); verr != nil {
			t.Fatalf("Config.Validate(%q) = %v, want nil", p, verr)
		}
	}
}

// TestOpenRootVerified_RootSwapRejected is the deterministic
// root-identity test: prepare's Lstat identity is captured, then the
// pathname is swapped for a symlink to a different directory before
// opening; openRootVerified must reject. No goroutines or sleeps: the
// rename/symlink is the synchronization point.
func TestOpenRootVerified_RootSwapRejected(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	rootPath := filepath.Join(base, "root")
	if err := os.Mkdir(rootPath, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rootPath, "inside.txt"), []byte("inside\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(base, "other")
	if err := os.Mkdir(other, 0o750); err != nil {
		t.Fatal(err)
	}

	info, err := os.Lstat(rootPath)
	if err != nil {
		t.Fatalf("lstat root: %v", err)
	}
	// Same directory, no swap: must open.
	r, err := source.OpenRootVerifiedForTest(rootPath, info)
	if err != nil {
		t.Fatalf("openRootVerified unchanged: %v", err)
	}
	_ = r.Close()

	// Swap the pathname for a symlink to a different directory.
	moved := filepath.Join(base, "root-moved")
	if rerr := os.Rename(rootPath, moved); rerr != nil {
		t.Fatal(rerr)
	}
	t.Cleanup(func() {
		_ = os.Remove(rootPath)
		_ = os.Rename(moved, rootPath)
	})
	if serr := os.Symlink(other, rootPath); serr != nil {
		t.Skipf("symlink unsupported: %v", serr)
	}

	r, err = source.OpenRootVerifiedForTest(rootPath, info)
	if err == nil {
		_ = r.Close()
		t.Fatal("openRootVerified accepted swapped root, want identity mismatch error")
	}
	if !errors.Is(err, contract.ErrInvalidConfig) {
		t.Fatalf("err = %v, want ErrInvalidConfig wrap", err)
	}
}

// TestFileSource_Run_FifoDirSwapDoesNotHang is the traversal
// regression: a directory replaced by a FIFO must fail fast instead
// of blocking in a plain directory open. The swap lands after
// collectEntries has listed the directory (its name is present) but
// before the recursive open, via the collectDir seam: collect runs
// to completion separately, then the FIFO is placed and a fresh
// collectDir call on it must return promptly under a timeout.
func TestFileSource_Run_FifoDirSwapDoesNotHang(t *testing.T) {
	t.Parallel()

	if _, lookErr := exec.LookPath("mkfifo"); lookErr != nil {
		t.Skip("mkfifo unavailable")
	}

	root := t.TempDir()
	sub := filepath.Join(root, "sub")
	if err := os.Mkdir(sub, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "inner.txt"), []byte("inner\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	rootFS, err := os.OpenRoot(root)
	if err != nil {
		t.Fatalf("open root: %v", err)
	}
	defer func() { _ = rootFS.Close() }()

	// Sanity: the intact directory enumerates.
	var rels []string
	if cerr := source.CollectDirForTest(rootFS, ".", "", &rels); cerr != nil {
		t.Fatalf("collect intact dir: %v", cerr)
	}
	found := false
	for _, rel := range rels {
		if rel == "sub" || rel == "sub/inner.txt" {
			found = true
		}
	}
	if !found {
		t.Fatalf("intact collect missing sub entries: %v", rels)
	}

	// Swap sub/ for a FIFO; the next directory open must not block.
	if rerr := os.RemoveAll(sub); rerr != nil {
		t.Fatal(rerr)
	}
	if merr := exec.Command("mkfifo", sub).Run(); merr != nil {
		t.Fatalf("mkfifo sub: %v", merr)
	}

	done := make(chan error, 1)
	go func() {
		var swapped []string
		done <- source.CollectDirForTest(rootFS, "sub", "sub", &swapped)
	}()
	select {
	case cerr := <-done:
		if cerr == nil {
			t.Fatal("collectDir over FIFO accepted it as a directory, want error")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("collectDir hung on FIFO directory (blocking open)")
	}
}

// TestFileSource_Run_NonUTF8NameBackedUp creates a file whose name
// is not valid UTF-8 and asserts the tar stream carries it
// byte-for-byte. Skipped only where the filesystem refuses such
// names (observed on darwin/APFS: EILSEQ), with the reason named.
func TestFileSource_Run_NonUTF8NameBackedUp(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	name := string([]byte{'b', 'a', 'd', 0xff, '.', 't', 'x', 't'})
	if err := os.WriteFile(filepath.Join(root, name), []byte("bad\n"), 0o600); err != nil {
		t.Skipf("filesystem refuses non-UTF-8 names (cannot create fixture): %v", err)
	}
	// Windows converts invalid filename bytes to U+FFFD on create, so
	// the fixture can succeed under a different name than requested.
	// Skip unless the directory entry preserves the requested bytes.
	if _, serr := os.Lstat(filepath.Join(root, name)); serr != nil {
		t.Skipf("filesystem did not preserve non-UTF-8 filename %q: %v", name, serr)
	}
	if err := os.WriteFile(filepath.Join(root, "good.txt"), []byte("good\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	_, err := source.NewFileSource().Run(t.Context(), fileConfig(root, nil, nil), &buf)
	if err != nil {
		t.Fatalf("run with non-UTF-8 name: %v", err)
	}

	names, files, _ := readTar(t, &buf)
	seen := false
	for _, n := range names {
		if n == name {
			seen = true
		}
	}
	if !seen {
		t.Fatalf("tar names %q missing non-UTF-8 %q", names, name)
	}
	if files[name] != "bad\n" {
		t.Fatalf("non-UTF-8 file content = %q, want %q", files[name], "bad\n")
	}
}
