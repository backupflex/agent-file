// Package storage provides the object-storage contract for backup
// archives: a single-PUT upload plus a manifest write beside the
// archive object (plan t4, ND-store, ND-keypath).
// The storage backend is S3-only by design (s3:// URL grammar, minio
// effective ClientOptions pinned in s3.go) for the extracted library;
// other backends are not planned (C8-source T3).
//
// W1 shape: PutObject is a direct single-PUT S3 implementation. In t8
// PutObject is RETAINED as a thin adapter over OpenObject multipart
// (OpenObject + [io.Copy] + Commit, contract B2) so t5 callers keep
// compiling; this package deliberately does NOT implement
// OpenObject/GetObject multipart or read methods here.
package storage

import (
	"context"
	"io"

	"github.com/backupflex/agent-file/pkg/agentcore/source"
)

// Store is the t4->t5 storage contract (plan contracts t4->t5).
//
// PutObject uploads r as a single PUT under key and returns the
// post-commit facts (key, size, sha256 of the stored bytes).
// WriteManifest writes manifest.json beside the object at key; it
// must be called only after a successful PutObject (core enriches
// Manifest - method/object/status - before calling it; see
// manifest_field_ownership). WriteManifest itself only marshals the
// enriched Manifest it is given.
//
// Manifest is reused from pkg/agentcore/source (t3); storage does not
// redefine it. source.Manifest.Object.Parts is core-owned post-commit
// facts and is left untouched here (W1 single-PUT writes no parts).
type Store interface {
	PutObject(ctx context.Context, key string, r io.Reader, meta PutOptions) (ObjectMeta, error)
	WriteManifest(ctx context.Context, key string, m source.Manifest) error
}

// PutOptions carries per-call upload options.
type PutOptions struct {
	// AllowOverwrite disables the ND-keypath fail-fast collision check.
	// Default false: an existing key returns ErrObjectExists.
	AllowOverwrite bool
}

// ObjectMeta records post-commit storage facts for one stored object.
type ObjectMeta struct {
	Key          string `json:"key"`
	SizeBytes    int64  `json:"size_bytes"`
	ObjectSHA256 string `json:"object_sha256"`
}
