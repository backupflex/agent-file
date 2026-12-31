// Package storage wires the object-storage client into the serve
// application. It is an APP module: it provides the storage.Store
// interface over the consumer-owned S3 client.
package storage

import (
	"github.com/backupflex/agent-file/pkg/agentcore/storage"
	"go.uber.org/fx"
)

// Module creates the fx module for object storage.
//
// It provides storage.Store via the frozen NewS3Store constructor
// from the storage.Config URL (resolved inside NewS3Store).
// No other provides live here.
func Module() fx.Option {
	return fx.Module(
		"storage",
		fx.Provide(
			func(cfg storage.Config) (storage.Store, error) {
				return storage.NewS3Store(cfg)
			},
		),
	)
}
