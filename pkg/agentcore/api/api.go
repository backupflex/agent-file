// Package api implements the Wave 1 REST surface (plan contract 5):
// tasks CRUD in memory (persistence is t12/W3), async manual run, and
// job listing with the ND-crypto sha mapping (API sha256 = object_sha256).
// Raw tar only in W1: method none, archive backup.tar; zstd/AES/multipart
// belong to Wave 2 tasks.
package api

import (
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/backupflex/agent-file/pkg/agentcore/source"
)

// Sentinel errors. Wrap with %w at call sites.
var (
	// ErrInvalidTask indicates a missing/malformed task payload.
	ErrInvalidTask = errors.New("invalid task")
	// ErrTaskExists indicates a task id already in use.
	ErrTaskExists = errors.New("task already exists")
	// ErrTaskNotFound indicates an unknown task id.
	ErrTaskNotFound = errors.New("task not found")
	// ErrJobNotFound indicates an unknown job id.
	ErrJobNotFound = errors.New("job not found")
	// ErrJobRunning indicates a job is already running for the task (ND-overlap).
	ErrJobRunning = errors.New("job already running for task")
	// ErrNonLoopbackBind indicates a non-loopback bind without the escape hatch.
	ErrNonLoopbackBind = errors.New("non-loopback bind refused")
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

// Task is the API task record. Source reuses the t3 flattened JSON shape
// (type/path/includes/excludes) so G1 payloads are accepted as-is.
type Task struct {
	ID        string        `json:"id"`
	Source    source.Config `json:"source"`
	Schedule  string        `json:"schedule,omitempty"`
	CreatedAt time.Time     `json:"created_at"`
	UpdatedAt time.Time     `json:"updated_at"`
}

// TaskConfig converts the task to the t3 Source.Run input.
func (t Task) TaskConfig() source.TaskConfig {
	return source.TaskConfig{ID: t.ID, Source: t.Source, Schedule: t.Schedule}
}

// JobRecord is the API job record (plan JobRecord shape + singular Sha256).
type JobRecord struct {
	ID            string     `json:"id"`
	TaskID        string     `json:"task_id"`
	Trigger       string     `json:"trigger"`
	Status        string     `json:"status"`
	StartedAt     time.Time  `json:"started_at"`
	FinishedAt    *time.Time `json:"finished_at,omitempty"`
	SizeBytes     int64      `json:"size_bytes"`
	ContentSHA256 string     `json:"content_sha256,omitempty"`
	ObjectSHA256  string     `json:"object_sha256,omitempty"`
	SHA256        string     `json:"sha256,omitempty"`
	Error         string     `json:"error,omitempty"`
}

// validateTask checks id/source rules shared by create and update.
func validateTask(t Task, registry *source.Registry) error {
	if t.Source.Type == "" {
		return fmt.Errorf("%w: source type is empty", ErrInvalidTask)
	}
	if registry != nil {
		if _, err := registry.Get(t.Source.Type); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidTask, err)
		}
	}
	if t.Source.Path == "" {
		return fmt.Errorf("%w: source path is empty", ErrInvalidTask)
	}
	if t.ID != "" {
		if err := validateTaskID(t.ID); err != nil {
			return err
		}
	}
	return nil
}

func validateTaskID(id string) error {
	if id == "" || strings.ContainsAny(id, "/\\ \t") || id == "." || id == ".." {
		return fmt.Errorf("%w: task id %q must be a single path segment", ErrInvalidTask, id)
	}
	return nil
}

// CheckBind enforces ND-rest R1: the listen address host must be
// loopback unless allowRemote (ALLOW_REMOTE_BIND=true) is set.
// A bare ":port" binds all interfaces and is refused. Empty host in
// "host:port" form is likewise refused; empty addr is refused.
func CheckBind(addr string, allowRemote bool) error {
	if allowRemote {
		return nil
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		// Maybe a bare host without port; treat whole string as host.
		host = addr
	}
	if host == "" {
		return fmt.Errorf("%w: %q binds all interfaces", ErrNonLoopbackBind, addr)
	}
	if host == "localhost" {
		return nil
	}
	ip := net.ParseIP(host)
	if ip != nil && ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("%w: %q (set ALLOW_REMOTE_BIND=true to override)", ErrNonLoopbackBind, addr)
}

// EnvAllowRemoteBind is the env escape hatch name for ND-rest R1.
// Kept as a helper so wiring and tests share one definition; callers pass
// the [os.Getenv] result semantics via ParseAllowRemoteBind.
const EnvAllowRemoteBind = "ALLOW_REMOTE_BIND"

// ParseAllowRemoteBind parses the ALLOW_REMOTE_BIND value (only "true" opts out).
func ParseAllowRemoteBind(v string) bool {
	return strings.EqualFold(strings.TrimSpace(v), "true")
}
