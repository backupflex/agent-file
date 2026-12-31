package serve

import (
	"context"
	"fmt"

	"github.com/backupflex/agent-file/internal/agent"
	"github.com/backupflex/agent-file/internal/commands/runner"
	"github.com/backupflex/agent-file/internal/config"
	"github.com/backupflex/agent-file/internal/server"
	"github.com/backupflex/agent-file/internal/source"
	"github.com/backupflex/agent-file/internal/storage"
	"github.com/go-core-fx/fiberfx"
	"github.com/go-core-fx/healthfx"
	"github.com/go-core-fx/httpfx"
	"github.com/go-core-fx/logger"
	"github.com/go-core-fx/validatorfx"
	"github.com/urfave/cli/v3"
	"go.uber.org/fx"
	"go.uber.org/zap"
)

// Command returns the serve command that starts the full application.
func Command(version healthfx.Version) *cli.Command {
	return &cli.Command{
		Name:  "serve",
		Usage: "Start the HTTP server and all services",
		Action: func(ctx context.Context, _ *cli.Command) error {
			return run(ctx, version)
		},
	}
}

func options(version healthfx.Version) []fx.Option {
	return []fx.Option{
		// CORE MODULES
		logger.Module(),
		logger.WithFxDefaultLogger(),
		// badgerfx.Module(),
		// bunfx.Module(),
		// cachefx.Module(cachefx.WithSweeper()),
		fiberfx.Module(),
		// gocqlfx.Module(),
		// gocqlxfx.Module(),
		// goosefx.Module(),
		// gormfx.Module(),
		healthfx.Module(),
		httpfx.Module(),
		// openaifx.Module(),
		// openrouterfx.Module(),
		// redisfx.Module(),
		// sqlfx.Module(),
		// sqlxfx.Module(),
		// telegofx.Module(telegofx.WithRouter()),
		validatorfx.Module(),
		// watermillfx.Module(),
		//
		// APP MODULES
		config.Module(),
		storage.Module(),
		source.Module(),
		server.Module(),
		//
		// BUSINESS MODULES
		fx.Supply(version),
		agent.Module(),
	}
}

func run(ctx context.Context, version healthfx.Version) error {
	err := runner.Run(
		ctx,
		append(
			options(version),

			fx.Invoke(func(lc fx.Lifecycle, logger *zap.Logger) {
				lc.Append(fx.Hook{
					OnStart: func(_ context.Context) error {
						logger.Info("app started")
						return nil
					},
					OnStop: func(_ context.Context) error {
						logger.Info("app stopped")
						return nil
					},
				})
			}),
		),
		func(ctx context.Context, app *fx.App) error {
			select {
			case <-ctx.Done():
			case <-app.Done():
			}

			return nil
		},
	)

	if err != nil {
		return fmt.Errorf("run: %w", err)
	}

	return nil
}
