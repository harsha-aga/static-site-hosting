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

**Deployment ids are time-sortable**, e.g. `20261210T150405-a1b2c3d4`: a UTC timestamp plus 4 random bytes, so two uploads in the same second don't collide and ids sort in upload order.

## Scope

Uploads must contain pre-built static output. The server never runs `npm install` or any other user code.

## With more time

- Object storage (e.g. S3) and a CDN in front instead of local disk
- Authentication and per-site API keys
- An optional sandboxed build step for projects that need compiling
- Garbage collection of old deployments, keeping the last N for rollback
- Custom domains
