package example

import (
	appcache "github.com/capcom6/go-project-template/internal/cache"
	"github.com/go-core-fx/cachefx/cache"
	"github.com/go-core-fx/fxutil"
	"github.com/go-core-fx/logger"
	"go.uber.org/fx"
)

type moduleConfig struct {
	withRun bool
}

// Option configures Module.
type Option func(*moduleConfig)

// WithRun registers the Service as a runnable, so its Run loop starts with
// the app. One-shot commands omit it to avoid starting the long-running
// Run loop.
func WithRun() Option {
	return func(cfg *moduleConfig) {
		cfg.withRun = true
	}
}

// Module creates and returns an FX module for the example package.
//
// This function defines how the example module should be wired into an application
// using the Uber FX dependency injection framework. It specifies all the components
// that make up the module and how they depend on each other.
//
// The module includes:
//   - A named logger for structured logging
//   - A repository for data access (provided privately)
//   - A cache created through the app-scoped factory (provided privately;
//     the cachefx sweeper reclaims expired entries)
//   - A service for business logic (provided publicly)
//
// FX will automatically resolve dependencies and inject them where needed.
// For example, the Service depends on Config, Repository, Metrics, and Logger,
// so FX will ensure these are available when creating the Service.
//
// Usage:
//
//	app := fx.New(
//	    example.Module(example.WithRun()),
//	    // other modules...
//	)
//
//	// The Service can then be injected into other components:
//	fx.Invoke(func(service *example.Service) {
//	    // Use the service
//	})
func Module(opts ...Option) fx.Option {
	cfg := new(moduleConfig)
	for _, opt := range opts {
		opt(cfg)
	}

	options := []fx.Option{
		// Add a named logger for this module
		logger.WithNamedLogger("example"),

		// Provide the metrics collector as a private dependency
		// This means it can only be used within this module
		fx.Provide(NewMetrics, fx.Private),

		// Provide the repository as a private dependency
		// This means it can only be used within this module
		fx.Provide(NewRepository, fx.Private),

		// Provide the module's cache through the app-scoped factory (private),
		// so the cachefx sweeper reclaims expired entries
		fx.Provide(
			func(factory appcache.Factory) (cache.Cache, error) {
				return factory.New("example")
			},
			NewStorage,
			fx.Private,
		),

		// Provide the service as a public dependency
		// This means it can be injected into other modules
		fx.Provide(New),
	}

	// Register the service as a runnable only when background work is needed.
	// One-shot commands (e.g. example) omit WithRun to avoid starting the
	// long-running Run loop.
	if cfg.withRun {
		options = append(options, fx.Invoke(fxutil.RegisterRunnable[*Service]()))
	}

	return fx.Module("example", options...)
}
