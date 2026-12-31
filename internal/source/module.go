package source

import (
	"github.com/backupflex/agent-file/pkg/agentcore/source"
	"github.com/go-core-fx/logger"
	"go.uber.org/fx"
	"go.uber.org/zap"
)

type moduleConfig struct{}

// Option configures Module.
type Option func(*moduleConfig)

// Module creates the fx module for the single source.
//
// It provides the internal file source directly as source.Source
// (type "file"), constructed with the "source" named logger. No
// other provides live here.
func Module(opts ...Option) fx.Option {
	cfg := new(moduleConfig)
	for _, opt := range opts {
		opt(cfg)
	}
	_ = cfg
	return fx.Module(
		"source",
		logger.WithNamedLogger("source"),
		fx.Provide(
			func(log *zap.Logger) source.Source {
				return NewFileSourceWithLogger(log)
			},
		),
	)
}
