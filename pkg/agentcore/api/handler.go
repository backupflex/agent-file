package api

import (
	"errors"

	"github.com/backupflex/agent-file/pkg/agentcore/agent"
	"github.com/go-core-fx/fiberfx/handler"
	"github.com/go-playground/validator/v10"
	"github.com/gofiber/fiber/v3"
	"go.uber.org/zap"
)

// taskService is the consumer subset tasksHandler needs from
// agent.Service; jobService likewise for jobsHandler. The factory
// takes the full agent.Service and assignment into the subset fields
// is compile-time checked.
type taskService interface {
	CreateTask(t agent.Task) (agent.Task, error)
	GetTask(id string) (agent.Task, error)
	ListTasks() []agent.Task
	UpdateTask(id string, upd agent.Task) (agent.Task, error)
	DeleteTask(id string) error
	StartRun(task agent.Task) (agent.JobRecord, error)
}

type jobService interface {
	ListJobs() []agent.JobRecord
	GetJob(id string) (agent.JobRecord, error)
}

// Handler is the meta REST handler mounting both route groups.
// It depends only on the agent.Service subsets plus DTOs and fiberfx
// helpers; storage, registry, and store types never appear here.
type Handler struct {
	tasks *tasksHandler
	jobs  *jobsHandler
}

// compile-time assertions.
var (
	_ handler.Handler = (*Handler)(nil)
	_ taskService     = (agent.Service)(nil)
	_ jobService      = (agent.Service)(nil)
)

// NewHandler builds the meta handler over svc (also used by tests directly).
func NewHandler(svc agent.Service, vd *validator.Validate, logger *zap.Logger) handler.Handler {
	return &Handler{
		tasks: newTasksHandler(svc, vd, logger),
		jobs:  newJobsHandler(svc, logger),
	}
}

// Register delegates to the sub-handlers, which own their routes.
func (h *Handler) Register(r fiber.Router) {
	h.tasks.Register(r)
	h.jobs.Register(r)
}

// errorsHandler is the single source of truth mapping service errors
// to wire responses for all task/job routes (at-gateway pattern).
// Handlers return raw (unwrapped) service errors; this middleware
// renders known sentinels exactly as the former per-handler rendering
// did: fiberfx.ErrorResponse with err.Error() verbatim as message,
// code = HTTP status, details omitted. Unknown errors return
// untouched so the app-level JSON error handler renders a generic
// 500 (and logs it). Body-validation errors from
// DecorateWithBodyEx are not matched here: they pass through to the
// group validation middleware, which stays their only renderer.
func errorsHandler(c fiber.Ctx) error {
	err := c.Next()
	if err == nil {
		return nil
	}

	switch {
	case errors.Is(err, agent.ErrTaskNotFound), errors.Is(err, agent.ErrJobNotFound):
		return fiber.NewError(
			fiber.StatusNotFound,
			err.Error(),
		)
	case errors.Is(err, agent.ErrTaskExists), errors.Is(err, agent.ErrJobRunning):
		return fiber.NewError(
			fiber.StatusConflict,
			err.Error(),
		)
	case errors.Is(err, agent.ErrInvalidTask):
		return fiber.NewError(
			fiber.StatusBadRequest,
			err.Error(),
		)
	}

	return err
}
