package serve

import (
	"context"
	"fmt"
	"os"

	"github.com/backupflex/agent-file/internal/commands/runner"
	"github.com/backupflex/agent-file/internal/config"
	"github.com/backupflex/agent-file/internal/server"
	"github.com/backupflex/agent-file/pkg/agentcore/api"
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
		logger.Module(),
		logger.WithFxDefaultLogger(),
		fiberfx.Module(),
		healthfx.Module(),
		httpfx.Module(),
		validatorfx.Module(),
		config.Module(),
		server.Module(),
		api.Module(),
		fx.Supply(version),
		fx.Supply(api.ToolVersion{Version: version.Version}),
		// ND-rest R1: refuse non-loopback bind unless ALLOW_REMOTE_BIND=true;
		// warn loudly when the override is used (critic C7). config.Config is
		// fx.Private in the config module, so the check reads fiberfx.Config.
		fx.Invoke(func(cfg fiberfx.Config, log *zap.Logger) error {
			allowRemote := api.ParseAllowRemoteBind(os.Getenv(api.EnvAllowRemoteBind))
			if err := api.CheckBind(cfg.Address, allowRemote); err != nil {
				return fmt.Errorf("bind check: %w", err)
			}
			if allowRemote {
				log.Warn(
					"ALLOW_REMOTE_BIND=true: HTTP server may bind a non-loopback address without authentication (ND-rest override)",
					zap.String("address", cfg.Address),
				)
			}
			return nil
		}),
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
