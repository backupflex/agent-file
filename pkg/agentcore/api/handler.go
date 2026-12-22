package api

import (
	"errors"
	"time"

	"github.com/go-core-fx/fiberfx/handler"
	validationmw "github.com/go-core-fx/fiberfx/validation"
	"github.com/go-playground/validator/v10"
	"github.com/gofiber/fiber/v3"
	"go.uber.org/zap"

	"github.com/backupflex/agent-file/pkg/agentcore/source"
)

// Handler is the REST handler for tasks/jobs (contract 5).
type Handler struct {
	handler.Base

	mem      *MemoryStore
	runner   *Runner
	registry *source.Registry
	logger   *zap.Logger
}

// compile-time assertion.
var _ handler.Handler = (*Handler)(nil)

// NewHandler builds the handler (fx provider; also used by tests directly).
func NewHandler(
	mem *MemoryStore,
	runner *Runner,
	registry *source.Registry,
	vd *validator.Validate,
	loggers ...*zap.Logger,
) *Handler {
	lg := zap.NewNop()
	if len(loggers) > 0 && loggers[0] != nil {
		lg = loggers[0]
	}
	if vd == nil {
		vd = validator.New()
	}
	return &Handler{
		Base: handler.Base{Validator: vd},
		mem:  mem, runner: runner, registry: registry, logger: lg,
	}
}

// Register mounts contract-5 routes on the v1 group (/api/v1 already applied).
func (h *Handler) Register(r fiber.Router) {
	g := r.Group("/tasks")
	g.Post("/", h.createTask)
	g.Get("/", h.listTasks)
	g.Get("/:id", h.getTask)
	g.Put("/:id", h.updateTask)
	g.Delete("/:id", h.deleteTask)
	g.Post("/:id/run", h.runTask)

	j := r.Group("/jobs")
	j.Get("/", h.listJobs)
	j.Get("/:id", h.getJob)
}

// --- DTOs (unknown JSON fields ignored; G1 payloads accepted as-is) ---

type taskRequest struct {
	ID       string        `json:"id"`
	Source   source.Config `json:"source"`
	Schedule string        `json:"schedule,omitempty"`
}

func (req taskRequest) toTask() Task {
	return Task{ID: req.ID, Source: req.Source, Schedule: req.Schedule, CreatedAt: time.Time{}, UpdatedAt: time.Time{}}
}

type runResponse struct {
	JobID   string `json:"job_id"`
	TaskID  string `json:"task_id"`
	Status  string `json:"status"`
	Trigger string `json:"trigger"`
}

func fiberErr(code int, msg string) error {
	return fiber.NewError(code, msg)
}

func (h *Handler) createTask(c fiber.Ctx) error {
	var req taskRequest
	if err := c.Bind().Body(&req); err != nil {
		return fiberErr(fiber.StatusBadRequest, "failed to parse body: "+err.Error())
	}
	t := req.toTask()
	if err := validateTask(t, h.registry); err != nil {
		return fiberErr(fiber.StatusBadRequest, err.Error())
	}
	created, err := h.mem.CreateTask(t, true)
	if err != nil {
		if errors.Is(err, ErrTaskExists) {
			return fiberErr(fiber.StatusConflict, err.Error())
		}
		return fiberErr(fiber.StatusBadRequest, err.Error())
	}
	return c.Status(fiber.StatusCreated).JSON(created)
}

func (h *Handler) listTasks(c fiber.Ctx) error {
	tasks := h.mem.ListTasks()
	if tasks == nil {
		tasks = []Task{}
	}
	return c.JSON(tasks)
}

func (h *Handler) getTask(c fiber.Ctx) error {
	t, err := h.mem.GetTask(c.Params("id"))
	if err != nil {
		return fiberErr(fiber.StatusNotFound, err.Error())
	}
	return c.JSON(t)
}

func (h *Handler) updateTask(c fiber.Ctx) error {
	id := c.Params("id")
	if _, err := h.mem.GetTask(id); err != nil {
		return fiberErr(fiber.StatusNotFound, err.Error())
	}
	var req taskRequest
	if err := c.Bind().Body(&req); err != nil {
		return fiberErr(fiber.StatusBadRequest, "failed to parse body: "+err.Error())
	}
	upd := req.toTask()
	upd.ID = id
	if err := validateTask(upd, h.registry); err != nil {
		return fiberErr(fiber.StatusBadRequest, err.Error())
	}
	updated, err := h.mem.UpdateTask(id, upd)
	if err != nil {
		if errors.Is(err, ErrTaskNotFound) {
			return fiberErr(fiber.StatusNotFound, err.Error())
		}
		return fiberErr(fiber.StatusBadRequest, err.Error())
	}
	return c.JSON(updated)
}

func (h *Handler) deleteTask(c fiber.Ctx) error {
	if err := h.mem.DeleteTask(c.Params("id")); err != nil {
		return fiberErr(fiber.StatusNotFound, err.Error())
	}
	return c.SendStatus(fiber.StatusNoContent)
}

func (h *Handler) runTask(c fiber.Ctx) error {
	task, err := h.mem.GetTask(c.Params("id"))
	if err != nil {
		return fiberErr(fiber.StatusNotFound, err.Error())
	}
	job, err := h.runner.StartRun(task)
	if err != nil {
		if errors.Is(err, ErrJobRunning) {
			return fiberErr(fiber.StatusConflict, err.Error())
		}
		return fiberErr(fiber.StatusInternalServerError, err.Error())
	}
	return c.Status(fiber.StatusAccepted).JSON(runResponse{
		JobID: job.ID, TaskID: job.TaskID, Status: job.Status, Trigger: job.Trigger,
	})
}

func (h *Handler) listJobs(c fiber.Ctx) error {
	jobs := h.mem.ListJobs()
	if jobs == nil {
		jobs = []JobRecord{}
	}
	return c.JSON(jobs)
}

func (h *Handler) getJob(c fiber.Ctx) error {
	j, err := h.mem.GetJob(c.Params("id"))
	if err != nil {
		return fiberErr(fiber.StatusNotFound, err.Error())
	}
	return c.JSON(j)
}

// Ensure validation middleware import stays (server group applies it globally;
// handler itself does manual sentinel validation for stable 400 codes).
var _ = validationmw.Middleware
