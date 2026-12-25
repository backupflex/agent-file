package storage_test

import (
	"testing"

	internalstorage "github.com/backupflex/agent-file/internal/storage"
	agentstorage "github.com/backupflex/agent-file/pkg/agentcore/storage"
	"go.uber.org/fx"
	"go.uber.org/fx/fxtest"
	"go.uber.org/zap"
)

// fakeStoreURL is a valid s3 URL over a fake local endpoint; the S3
// client is built lazily (no network call at construction).
const fakeStoreURL = "s3://backups?endpoint=" +
	"http%3A%2F%2F127.0.0.1%3A9000" +
	"&region=us-east-1&force_path_style=true&tls=false" +
	"&access_key_id=test-id&secret_access_key=test-secret"

func TestModuleProvidesStore(t *testing.T) {
	t.Parallel()

	var st agentstorage.Store

	app := fxtest.New(t,
		fx.Provide(zap.NewNop),
		fx.Supply(agentstorage.Config{URL: fakeStoreURL}),
		internalstorage.Module(),
		fx.Invoke(func(s agentstorage.Store) { st = s }),
	)
	t.Cleanup(app.RequireStop)

	app.RequireStart()

	if st == nil {
		t.Fatal("store was not provided")
	}
	if _, ok := st.(*agentstorage.S3Store); !ok {
		t.Fatalf("want *storage.S3Store, got %T", st)
	}
}
