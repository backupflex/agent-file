package example

import (
	"context"
	"fmt"
	"os"

	"github.com/capcom6/go-project-template/internal/cache"
	"github.com/capcom6/go-project-template/internal/commands/runner"
	"github.com/capcom6/go-project-template/internal/config"
	"github.com/capcom6/go-project-template/internal/example"
	"github.com/go-core-fx/cachefx"
	"github.com/go-core-fx/healthfx"
	"github.com/go-core-fx/logger"
	"github.com/urfave/cli/v3"
	"go.uber.org/fx"
)

// Command returns a one-shot command that demonstrates composing a minimal Fx graph.
//
// It wires only the modules needed for this command (logger, config, example),
// prints the configured example value, and exits. This pattern is useful for
// CLI tools, migrations, data sync, admin tasks, etc.
func Command(version healthfx.Version) *cli.Command {
	return &cli.Command{
		Name:  "example",
		Usage: "Run an example one-shot task demonstrating Fx DI",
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
		cachefx.Module(),
		// fiberfx.Module(),
		// gocqlfx.Module(),
		// gocqlxfx.Module(),
		// sqlfx.Module(),
		// goosefx.Module(),
		// gormfx.Module(),
		// healthfx.Module(),
		// openrouterfx.Module(),
		// redisfx.Module(),
		// sqlxfx.Module(),
		// telegofx.Module(telegofx.WithRouter()),
		// validatorfx.Module(),
		// watermillfx.Module(),
		//
		// APP MODULES
		config.Module(),
		cache.Module(),
		//
		// BUSINESS MODULES
		fx.Supply(version),
		example.Module(),
	}
}

func run(ctx context.Context, version healthfx.Version) error {
	var svc *example.Service

	err := runner.Run(
		ctx,
		append(
			options(version),
			fx.Populate(&svc),
		),
		func(_ context.Context, _ *fx.App) error {
			fmt.Fprintf(os.Stdout, "example value: %s\n", svc.Example(ctx))

			return nil
		},
	)

	if err != nil {
		return fmt.Errorf("run: %w", err)
	}

	return nil
}
