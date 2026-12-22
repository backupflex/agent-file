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

// S3Config holds S3-compatible object storage settings (MinIO locally, AWS S3 later).
type S3Config struct {
	Endpoint        string `koanf:"endpoint"`
	Region          string `koanf:"region"`
	Bucket          string `koanf:"bucket"`
	AccessKeyID     string `koanf:"access_key_id"`
	SecretAccessKey string `koanf:"secret_access_key"`
	ForcePathStyle  bool   `koanf:"force_path_style"`
}

type Config struct {
	HTTP       http             `koanf:"http"`
	HTTPClient httpClientConfig `koanf:"http_client"`
	S3         S3Config         `koanf:"s3"`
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
		S3: S3Config{
			Endpoint:        "http://127.0.0.1:9000",
			Region:          "us-east-1",
			Bucket:          "backups",
			AccessKeyID:     "",
			SecretAccessKey: "",
			ForcePathStyle:  true,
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
