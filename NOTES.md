# Design notes

A backend for hosting static websites: upload a zip of pre-built HTML/CSS/JS, store each upload as a deployment, and serve the live one in a browser.

## Architecture

| Layer | Location | Responsibility |
| --- | --- | --- |
| Entry point | `cmd/main.go` | Opens the database, creates the store, registers routes |
| Models | `models/models.go` | `Site` and `Deployment` data shapes, deployment statuses |
| Store | `services/store.go` | All database access; handlers never write SQL |
| Routes | `routes/` | HTTP handlers |
| Middleware | `middleware/` | Request logging |

Data lives in two places:

- **Metadata** (sites, deployments, which deployment is live) in SQLite at `db/database.db`
- **Site files** on disk under `data/{site}/{deploymentId}/`

## API

| Method | Path | Does | Errors |
| --- | --- | --- | --- |
| POST | `/sites` | Create a site from `{"name": "my-site"}` | 400 invalid name, 409 name taken |
| GET | `/sites/{name}` | Site details, including the active deployment id | 404 unknown site |
| POST | `/sites/{name}/deployments` | Upload a zip (multipart field `file`); it goes live on success | 400 bad zip, 404 unknown site, 413 too large |

Errors are JSON: `{"error": "..."}`. Server errors (500) are logged in full but return only a generic message, so internal paths or SQL never reach the client.

## Data model

- `sites`: `name` (primary key), `active_deployment_id` (nullable), `created_at`
- `deployments`: `id` (primary key), `site_name` (references `sites`), `status`, `file_count`, `size_bytes`, `created_at`

A deployment moves through `uploading` → `ready`, or `uploading` → `failed`.

## Decisions and trade-offs

**The database persists across restarts.** The starter deleted `db/database.db` on every start. I removed that, because the site files on disk also persist. Wiping only the database would leave orphaned files on disk that nothing points to, and a hosting platform should keep serving sites after a restart. `main.go` creates the `db/` folder if it is missing, so a fresh clone runs without setup.

**One store owns all SQL.** Handlers call methods like `CreateSite` and `SetActiveDeployment` and never build queries. This keeps HTTP concerns separate from storage and makes each layer testable on its own. All queries use `?` placeholders, so user input never becomes part of the SQL text.

**Duplicate site names are rejected atomically.** `CreateSite` uses `INSERT ... ON CONFLICT(name) DO NOTHING` and checks the affected row count. There is no "check, then insert" gap where two simultaneous requests could both succeed.

**Only valid deployments can go live.** `SetActiveDeployment` updates the site only if the deployment belongs to that site and has status `ready`. A failed upload, or another site's deployment, can never be made live, including through a rollback request.

**Foreign keys are enforced.** SQLite ignores `REFERENCES` constraints unless `_foreign_keys=on` is set on the connection, so a deployment can't point at a site that doesn't exist.

**Site names are restricted** to lowercase letters, digits and hyphens (1–63 characters). Site names become folder names and URL segments, so this rules out `/`, `..` and other path tricks at the boundary.

**Uploads are checked fully before anything is written.** `services/storage.go` validates every zip entry first, then extracts. It rejects path traversal ("zip slip", e.g. `../evil.txt`) and absolute paths using `filepath.IsLocal`, then double-checks each final path stays inside the deployment folder. It also rejects symlinks (which could point anywhere on the server), duplicate entries, more than 1,000 files, and bundles without `index.html` at the root.

**Size is limited twice.** The upload itself is capped at 50 MB with `http.MaxBytesReader`. The uncompressed total is capped at 100 MB by counting bytes as they are copied, not by trusting the size the zip header claims, which stops zip bombs.

**Wrapper folders and OS junk are handled.** Zipping a folder on a Mac puts everything under one top-level folder (both example bundles do) and adds `__MACOSX/` and `._*` files. If every file shares one top-level folder, it is stripped so `index.html` lands at the root; macOS and Windows junk files are skipped.

**Deploys are atomic.** Files are extracted into a hidden `data/{site}/.tmp-{id}/` folder and moved into place with a single `os.Rename` only when everything succeeded. On any failure the temp folder is deleted, so a half-written deployment never exists at its real path.

**Failed uploads stay in the history.** A deployment row is created as `uploading` before extraction and becomes `ready` or `failed`. Keeping failed attempts makes the history honest and debuggable.

**A successful upload goes live immediately.** This is the simplest useful default. Rollback (activating an earlier ready deployment) covers a bad release.

**Deployment ids are time-sortable**, e.g. `20261210T150405-a1b2c3d4`: a UTC timestamp plus 4 random bytes, so two uploads in the same second don't collide and ids sort in upload order.

## Scope

Uploads must contain pre-built static output. The server never runs `npm install` or any other user code.

## Trade-offs and known limitations

| Choice | What it buys | What it costs |
| --- | --- | --- |
| SQLite + local disk | Zero setup; runs anywhere the starter runs | Single machine: no horizontal scaling, and a disk failure loses every site |
| Database persists across restarts | Sites keep serving after a restart; DB and disk agree | No clean slate per run; manual testing needs `rm -rf data db/database.db` |
| Strict site names | Names are safe as folder names and URL segments | No spaces or capitals; a separate display name would be needed |
| Reject the whole bundle on one unsafe file | Simple, safe, clear error | One odd file blocks the deploy |
| Strip a single wrapper folder | Zips made by compressing a folder just work | A site that intentionally lives in one folder is flattened |
| Fixed limits (50 MB upload, 100 MB unzipped, 1,000 files) | Protects disk and memory from huge uploads and zip bombs | Large legitimate sites are refused; limits are not configurable |
| Validate every entry, then extract | Bad zips write nothing | The zip's file list is walked twice (negligible) |
| Temp folder + rename | A deployment appears all at once or not at all | A crash during extraction can leave a `.tmp-` folder behind |
| Keep failed deployments | Honest, debuggable history | History grows without bound |
| New uploads go live immediately | Simplest "deploy" behaviour | No review step before going live |
| Generic 500 responses | Internal paths and SQL never leak | Clients get less detail; operators rely on logs |

## With more time

- Object storage (e.g. S3) and a CDN in front instead of local disk, with metadata in Postgres, so servers are stateless and can scale out
- Authentication and per-site API keys
- An optional sandboxed build step for projects that need compiling
- Garbage collection of old deployments, keeping the last N for rollback, and pruning old failed attempts
- A startup sweep that removes leftover `.tmp-` folders from interrupted uploads
- Configurable size and file limits (per site or per plan)
- An `activate=false` upload option so a deployment can be previewed before going live
- Request ids in logs and error responses, to trace a failure from the client to the server log
- Custom domains
