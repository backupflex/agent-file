package source

import (
	"encoding/json"
	"time"
)

// Origin is the source-side block of Manifest: the ONLY fields
// a Source owns and fills (manifest_field_ownership, M4). Config is
// the opaque per-type JSON the Source consumed (echoed raw).
type Origin struct {
	Type   string          `json:"type"`
	Config json.RawMessage `json:"config,omitempty"`
}

// Method records the effective pipeline configuration.
type Method struct {
	Compress bool `json:"compress"`
	Encrypt  bool `json:"encrypt"`
}

// Part records one stored multipart part (post-commit facts, core-owned).
type Part struct {
	Number int    `json:"number"`
	Size   int64  `json:"size_bytes"`
	ETag   string `json:"etag,omitempty"`
}

// Object records post-commit storage facts (core-owned).
type Object struct {
	Key          string `json:"key"`
	SizeBytes    int64  `json:"size_bytes"`
	ObjectSHA256 string `json:"object_sha256"`
	Parts        []Part `json:"parts,omitempty"`
}

// Manifest is the backup truth record stored beside each archive.
//
// Field ownership (manifest_field_ownership, M4): Source.Run fills ONLY
// Source (plus SchemaVersion, the constant from this package). Every
// other field is populated by core later - TaskID/JobID/CreatedAt/
// ToolVersion at job start, Method/ContentSHA256/KeyFingerprint while
// streaming, Object after storage Commit, Status after Commit/Abort.
// Zero values for those fields pre-enrichment are expected, not a bug.
type Manifest struct {
	SchemaVersion  int       `json:"schema_version"`
	TaskID         string    `json:"task_id,omitempty"`
	JobID          string    `json:"job_id,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	Source         Origin    `json:"source"`
	ToolVersion    string    `json:"tool_version,omitempty"`
	Method         Method    `json:"method"`
	ContentSHA256  string    `json:"content_sha256,omitempty"`
	Object         Object    `json:"object"`
	Status         string    `json:"status,omitempty"`
	KeyFingerprint string    `json:"key_fingerprint,omitempty"`
}
