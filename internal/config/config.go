package config

import (
	"fmt"
	"os"
	"time"

	"github.com/go-core-fx/config"
)

type http struct {
	Address     string   `koanf:"address"`
	ProxyHeader string   `koanf:"proxy_header"`
	Proxies     []string `koanf:"proxies"`

	OpenAPI openAPIConfig `koanf:"openapi"`
}

type openAPIConfig struct {
	Enabled    bool   `koanf:"enabled"`
	PublicHost string `koanf:"public_host"`
	PublicPath string `koanf:"public_path"`
}

type httpClientConfig struct {
	ProxyURL            string              `koanf:"proxy_url"`
	Bypass              string              `koanf:"bypass"`
	Timeout             time.Duration       `koanf:"timeout"`
	MaxIdleConns        int                 `koanf:"max_idle_conns"`
	MaxIdleConnsPerHost int                 `koanf:"max_idle_conns_per_host"`
	IdleConnTimeout     time.Duration       `koanf:"idle_conn_timeout"`
	TLS                 httpClientTLSConfig `koanf:"tls"`
}

type httpClientTLSConfig struct {
	RootCAFile          string `koanf:"root_ca_file"`
	RootCAPEM           string `koanf:"root_ca_pem"`
	RootCAReplaceSystem bool   `koanf:"root_ca_replace_system"`
}

type storageConfig struct {
	URL string `koanf:"url"`
}

// defaultStorageURL is the bare dev default. It carries no
// credentials; the storage consumer fails fast at startup unless a
// complete credential source is configured.
const defaultStorageURL = "s3://backups?endpoint=http%3A%2F%2F127.0.0.1%3A9000" +
	"&region=us-east-1&force_path_style=true&tls=false"

type Config struct {
	HTTP       http             `koanf:"http"`
	HTTPClient httpClientConfig `koanf:"http_client"`
	Storage    storageConfig    `koanf:"storage"`
}

func Default() Config {
	return Config{
		HTTP: http{
			Address:     "127.0.0.1:3000",
			ProxyHeader: "X-Forwarded-For",
			Proxies:     []string{},
			OpenAPI: openAPIConfig{
				Enabled:    true,
				PublicHost: "",
				PublicPath: "",
			},
		},
		HTTPClient: httpClientConfig{
			ProxyURL:            "",
			Bypass:              "",
			Timeout:             0,
			MaxIdleConns:        0,
			MaxIdleConnsPerHost: 0,
			IdleConnTimeout:     0,
			TLS: httpClientTLSConfig{
				RootCAFile:          "",
				RootCAPEM:           "",
				RootCAReplaceSystem: false,
			},
		},
		Storage: storageConfig{
			URL: defaultStorageURL,
		},
	}
}

func New() (Config, error) {
	cfg := Default()

	options := []config.Option{}
	if yamlPath := os.Getenv("CONFIG_PATH"); yamlPath != "" {
		options = append(options, config.WithLocalYAML(yamlPath))
	}

	if err := config.Load(&cfg, options...); err != nil {
		return Config{}, fmt.Errorf("failed to load config: %w", err)
	}

	return cfg, nil
}
