package api

import (
	"fmt"

	"github.com/gofiber/fiber/v3"
	"go.uber.org/zap"
)

// jobsHandler serves the two GET-only job routes (contract 5).
type jobsHandler struct {
	svc    jobService
	logger *zap.Logger
}

func newJobsHandler(svc jobService, logger *zap.Logger) *jobsHandler {
	return &jobsHandler{svc: svc, logger: logger}
}

// Register mounts the job routes on the v1 group (/api/v1 already
// applied), running through errorsHandler, the single error-mapping
// middleware; handlers return raw service errors to it.
func (h *jobsHandler) Register(r fiber.Router) {
	g := r.Group("/jobs", errorsHandler)
	g.Get("/", h.listJobs)
	g.Get("/:id", h.getJob)
}

//	@Summary	List backup jobs
//	@Tags		jobs
//	@Produce	json
//	@Success	200	{array}	JobModel
//	@Router		/jobs [get]
//
// ListJobs lists all backup jobs.
func (h *jobsHandler) listJobs(c fiber.Ctx) error {
	domains := h.svc.ListJobs()
	models := make([]JobModel, 0, len(domains))
	for _, j := range domains {
		models = append(models, NewJobModel(j))
	}
	return c.JSON(models)
}

//	@Summary	Get a backup job
//	@Tags		jobs
//	@Produce	json
//	@Param		id	path		string	true	"Job id"
//	@Success	200	{object}	JobModel
//	@Failure	404	{object}	fiberfx.ErrorResponse
//	@Router		/jobs/{id} [get]
//
// GetJob returns one backup job by id.
func (h *jobsHandler) getJob(c fiber.Ctx) error {
	j, err := h.svc.GetJob(c.Params("id"))
	if err != nil {
		return fmt.Errorf("%w", err)
	}
	return c.JSON(NewJobModel(j))
}
