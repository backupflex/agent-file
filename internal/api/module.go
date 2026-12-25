// Package api wires the tasks/jobs business logic into the serve
// application. It is a BUSINESS module: it provides the api.Service
// publicly; the in-memory store it depends on stays private.
package api

import (
	agentapi "github.com/backupflex/agent-file/pkg/agentcore/api"
	contract "github.com/backupflex/agent-file/pkg/agentcore/source"
	agentstorage "github.com/backupflex/agent-file/pkg/agentcore/storage"
	"github.com/go-core-fx/logger"
	"go.uber.org/fx"
	"go.uber.org/zap"
)

type moduleConfig struct {
	toolVersion string
}

// Option configures Module.
type Option func(*moduleConfig)

// WithToolVersion records toolVersion in job manifests.
func WithToolVersion(version string) Option {
	return func(cfg *moduleConfig) {
		cfg.toolVersion = version
	}
}

// Module creates the fx module for the tasks/jobs business logic.
//
// It provides api.Service publicly via api.NewService over the
// source registry, the object store, and the private memory store.
// The "api" named logger is preserved exactly as before.
func Module(opts ...Option) fx.Option {
	cfg := new(moduleConfig)
	for _, opt := range opts {
		opt(cfg)
	}

	return fx.Module(
		"api",
		logger.WithNamedLogger("api"),

		fx.Provide(agentapi.NewMemoryStore, fx.Private),

		fx.Provide(
			func(
				registry *contract.Registry,
				st agentstorage.Store,
				mem *agentapi.MemoryStore,
				log *zap.Logger,
			) agentapi.Service {
				return agentapi.NewService(registry, st, mem, log, cfg.toolVersion)
			},
		),
	)
}
