package api

import (
	"fmt"

	"github.com/go-core-fx/fiberfx/validation"
	"github.com/go-playground/validator/v10"
	"github.com/gofiber/fiber/v3"
	"go.uber.org/zap"
)

// tasksHandler serves the six task routes (contract 5).
type tasksHandler struct {
	svc    taskService
	vd     *validator.Validate
	logger *zap.Logger
}

func newTasksHandler(svc taskService, vd *validator.Validate, logger *zap.Logger) *tasksHandler {
	return &tasksHandler{svc: svc, vd: vd, logger: logger}
}

// Register mounts the task routes on the v1 group (/api/v1 already
// applied). POST/PUT bodies go through validation.DecorateWithBodyEx
// so parse, struct-tag validation, and taskRequest.Validate()
// (Validatable) all happen in the decorator (directive 10, no direct
// body binding). The group runs through errorsHandler, the single
// error-mapping middleware; handlers return raw service errors to it.
func (h *tasksHandler) Register(r fiber.Router) {
	g := r.Group("/tasks", errorsHandler)
	g.Post("/", validation.DecorateWithBodyEx[taskRequest](h.vd, h.createTask))
	g.Get("/", h.listTasks)
	g.Get("/:id", h.getTask)
	g.Put("/:id", validation.DecorateWithBodyEx[updateTaskRequest](h.vd, h.updateTask))
	g.Delete("/:id", h.deleteTask)
	g.Post("/:id/run", h.runTask)
}

//	@Summary		Create a backup task
//	@Description	Validates the source registry and path, then stores the task in memory (Wave 1 has no persistence). Returns 409 when the id already exists.
//	@Tags			tasks
//	@Accept			json
//	@Produce		json
//	@Param			body	body		taskRequest	true	"Task payload (id optional; generated when empty)"
//	@Success		201		{object}	TaskModel
//	@Failure		400		{object}	fiberfx.ErrorResponse
//	@Failure		409		{object}	fiberfx.ErrorResponse
//	@Router			/tasks [post]
//
// CreateTask creates a backup task.
func (h *tasksHandler) createTask(c fiber.Ctx, req *taskRequest) error {
	created, err := h.svc.CreateTask(req.toTask())
	if err != nil {
		return fmt.Errorf("%w", err)
	}
	return c.Status(fiber.StatusCreated).JSON(NewTaskModel(created))
}

//	@Summary	List backup tasks
//	@Tags		tasks
//	@Produce	json
//	@Success	200	{array}	TaskModel
//	@Router		/tasks [get]
//
// ListTasks lists all backup tasks.
func (h *tasksHandler) listTasks(c fiber.Ctx) error {
	domains := h.svc.ListTasks()
	models := make([]TaskModel, 0, len(domains))
	for _, t := range domains {
		models = append(models, NewTaskModel(t))
	}
	return c.JSON(models)
}

//	@Summary	Get a backup task
//	@Tags		tasks
//	@Produce	json
//	@Param		id	path		string	true	"Task id"
//	@Success	200	{object}	TaskModel
//	@Failure	404	{object}	fiberfx.ErrorResponse
//	@Router		/tasks/{id} [get]
//
// GetTask returns one backup task by id.
func (h *tasksHandler) getTask(c fiber.Ctx) error {
	t, err := h.svc.GetTask(c.Params("id"))
	if err != nil {
		return fmt.Errorf("%w", err)
	}
	return c.JSON(NewTaskModel(t))
}

//	@Summary		Update a backup task
//	@Description	Replaces the source/schedule of an existing task. The path id wins over any id in the body.
//	@Tags			tasks
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string		true	"Task id"
//	@Param			body	body		taskRequest	true	"Task payload"
//	@Success		200		{object}	TaskModel
//	@Failure		400		{object}	fiberfx.ErrorResponse
//	@Failure		404		{object}	fiberfx.ErrorResponse
//	@Router			/tasks/{id} [put]
//
// UpdateTask replaces the source/schedule of a task.
func (h *tasksHandler) updateTask(c fiber.Ctx, req *updateTaskRequest) error {
	id := c.Params("id")
	updated, err := h.svc.UpdateTask(id, req.toTask())
	if err != nil {
		return fmt.Errorf("%w", err)
	}
	return c.JSON(NewTaskModel(updated))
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
func (h *tasksHandler) deleteTask(c fiber.Ctx) error {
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
func (h *tasksHandler) runTask(c fiber.Ctx) error {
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
