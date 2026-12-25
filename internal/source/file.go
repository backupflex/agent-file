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
	"sort"
	"time"

	"go.uber.org/zap"

	contract "github.com/backupflex/agent-file/pkg/agentcore/source"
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
		return fmt.Errorf("%w: source path is empty", contract.ErrInvalidConfig)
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
		return fmt.Errorf("%w: empty pattern", contract.ErrInvalidFilter)
	}
	if _, err := path.Match(pattern, ""); err != nil {
		return fmt.Errorf("%w: pattern %q: %w", contract.ErrInvalidFilter, pattern, err)
	}
	return nil
}

// decodeConfig decodes the opaque raw config into Config.
func decodeConfig(raw json.RawMessage) (Config, error) {
	if len(raw) == 0 || !json.Valid(raw) {
		return Config{}, fmt.Errorf("%w: source config is missing or invalid JSON", contract.ErrInvalidConfig)
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return Config{}, fmt.Errorf("%w: decode file config: %w", contract.ErrInvalidConfig, err)
	}
	return cfg, nil
}

// ValidateConfig implements contract.ConfigValidator (create-time hook).
func (s *FileSource) ValidateConfig(raw json.RawMessage) error {
	cfg, err := decodeConfig(raw)
	if err != nil {
		return err
	}
	return cfg.Validate()
}

// Type returns the file source type key.
func (s *FileSource) Type() string {
	return contract.TypeFile
}

// Run decodes the opaque file config, walks its path deterministically
// (sorted order), applies the include/exclude filters, and writes a
// tar stream to w.
//
// It returns a Manifest with ONLY source-side fields filled
// (SchemaVersion + Source{Type, Config-echoed-raw}); core enriches the
// rest. The manifest config echoes the exact raw bytes consumed.
// Any walk/read/write failure aborts the run with an error - a partial
// tar is never reported as success.
func (s *FileSource) Run(ctx context.Context, cfg contract.TaskConfig, w io.Writer) (contract.Manifest, error) {
	root, includes, excludes, verr := s.prepare(ctx, cfg, w)
	if verr != nil {
		return contract.Manifest{}, verr
	}

	entries, cerr := collectEntries(root)
	if cerr != nil {
		return contract.Manifest{}, cerr
	}

	tw := tar.NewWriter(w)

	serr := s.stream(ctx, tw, root, entries, includes, excludes)
	if serr != nil {
		_ = tw.Close()

		return contract.Manifest{}, serr
	}

	if closeErr := tw.Close(); closeErr != nil {
		return contract.Manifest{}, fmt.Errorf("close tar writer: %w", closeErr)
	}

	return contract.Manifest{
		SchemaVersion: contract.SchemaVersionV1,
		TaskID:        "",
		JobID:         "",
		CreatedAt:     time.Time{},
		Source: contract.Origin{
			Type:   contract.TypeFile,
			Config: append(json.RawMessage(nil), cfg.Source.Config...),
		},
		ToolVersion:    "",
		Method:         contract.Method{Compress: false, Encrypt: false},
		ContentSHA256:  "",
		Object:         contract.Object{Key: "", SizeBytes: 0, ObjectSHA256: "", Parts: nil},
		Status:         "",
		KeyFingerprint: "",
	}, nil
}

// prepare validates the config, compiles filters, and stats the root.
func (s *FileSource) prepare(
	ctx context.Context, cfg contract.TaskConfig, w io.Writer,
) (string, []string, []string, error) {
	if w == nil {
		return "", nil, nil, fmt.Errorf("%w: writer is nil", contract.ErrInvalidConfig)
	}
	if cfg.Source.Type != contract.TypeFile {
		return "", nil, nil, fmt.Errorf(
			"%w: source type %q, want %q",
			contract.ErrInvalidConfig,
			cfg.Source.Type,
			contract.TypeFile,
		)
	}
	fcfg, dcerr := decodeConfig(cfg.Source.Config)
	if dcerr != nil {
		return "", nil, nil, dcerr
	}
	if verr := fcfg.Validate(); verr != nil {
		return "", nil, nil, verr
	}
	if ctx == nil {
		return "", nil, nil, fmt.Errorf("%w: context is nil", contract.ErrInvalidConfig)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", nil, nil, fmt.Errorf("run file source: %w", ctxErr)
	}

	includes, ierr := compilePatterns(fcfg.Includes)
	if ierr != nil {
		return "", nil, nil, ierr
	}
	excludes, eerr := compilePatterns(fcfg.Excludes)
	if eerr != nil {
		return "", nil, nil, eerr
	}

	info, serr := os.Lstat(fcfg.Path)
	if serr != nil {
		return "", nil, nil, fmt.Errorf("stat source path %s: %w", fcfg.Path, serr)
	}
	// A symlinked root is rejected rather than followed: the walk never
	// descends a root symlink, so following it here would silently
	// produce an empty archive reported as ready.
	if info.Mode()&fs.ModeSymlink != 0 {
		return "", nil, nil, fmt.Errorf("%w: source path %s is a symlink", contract.ErrInvalidConfig, fcfg.Path)
	}
	if !info.IsDir() {
		return "", nil, nil, fmt.Errorf(
			"%w: source path %s is not a directory",
			contract.ErrInvalidConfig,
			fcfg.Path,
		)
	}

	return fcfg.Path, includes, excludes, nil
}

// stream writes the filtered entries to tw in sorted order.
func (s *FileSource) stream(
	ctx context.Context, tw *tar.Writer, root string, entries, includes, excludes []string,
) error {
	for _, rel := range entries {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("run file source: %w", ctxErr)
		}

		full := filepath.Join(root, filepath.FromSlash(rel))

		finfo, lerr := os.Lstat(full)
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

		if werr := writeEntry(tw, root, rel, finfo); werr != nil {
			return werr
		}
	}

	return nil
}

// compilePatterns validates glob patterns and returns them unchanged.
func compilePatterns(patterns []string) ([]string, error) {
	for _, p := range patterns {
		if p == "" {
			return nil, fmt.Errorf("%w: empty pattern", contract.ErrInvalidFilter)
		}
		if _, merr := path.Match(p, ""); merr != nil {
			return nil, fmt.Errorf("%w: pattern %q: %w", contract.ErrInvalidFilter, p, merr)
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

// collectEntries walks root and returns slash-separated relative paths
// in deterministic sorted order. Symlinked dirs are not descended, so
// [filepath.WalkDir] (which never follows symlinks) is sufficient.
func collectEntries(root string) ([]string, error) {
	var rels []string

	walkErr := filepath.WalkDir(root, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return fmt.Errorf("walk %s: %w", p, werr)
		}
		if p == root {
			// The root was validated as a directory in prepare, but a
			// concurrent replacement could swap it before the walk.
			// Fail instead of descending nothing and reporting an
			// empty archive as a successful backup.
			if !d.IsDir() {
				return fmt.Errorf("%w: source root %s is not a directory", contract.ErrInvalidConfig, root)
			}

			return nil
		}

		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return fmt.Errorf("rel %s: %w", p, rerr)
		}

		rels = append(rels, filepath.ToSlash(rel))

		return nil
	})
	if walkErr != nil {
		return nil, fmt.Errorf("collect entries under %s: %w", root, walkErr)
	}

	sort.Strings(rels)

	return rels, nil
}

// writeEntry writes one entry (dir, regular file, or symlink) to tw.
// Other special files (devices, sockets, named pipes) are rejected.
func writeEntry(tw *tar.Writer, root, rel string, finfo fs.FileInfo) error {
	full := filepath.Join(root, filepath.FromSlash(rel))

	hdr, herr := tar.FileInfoHeader(finfo, "")
	if herr != nil {
		return fmt.Errorf("tar header %s: %w", rel, herr)
	}
	hdr.Name = rel
	if finfo.IsDir() {
		hdr.Name = rel + "/"
	}

	if finfo.Mode()&fs.ModeSymlink != 0 {
		target, rerr := os.Readlink(full)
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
		return fmt.Errorf("%w: unsupported file type for %s (mode %s)", contract.ErrInvalidConfig, rel, mode)
	}

	if whErr := tw.WriteHeader(hdr); whErr != nil {
		return fmt.Errorf("write tar header %s: %w", rel, whErr)
	}

	if hdr.Typeflag != tar.TypeReg {
		return nil
	}

	f, oerr := os.Open(filepath.Clean(full))
	if oerr != nil {
		return fmt.Errorf("open %s: %w", rel, oerr)
	}
	defer func() { _ = f.Close() }()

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
	_ contract.Source          = (*FileSource)(nil)
	_ contract.ConfigValidator = (*FileSource)(nil)
)
