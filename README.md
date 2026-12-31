# agent-file

BackupFlex directory backup agent: backs up a directory as a tar stream to
S3-compatible object storage, driven over a small REST API.

<p align="right">(<a href="#readme-top">back to top</a>)</p>

## Table of Contents

- [agent-file](#agent-file)
  - [Table of Contents](#table-of-contents)
  - [About The Project](#about-the-project)
    - [Features](#features)
    - [Built With](#built-with)
  - [Getting Started](#getting-started)
    - [Prerequisites](#prerequisites)
    - [Installation](#installation)
    - [Local MinIO](#local-minio)
  - [Usage](#usage)
    - [Run the server](#run-the-server)
    - [Create a task and run a backup](#create-a-task-and-run-a-backup)
    - [API reference](#api-reference)
    - [File source configuration](#file-source-configuration)
    - [Object layout](#object-layout)
  - [Configuration](#configuration)
    - [`STORAGE__URL` grammar](#storage__url-grammar)
  - [Limitations](#limitations)
  - [Roadmap](#roadmap)
  - [Contributing](#contributing)
  - [License](#license)
  - [Contact](#contact)
  - [Acknowledgments](#acknowledgments)

<p align="right">(<a href="#readme-top">back to top</a>)</p>

## About The Project

`agent-file` is a standalone Go service that archives a directory tree to
S3-compatible storage (MinIO locally, S3 in production). Work is described
as *tasks* and executed as immutable *jobs*: a task names a source
directory, and a manual run streams that directory as a tar archive into a
bucket, then writes a `manifest.json` beside the archive recording the
object key, size, and SHA-256 digests.

State is kept in memory for now; the service is a loopback MVP
(`127.0.0.1:3000`, no authentication) intended to run next to the data it
backs up.

### Features

- REST API for backup tasks and jobs (`/api/v1/tasks`, `/api/v1/jobs`)
- Directory backup as a tar stream with symlink confinement: reads never
  escape the configured root, symlinked roots are rejected, symlinks
  inside the tree are stored as symlink entries
- Include/exclude glob filters on files and symlinks (excludes win)
- Object storage over S3-compatible endpoints via a single URL
  (`STORAGE__URL`); credentials from the URL or the `AWS_*` environment,
  never anonymous, never logged
- Conditional PUT: an existing object key is never overwritten
- Per-job `manifest.json` truth record beside every archive
- Health endpoints, Prometheus metrics, and OpenAPI docs

### Built With

- [Go](https://go.dev/) 1.26.7+
- [Fiber](https://github.com/gofiber/fiber) v3 — HTTP server
- [Uber Fx](https://github.com/uber-go/fx) — dependency injection
- [urfave/cli](https://github.com/urfave/cli) v3 — CLI shell
- [minio-go](https://github.com/minio/minio-go) — S3 client
- [Swagger / swaggo](https://github.com/swaggo/swag) — OpenAPI docs

<p align="right">(<a href="#readme-top">back to top</a>)</p>

## Getting Started

### Prerequisites

- Go 1.26.7 or later
- `golangci-lint` v2.14.0 or later (for `make lint`)
- `swag` CLI (for `make gen`): `go install github.com/swaggo/swag/cmd/swag@latest`
- Docker with the Compose plugin (for the local MinIO fixture)
- An S3-compatible bucket reachable from the agent. For local development,
  the MinIO fixture below provides one.

### Installation

1. Clone the repository, then download dependencies:

   ```sh
   git clone https://github.com/backupflex/agent-file.git
   cd agent-file
   make deps
   ```

2. Configure the environment (storage URL with credentials):

   ```sh
   cp .env.example .env   # then fill in STORAGE__URL / AWS_* credentials
   ```

3. Build:

   ```sh
   make build   # produces bin/agent-file (BINARY_NAME = basename of PWD)
   ```

### Local MinIO

A disposable MinIO fixture with a `backups` bucket is provided for local
development:

```sh
docker compose -f deployments/docker-compose.yml up -d
curl -sf http://127.0.0.1:9000/minio/health/live
```

The fixture reads `AWS_ACCESS_KEY_ID` / `AWS_SECRET_ACCESS_KEY` from the
environment and falls back to the dev-only placeholders `minioadmin` /
`minioadmin`; never use those defaults outside local development.
Tear down with `docker compose -f deployments/docker-compose.yml down -v`
(removes the data volume).

With MinIO running, the default `STORAGE__URL` in `.env.example` matches
the fixture: bucket `backups`, endpoint `http://127.0.0.1:9000`. The
bucket must exist before the first run — the agent never creates buckets.

<p align="right">(<a href="#readme-top">back to top</a>)</p>

## Usage

### Run the server

```sh
./bin/agent-file serve        # default command; `serve` may be omitted
curl -sf http://127.0.0.1:3000/health
curl http://127.0.0.1:3000/api/v1/docs/
```

Useful endpoints:

- Health: `/health`, `/health/live`, `/health/ready`, `/health/startup`
- Metrics: `/metrics`
- OpenAPI docs: `/api/v1/docs`

### Create a task and run a backup

```sh
# Create a task (201; omit "id" to have one generated)
curl -s -X POST http://127.0.0.1:3000/api/v1/tasks \
  -H 'Content-Type: application/json' \
  -d '{"id":"my-backup","source":{"type":"file","config":{"path":"/tmp/wave1-demo"}}}'

# Admit a manual run (202; one running job per task)
curl -s -X POST http://127.0.0.1:3000/api/v1/tasks/my-backup/run

# Poll the job until status is "ready" (or "failed")
curl http://127.0.0.1:3000/api/v1/jobs/<job-id>
```

A ready job reports `size_bytes` and the `sha256` digest of the stored
object (`sha256` equals `object_sha256`; `content_sha256` is the digest of
the tar stream). The archive and its `manifest.json` land in the bucket
under the key layout below.

Hand-written request examples, including negative cases, live in
[`requests.http`](requests.http).

### API reference

All task/job routes are under `/api/v1`. There is no authentication.

| Method & path          | Purpose                                           | Success |
| ---------------------- | ------------------------------------------------- | ------- |
| `POST /tasks`          | Create a task (`id` optional; generated if empty) | 201     |
| `GET /tasks`           | List tasks                                        | 200     |
| `GET /tasks/{id}`      | Get one task                                      | 200     |
| `PUT /tasks/{id}`      | Replace a task's source/schedule (path id wins)   | 200     |
| `DELETE /tasks/{id}`   | Delete a task definition (job history retained)   | 204     |
| `POST /tasks/{id}/run` | Admit one manual backup run                       | 202     |
| `GET /jobs`            | List jobs                                         | 200     |
| `GET /jobs/{id}`       | Get one job                                       | 200     |

Errors are JSON `{"code": <status>, "message": "..."}` with status
400 (invalid payload), 404 (unknown task/job), or 409 (duplicate task id,
or a job already pending/running for the task). A `POST /tasks/{id}/run`
202 acknowledges admission only — poll `GET /jobs/{id}` for the terminal
state (`ready` or `failed`).

Task payload:

```json
{
  "id": "my-backup",
  "source": {
    "type": "file",
    "config": { "path": "/data", "includes": ["*.txt"], "excludes": ["*.log"] }
  },
  "schedule": ""
}
```

Job fields: `id`, `task_id`, `trigger` (`manual`), `status` (`pending`,
`running`, `ready`, `failed`), `started_at`, `finished_at`, `size_bytes`,
`content_sha256`, `object_sha256`, `sha256`, `error`.

### File source configuration

The only source type is `file`. Its `config` object:

| Field      | Required | Description                                                                                               |
| ---------- | -------- | --------------------------------------------------------------------------------------------------------- |
| `path`     | yes      | Directory to back up. Must exist, be a directory, and not be a symlink.                                   |
| `includes` | no       | Glob patterns (`path.Match`); a file/symlink must match one to be stored. Empty means include everything. |
| `excludes` | no       | Glob patterns; matches are dropped. Excludes win over includes.                                           |

Patterns are matched against the slash-separated relative path and against
the base name. Directories are always stored as structural tar entries so
the archive keeps its shape. Symlinks inside the tree are never followed —
they are stored as symlink entries with the target verbatim. Rejected at
create time: empty `path`, non-compiling or empty patterns, a root whose
cleaning changes it and which contains a `..` element, and any source type
other than `file` (400).

### Object layout

Each run writes one archive and one manifest, with conditional PUTs (an
existing key is never overwritten; a same-second collision fails the job):

```
[<endpoint-path>/]<task-id>/<YYYY-MM-DDTHHMMSSZ>/backup.tar
[<endpoint-path>/]<task-id>/<YYYY-MM-DDTHHMMSSZ>/manifest.json
```

`<endpoint-path>` is present only when the `STORAGE__URL` endpoint has a
non-root path (e.g. `https://host/base` → prefix `base/`); it is not part
of the HTTP endpoint. `manifest.json` records `schema_version`, `task_id`,
`job_id`, `created_at`, the source origin (type + echoed config),
`tool_version`, `method` (`{"compress": false, "encrypt": false}` — raw
tar only), `content_sha256`, the post-commit `object` facts (key, size,
`object_sha256`), and `status`.

<p align="right">(<a href="#readme-top">back to top</a>)</p>

## Configuration

Configuration is loaded from, in increasing precedence order: YAML file
(`CONFIG_PATH`), `.env` file in the working directory, then real
environment variables. Names below use the `__` separator (e.g.
`STORAGE__URL` ↔ config key `storage.url`).

Only `STORAGE__URL` is required — everything else has a built-in default.
See [`.env.example`](.env.example) for the full list of variables,
formats, and defaults.

| Variable       | Default                                                                                                | Description                                                                                                                                             |
| -------------- | ------------------------------------------------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `STORAGE__URL` | `s3://backups?endpoint=http%3A%2F%2F127.0.0.1%3A9000&region=us-east-1&force_path_style=true&tls=false` | Object storage URL (see below). The built-in default carries no credentials and fails fast at startup until a complete credential source is configured. |

### `STORAGE__URL` grammar

```
s3://<bucket>?endpoint=<url-escaped endpoint>&region=<region>&force_path_style=<bool>&tls=<bool>&access_key_id=<id>&secret_access_key=<secret>&session_token=<token>
```

The bucket is the URL host. `endpoint` is required and URL-escaped (e.g.
`http%3A%2F%2F127.0.0.1%3A9000`); unknown or duplicate query keys are
rejected. `region` is optional: absent means empty/auto-locate,
present-but-empty is a startup error. `force_path_style` defaults to
`true`. `tls` defaults to the endpoint scheme (https = true); an explicit
`tls` must agree with the scheme, and plain http is rejected for
non-loopback endpoints (loopback http is fine for MinIO). A non-root
endpoint path becomes the object key prefix in the bucket.

Credentials (first matching source wins; sources are never mixed and a
session token is only valid together with its pair):

1. A complete `AWS_*` pair in the real process environment:
   `AWS_ACCESS_KEY_ID` (or `AWS_ACCESS_KEY`) + `AWS_SECRET_ACCESS_KEY`
   (or `AWS_SECRET_KEY`), optional `AWS_SESSION_TOKEN`. A `.env` entry
   does not supply these unless it was exported first.
2. A complete URL pair: `access_key_id` + `secret_access_key`, optional
   `session_token`.

A partial source (key without secret, token without its pair) is a startup
error, as is having no credentials at all — the agent never runs
anonymously. Credentials and the raw URL are never logged; log
representations redact credential values. The bucket must already exist.

## Limitations

Current Wave 1 scope, stated plainly so callers do not over-rely on it:

- Tasks and jobs are kept **in memory only** — a restart loses all task
  definitions and job history.
- Runs are **manual only**. The `schedule` field is stored on the task
  but never fired; there is no cron scheduler yet.
- Archives are **raw tar only** (`backup.tar`, method none). Compression
  (zstd), encryption (AES-GCM), and multipart scheduling belong to later
  waves.
- Object keys are **second-granularity** timestamps; two runs of the same
  task started in the same second collide, and the second fails instead
  of overwriting.
- No authentication on the HTTP API — keep the server on loopback or
  behind a trusted proxy.

## Roadmap

- Persistence for tasks and jobs (replace the in-memory store)
- Scheduled (cron) runs alongside manual runs
- Compression (zstd) and encryption (AES-GCM) pipeline methods
- Authentication for the HTTP API

See the [open issues](https://github.com/backupflex/agent-file/issues) for
the full list of proposed features.

<p align="right">(<a href="#readme-top">back to top</a>)</p>

## Contributing

1. Fork the project
2. Create your feature branch (`git checkout -b feature/AmazingFeature`)
3. Make your changes and run the quality gates:

   ```sh
   make fmt      # format (also regenerates swagger docs)
   make lint     # golangci-lint run --timeout=5m
   make test     # go test -race -shuffle=on -count=1 -coverprofile
   make coverage
   ```

4. Commit your changes (`git commit -m 'Add some AmazingFeature'`)
5. Push to the branch (`git push origin feature/AmazingFeature`)
6. Open a Pull Request

If you have a suggestion that would make this better, please fork the
repo and create a pull request, or open an issue with the tag "enhancement".

<p align="right">(<a href="#readme-top">back to top</a>)</p>

## License

Distributed under the Apache 2.0 License. See `LICENSE` for more
information.

<p align="right">(<a href="#readme-top">back to top</a>)</p>

## Contact

Project Link: [https://github.com/backupflex/agent-file](https://github.com/backupflex/agent-file)

<p align="right">(<a href="#readme-top">back to top</a>)</p>

## Acknowledgments

- [Best README Template](https://github.com/othneildrew/Best-README-Template)
- [Go Fiber](https://github.com/gofiber/fiber)
- [Uber Fx](https://github.com/uber-go/fx)
- [MinIO Go client](https://github.com/minio/minio-go)
