package serve

import (
	"context"
	"fmt"

	"github.com/capcom6/go-project-template/internal/bot"
	"github.com/capcom6/go-project-template/internal/cache"
	"github.com/capcom6/go-project-template/internal/commands/runner"
	"github.com/capcom6/go-project-template/internal/config"
	"github.com/capcom6/go-project-template/internal/db"
	"github.com/capcom6/go-project-template/internal/example"
	"github.com/capcom6/go-project-template/internal/server"
	"github.com/capcom6/go-project-template/internal/telegram"
	"github.com/go-core-fx/bunfx"
	"github.com/go-core-fx/cachefx"
	"github.com/go-core-fx/fiberfx"
	"github.com/go-core-fx/goosefx"
	"github.com/go-core-fx/healthfx"
	"github.com/go-core-fx/httpfx"
	"github.com/go-core-fx/logger"
	"github.com/go-core-fx/sqlfx"
	"github.com/go-core-fx/telegofx"
	"github.com/go-core-fx/validatorfx"
	"github.com/urfave/cli/v3"
	"go.uber.org/fx"
	"go.uber.org/zap"
)

// Command returns the serve command that starts the full application.
func Command(version healthfx.Version) *cli.Command {
	return &cli.Command{
		Name:  "serve",
		Usage: "Start the HTTP server, Telegram bot, and all services",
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
		bunfx.Module(),
		cachefx.Module(cachefx.WithSweeper()),
		fiberfx.Module(),
		// gocqlfx.Module(),
		// gocqlxfx.Module(),
		goosefx.Module(),
		// gormfx.Module(),
		healthfx.Module(),
		httpfx.Module(),
		// openaifx.Module(),
		// openrouterfx.Module(),
		// redisfx.Module(),
		sqlfx.Module(),
		// sqlxfx.Module(),
		telegofx.Module(telegofx.WithRouter()),
		validatorfx.Module(),
		// watermillfx.Module(),
		//
		// APP MODULES
		config.Module(),
		cache.Module(),
		telegram.Module(),
		db.Module(),
		server.Module(),
		//
		// BUSINESS MODULES
		fx.Supply(version),
		bot.Module(),
		example.Module(example.WithRun()),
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
