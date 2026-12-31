package source

import (
	"encoding/json"
	"fmt"
)

// SourceConfig is the per-type opaque source block of a TaskConfig:
// the core knows ONLY the type key and the raw config bytes. Config
// is impl-defined JSON (re-frozen at C8-source; the file impl in
// internal/source is the reference), decoded and validated by the
// Source implementation for Type. Core never interprets Config.
//
//nolint:revive // stutter exempt: dictated contract name (C8-source SourceConfig)
type SourceConfig struct {
	Type   string          `json:"type"`
	Config json.RawMessage `json:"config,omitempty" swaggertype:"object"`
}

// Validate checks type presence and that Config is present and valid
// JSON (determinate C8-source rule: config is required bytes for any
// create/run; core cannot know per-type semantics beyond that).
// Unknown source types are deliberately NOT rejected here: existence
// is a registry/run-time check (Service), not config validation. The
// impl's Validate (ConfigValidator) decides field-level validity.
func (c SourceConfig) Validate() error {
	if c.Type == "" {
		return fmt.Errorf("%w: source type is empty", ErrInvalidConfig)
	}
	if len(c.Config) == 0 {
		return fmt.Errorf("%w: source config is missing", ErrInvalidConfig)
	}
	if !json.Valid(c.Config) {
		return fmt.Errorf("%w: source config is not valid JSON", ErrInvalidConfig)
	}
	return nil
}

// TaskConfig is the per-task source configuration handed to Source.Run.
//
// Schedule is the optional cron expression. Persistence and firing of
// schedules belong to later tasks; here it is just carried config.
type TaskConfig struct {
	ID       string       `json:"id"`
	Source   SourceConfig `json:"source"`
	Schedule string       `json:"schedule,omitempty"`
}

// Validate delegates to the embedded SourceConfig validation. The
// id rule (single path segment) is the api layer's concern when a
// task id is present; TaskConfig itself carries it unchanged.
func (tc TaskConfig) Validate() error {
	return tc.Source.Validate()
}
