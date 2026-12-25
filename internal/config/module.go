package config

import (
	"github.com/go-core-fx/fiberfx"
	"github.com/go-core-fx/fiberfx/openapi"
	"github.com/go-core-fx/httpfx"
	"go.uber.org/fx"

	storagepkg "github.com/backupflex/agent-file/pkg/agentcore/storage"
)

func Module() fx.Option {
	return fx.Module(
		"config",
		fx.Provide(New, fx.Private),
		fx.Provide(
			// Pass-as-is mapping of the raw storage URL to the
			// consumer-owned storage.Config; the consumer parses and
			// checks it when it is consumed.
			func(cfg Config) storagepkg.Config {
				return storagepkg.Config{URL: cfg.Storage.URL}
			},
			func(cfg Config) fiberfx.Config {
				return fiberfx.Config{
					Address:     cfg.HTTP.Address,
					ProxyHeader: cfg.HTTP.ProxyHeader,
					Proxies:     cfg.HTTP.Proxies,
				}
			},
			func(cfg Config) openapi.Config {
				return openapi.Config{
					Enabled:    cfg.HTTP.OpenAPI.Enabled,
					PublicHost: cfg.HTTP.OpenAPI.PublicHost,
					PublicPath: cfg.HTTP.OpenAPI.PublicPath,
				}
			},
			func(cfg Config) httpfx.Config {
				return httpfx.Config{
					ProxyURL:            cfg.HTTPClient.ProxyURL,
					Bypass:              cfg.HTTPClient.Bypass,
					Timeout:             cfg.HTTPClient.Timeout,
					MaxIdleConns:        cfg.HTTPClient.MaxIdleConns,
					MaxIdleConnsPerHost: cfg.HTTPClient.MaxIdleConnsPerHost,
					IdleConnTimeout:     cfg.HTTPClient.IdleConnTimeout,
					TLS: httpfx.TLSConfig{
						RootCAFile:          cfg.HTTPClient.TLS.RootCAFile,
						RootCAPEM:           cfg.HTTPClient.TLS.RootCAPEM,
						RootCAReplaceSystem: cfg.HTTPClient.TLS.RootCAReplaceSystem,
					},
				}
			},
		),
	)
}
