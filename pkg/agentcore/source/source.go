// Package source defines the locked agent-core source contract: the
// Source interface, TaskConfig, and Manifest.
//
// The extraction library keeps contracts (plus service, storage, and
// pipeline) in pkg/. Concrete source implementations live with their
// embedding binary: the file source is agent-file-only forever
// (internal/source) and is intentionally not part of this package.
package source

import (
	"context"
	"encoding/json"
	"errors"
	"io"
)

// Sentinel errors for the source package. Wrap with %w at call sites.
var (
	// ErrInvalidConfig indicates a missing or malformed TaskConfig.
	ErrInvalidConfig = errors.New("invalid source config")
	// ErrInvalidFilter indicates an include/exclude pattern that does not compile.
	ErrInvalidFilter = errors.New("invalid filter pattern")
	// ErrUnknownSource indicates a task source type does not match the
	// single Source type the agent is configured with.
	ErrUnknownSource = errors.New("unknown source type")
)

// SchemaVersionV1 is the current manifest schema version.
const SchemaVersionV1 = 1

// TypeFile is the source type emitted by the file Source.
const TypeFile = "file"

// Source is the locked source contract (01-plan.md sec.4.1):
//
//	type Source interface {
//	    Run(ctx context.Context, cfg TaskConfig, w io.Writer) (Result, error)
//	}
//
// A Source writes ONLY bytes to w (the file Source writes a tar stream,
// per decision D-c/C1) and returns source-owned Result metadata only.
// Manifest assembly is the caller's job: the service embeds Result
// into Manifest and fills the remaining fields (see Manifest).
type Source interface {
	// Type returns the source type key used in TaskConfig.
	Type() string
	// Run streams source bytes to w and returns source-owned Result.
	Run(ctx context.Context, cfg TaskConfig, w io.Writer) (Result, error)
}

// ConfigValidator is an OPTIONAL interface a Source may implement to
// validate its opaque config at create/update time (Service hook).
// Sources that do not implement it keep core-only validation.
type ConfigValidator interface {
	// ValidateConfig decodes raw and checks it; wrap sentinel errors.
	ValidateConfig(raw json.RawMessage) error
}
