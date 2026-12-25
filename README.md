# agent-file

BackupFlex directory backup agent (Wave 1 bootstrap).

Purpose: standalone Go utility that will back up a directory as a stream to
S3-compatible storage. This bootstrap task provides the trimmed template
skeleton: root `main.go` entry, `serve` command, Fiber HTTP server on
`127.0.0.1:3000` with `/health`, `/metrics`, and OpenAPI docs.

## Build / test / lint

```sh
make build   # bin/agent-file (BINARY_NAME = basename PWD)
make test    # go test -race -shuffle=on -count=1 -coverprofile
make lint    # golangci-lint run --timeout=5m
make gen     # regenerate swagger docs in internal/server/docs
```

## Run

```sh
make build
./bin/agent-file serve
curl -sf http://127.0.0.1:3000/health
```

Config: env vars + optional YAML via `CONFIG_PATH` (see `.env.example`).
HTTP defaults to `127.0.0.1:3000`.

## License

Apache 2.0 (see LICENSE).
