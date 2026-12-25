package source

import (
	contract "github.com/backupflex/agent-file/pkg/agentcore/source"
	"github.com/go-core-fx/logger"
	"go.uber.org/fx"
	"go.uber.org/zap"
)

// Module creates the fx module for the source registry.
//
// It provides *source.Registry with the internal file source
// registered under "file", constructed with the "source" named
// logger. No other provides live here.
func Module() fx.Option {
	return fx.Module(
		"source",
		logger.WithNamedLogger("source"),
		fx.Provide(
			func(log *zap.Logger) *contract.Registry {
				return contract.NewRegistry(NewFileSourceWithLogger(log))
			},
		),
	)
}
