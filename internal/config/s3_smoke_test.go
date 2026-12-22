package config_test

import (
	"testing"

	"github.com/backupflex/agent-file/internal/config"
)

func TestS3SmokeDefaultsAndEnv(t *testing.T) {
	t.Setenv("S3__ENDPOINT", "http://example.invalid:9000")
	t.Setenv("S3__BUCKET", "mybkt")
	t.Setenv("S3__FORCE_PATH_STYLE", "false")
	u := config.Default()
	if u.S3.Endpoint != "http://127.0.0.1:9000" || u.S3.Bucket != "backups" ||
		!u.S3.ForcePathStyle || u.S3.AccessKeyID != "" || u.S3.SecretAccessKey != "" {
		t.Fatalf("bad defaults: %+v", u.S3)
	}
	c, err := config.New()
	if err != nil {
		t.Fatal(err)
	}
	if c.S3.Endpoint != "http://example.invalid:9000" || c.S3.Bucket != "mybkt" || c.S3.ForcePathStyle {
		t.Fatalf("env not applied: %+v", c.S3)
	}
}
