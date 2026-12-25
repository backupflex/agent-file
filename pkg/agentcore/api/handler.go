package api

import (
	"fmt"

	"github.com/go-core-fx/fiberfx/handler"
	"github.com/go-core-fx/fiberfx/validation"
	"github.com/go-playground/validator/v10"
	"github.com/gofiber/fiber/v3"
	"go.uber.org/zap"
)

// Handler is the REST handler for tasks/jobs (contract 5). It depends
// only on the Service interface plus DTOs and fiberfx helpers
// (directive 8); storage, registry, and store types never appear here.
type Handler struct {
	handler.Base

	svc    Service
	logger *zap.Logger
}

// compile-time assertion.
var _ handler.Handler = (*Handler)(nil)

// NewHandler builds the handler over svc (also used by tests directly).
// vd drives the validation decorators; nil installs a default validator.
func NewHandler(
	svc Service,
	vd *validator.Validate,
	loggers ...*zap.Logger,
) handler.Handler {
	lg := zap.NewNop()
	if len(loggers) > 0 && loggers[0] != nil {
		lg = loggers[0]
	}
	if vd == nil {
		vd = validator.New()
	}
	return &Handler{
		Base: handler.Base{Validator: vd},
		svc:  svc, logger: lg,
	}
}

// Register mounts contract-5 routes on the v1 group (/api/v1 already applied).
// POST/PUT bodies go through validation.DecorateWithBodyEx so parse,
// struct-tag validation, and taskRequest.Validate() (Validatable)
// all happen in the decorator (directive 10, no direct body binding).
// Both groups run through errorsHandler, the single error-mapping
// middleware; handlers return raw service errors to it.
func (h *Handler) Register(r fiber.Router) {
	g := r.Group("/tasks", h.errorsHandler)
	g.Post("/", validation.DecorateWithBodyEx[taskRequest](h.Validator, h.createTask))
	g.Get("/", h.listTasks)
	g.Get("/:id", h.getTask)
	g.Put("/:id", validation.DecorateWithBodyEx[taskRequest](h.Validator, h.updateTask))
	g.Delete("/:id", h.deleteTask)
	g.Post("/:id/run", h.runTask)

	j := r.Group("/jobs", h.errorsHandler)
	j.Get("/", h.listJobs)
	j.Get("/:id", h.getJob)
}

//	@Summary		Create a backup task
//	@Description	Validates the source registry and path, then stores the task in memory (Wave 1 has no persistence). Returns 409 when the id already exists.
//	@Tags			tasks
//	@Accept			json
//	@Produce		json
//	@Param			body	body		taskRequest	true	"Task payload (id optional; generated when empty)"
//	@Success		201		{object}	Task
//	@Failure		400		{object}	fiberfx.ErrorResponse
//	@Failure		409		{object}	fiberfx.ErrorResponse
//	@Router			/tasks [post]
//
// CreateTask creates a backup task.
func (h *Handler) createTask(c fiber.Ctx, req *taskRequest) error {
	created, err := h.svc.CreateTask(req.toTask())
	if err != nil {
		return fmt.Errorf("%w", err)
	}
	return c.Status(fiber.StatusCreated).JSON(created)
}

//	@Summary	List backup tasks
//	@Tags		tasks
//	@Produce	json
//	@Success	200	{array}	Task
//	@Router		/tasks [get]
//
// ListTasks lists all backup tasks.
func (h *Handler) listTasks(c fiber.Ctx) error {
	tasks := h.svc.ListTasks()
	if tasks == nil {
		tasks = []Task{}
	}
	return c.JSON(tasks)
}

//	@Summary	Get a backup task
//	@Tags		tasks
//	@Produce	json
//	@Param		id	path		string	true	"Task id"
//	@Success	200	{object}	Task
//	@Failure	404	{object}	fiberfx.ErrorResponse
//	@Router		/tasks/{id} [get]
//
// GetTask returns one backup task by id.
func (h *Handler) getTask(c fiber.Ctx) error {
	t, err := h.svc.GetTask(c.Params("id"))
	if err != nil {
		return fmt.Errorf("%w", err)
	}
	return c.JSON(t)
}

//	@Summary		Update a backup task
//	@Description	Replaces the source/schedule of an existing task. The path id wins over any id in the body.
//	@Tags			tasks
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string		true	"Task id"
//	@Param			body	body		taskRequest	true	"Task payload"
//	@Success		200		{object}	Task
//	@Failure		400		{object}	fiberfx.ErrorResponse
//	@Failure		404		{object}	fiberfx.ErrorResponse
//	@Router			/tasks/{id} [put]
//
// UpdateTask replaces the source/schedule of a task.
func (h *Handler) updateTask(c fiber.Ctx, req *taskRequest) error {
	id := c.Params("id")
	updated, err := h.svc.UpdateTask(id, req.toTask())
	if err != nil {
		return fmt.Errorf("%w", err)
	}
	return c.JSON(updated)
}

//	@Summary		Delete a backup task
//	@Description	Removes the task definition. Job history is retained (Wave 1).
//	@Tags			tasks
//	@Param			id	path	string	true	"Task id"
//	@Success		204
//	@Failure		404	{object}	fiberfx.ErrorResponse
//	@Router			/tasks/{id} [delete]
//
// DeleteTask removes a backup task definition.
func (h *Handler) deleteTask(c fiber.Ctx) error {
	if err := h.svc.DeleteTask(c.Params("id")); err != nil {
		return fmt.Errorf("%w", err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

//	@Summary		Start a manual backup run
//	@Description	Admits one job per task (409 with the running job id when a job is already pending/running). 202 acknowledges admission, not completion; poll GET /jobs/{id} for the terminal state.
//	@Tags			tasks
//	@Produce		json
//	@Param			id	path		string	true	"Task id"
//	@Success		202	{object}	runResponse
//	@Failure		404	{object}	fiberfx.ErrorResponse
//	@Failure		409	{object}	fiberfx.ErrorResponse
//	@Router			/tasks/{id}/run [post]
//
// RunTask admits one manual backup run for a task.
func (h *Handler) runTask(c fiber.Ctx) error {
	task, err := h.svc.GetTask(c.Params("id"))
	if err != nil {
		return fmt.Errorf("%w", err)
	}
	job, err := h.svc.StartRun(task)
	if err != nil {
		return fmt.Errorf("%w", err)
	}
	return c.Status(fiber.StatusAccepted).JSON(runResponse{
		JobID: job.ID, TaskID: job.TaskID, Status: job.Status, Trigger: job.Trigger,
	})
}

//	@Summary	List backup jobs
//	@Tags		jobs
//	@Produce	json
//	@Success	200	{array}	JobRecord
//	@Router		/jobs [get]
//
// ListJobs lists all backup jobs.
func (h *Handler) listJobs(c fiber.Ctx) error {
	jobs := h.svc.ListJobs()
	if jobs == nil {
		jobs = []JobRecord{}
	}
	return c.JSON(jobs)
}

//	@Summary	Get a backup job
//	@Tags		jobs
//	@Produce	json
//	@Param		id	path		string	true	"Job id"
//	@Success	200	{object}	JobRecord
//	@Failure	404	{object}	fiberfx.ErrorResponse
//	@Router		/jobs/{id} [get]
//
// GetJob returns one backup job by id.
func (h *Handler) getJob(c fiber.Ctx) error {
	j, err := h.svc.GetJob(c.Params("id"))
	if err != nil {
		return fmt.Errorf("%w", err)
	}
	return c.JSON(j)
}
