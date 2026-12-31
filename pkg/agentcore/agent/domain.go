// Package agent implements the Wave 1 backup business logic: tasks
// CRUD in memory (persistence is t12/W3), async manual run, and job
// listing with the ND-crypto sha mapping (API sha256 = object_sha256).
// Raw tar only in W1: method none, archive backup.tar; zstd/AES/multipart
// belong to Wave 2 tasks. The wire layer lives in pkg/agentcore/api.
package agent

import (
	"fmt"
	"strings"
	"time"

	"github.com/backupflex/agent-file/pkg/agentcore/source"
)

// Job statuses (plan t5 / task_definition).
const (
	StatusPending = "pending"
	StatusRunning = "running"
	StatusReady   = "ready"
	StatusFailed  = "failed"
	StatusSkipped = "skipped"
)

// TriggerManual is the only W1 trigger; cron is t11.
const TriggerManual = "manual"

// Task is the backup task record. Source is the opaque per-type block
// {type, config} (C8-source); config JSON is impl-defined.
type Task struct {
	ID        string
	Source    source.SourceConfig
	Schedule  string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// TaskConfig converts the task to the t3 Source.Run input.
func (t Task) TaskConfig() source.TaskConfig {
	return source.TaskConfig{ID: t.ID, Source: t.Source, Schedule: t.Schedule}
}

// Validate checks the task payload rules shared by create and update:
// core source checks (type + opaque config presence/valid JSON) plus,
// when an id is present, the single path-segment rule. Per-type
// config validity and unknown types are NOT rejected here; those are
// Service/registry checks (ConfigValidator hook).
func (t Task) Validate() error {
	if err := t.Source.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidTask, err)
	}
	if t.ID != "" {
		if err := validateTaskID(t.ID); err != nil {
			return err
		}
	}
	return nil
}

// JobRecord is the backup job record (plan JobRecord shape + singular Sha256).
type JobRecord struct {
	ID            string
	TaskID        string
	Trigger       string
	Status        string
	StartedAt     time.Time
	FinishedAt    *time.Time
	SizeBytes     int64
	ContentSHA256 string
	ObjectSHA256  string
	SHA256        string
	Error         string
}

func validateTaskID(id string) error {
	if id == "" || strings.ContainsAny(id, "/\\ \t") || id == "." || id == ".." {
		return fmt.Errorf("%w: task id %q must be a single path segment", ErrInvalidTask, id)
	}
	return nil
}
