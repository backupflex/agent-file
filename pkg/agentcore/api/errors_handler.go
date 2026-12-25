package api

import (
	"errors"

	"github.com/go-core-fx/fiberfx"
	"github.com/gofiber/fiber/v3"
)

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
func (h *Handler) errorsHandler(c fiber.Ctx) error {
	err := c.Next()
	if err == nil {
		return nil
	}

	switch {
	case errors.Is(err, ErrTaskNotFound), errors.Is(err, ErrJobNotFound):
		return c.Status(fiber.StatusNotFound).JSON(
			fiberfx.NewErrorResponse(err.Error(), fiber.StatusNotFound, nil),
		)
	case errors.Is(err, ErrTaskExists), errors.Is(err, ErrJobRunning):
		return c.Status(fiber.StatusConflict).JSON(
			fiberfx.NewErrorResponse(err.Error(), fiber.StatusConflict, nil),
		)
	case errors.Is(err, ErrInvalidTask):
		return c.Status(fiber.StatusBadRequest).JSON(
			fiberfx.NewErrorResponse(err.Error(), fiber.StatusBadRequest, nil),
		)
	}

	return err
}
