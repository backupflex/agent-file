package api

import (
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"
)

// MemoryStore is the W1 in-memory tasks+jobs store. Persistence is t12 (W3).
type MemoryStore struct {
	mu    sync.RWMutex
	tasks map[string]Task
	jobs  map[string]JobRecord
}

// NewMemoryStore returns an empty in-memory store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		mu:    sync.RWMutex{},
		tasks: make(map[string]Task),
		jobs:  make(map[string]JobRecord),
	}
}

func cloneTask(t Task) Task {
	t.Source.Includes = append([]string(nil), t.Source.Includes...)
	t.Source.Excludes = append([]string(nil), t.Source.Excludes...)
	return t
}

// CreateTask inserts t, generating a UUID id when empty. allowIDConflict=false
// semantics: duplicate explicit id returns ErrTaskExists.
func (s *MemoryStore) CreateTask(t Task, allowGenerate bool) (Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t.ID == "" && allowGenerate {
		t.ID = uuid.NewString()
	}
	if _, ok := s.tasks[t.ID]; ok {
		return Task{}, fmt.Errorf("%w: %q", ErrTaskExists, t.ID)
	}
	now := time.Now().UTC()
	t.CreatedAt = now
	t.UpdatedAt = now
	s.tasks[t.ID] = cloneTask(t)
	return cloneTask(t), nil
}

// GetTask returns a copy of the task.
func (s *MemoryStore) GetTask(id string) (Task, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	t, ok := s.tasks[id]
	if !ok {
		return Task{}, fmt.Errorf("%w: %q", ErrTaskNotFound, id)
	}
	return cloneTask(t), nil
}

// ListTasks returns tasks sorted by id (deterministic for tests/UI).
func (s *MemoryStore) ListTasks() []Task {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Task, 0, len(s.tasks))
	for _, t := range s.tasks {
		out = append(out, cloneTask(t))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// UpdateTask replaces source/schedule of an existing task; id in body, if
// present and different, is ignored by the handler (path id wins).
func (s *MemoryStore) UpdateTask(id string, upd Task) (Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.tasks[id]
	if !ok {
		return Task{}, fmt.Errorf("%w: %q", ErrTaskNotFound, id)
	}
	cur.Source = upd.Source
	cur.Schedule = upd.Schedule
	cur.UpdatedAt = time.Now().UTC()
	s.tasks[id] = cloneTask(cur)
	return cloneTask(cur), nil
}

// DeleteTask removes a task. Jobs are retained (history; t12 scope).
func (s *MemoryStore) DeleteTask(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.tasks[id]; !ok {
		return fmt.Errorf("%w: %q", ErrTaskNotFound, id)
	}
	delete(s.tasks, id)
	return nil
}

// CreateJobIfIdle atomically checks-for-no-active-job and inserts j
// under one write lock, so concurrent admissions cannot both win.
// It returns ErrJobRunning wrapping the active job id when the task
// already has a pending/running job.
func (s *MemoryStore) CreateJobIfIdle(j JobRecord) (JobRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, existing := range s.jobs {
		if existing.TaskID == j.TaskID && (existing.Status == StatusPending || existing.Status == StatusRunning) {
			return JobRecord{}, fmt.Errorf("%w: %s", ErrJobRunning, existing.ID)
		}
	}
	s.jobs[j.ID] = j
	return j, nil
}

// UpdateJob replaces a job record (runner lifecycle writes).
func (s *MemoryStore) UpdateJob(j JobRecord) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.jobs[j.ID] = j
}

// GetJob returns a copy of the job.
func (s *MemoryStore) GetJob(id string) (JobRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	j, ok := s.jobs[id]
	if !ok {
		return JobRecord{}, fmt.Errorf("%w: %q", ErrJobNotFound, id)
	}
	if j.FinishedAt != nil {
		fin := *j.FinishedAt
		j.FinishedAt = &fin
	}
	return j, nil
}

// ListJobs returns jobs sorted by started_at then id.
func (s *MemoryStore) ListJobs() []JobRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]JobRecord, 0, len(s.jobs))
	for _, j := range s.jobs {
		if j.FinishedAt != nil {
			fin := *j.FinishedAt
			j.FinishedAt = &fin
		}
		out = append(out, j)
	}
	sort.Slice(out, func(i, j int) bool {
		if leading := out[i].StartedAt.Compare(out[j].StartedAt); leading != 0 {
			return leading < 0
		}
		return out[i].ID < out[j].ID
	})
	return out
}
