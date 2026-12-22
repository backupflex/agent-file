// Package runner starts and stops a Fx application for a CLI command.
package runner

import (
	"context"
	"errors"
	"fmt"

	"go.uber.org/fx"
)

// Run starts the Fx app assembled from opts, invokes body, and stops the app.
//
// Start and Stop use the app's own start and stop timeouts; Start failures are
// returned wrapped and never reach body. Body and stop errors are joined so a
// command reports either failure.
func Run(ctx context.Context, opts []fx.Option, body func(context.Context, *fx.App) error) error {
	app := fx.New(opts...)

	startCtx, cancelStart := context.WithTimeout(ctx, app.StartTimeout())
	defer cancelStart()

	if err := app.Start(startCtx); err != nil {
		return fmt.Errorf("start: %w", err)
	}

	bodyErr := body(ctx, app)

	stopCtx, cancelStop := context.WithTimeout(context.Background(), app.StopTimeout())
	defer cancelStop()

	stopErr := app.Stop(stopCtx)
	if stopErr != nil {
		stopErr = fmt.Errorf("failed to stop app: %w", stopErr)
	}

	return errors.Join(bodyErr, stopErr)
}
