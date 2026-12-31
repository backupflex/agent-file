package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/backupflex/agent-file/pkg/agentcore/source"
	"github.com/backupflex/agent-file/pkg/agentcore/storage"
)

// Service is the business-logic surface handlers depend on
// (directive 8). Handlers reference only this interface plus DTOs;
// the source, storage.Store, the in-memory store, and the runner are
// service-internal implementation details.
type Service interface {
	CreateTask(t Task) (Task, error)
	GetTask(id string) (Task, error)
	ListTasks() []Task
	UpdateTask(id string, upd Task) (Task, error)
	DeleteTask(id string) error
	StartRun(task Task) (JobRecord, error)
	GetJob(id string) (JobRecord, error)
	ListJobs() []JobRecord
	// Wait blocks until in-flight runs finish (tests/shutdown helper).
	Wait()
}

type service struct {
	src         source.Source
	store       storage.Store
	mem         *MemoryStore
	logger      *zap.Logger
	toolVersion string
	now         func() time.Time
	wg          sync.WaitGroup
}

var _ Service = (*service)(nil)

// NewService builds the task/job service over plain dependencies.
// cfg.ToolVersion is recorded in the manifest.
func NewService(
	src source.Source,
	st storage.Store,
	mem *MemoryStore,
	logger *zap.Logger,
	cfg Config,
) Service {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &service{
		src: src, store: st, mem: mem, logger: logger,
		toolVersion: cfg.ToolVersion, now: func() time.Time { return time.Now().UTC() },
		wg: sync.WaitGroup{},
	}
}

// validateSourceType is the service-side source-type + per-type
// config check: mismatched source types are rejected here
// (ErrInvalidTask), never in Validate() (directive 7 boundary).
// When the single source implements source.ConfigValidator, its
// ValidateConfig runs on the opaque config and failures wrap in
// ErrInvalidTask.
func (s *service) validateSourceType(t Task) error {
	if t.Source.Type != s.src.Type() {
		return fmt.Errorf("%w: %w", ErrInvalidTask, source.ErrUnknownSource)
	}
	if v, ok := s.src.(source.ConfigValidator); ok {
		if verr := v.ValidateConfig(t.Source.Config); verr != nil {
			return fmt.Errorf("%w: %w", ErrInvalidTask, verr)
		}
	}
	return nil
}

// CreateTask validates t, checks the source type against the
// single source, and stores it (generating an id when empty).
func (s *service) CreateTask(t Task) (Task, error) {
	if err := t.Validate(); err != nil {
		return Task{}, err
	}
	if err := s.validateSourceType(t); err != nil {
		return Task{}, err
	}
	return s.mem.CreateTask(t, true)
}

// GetTask returns one task by id.
func (s *service) GetTask(id string) (Task, error) {
	return s.mem.GetTask(id)
}

// ListTasks returns all tasks sorted by id.
func (s *service) ListTasks() []Task {
	return s.mem.ListTasks()
}

// UpdateTask replaces source/schedule of an existing task. The id
// argument wins over any id in upd.
func (s *service) UpdateTask(id string, upd Task) (Task, error) {
	if _, err := s.mem.GetTask(id); err != nil {
		return Task{}, err
	}
	upd.ID = id
	if err := upd.Validate(); err != nil {
		return Task{}, err
	}
	if err := s.validateSourceType(upd); err != nil {
		return Task{}, err
	}
	return s.mem.UpdateTask(id, upd)
}

// DeleteTask removes a task definition. Job history is retained.
func (s *service) DeleteTask(id string) error {
	return s.mem.DeleteTask(id)
}

// StartRun creates a pending job, enforces ND-overlap atomically
// (ErrJobRunning wrapping the running job id), and launches the
// async run goroutine. The goroutine uses a [context.Background]
// derived ctx so a disconnecting HTTP client cannot cancel a backup
// mid-flight; fx shutdown is out of W1 scope.
func (s *service) StartRun(task Task) (JobRecord, error) {
	now := s.now()
	job := JobRecord{
		ID: uuid.NewString(), TaskID: task.ID, Trigger: TriggerManual,
		Status: StatusPending, StartedAt: now, FinishedAt: nil, SizeBytes: 0,
		ContentSHA256: "", ObjectSHA256: "", SHA256: "", Error: "",
	}
	// Atomic admission: check + insert under one store lock so two
	// concurrent runs for the same task cannot both be accepted (F3).
	job, err := s.mem.CreateJobIfIdle(job)
	if err != nil {
		return JobRecord{}, err
	}
	s.wg.Go(func() {
		s.execute(context.Background(), task, job)
	})
	return job, nil
}

// Wait blocks until in-flight runs finish (tests/shutdown helper).
func (s *service) Wait() { s.wg.Wait() }

// GetJob returns one job by id.
func (s *service) GetJob(id string) (JobRecord, error) {
	return s.mem.GetJob(id)
}

// ListJobs returns all jobs sorted by started_at then id.
func (s *service) ListJobs() []JobRecord {
	return s.mem.ListJobs()
}

// execute runs one job end-to-end. State transitions:
// pending -> running -> ready | failed. No manifest on failed PUT/source;
// manifest-after-PUT failure also marks the job failed (object exists but
// the truth record does not - surfaced honestly via Error).
func (s *service) execute(ctx context.Context, task Task, job JobRecord) {
	fail := func(err error) {
		fin := s.now()
		job.Status = StatusFailed
		job.Error = err.Error()
		job.FinishedAt = &fin
		s.mem.UpdateJob(job)
		s.logger.Error("job failed", zap.String("job_id", job.ID), zap.String("task_id", task.ID), zap.Error(err))
	}
	job.Status = StatusRunning
	s.mem.UpdateJob(job)

	if task.Source.Type != s.src.Type() {
		fail(fmt.Errorf("%w: %q", source.ErrUnknownSource, task.Source.Type))
		return
	}
	src := s.src
	method := source.Method{Compress: false, Encrypt: false}
	key, kerr := storage.ObjectKey(task.ID, job.StartedAt, storage.ArchiveNameForMethod(method))
	if kerr != nil {
		fail(kerr)
		return
	}
	meta, res, contentSHA, serr := s.streamToStore(ctx, src, task, key)
	if serr != nil {
		fail(serr)
		return
	}
	m := enrichManifest(res, task, job, s.toolVersion, method, meta, contentSHA)
	if werr := s.store.WriteManifest(ctx, key, m); werr != nil {
		fail(werr)
		return
	}
	fin := s.now()
	job.Status = StatusReady
	job.FinishedAt = &fin
	job.SizeBytes = meta.SizeBytes
	job.ContentSHA256 = contentSHA
	job.ObjectSHA256 = meta.ObjectSHA256
	job.SHA256 = meta.ObjectSHA256
	s.mem.UpdateJob(job)
	s.logger.Info("job ready", zap.String("job_id", job.ID), zap.String("task_id", task.ID),
		zap.Int64("size_bytes", meta.SizeBytes))
}

func enrichManifest(
	res source.Result, task Task, job JobRecord, toolVersion string,
	method source.Method, meta storage.ObjectMeta, contentSHA string,
) source.Manifest {
	m := source.Manifest{
		SchemaVersion:  0,
		TaskID:         "",
		JobID:          "",
		CreatedAt:      time.Time{},
		Source:         res.Source,
		ToolVersion:    "",
		Method:         source.Method{Compress: false, Encrypt: false},
		ContentSHA256:  "",
		Object:         source.Object{Key: "", SizeBytes: 0, ObjectSHA256: "", Parts: nil},
		Status:         "",
		KeyFingerprint: "",
	}
	m.SchemaVersion = source.SchemaVersionV1
	m.TaskID = task.ID
	m.JobID = job.ID
	m.CreatedAt = job.StartedAt
	m.ToolVersion = toolVersion
	m.Method = method
	m.ContentSHA256 = contentSHA
	m.Object = source.Object{Key: meta.Key, SizeBytes: meta.SizeBytes, ObjectSHA256: meta.ObjectSHA256, Parts: nil}
	m.Status = StatusReady
	return m
}

type srcResult struct {
	result source.Result
	err    error
}

func (s *service) streamToStore(
	ctx context.Context, src source.Source, task Task, key string,
) (storage.ObjectMeta, source.Result, string, error) {
	// Source.Run needs a stream target. Storage PutObject consumes a reader,
	// so spool via io.Pipe: source goroutine writes tar, tee hashes content,
	// PutObject reads. Content sha = tar stream digest (pre-anything, W1 raw).
	pr, pw := io.Pipe()
	hash := sha256.New()
	tee := &hashWriter{w: pw, h: hash}
	srcDone := make(chan srcResult, 1)
	go func() {
		result, serr := src.Run(ctx, task.TaskConfig(), tee)
		_ = pw.CloseWithError(serr)
		srcDone <- srcResult{result: result, err: serr}
	}()
	meta, perr := s.store.PutObject(ctx, key, pr, storage.PutOptions{AllowOverwrite: false})
	if perr != nil {
		// F1 (preserve exactly): release the producer blocked writing
		// to the pipe BEFORE waiting for it; otherwise both sides
		// deadlock and the job stays running forever. Close plainly:
		// CloseWithError(perr) would deliver perr itself to the blocked
		// writer, hiding the io.ErrClosedPipe artifact the attribution
		// branch below detects.
		_ = pr.Close()
	}
	sr := <-srcDone
	_ = pr.Close()
	// F2: attribute the SOURCE error when one exists. The store
	// surfaces pipe read failures wrapped as put errors (e.g.
	// "put object: ... stat source path ..."), so a put error that
	// wraps the source error must not win. The one exception is a
	// pipe-close artifact: the source died only because a genuine
	// put refusal (non-draining store, same-second ErrObjectExists
	// before any read) closed the reader - then the put error is
	// the real cause and the artifact (io.ErrClosedPipe) is noise.
	if sr.err != nil {
		if errors.Is(sr.err, io.ErrClosedPipe) && perr != nil && !errors.Is(perr, sr.err) {
			return storage.ObjectMeta{Key: "", SizeBytes: 0, ObjectSHA256: ""}, source.Result{}, "",
				fmt.Errorf("put object: %w", perr)
		}
		return storage.ObjectMeta{Key: "", SizeBytes: 0, ObjectSHA256: ""}, source.Result{}, "",
			fmt.Errorf("run source: %w", sr.err)
	}
	if perr != nil {
		return storage.ObjectMeta{Key: "", SizeBytes: 0, ObjectSHA256: ""}, source.Result{}, "",
			fmt.Errorf("put object: %w", perr)
	}
	return meta, sr.result, hex.EncodeToString(hash.Sum(nil)), nil
}

// hashWriter tees writes to pw and the hash (content_sha scope).
type hashWriter struct {
	w io.Writer
	h interface{ Write([]byte) (int, error) }
}

func (hw *hashWriter) Write(p []byte) (int, error) {
	n, herr := hw.h.Write(p)
	if herr != nil {
		return n, fmt.Errorf("hash stream: %w", herr)
	}
	written, werr := hw.w.Write(p[:n])
	if werr != nil {
		return written, fmt.Errorf("write stream: %w", werr)
	}
	return written, nil
}
