package source

import (
	"github.com/go-core-fx/logger"
	"go.uber.org/fx"
	"go.uber.org/zap"
)

// Module wires the source registry with the file source. Named logger
// "source" keeps FileSource logs scoped to this package.
func Module(opts ...func()) fx.Option {
	_ = opts

	return fx.Module(
		"source",
		logger.WithNamedLogger("source"),
		fx.Provide(
			func(log *zap.Logger) *Registry {
				return NewRegistry(NewFileSourceWithLogger(log))
			},
		),
	)
}
