package storage

import "errors"

// Sentinel errors for the storage package. Wrap with %w at call sites.
// Names are stable (renames forbidden).
var (
	// ErrInvalidConfig indicates a missing or malformed storage Config.
	ErrInvalidConfig = errors.New("invalid storage config")
	// ErrInvalidKey indicates a malformed object key or key-build input.
	ErrInvalidKey = errors.New("invalid object key")
	// ErrObjectExists indicates the target key already exists (ND-keypath
	// same-second collision: job fails fast, no silent overwrite).
	ErrObjectExists = errors.New("object already exists")
	// ErrPutObject indicates the underlying object upload failed.
	ErrPutObject = errors.New("put object failed")
	// ErrWriteManifest indicates the underlying manifest write failed.
	ErrWriteManifest = errors.New("write manifest failed")
)
