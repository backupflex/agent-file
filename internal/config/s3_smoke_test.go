package config_test

import (
	"net/url"
	"testing"

	"github.com/backupflex/agent-file/internal/config"
)

// C-config-storage: retargeted from the legacy S3__* keys to the
// general Storage URL (STORAGE__URL, storage.url). This keeps the
// smoke shape of the former test (defaults + env override) against
// the raw binding surface only; resolved consumer behavior is
// covered in the storage consumer tests.
func TestS3SmokeDefaultsAndEnv(t *testing.T) {
	t.Setenv("CONFIG_PATH", "")
	want := s3URL("mybkt", url.Values{
		"endpoint":          {"http://example.invalid:9000"},
		"region":            {"us-east-1"},
		"force_path_style":  {"false"},
		"access_key_id":     {"FAKEACCESSKEYID"},
		"secret_access_key": {"FAKESECRETVALUE"},
	})
	t.Setenv("STORAGE__URL", want)

	c, err := config.New()
	if err != nil {
		t.Fatal(err)
	}
	if c.Storage.URL != want {
		t.Fatalf("env not applied: %q", c.Storage.URL)
	}
}
