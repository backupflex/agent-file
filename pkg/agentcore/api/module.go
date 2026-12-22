package api

import (
	"github.com/go-core-fx/fiberfx/handler"
	"github.com/go-core-fx/logger"
	"github.com/go-playground/validator/v10"
	"go.uber.org/fx"
	"go.uber.org/zap"

	"github.com/backupflex/agent-file/internal/config"
	"github.com/backupflex/agent-file/pkg/agentcore/source"
	"github.com/backupflex/agent-file/pkg/agentcore/storage"
)

// Module wires the W1 API: source registry (file), S3 storage from
// internal/config, in-memory store, runner, and the handlers-group handler.
// Tool version comes from the supplied healthfx.Version via fx.Supply in
// serve options (provided as string param through ToolVersion type below).
//
// Note: pkg/agentcore/api importing internal/config mirrors storage.Config
// duplication: we map field-for-field here at the wiring edge only; core
// logic stays in pkg/agentcore and storage never imports internal/config.
func Module() fx.Option {
	return fx.Module(
		"api",
		logger.WithNamedLogger("api"),

		fx.Provide(
			func(log *zap.Logger) *source.Registry {
				return source.NewRegistry(source.NewFileSourceWithLogger(log))
			},
			func(cfg config.S3Config) (storage.Store, error) {
				return storage.NewS3Store(storage.Config{
					Endpoint:        cfg.Endpoint,
					Region:          cfg.Region,
					Bucket:          cfg.Bucket,
					AccessKeyID:     cfg.AccessKeyID,
					SecretAccessKey: cfg.SecretAccessKey,
					ForcePathStyle:  cfg.ForcePathStyle,
				})
			},
			NewMemoryStore,
			func(registry *source.Registry, st storage.Store, mem *MemoryStore, log *zap.Logger, tv ToolVersion) *Runner {
				return NewRunner(registry, st, mem, log, tv.Version)
			},
			fx.Private,
		),

		fx.Provide(
			fx.Annotate(
				func(mem *MemoryStore, runner *Runner, registry *source.Registry, vd *validator.Validate, log *zap.Logger) handler.Handler {
					return NewHandler(mem, runner, registry, vd, log)
				},
				fx.ResultTags(`group:"handlers"`),
			),
		),
	)
}

// ToolVersion carries the binary version string into the runner/manifest.
type ToolVersion struct {
	Version string
}
