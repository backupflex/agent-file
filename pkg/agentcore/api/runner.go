package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/backupflex/agent-file/pkg/agentcore/source"
	"github.com/backupflex/agent-file/pkg/agentcore/storage"
)

// Runner executes manual runs: source tar stream -> storage PutObject ->
// enriched WriteManifest. W1 only: method none (no pipeline stages, t7+).
type Runner struct {
	registry    *source.Registry
	store       storage.Store
	mem         *MemoryStore
	logger      *zap.Logger
	toolVersion string
	now         func() time.Time
	wg          sync.WaitGroup
}

// NewRunner builds a Runner. toolVersion is recorded in the manifest.
func NewRunner(
	registry *source.Registry,
	st storage.Store,
	mem *MemoryStore,
	logger *zap.Logger,
	toolVersion string,
) *Runner {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &Runner{
		registry: registry, store: st, mem: mem, logger: logger,
		toolVersion: toolVersion, now: func() time.Time { return time.Now().UTC() },
		wg: sync.WaitGroup{},
	}
}

// StartRun creates a pending job, enforces ND-overlap (409 via ErrJobRunning
// wrapping the running job id), and launches the async goroutine.
// The goroutine uses a [context.Background] derived ctx so a disconnecting
// HTTP client cannot cancel a backup mid-flight; fx shutdown is out of W1 scope.
func (r *Runner) StartRun(task Task) (JobRecord, error) {
	now := r.now()
	job := JobRecord{
		ID: uuid.NewString(), TaskID: task.ID, Trigger: TriggerManual,
		Status: StatusPending, StartedAt: now, FinishedAt: nil, SizeBytes: 0,
		ContentSHA256: "", ObjectSHA256: "", SHA256: "", Error: "",
	}
	// Atomic admission: check + insert under one store lock so two
	// concurrent runs for the same task cannot both be accepted.
	job, err := r.mem.CreateJobIfIdle(job)
	if err != nil {
		return JobRecord{}, err
	}
	r.wg.Go(func() {
		r.execute(context.Background(), task, job)
	})
	return job, nil
}

// Wait blocks until in-flight runs finish (tests/shutdown helper).
func (r *Runner) Wait() { r.wg.Wait() }

// execute runs one job end-to-end. State transitions:
// pending -> running -> ready | failed. No manifest on failed PUT/source;
// manifest-after-PUT failure also marks the job failed (object exists but
// the truth record does not - surfaced honestly via Error).
func (r *Runner) execute(ctx context.Context, task Task, job JobRecord) {
	fail := func(err error) {
		fin := r.now()
		job.Status = StatusFailed
		job.Error = err.Error()
		job.FinishedAt = &fin
		r.mem.UpdateJob(job)
		r.logger.Error("job failed", zap.String("job_id", job.ID), zap.String("task_id", task.ID), zap.Error(err))
	}
	job.Status = StatusRunning
	r.mem.UpdateJob(job)

	src, err := r.registry.Get(task.Source.Type)
	if err != nil {
		fail(err)
		return
	}
	method := source.Method{Compress: false, Encrypt: false}
	key, kerr := storage.ObjectKey(task.ID, job.StartedAt, storage.ArchiveNameForMethod(method))
	if kerr != nil {
		fail(kerr)
		return
	}
	meta, srcManifest, contentSHA, serr := r.streamToStore(ctx, src, task, key)
	if serr != nil {
		fail(serr)
		return
	}
	m := enrichManifest(srcManifest, task, job, r.toolVersion, method, meta, contentSHA)
	if werr := r.store.WriteManifest(ctx, key, m); werr != nil {
		fail(werr)
		return
	}
	fin := r.now()
	job.Status = StatusReady
	job.FinishedAt = &fin
	job.SizeBytes = meta.SizeBytes
	job.ContentSHA256 = contentSHA
	job.ObjectSHA256 = meta.ObjectSHA256
	job.SHA256 = meta.ObjectSHA256
	r.mem.UpdateJob(job)
	r.logger.Info("job ready", zap.String("job_id", job.ID), zap.String("task_id", task.ID),
		zap.Int64("size_bytes", meta.SizeBytes))
}

func enrichManifest(
	srcManifest source.Manifest, task Task, job JobRecord, toolVersion string,
	method source.Method, meta storage.ObjectMeta, contentSHA string,
) source.Manifest {
	m := srcManifest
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
	manifest source.Manifest
	err      error
}

func (r *Runner) streamToStore(
	ctx context.Context, src source.Source, task Task, key string,
) (storage.ObjectMeta, source.Manifest, string, error) {
	// Source.Run needs a stream target. Storage PutObject consumes a reader,
	// so spool via io.Pipe: source goroutine writes tar, tee hashes content,
	// PutObject reads. Content sha = tar stream digest (pre-anything, W1 raw).
	pr, pw := io.Pipe()
	hash := sha256.New()
	tee := &hashWriter{w: pw, h: hash}
	srcDone := make(chan srcResult, 1)
	go func() {
		manifest, serr := src.Run(ctx, task.TaskConfig(), tee)
		_ = pw.CloseWithError(serr)
		srcDone <- srcResult{manifest: manifest, err: serr}
	}()
	meta, perr := r.store.PutObject(ctx, key, pr, storage.PutOptions{AllowOverwrite: false})
	if perr != nil {
		// Release the producer blocked writing to the pipe before
		// waiting for it; otherwise both sides deadlock and the job
		// stays running forever instead of reaching failed.
		_ = pr.CloseWithError(perr)
	}
	sr := <-srcDone
	_ = pr.Close()
	if perr != nil {
		return storage.ObjectMeta{Key: "", SizeBytes: 0, ObjectSHA256: ""}, source.Manifest{}, "",
			fmt.Errorf("put object: %w", perr)
	}
	if sr.err != nil {
		return storage.ObjectMeta{Key: "", SizeBytes: 0, ObjectSHA256: ""}, source.Manifest{}, "",
			fmt.Errorf("run source: %w", sr.err)
	}
	return meta, sr.manifest, hex.EncodeToString(hash.Sum(nil)), nil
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
