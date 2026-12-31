# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

Initial release of the Wave 1 directory backup agent, developed on the
`agent-file/bootstrap` branch ahead of the first tagged release. The
service backs up a directory as a tar stream to S3-compatible storage
(MinIO locally) and is driven over a small REST API.

### New Features

#### Backup tasks and jobs

- **Backup tasks API** — create, list, get, update, and delete backup
  tasks under `/api/v1/tasks` (201 on create, generated id when omitted,
  409 on duplicate id, 204 on delete)

  ```sh
  curl -s -X POST http://127.0.0.1:3000/api/v1/tasks \
    -H 'Content-Type: application/json' \
    -d '{"id":"my-backup","source":{"type":"file","config":{"path":"/tmp/wave1-demo"}}}'
  ```

- **Manual backup runs** — `POST /api/v1/tasks/{id}/run` admits one run
  per task (202) and executes it asynchronously; a second run while one
  is pending/running is refused with 409

  ```sh
  curl -s -X POST http://127.0.0.1:3000/api/v1/tasks/my-backup/run
  curl http://127.0.0.1:3000/api/v1/jobs/<job-id>   # poll until status=ready
  ```

- **Jobs API** — list and inspect jobs under `/api/v1/jobs`; a ready job
  reports `size_bytes`, `sha256` (equal to `object_sha256`), and
  `content_sha256`, while a failed job reports its `error`
- **Health, metrics, and docs endpoints** — `/health` (plus `/live`,
  `/ready`, `/startup`), `/metrics`, and OpenAPI docs at `/api/v1/docs`

#### File source

- **`file` source type** — the sole source type: backs up a directory
  tree as a tar stream with `path` plus optional `includes`/`excludes`
  glob patterns (excludes win)

  ```json
  { "path": "/data", "includes": ["*.txt"], "excludes": ["*.log"] }
  ```

- **Symlink-safe traversal** — reads are confined to the configured root
  (a symlinked root is rejected; symlinked directories are not descended;
  in-tree symlinks are stored as symlink entries) with sorted,
  deterministic archive ordering

#### Object storage

- **S3-compatible storage via `STORAGE__URL`** — one URL names the
  bucket, endpoint, region, and credentials; `AWS_*` environment
  credentials take precedence over URL credentials, partial pairs fail
  fast at startup, and the agent never runs anonymously

  ```dotenv
  STORAGE__URL=s3://backups?endpoint=http%3A%2F%2F127.0.0.1%3A9000&region=us-east-1&force_path_style=true&tls=false&access_key_id=<access-key>&secret_access_key=<secret-key>
  ```

- **Immutable object keys** — archives land at
  `<task-id>/<timestamp>/backup.tar` with a `manifest.json` truth record
  beside each archive; conditional PUTs refuse overwrites
- **Local MinIO fixture** — `deployments/docker-compose.yml` provides a
  disposable MinIO with a `backups` bucket for development

### Known Limitations

- Tasks and jobs are kept in memory only and are lost on restart
- Runs are manual only; the stored `schedule` field is not yet fired
  (no cron scheduler)
- Archives are raw tar only; compression, encryption, and multipart
  scheduling are planned for later waves
