// Package agent wires the tasks/jobs business logic into the serve
// application. It is a BUSINESS module: it provides the agent.Service
// publicly; the in-memory store it depends on stays private.
package agent

import (
	"github.com/backupflex/agent-file/pkg/agentcore/agent"
	"github.com/go-core-fx/healthfx"
	"github.com/go-core-fx/logger"
	"go.uber.org/fx"
)

// Module creates the fx module for the tasks/jobs business logic.
//
// It provides agent.Service publicly via agent.NewService over the
// source registry, the object store, and the private memory store.
// The "agent" named logger is preserved exactly as before.
func Module() fx.Option {
	return fx.Module(
		"agent",
		logger.WithNamedLogger("agent"),

		fx.Provide(agent.NewMemoryStore, fx.Private),

		fx.Provide(func(v healthfx.Version) agent.Config {
			return agent.Config{ToolVersion: v.Version}
		}),

		fx.Provide(agent.NewService),
	)
}
