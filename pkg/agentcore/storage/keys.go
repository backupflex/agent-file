package storage

import (
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/backupflex/agent-file/pkg/agentcore/source"
)

// Pinned archive filenames per method (plan NEW-4 / ND-keypath).
const (
	// ArchiveNone is the W1 raw-tar archive name (method none).
	ArchiveNone = "backup.tar"
	// ArchiveZstd is the zstd archive name (method zstd).
	ArchiveZstd = "backup.tar.zst"
	// ArchiveZstdEnc is the encrypted archive name (method zstd+aesgcm).
	ArchiveZstdEnc = "backup.tar.zst.enc"
	// ManifestName is the manifest filename beside every archive.
	ManifestName = "manifest.json"
)

// timestampLayout is RFC3339-UTC seconds without colons
// (plan assumption, ND-keypath): e.g. 2026-12-22T103045Z.
const timestampLayout = "2006-01-02T150405Z"

// ArchiveNameForMethod returns the pinned archive filename for an
// effective pipeline method (NEW-4). Encrypt implies the zst.enc
// name even without compress set; the pipeline itself (t7) enforces
// compress-before-encrypt ordering.
func ArchiveNameForMethod(m source.Method) string {
	if m.Encrypt {
		return ArchiveZstdEnc
	}
	if m.Compress {
		return ArchiveZstd
	}
	return ArchiveNone
}

// FormatTimestamp renders t as an RFC3339-UTC-seconds timestamp dir
// without colons. Sub-second precision is truncated.
func FormatTimestamp(t time.Time) string {
	return t.UTC().Truncate(time.Second).Format(timestampLayout)
}

// Prefix returns "<task-id>/<timestamp>/" for a job start time.
func Prefix(taskID string, when time.Time) (string, error) {
	if err := validateTaskID(taskID); err != nil {
		return "", err
	}
	return taskID + "/" + FormatTimestamp(when) + "/", nil
}

// ObjectKey builds "<task-id>/<timestamp>/<archive>" (contract 4).
func ObjectKey(taskID string, when time.Time, archive string) (string, error) {
	if err := validateTaskID(taskID); err != nil {
		return "", err
	}
	if err := validateArchiveName(archive); err != nil {
		return "", err
	}
	p, err := Prefix(taskID, when)
	if err != nil {
		return "", err
	}
	return p + archive, nil
}

// ManifestKey derives the manifest key beside an object key:
// "<task-id>/<timestamp>/manifest.json" for archive keys, or the
// manifest in the same directory for any nested key.
func ManifestKey(objectKey string) (string, error) {
	if err := validateObjectKey(objectKey); err != nil {
		return "", err
	}
	dir := path.Dir(objectKey)
	if dir == "." || dir == "/" {
		return "", fmt.Errorf("%w: key %q has no parent directory", ErrInvalidKey, objectKey)
	}
	return dir + "/" + ManifestName, nil
}

func validateTaskID(taskID string) error {
	if taskID == "" {
		return fmt.Errorf("%w: task id is empty", ErrInvalidKey)
	}
	if strings.ContainsAny(taskID, "/\\ \t") || taskID == "." || taskID == ".." {
		return fmt.Errorf("%w: task id %q must be a single path segment", ErrInvalidKey, taskID)
	}
	return nil
}

func validateArchiveName(archive string) error {
	switch archive {
	case ArchiveNone, ArchiveZstd, ArchiveZstdEnc:
		return nil
	default:
		return fmt.Errorf("%w: archive name %q is not a pinned name", ErrInvalidKey, archive)
	}
}

func validateObjectKey(key string) error {
	if key == "" {
		return fmt.Errorf("%w: key is empty", ErrInvalidKey)
	}
	if strings.HasPrefix(key, "/") || strings.Contains(key, "//") {
		return fmt.Errorf("%w: key %q is malformed", ErrInvalidKey, key)
	}
	// Reject traversal segments only: "a..b" is a valid single segment,
	// while "." / ".." as whole segments escape the prefix.
	for seg := range strings.SplitSeq(key, "/") {
		if seg == "." || seg == ".." {
			return fmt.Errorf("%w: key %q is malformed", ErrInvalidKey, key)
		}
	}
	return nil
}
