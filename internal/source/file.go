// Package source is the agent-file implementation of the file
// Source against the contract in pkg/agentcore/source: a sorted
// filesystem walk streamed as tar. It lives in internal/ because
// the file source is agent-file-only; pkg/agentcore/source stays
// a pure contract (interface, TaskConfig, Manifest, Registry). It
// also wires the source registry (module.go) as an APP module.
package source

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"

	"go.uber.org/zap"

	"github.com/backupflex/agent-file/pkg/agentcore/source"
)

// FileSource is the agent-file Source. Symlink policy: symlinks are
// NEVER followed. A symlink inside the tree is stored as a tar symlink
// entry (target verbatim); a symlinked directory is not descended.
// This avoids cycles and escaping the configured root.
type FileSource struct {
	logger *zap.Logger
}

// NewFileSource returns a FileSource with a discard logger.
// Use NewFileSourceWithLogger to wire a named logger.
func NewFileSource() *FileSource {
	return &FileSource{logger: zap.NewNop()}
}

// NewFileSourceWithLogger returns a FileSource logging via logger
// (typically a named logger from the serve wiring).
func NewFileSourceWithLogger(logger *zap.Logger) *FileSource {
	return &FileSource{logger: logger}
}

// Config is the file source's impl-defined config (opaque to core).
// Field/json names match the pre-C8 flattened payload exactly.
type Config struct {
	Path     string   `json:"path"`
	Includes []string `json:"includes,omitempty"`
	Excludes []string `json:"excludes,omitempty"`
}

// filtersOf returns the include/exclude patterns of the config.
func (c Config) filtersOf() filters { return filters{includes: c.Includes, excludes: c.Excludes} }

type filters struct {
	includes []string
	excludes []string
}

// Validate checks path presence and pattern validity, verbatim from
// the former core Config.Validate semantics.
func (c Config) Validate() error {
	if c.Path == "" {
		return fmt.Errorf("%w: source path is empty", source.ErrInvalidConfig)
	}
	// Create-time mirror of the Run-time rejection in prepare: a root
	// whose cleaning changes it and which contains a ".." element
	// (e.g. <dir>/symlink/../real) resolves differently under
	// filepath cleaning than under os.Root, so the task is refused
	// at create time instead of failing only when run. prepare keeps
	// the same check as defense in depth for direct Run callers.
	if cleaned := filepath.Clean(c.Path); cleaned != c.Path && hasDotDotElement(c.Path) {
		return fmt.Errorf(
			"%w: source path %s contains an ambiguous \"..\" element",
			source.ErrInvalidConfig, c.Path)
	}
	return c.filtersOf().Validate()
}

// Validate checks filter patterns: non-empty and [path.Match]-compilable.
func (f filters) Validate() error {
	for _, pattern := range f.includes {
		if err := validatePattern(pattern); err != nil {
			return err
		}
	}
	for _, pattern := range f.excludes {
		if err := validatePattern(pattern); err != nil {
			return err
		}
	}
	return nil
}

func validatePattern(pattern string) error {
	if pattern == "" {
		return fmt.Errorf("%w: empty pattern", source.ErrInvalidFilter)
	}
	if _, err := path.Match(pattern, ""); err != nil {
		return fmt.Errorf("%w: pattern %q: %w", source.ErrInvalidFilter, pattern, err)
	}
	return nil
}

// decodeConfig decodes the opaque raw config into Config.
func decodeConfig(raw json.RawMessage) (Config, error) {
	if len(raw) == 0 || !json.Valid(raw) {
		return Config{}, fmt.Errorf("%w: source config is missing or invalid JSON", source.ErrInvalidConfig)
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return Config{}, fmt.Errorf("%w: decode file config: %w", source.ErrInvalidConfig, err)
	}
	return cfg, nil
}

// ValidateConfig implements source.ConfigValidator (create-time hook).
func (s *FileSource) ValidateConfig(raw json.RawMessage) error {
	cfg, err := decodeConfig(raw)
	if err != nil {
		return err
	}
	return cfg.Validate()
}

// Type returns the file source type key.
func (s *FileSource) Type() string {
	return source.TypeFile
}

// Run decodes the opaque file config, walks its path deterministically
// (sorted order), applies the include/exclude filters, and writes a
// tar stream to w.
//
// It returns a source.Result with ONLY source-side fields filled
// (Source{Type, Config-echoed-raw}); the service embeds it into the
// Manifest and enriches the rest. The result config echoes the exact
// raw bytes consumed. Any walk/read/write failure aborts the run with
// an error - a partial tar is never reported as success.
func (s *FileSource) Run(ctx context.Context, cfg source.TaskConfig, w io.Writer) (source.Result, error) {
	root, rootInfo, includes, excludes, verr := s.prepare(ctx, cfg, w)
	if verr != nil {
		return source.Result{}, verr
	}

	// Open the root once and verify it still names the directory
	// prepare validated: enumeration and every entry read below go
	// through this single handle, so a pathname/root swap between
	// prepare's Lstat and here cannot silently substitute another
	// tree. The verify step runs before any enumeration or tar bytes.
	rootFS, oerr := openRootVerified(root, rootInfo)
	if oerr != nil {
		return source.Result{}, oerr
	}
	defer func() { _ = rootFS.Close() }()

	entries, cerr := collectEntries(rootFS)
	if cerr != nil {
		return source.Result{}, cerr
	}

	tw := tar.NewWriter(w)

	serr := s.stream(ctx, tw, rootFS, entries, includes, excludes)
	if serr != nil {
		_ = tw.Close()

		return source.Result{}, serr
	}

	if closeErr := tw.Close(); closeErr != nil {
		return source.Result{}, fmt.Errorf("close tar writer: %w", closeErr)
	}

	return source.Result{
		Source: source.Origin{
			Type:   source.TypeFile,
			Config: append(json.RawMessage(nil), cfg.Source.Config...),
		},
	}, nil
}

// prepare validates the config, compiles filters, and stats the root.
// It returns the cleaned root path together with the FileInfo from that
// Lstat: Run binds the opened root handle to this identity (see
// openRootVerified) so a swap of the pathname between the two steps
// fails instead of backing up a different directory.
func (s *FileSource) prepare(
	ctx context.Context, cfg source.TaskConfig, w io.Writer,
) (string, fs.FileInfo, []string, []string, error) {
	if w == nil {
		return "", nil, nil, nil, fmt.Errorf("%w: writer is nil", source.ErrInvalidConfig)
	}
	if cfg.Source.Type != source.TypeFile {
		return "", nil, nil, nil, fmt.Errorf(
			"%w: source type %q, want %q",
			source.ErrInvalidConfig,
			cfg.Source.Type,
			source.TypeFile,
		)
	}
	fcfg, dcerr := decodeConfig(cfg.Source.Config)
	if dcerr != nil {
		return "", nil, nil, nil, dcerr
	}
	if verr := fcfg.Validate(); verr != nil {
		return "", nil, nil, nil, verr
	}
	if ctx == nil {
		return "", nil, nil, nil, fmt.Errorf("%w: context is nil", source.ErrInvalidConfig)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", nil, nil, nil, fmt.Errorf("run file source: %w", ctxErr)
	}

	includes, ierr := compilePatterns(fcfg.Includes)
	if ierr != nil {
		return "", nil, nil, nil, ierr
	}
	excludes, eerr := compilePatterns(fcfg.Excludes)
	if eerr != nil {
		return "", nil, nil, nil, eerr
	}

	// A root containing a ".." element that cleaning changes (e.g.
	// <dir>/symlink/../real) is rejected: filepath cleaning and
	// kernel/../os.Root resolution diverge on symlinked components,
	// so enumeration and reads could silently cover different trees.
	// Ordinary roots (including a trailing slash or symlink ancestors
	// such as /tmp) are fine: they are cleaned and pinned by the
	// single os.Root handle opened in Run.
	root := fcfg.Path
	if cleaned := filepath.Clean(root); cleaned != root {
		if hasDotDotElement(root) {
			return "", nil, nil, nil, fmt.Errorf(
				"%w: source path %s contains an ambiguous \"..\" element",
				source.ErrInvalidConfig, fcfg.Path)
		}
		root = cleaned
	}

	info, serr := os.Lstat(root)
	if serr != nil {
		return "", nil, nil, nil, fmt.Errorf("stat source path %s: %w", fcfg.Path, serr)
	}
	// A symlinked root is rejected rather than followed: the walk never
	// descends a root symlink, so following it here would silently
	// produce an empty archive reported as ready.
	if info.Mode()&fs.ModeSymlink != 0 {
		return "", nil, nil, nil, fmt.Errorf("%w: source path %s is a symlink", source.ErrInvalidConfig, fcfg.Path)
	}
	if !info.IsDir() {
		return "", nil, nil, nil, fmt.Errorf(
			"%w: source path %s is not a directory",
			source.ErrInvalidConfig,
			fcfg.Path,
		)
	}

	return root, info, includes, excludes, nil
}

// openRootVerified opens root and binds the handle to the identity
// prepare validated: the opened root must be the same file ([os.SameFile])
// as the Lstat result. Stat(".") through the handle describes the
// directory the handle actually references - if the pathname was swapped
// for a symlink (or another directory) after the Lstat, OpenRoot follows
// it, yet SameFile still fails because the target is a different file.
// On any failure the handle is closed and no error is silently dropped.
func openRootVerified(root string, info fs.FileInfo) (*os.Root, error) {
	rootFS, oerr := os.OpenRoot(root)
	if oerr != nil {
		return nil, fmt.Errorf("open root %s: %w", root, oerr)
	}
	openedInfo, serr := rootFS.Stat(".")
	if serr != nil {
		_ = rootFS.Close()
		return nil, fmt.Errorf("stat opened root %s: %w", root, serr)
	}
	if !os.SameFile(info, openedInfo) {
		_ = rootFS.Close()
		return nil, fmt.Errorf(
			"%w: source path %s changed after validation (root identity mismatch)",
			source.ErrInvalidConfig, root)
	}
	return rootFS, nil
}

// hasDotDotElement reports whether p contains a ".." path element.
func hasDotDotElement(p string) bool {
	return slices.Contains(strings.Split(filepath.ToSlash(p), "/"), "..")
}

// stream writes the filtered entries to tw in sorted order. All
// opens/stat calls go through rootFS (os.Root), which refuses any
// path whose components escape the root - including a symlink
// swapped in after collectEntries.
func (s *FileSource) stream(
	ctx context.Context, tw *tar.Writer, rootFS *os.Root, entries, includes, excludes []string,
) error {
	for _, rel := range entries {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("run file source: %w", ctxErr)
		}

		finfo, lerr := rootFS.Lstat(rel)
		if lerr != nil {
			return fmt.Errorf("lstat %s: %w", rel, lerr)
		}

		// Directories are tarred as structural entries regardless of
		// file filters, so the archive keeps its shape; files and
		// symlinks below dirs are filter-checked individually.
		if !finfo.IsDir() && !matchesFilters(rel, includes, excludes) {
			s.logger.Debug("file source: filtered out", zap.String("path", rel))

			continue
		}

		if werr := writeEntry(tw, rootFS, rel, finfo); werr != nil {
			return werr
		}
	}

	return nil
}

// compilePatterns validates glob patterns and returns them unchanged.
func compilePatterns(patterns []string) ([]string, error) {
	for _, p := range patterns {
		if p == "" {
			return nil, fmt.Errorf("%w: empty pattern", source.ErrInvalidFilter)
		}
		if _, merr := path.Match(p, ""); merr != nil {
			return nil, fmt.Errorf("%w: pattern %q: %w", source.ErrInvalidFilter, p, merr)
		}
	}

	return patterns, nil
}

// matchesFilters reports whether rel passes the include/exclude filters.
// Excludes win; empty includes means include everything.
func matchesFilters(rel string, includes, excludes []string) bool {
	if matchAny(rel, excludes) {
		return false
	}
	if len(includes) == 0 {
		return true
	}

	return matchAny(rel, includes)
}

func matchAny(rel string, patterns []string) bool {
	base := path.Base(rel)

	for _, p := range patterns {
		if ok, _ := path.Match(p, rel); ok {
			return true
		}
		if ok, _ := path.Match(p, base); ok {
			return true
		}
	}

	return false
}

// collectEntries enumerates the tree through the opened root handle
// and returns slash-separated relative paths in deterministic sorted
// order. Symlinked dirs are not descended: each entry is Lstat-ed
// through the handle and only real directories are opened. Relative
// paths are built by joining names during the recursion itself, never
// from [filepath.Rel] against the raw root string, so enumeration
// cannot diverge from the reads in stream.
func collectEntries(rootFS *os.Root) ([]string, error) {
	var rels []string

	if err := collectDir(rootFS, ".", "", &rels); err != nil {
		return nil, fmt.Errorf("collect entries: %w", err)
	}

	sort.Strings(rels)

	return rels, nil
}

// collectDir appends every entry below dirRel ("." for the root) to
// rels, recursing into real subdirectories only.
//
// The traversal is manual and OS-level on purpose: going through
// rootFS.FS() + [fs.WalkDir] would subject every name to
// [fs.ValidPath], rejecting non-UTF-8 names that are legal on disk,
// and would open directories with a plain blocking open, hanging on
// a directory swapped for a FIFO. Here each directory is opened
// through the [os.Root] handle with dirOpenFlags (O_NONBLOCK, plus
// O_DIRECTORY where the platform provides it) and immediately
// Stat-verified to be a directory before any ReadDir call, so a
// swapped-in FIFO/device/file fails fast. Raw names from ReadDir go
// unvalidated into rel paths: non-UTF-8 file names round-trip
// byte-for-byte into tar headers, and [os.Root] still confines
// every open to the tree.
func collectDir(rootFS *os.Root, dirRel, prefix string, rels *[]string) error {
	dir, oerr := rootFS.OpenFile(dirRel, dirOpenFlags, 0)
	if oerr != nil {
		return fmt.Errorf("open dir %s: %w", dirRel, oerr)
	}

	info, serr := dir.Stat()
	if serr != nil {
		_ = dir.Close()

		return fmt.Errorf("stat dir %s: %w", dirRel, serr)
	}
	if !info.IsDir() {
		_ = dir.Close()

		if dirRel == "." {
			return fmt.Errorf("%w: source root is not a directory", source.ErrInvalidConfig)
		}

		return fmt.Errorf("%w: %s is not a directory", source.ErrInvalidConfig, dirRel)
	}

	entries, rerr := dir.ReadDir(-1)
	if rerr != nil {
		_ = dir.Close()

		return fmt.Errorf("read dir %s: %w", dirRel, rerr)
	}

	// Close before descending: ReadDir has already collected the
	// entries, so holding the handle open would retain one descriptor
	// per ancestor for the whole subtree and exhaust the process
	// limit on deep trees.
	if cerr := dir.Close(); cerr != nil {
		return fmt.Errorf("close dir %s: %w", dirRel, cerr)
	}

	for _, entry := range entries {
		rel := entry.Name()
		if prefix != "" {
			rel = prefix + "/" + rel
		}
		*rels = append(*rels, rel)

		if entry.IsDir() {
			// DirEntry.IsDir reports the Lstat type: a symlinked
			// dir does not qualify and is never descended.
			if cerr := collectDir(rootFS, rel, rel, rels); cerr != nil {
				return cerr
			}
		}
	}

	return nil
}

// writeEntry writes one entry (dir, regular file, or symlink) to tw.
// Other special files (devices, sockets, named pipes) are rejected.
// All filesystem access goes through rootFS: a regular file replaced
// by a symlink (or an ancestor replaced by a symlink after the
// earlier Lstat) cannot leak content from outside the root, because
// Root.Open refuses escapes and returns an error instead.
func writeEntry(tw *tar.Writer, rootFS *os.Root, rel string, finfo fs.FileInfo) error {
	hdr, herr := tar.FileInfoHeader(finfo, "")
	if herr != nil {
		return fmt.Errorf("tar header %s: %w", rel, herr)
	}
	hdr.Name = rel
	if finfo.IsDir() {
		hdr.Name = rel + "/"
	}

	if finfo.Mode()&fs.ModeSymlink != 0 {
		target, rerr := rootFS.Readlink(rel)
		if rerr != nil {
			return fmt.Errorf("readlink %s: %w", rel, rerr)
		}
		hdr.Linkname = target
	}

	mode := finfo.Mode()
	switch {
	case mode.IsDir():
		hdr.Typeflag = tar.TypeDir
	case mode&fs.ModeSymlink != 0:
		hdr.Typeflag = tar.TypeSymlink
	case mode.IsRegular():
		hdr.Typeflag = tar.TypeReg
	default:
		return fmt.Errorf("%w: unsupported file type for %s (mode %s)", source.ErrInvalidConfig, rel, mode)
	}

	if whErr := tw.WriteHeader(hdr); whErr != nil {
		return fmt.Errorf("write tar header %s: %w", rel, whErr)
	}

	if hdr.Typeflag != tar.TypeReg {
		return nil
	}

	// O_NONBLOCK makes the open FIFO-safe: a regular file raced into
	// a FIFO/device between the Lstat check and this open must not
	// block here. The opened file is type-verified via Stat below
	// before any bytes are copied.
	f, oerr := rootFS.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if oerr != nil {
		return fmt.Errorf("open %s: %w", rel, oerr)
	}
	defer func() { _ = f.Close() }()

	// Defense in depth on top of Root.Open: the opened file must be
	// the regular file the header describes. Equal-size replacement
	// by another regular file inside the root is not an escape, but
	// a type swap (dir/device/fifo) must fail the run, not archive.
	openedInfo, serr := f.Stat()
	if serr != nil {
		return fmt.Errorf("stat %s: %w", rel, serr)
	}
	if !openedInfo.Mode().IsRegular() {
		return fmt.Errorf(
			"%w: opened %s is not a regular file (mode %s)",
			source.ErrInvalidConfig, rel, openedInfo.Mode())
	}

	if _, cerr := io.Copy(tw, f); cerr != nil {
		if errors.Is(cerr, fs.ErrPermission) {
			return fmt.Errorf("read %s: %w", rel, cerr)
		}

		return fmt.Errorf("copy %s: %w", rel, cerr)
	}

	return nil
}

// Compile-time assertions that *FileSource implements the contracts.
var (
	_ source.Source          = (*FileSource)(nil)
	_ source.ConfigValidator = (*FileSource)(nil)
)
