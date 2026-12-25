package config_test

import (
	"net/url"
	"os"
	"testing"

	"github.com/backupflex/agent-file/internal/config"
	storagepkg "github.com/backupflex/agent-file/pkg/agentcore/storage"
	"go.uber.org/fx"
)

// TestStorageYAMLPath: the optional YAML file (CONFIG_PATH) still
// loads, and env still wins over YAML.
func TestStorageYAMLPath(t *testing.T) {
	yamlPath := t.TempDir() + "/config.yaml"
	content := "storage:\n" +
		"  url: \"s3://yamlbkt?endpoint=http%3A%2F%2F127.0.0.1%3A9000" +
		"&access_key_id=fakeid&secret_access_key=fakesecret\"\n"
	if err := writeTestFile(yamlPath, content); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CONFIG_PATH", yamlPath)

	cfg, err := config.New()
	if err != nil {
		t.Fatal(err)
	}
	wantYAML := "s3://yamlbkt?endpoint=http%3A%2F%2F127.0.0.1%3A9000" +
		"&access_key_id=fakeid&secret_access_key=fakesecret"
	if cfg.Storage.URL != wantYAML {
		t.Fatalf("yaml not loaded: %q", cfg.Storage.URL)
	}

	t.Setenv("STORAGE__URL", "s3://envbkt?endpoint=http%3A%2F%2F127.0.0.1%3A9000")
	cfg2, err := config.New()
	if err != nil {
		t.Fatal(err)
	}
	if cfg2.Storage.URL != "s3://envbkt?endpoint=http%3A%2F%2F127.0.0.1%3A9000" {
		t.Fatalf("env did not win over yaml: %q", cfg2.Storage.URL)
	}
}

func s3URL(host string, query url.Values) string {
	u := url.URL{Scheme: "s3", Host: host, RawQuery: query.Encode()}

	return u.String()
}

const wantDefaultStorageURL = "s3://backups?endpoint=http%3A%2F%2F127.0.0.1%3A9000" +
	"&region=us-east-1&force_path_style=true&tls=false"

func writeTestFile(path, content string) error {
	return os.WriteFile(path, []byte(content), 0o600)
}

// TestStorageDefaultsAndEnv covers raw binding only: defaults,
// STORAGE__URL override, and that legacy single-value keys no longer
// bind. Grammar, credential precedence, and redaction live in the
// storage consumer tests (pkg/agentcore/storage).
func TestStorageDefaultsAndEnv(t *testing.T) {
	t.Setenv("CONFIG_PATH", "")

	if got := config.Default().Storage.URL; got != wantDefaultStorageURL {
		t.Fatalf("default storage URL = %q, want %q", got, wantDefaultStorageURL)
	}

	custom := s3URL("mybkt", url.Values{
		"endpoint":          {"http://example.invalid:9000"},
		"region":            {"eu-west-1"},
		"force_path_style":  {"false"},
		"tls":               {"true"},
		"access_key_id":     {"FAKEACCESSKEYID"},
		"secret_access_key": {"FAKESECRETVALUE"},
	})
	t.Setenv("STORAGE__URL", custom)
	// Legacy single-value keys must no longer bind.
	t.Setenv("S3__BUCKET", "legacybkt")
	t.Setenv("S3__ENDPOINT", "http://legacy.invalid:9000")

	cfg, err := config.New()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Storage.URL != custom {
		t.Fatalf("STORAGE__URL not bound (or legacy keys leaked): %q", cfg.Storage.URL)
	}
}

// TestStorageRawPassAsIs: an invalid storage URL passes config
// untouched; the consumer fails fast at construction instead.
func TestStorageRawPassAsIs(t *testing.T) {
	t.Setenv("CONFIG_PATH", "")
	raw := "s3://backups?endpoint=%zz&secret_access_key=FAKESECRETVALUE"
	t.Setenv("STORAGE__URL", raw)

	cfg, err := config.New()
	if err != nil {
		t.Fatalf("config.New must not reject raw storage URL: %v", err)
	}
	if cfg.Storage.URL != raw {
		t.Fatalf("raw URL changed in transit: %q", cfg.Storage.URL)
	}

	var got storagepkg.Config
	app := fx.New(config.Module(), fx.Invoke(func(sc storagepkg.Config) {
		got = sc
	}))
	if appErr := app.Err(); appErr != nil {
		t.Fatalf("fx app: %v", appErr)
	}
	if got.URL != raw {
		t.Fatalf("module storage.Config URL = %q, want pass-as-is %q", got.URL, raw)
	}
}

func TestModuleProvidesPassAsIsStorageConfig(t *testing.T) {
	t.Setenv("CONFIG_PATH", "")
	raw := s3URL("backups", url.Values{
		"endpoint":          {"http://127.0.0.1:9000"},
		"region":            {"us-east-1"},
		"force_path_style":  {"true"},
		"tls":               {"false"},
		"access_key_id":     {"FAKEACCESSKEYID"},
		"secret_access_key": {"FAKESECRETVALUE"},
		"session_token":     {"FAKETOKENVALUE"},
	})
	t.Setenv("STORAGE__URL", raw)

	var got storagepkg.Config

	app := fx.New(config.Module(), fx.Invoke(func(sc storagepkg.Config) {
		got = sc
	}))
	if err := app.Err(); err != nil {
		t.Fatalf("fx app: %v", err)
	}
	want := storagepkg.Config{URL: raw}
	if got != want {
		t.Fatalf("module storage.Config = %+v want %+v", got, want)
	}
}
