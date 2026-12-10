# Static Site Hosting API

[![CI](https://github.com/harsha-aga/static-site-hosting/actions/workflows/ci.yml/badge.svg)](https://github.com/harsha-aga/static-site-hosting/actions/workflows/ci.yml)

A Go backend that hosts static websites. Upload a zip of pre-built HTML, CSS and JavaScript, and the server stores it as a deployment and serves it in the browser. Every upload is kept, so you can preview a version before it goes live and roll back instantly.

Built for the BigCommerce coding assignment; the original brief is in [ASSIGNMENT.md](ASSIGNMENT.md). Design decisions and trade-offs are in [NOTES.md](NOTES.md).

## Features

- **Upload** a zip and have it served at `/s/{site}/`
- **Safe extraction**: blocks path traversal ("zip slip"), absolute paths and symlinks; caps file count and size (including zip bombs); handles macOS wrapper folders and `__MACOSX` junk
- **Atomic deploys**: a deployment appears all at once or not at all
- **Deployment history** with a status for every upload (`ready` or `failed`)
- **Preview URLs** for any ready deployment, live or not
- **Instant rollback** by switching which deployment is live; no files are copied
- **Stage a release** with `?activate=false`, preview it, then promote it

## Requirements

- Go 1.24.4 or higher
- A C compiler, needed by the SQLite driver (`mattn/go-sqlite3` uses cgo)
  - macOS: Xcode Command Line Tools (`xcode-select --install`)
  - Linux: `gcc` (e.g. `apt install build-essential`)

## Run

```bash
go mod tidy
go run ./cmd/main.go
```

The server listens on `http://localhost:8080`. The first build takes a minute while SQLite compiles. Press Ctrl+C to stop it; uploads already in progress are allowed to finish first.

Options:

| Flag | Default | Meaning |
| --- | --- | --- |
| `-addr` | `:8080` | Address to listen on |
| `-db` | `./db/database.db` | SQLite database file |
| `-data` | `./data` | Folder for deployment files |

For example, `go run ./cmd/main.go -addr :9090` runs on port 9090.

Each request is logged when it finishes, with its status, duration, size and a request id:

```
2026/12/10 13:47:39 GET /s/demo/ 200 412µs 780B id=3f9a2c1d
```

The same id is returned in the `X-Request-ID` response header, so a request seen in a browser or `curl -i` can be matched to its log line.

Data is stored locally and persists across restarts:

- `db/database.db`: sites and deployments (SQLite)
- `data/{site}/{deploymentId}/`: each deployment's files

To start from a clean slate, stop the server and run `rm -rf data db/database.db`.

## Test

```bash
go test ./...
```

Add `-race` to also check for unsafe concurrent memory access. GitHub Actions runs formatting checks, `go vet` and the full test suite with `-race` on every push (see the badge above). The tests cover safe extraction, serving, the HTTP API end to end on a real SQLite database, concurrent requests, and the real server over TCP (restarts, graceful shutdown and slow clients). See [NOTES.md](NOTES.md#testing) for what each test file checks.

## Quick start

Run these from the project root while the server is running. The example bundles are in `examples/`.

```bash
# Create a site
curl -X POST localhost:8080/sites -d '{"name":"demo"}'

# Deploy the simple example; it goes live immediately
curl -F file=@examples/simple-bundle.zip localhost:8080/sites/demo/deployments
```

Open http://localhost:8080/s/demo/ to see the site.

### Stage, preview, promote and roll back

```bash
# Upload a new version without making it live
curl -F file=@examples/complex-bundle.zip "localhost:8080/sites/demo/deployments?activate=false"

# List deployments, newest first; each ready one has a preview_url
curl localhost:8080/sites/demo/deployments
```

Open `http://localhost:8080` + the new deployment's `preview_url` to check it, while `/s/demo/` still serves the old version.

```bash
# Promote the new version
curl -X POST localhost:8080/sites/demo/deployments/{NEW_ID}/activate

# Roll back to the previous version
curl -X POST localhost:8080/sites/demo/deployments/{OLD_ID}/activate
```

## API

| Method | Path | Description | Success | Errors |
| --- | --- | --- | --- | --- |
| `POST` | `/sites` | Create a site. Body: `{"name": "my-site"}` | 201 | 400 invalid name, 409 name taken |
| `GET` | `/sites/{name}` | Site details, including the active deployment id | 200 | 404 |
| `POST` | `/sites/{name}/deployments` | Upload a zip as multipart field `file`. Goes live unless `?activate=false` | 201 | 400 invalid bundle, 404 unknown site, 413 too large |
| `GET` | `/sites/{name}/deployments` | Deployment history, newest first | 200 | 404 |
| `POST` | `/sites/{name}/deployments/{id}/activate` | Make a ready deployment live (promote or roll back) | 200 | 404 unknown deployment, 409 not ready |
| `GET` | `/s/{name}/{path}` | Serve the live site | 200 | 404 |
| `GET` | `/p/{name}/{id}/{path}` | Preview a specific ready deployment | 200 | 404 |

Site names are 1–63 characters of lowercase letters, digits and hyphens. API errors are JSON: `{"error": "..."}`.

### Example responses

`POST /sites/demo/deployments`:

```json
{
  "id": "20261210T080658-6635b57d",
  "site_name": "demo",
  "status": "ready",
  "file_count": 4,
  "size_bytes": 27386,
  "created_at": "2026-12-10T08:06:58.384744Z",
  "active": true,
  "preview_url": "/p/demo/20261210T080658-6635b57d/"
}
```

A rejected upload is still recorded, with status `failed`:

```json
{
  "deployment_id": "20261210T080733-fff7f2b7",
  "error": "invalid bundle: not a valid zip file"
}
```

## Upload rules

A bundle is rejected (400) if it:

- is not a valid zip
- contains a path that escapes the site folder (`../`, absolute paths) or a symlink
- has no `index.html` at its root (a single top-level wrapper folder is stripped first)
- contains duplicate file names
- has more than 1,000 files or more than 100 MB uncompressed

The upload itself is limited to 50 MB (413). Bundles must contain pre-built output: the server never runs build tools or any user code.

## Project structure

```
cmd/main.go              Entry point: flags, timeouts, graceful shutdown, wiring
models/models.go         Site and Deployment types
services/db.go           Opens SQLite with the settings the app relies on
services/store.go        All database access (SQLite)
services/storage.go      Safe zip extraction to disk
routes/sites.go          Site and upload endpoints
routes/deployments.go    History, activate (rollback) and preview endpoints
routes/serve.go          Serving deployment files to the browser
middleware/              Request logging with status, duration and request ids
examples/                Example site bundles
```

## Limitations and next steps

This runs on a single machine with local disk and SQLite, and sites are served under a path prefix rather than their own subdomains. [NOTES.md](NOTES.md) covers the trade-offs and what I'd do with more time, including object storage with a CDN, per-site subdomains, authentication, and cleanup of old deployments.
