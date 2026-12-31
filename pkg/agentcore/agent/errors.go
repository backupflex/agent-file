package agent

import "errors"

// Sentinel errors. Wrap with %w at call sites. Names are a frozen
// API surface (t5 tests + t6 freeze); do not rename.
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
)
