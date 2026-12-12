# Design notes

A backend for hosting static websites: upload a zip of pre-built HTML/CSS/JS, store each upload as a deployment, and serve the live one in a browser.

## Scope

I built the assignment in two phases, and the commit history shows them in order.

**1. The core: what the brief asks for.** Upload a zip, extract it safely, track deployments and site metadata, and serve the live site, plus the two extras the brief suggests: preview URLs and rollback. This is the heart of the submission:

| Feature | Where |
| --- | --- |
| Sites with a title and description, and deployments, in SQLite | `services/store.go`, `models/models.go` |
| Safe zip extraction | `services/storage.go` |
| Site endpoints (create, view, update details) and upload | `routes/sites.go` |
| Serving the live site, with caching that survives rollback | `routes/serve.go` |
| Deployment history, previews and rollback | `routes/deployments.go` |
| Tests for all of the above | `services/storage_test.go`, `routes/serve_test.go`, `routes/api_test.go` |

**2. Hardening: beyond the brief.** Once the core worked end to end, I went back over the "known limitations" and closed the ones a real hosting service couldn't ship with, one commit each:

- An API key for deploying and managing sites (viewing stays public)
- Retention: each site keeps its newest 10 deployments plus the live one, and deployments can be deleted
- Recovery from uploads interrupted by a crash
- Server timeouts and graceful shutdown
- Explicit SQLite settings, with concurrency tests run under the race detector
- Request logging with status, duration and request ids
- Unit tests for the store and helpers, end-to-end tests against a real server, and CI on every push

Testing this phase was worthwhile in itself: a stress test of concurrent uploads found a real race between pruning and publishing, described under Decisions.

**Not built, on purpose.** Per-site subdomains, a health-check endpoint, a Docker image and gzip compression would all help in production, but none changes what the brief evaluates, and each is more surface to get wrong. They're under "With more time". Uploads must also contain pre-built output: the server never runs `npm install` or any other user code, because building untrusted projects safely needs sandboxing that is a project of its own.

## Architecture

| Layer | Location | Responsibility |
| --- | --- | --- |
| Entry point | `cmd/main.go` | Flags, startup recovery, timeouts, graceful shutdown; wires everything together |
| Models | `models/models.go` | `Site` and `Deployment` data shapes, deployment statuses |
| Database | `services/db.go`, `services/store.go` | Opening SQLite with the right settings; all SQL (handlers never write any) |
| Disk storage | `services/storage.go` | Safe extraction into `data/{site}/{id}/`, removing deployments and leftovers |
| HTTP API | `routes/sites.go`, `routes/deployments.go`, `routes/auth.go` | Site, upload, history, activate and delete endpoints; the API key check |
| Serving | `routes/serve.go` | Live sites at `/s/` and previews at `/p/` |
| Middleware | `middleware/` | Request logging with request ids |

A request flows through the layers in one direction: middleware → routes → services → SQLite and disk. Routes decide what HTTP status to return; services know nothing about HTTP.

Data lives in two places:

- **Metadata** (sites, deployments, which deployment is live) in SQLite at `db/database.db`
- **Site files** on disk under `data/{site}/{deploymentId}/`

## API

| Method | Path | Does | Errors |
| --- | --- | --- | --- |
| POST | `/sites` | Create a site from `{"name": "my-site", "title": "...", "description": "..."}` (title and description optional) | 400 invalid name or details, 409 name taken |
| GET | `/sites/{name}` | Site details: title, description and the active deployment id | 404 unknown site |
| PATCH | `/sites/{name}` | Change the title and/or description; omitted fields keep their values | 400 invalid details or rename attempt, 404 unknown site |
| POST | `/sites/{name}/deployments` | Upload a zip (multipart field `file`); it goes live on success, unless `?activate=false` | 400 bad zip, 404 unknown site, 413 too large |
| GET | `/sites/{name}/deployments` | Deployment history, newest first, each with `active` and `preview_url` | 404 unknown site |
| POST | `/sites/{name}/deployments/{id}/activate` | Make a ready deployment live (rollback or promote) | 404 unknown site or deployment, 409 not ready |
| DELETE | `/sites/{name}/deployments/{id}` | Delete a deployment and its files (204) | 404 unknown site or deployment, 409 live or still uploading |
| GET | `/s/{name}/{path}` | Serve the live site in a browser (`/s/{name}` redirects to `/s/{name}/`) | 404 unknown site, no live deployment, or missing file |
| GET | `/p/{name}/{id}/{path}` | Preview any ready deployment, live or not | 404 unknown or not-ready deployment |

All `/sites` endpoints require `Authorization: Bearer <API key>` (401 otherwise); `/s/` and `/p/` are public. Errors are JSON: `{"error": "..."}`. Server errors (500) are logged in full but return only a generic message, so internal paths or SQL never reach the client.

## Data model

- `sites`: `name` (primary key), `title`, `description`, `active_deployment_id` (nullable), `created_at`
- `deployments`: `id` (primary key), `site_name` (references `sites`), `status`, `file_count`, `size_bytes`, `created_at`

A deployment moves through `uploading` → `ready`, or `uploading` → `failed`.

## Decisions and trade-offs

**The database persists across restarts.** The starter deleted `db/database.db` on every start. I removed that, because the site files on disk also persist. Wiping only the database would leave orphaned files on disk that nothing points to, and a hosting platform should keep serving sites after a restart. `main.go` creates the `db/` folder if it is missing, so a fresh clone runs without setup.

**One store owns all SQL.** Handlers call methods like `CreateSite` and `SetActiveDeployment` and never build queries. This keeps HTTP concerns separate from storage and makes each layer testable on its own. All queries use `?` placeholders, so user input never becomes part of the SQL text.

**Duplicate site names are rejected atomically.** `CreateSite` uses `INSERT ... ON CONFLICT(name) DO NOTHING` and checks the affected row count. There is no "check, then insert" gap where two simultaneous requests could both succeed.

**Only valid deployments can go live.** `SetActiveDeployment` updates the site only if the deployment belongs to that site and has status `ready`. A failed upload, or another site's deployment, can never be made live, including through a rollback request.

**One function opens the database, for the server and the tests.** `services.OpenDB` applies three SQLite settings, and `services/db_test.go` asks SQLite directly that each is really on:

- **Foreign keys on.** SQLite ignores `REFERENCES` constraints unless enabled, so without it a deployment could point at a site that doesn't exist.
- **A 5-second busy timeout.** SQLite allows one write at a time. With the timeout, concurrent uploads and rollbacks wait their turn instead of failing with `database is locked`. The driver already defaults to 5 seconds; I state it explicitly so the app doesn't silently depend on a driver default.
- **WAL journal mode.** Page views can read while an upload is writing, instead of waiting for it.

**Concurrency was tested, not assumed.** `routes/concurrency_test.go` fires 20 simultaneous requests at once: uploads mixed with page views, the same site name created 20 times, and rapid promote/rollback switches. Run with Go's race detector (`go test -race`), every request succeeds, exactly one site is created (the rest get 409), and exactly one deployment ends up live. These tests passed before the explicit database settings were added, which showed the driver's default timeout was already preventing lock errors; the settings make that guarantee explicit.

**Site names are restricted** to lowercase letters, digits and hyphens (1–63 characters). Site names become folder names and URL segments, so this rules out `/`, `..` and other path tricks at the boundary.

**Uploads are checked fully before anything is written.** `services/storage.go` validates every zip entry first, then extracts. It rejects path traversal ("zip slip", e.g. `../evil.txt`) and absolute paths using `filepath.IsLocal`, then double-checks each final path stays inside the deployment folder. It also rejects symlinks (which could point anywhere on the server), duplicate entries, more than 1,000 files, and bundles without `index.html` at the root.

**Size is limited twice.** The upload itself is capped at 50 MB with `http.MaxBytesReader`. The uncompressed total is capped at 100 MB by counting bytes as they are copied, not by trusting the size the zip header claims, which stops zip bombs.

**Wrapper folders and OS junk are handled.** Zipping a folder on a Mac puts everything under one top-level folder (both example bundles do) and adds `__MACOSX/` and `._*` files. If every file shares one top-level folder, it is stripped so `index.html` lands at the root; macOS and Windows junk files are skipped.

**Deploys are atomic.** Files are extracted into a hidden `data/{site}/.tmp-{id}/` folder and moved into place with a single `os.Rename` only when everything succeeded. On any failure the temp folder is deleted, so a half-written deployment never exists at its real path.

**Interrupted uploads are cleaned up on startup.** If the server crashes or is killed mid-upload, it leaves a half-written `.tmp-{id}` folder and a deployment stuck at `uploading`. Before accepting requests, the server deletes leftover temp folders and marks `uploading` deployments as `failed`. This is safe only at startup, when no upload can be running, which is why it isn't done while serving.

**Failed uploads stay in the history.** A deployment row is created as `uploading` before extraction and becomes `ready` or `failed`. Keeping failed attempts makes the history honest and debuggable.

**A successful upload goes live immediately, unless `?activate=false`.** Going live is the simplest useful default. With `?activate=false` the deployment is stored and viewable at its preview URL but not live, so it can be checked first and promoted with the activate endpoint.

**Rollback is a pointer change.** Every deployment's files stay on disk, and a site only stores which one is live. Activating an older deployment updates that one field, so a rollback is instant and copies no files. Only `ready` deployments of the same site can be activated; the activate endpoint returns 409 for a `failed` one, and the store enforces the same rule in SQL.

**Old deployments are pruned automatically.** Keeping every deployment made rollback instant but let disk use grow forever. After each successful upload, a site keeps its newest N deployments (`-keep`, default 10) plus the live one, which may be older after a rollback; everything else is deleted. That bounds disk use while keeping a rollback window of the last 10 versions. Deployments can also be deleted one at a time with `DELETE`.

**Deleting is safe against rollbacks and partial failures.** The live deployment can't be deleted (409: activate another first), and neither can one still uploading. The "not live" check and the delete are a single SQL statement, so a rollback arriving at the same moment can't make the deployment live between the check and the delete. The database row is deleted before the files: if removing the files then fails, the worst case is an unused folder on disk, whereas the reverse order could leave a `ready` deployment pointing at files that are gone. A pruning failure is logged but doesn't fail the upload that triggered it, since that upload already succeeded.

**Publishing an upload is one transaction (a race found by testing).** A stress test of 20 simultaneous uploads with a retention limit of 3 returned some 500s. An upload marked itself `ready` and then, as a separate step, made itself live. In the gap between the two, another upload finished and pruned: the first upload had *started* earlier, so it counted as old, and being ready but not yet live it was deleted. The first upload then failed to go live because its row was gone. The fix: `PublishDeployment` marks ready and activates in one transaction, so a deployment goes straight from `uploading` (never pruned) to live (never pruned). The handler also builds its response from data it already has instead of reading the row back. A staged upload (`?activate=false`) is ready but not live, so under very heavy concurrent uploads with a small limit it can be pruned as soon as it finishes; that follows the retention rule and is no longer an error. `TestConcurrentUploadsWithPruning` reproduces the race and now passes repeatedly under `-race`.

**Every deployment lookup is scoped to its site (no IDOR).** A deployment id never works alone: every query that reads, activates or deletes a deployment filters on both `id` and `site_name` (`WHERE id = ? AND site_name = ?`). So `/sites/a/deployments/{an id from site b}` is a 404, not a way to touch site b's history, and a test covers this. With one shared API key there is no "user A vs user B" yet: whoever holds the key manages every site. Once there are tenants, the same rule extends one level up: every lookup also filters on the owner, so an id from someone else's site behaves exactly like one that doesn't exist (404, never 403, so it doesn't confirm the site exists).

**Uploaded files are stored and served, never executed.** The server treats a bundle as bytes: there's no build step and nothing from the zip is ever run, and files are written without the execute bit (`0644`). Zip slip and symlinks are refused on upload, `os.OpenRoot` confines serving to the deployment's folder, and `nosniff` stops browsers from running a file as a different type. The remaining risk is to visitors, not the server: a site could host phishing pages or malware downloads. Real platforms answer that with scanning, Safe Browsing checks and abuse takedowns, none of which is built here.

**No per-client environment, on purpose.** Per-tenant containers or VMs isolate code that runs on the server, and serving static files runs none, so they would cost a process per mostly idle site and protect nothing. The isolation that matters here is different: browser origin (a subdomain per site), data ownership (per-tenant keys and owner checks), storage (quotas) and traffic (a CDN and per-tenant rate limits). A sandbox becomes necessary only with a build step (`npm install && npm run build` runs customer code), and then only for the build: its output is still static files served from shared infrastructure.

**Site metadata belongs to the site, not to a deployment.** The brief asks for metadata about the site. The platform records some itself (when the site was created, which deployment is live, and each deployment's status, size and file count), and users can add a title and description when creating a site and change them later with `PATCH`. They live on the `sites` row rather than with each upload, so a new upload or a rollback never undoes a title change. `PATCH` updates only the fields sent: in Go, pointer fields tell "not sent" apart from "sent as empty", so `{"description": ""}` clears the description and leaves the title alone. The name can't be changed with `PATCH` (400), because it is part of every URL of the site. Titles are one line of up to 100 characters and descriptions up to 1,000 (counting characters, not bytes), and request bodies reject unknown fields, so a typo like `"titel"` is reported instead of silently ignored.

**The schema migrates existing databases.** Adding the title and description columns meant databases created earlier already had a `sites` table without them, and `CREATE TABLE IF NOT EXISTS` doesn't change an existing table. On startup, the store checks the table's columns and adds any that are missing with `ALTER TABLE ... ADD COLUMN`, giving existing sites empty values. It's safe to run on every start. A full migration tool with numbered versions would be the next step if the schema kept changing.

**Previews reuse the serving code.** `/p/{name}/{id}/` serves a specific deployment through the same `serveFromDir` as the live site, so it behaves identically. The id comes from the URL, so it is looked up in the database (and must be `ready`) before it is ever used in a folder path. Preview responses carry `X-Robots-Tag: noindex` to keep them out of search engines.

**Sites are served under a path prefix, `/s/{name}/`.** This works on `localhost` with no DNS setup. Because the example sites use relative links (`style.css`, `images/sample1.jpg`), `/s/{name}` without a trailing slash redirects to `/s/{name}/`; otherwise the browser would resolve `style.css` to `/s/style.css` and the page would load unstyled. Subfolders get the same redirect. A real host would use a subdomain per site (`{name}.example.com`), which also isolates each site's cookies and scripts from the others.

**Serving cannot escape the deployment folder.** Files are opened through `os.OpenRoot` (Go 1.24), which confines every lookup to the deployment folder at the OS level, so neither `..` in a path nor a symlink can reach other files. This is defence in depth on top of rejecting symlinks at upload.

**Serving details.** A folder serves its `index.html`; a folder without one returns 404 rather than listing its files. A site's own `404.html` is used for missing pages when present. `http.ServeContent` sets `Content-Type` from the extension and handles HEAD and range requests. HTML is sent with `Cache-Control: no-cache` so the browser revalidates it on every visit, and every file gets `X-Content-Type-Options: nosniff` so browsers trust the declared type instead of guessing.

**Browser caching is keyed on the deployment, not on file timestamps.** Testing rollback exposed a bug: with `Last-Modified`, the browser asked "changed since 07:53?" after a rollback, and the older deployment's files really were older, so the server answered `304 Not Modified` and the browser kept showing the newer site (with broken images, since its files weren't in the old deployment). The fix sends an `ETag` built from the deployment id and the file path, and no `Last-Modified`. A deployment's files never change after upload, so the ETag changes exactly when a different deployment goes live. `TestServeRollbackIsNotCached` reproduces the bug and guards against it.

**The server has timeouts and shuts down gracefully.** A bare `http.ListenAndServe` has no timeouts, so a client that sends its request headers a byte at a time can hold a connection open forever ("Slowloris"), and enough of them exhaust the server. `main.go` sets `ReadHeaderTimeout` (10 s), generous `ReadTimeout`/`WriteTimeout` (5 min, since uploads can be up to 50 MB on a slow link) and an `IdleTimeout`. On Ctrl+C or `SIGTERM` the server stops accepting connections, lets in-flight requests such as uploads finish (up to 30 s), then closes the database. `cmd/main_test.go` checks both over real TCP connections.

**Deploying needs an API key; viewing doesn't.** Without auth, anyone who could reach the server could create sites, upload over someone's site or roll it back. Every `/sites` endpoint now requires `Authorization: Bearer <key>`, checked by one wrapper (`routes/auth.go`) applied where routes are registered, so a new endpoint can't silently skip it. Serving (`/s/`, `/p/`) stays public, since visitors must not need a key. Details:

- **Secure by default.** The key comes from `API_KEY` or `-api-key`. If neither is set the server generates a random 256-bit key and prints it, rather than running open. `run()` also refuses to start with an empty key, and an empty configured key rejects every request (fail closed).
- **Constant-time comparison.** `subtle.ConstantTimeCompare` takes the same time however much of a guess matches, so timing can't reveal the key byte by byte.
- **Environment variable preferred.** A flag's value appears in the process list (`ps`) for other users on the machine; an environment variable doesn't.
- **Rejected before the handler runs.** A request without the key never reaches the handler, so it can't have side effects; a test checks a rejected activate leaves the live site unchanged.

**Every request is logged with its outcome and an id.** One line per request after it finishes: method, path, status, duration, response size and a short random request id, e.g. `GET /s/demo/ 200 1.2ms 780B id=3f9a2c1d`. The id is also returned in an `X-Request-ID` header, so a failing request a user reports can be found in the logs. Capturing the status needs a small wrapper around `http.ResponseWriter`; it implements `Unwrap` so features like flushing still reach the real writer.

**Configuration via flags.** `-addr`, `-db` and `-data` override the defaults (`:8080`, `./db/database.db`, `./data`), so the server can run on another port or against other folders without code changes. The tests use this to run real servers on random ports with temp folders.

**Deployment ids are time-sortable**, e.g. `20261210T150405-a1b2c3d4`: a UTC timestamp plus 4 random bytes, so two uploads in the same second don't collide and ids sort in upload order.

## Testing

The tests run at three levels: unit tests of single functions with no database or network, integration tests that drive the real router, SQLite and disk together, and end-to-end tests that start the real server on a port. Run everything with `go test ./...`, or `go test -race ./...` to also check for unsafe concurrent memory access.

| File | What it covers |
| --- | --- |
| `services/storage_test.go` | Safe extraction: both example bundles, wrapper-folder stripping, and rejection of zip slip, absolute paths, symlinks, duplicates, missing `index.html`, non-zips, and file-count and size limits, each checked to leave nothing on disk |
| `routes/serve_test.go` | Serving from a folder: index files, redirects, 404s, no directory listings, custom `404.html`, headers, no escape via `..` or symlinks, and the rollback caching regression |
| `middleware/logging_middleware_test.go` | Each log line has the right status and size (including the implicit 200), every response gets a distinct `X-Request-ID` that appears in its log line, and flushing still works through the wrapper |
| `cmd/main_test.go` | The real server on a random port over real TCP: a site deployed over the network is still served after a restart, Ctrl+C lets an in-flight upload finish while refusing new connections, a client that stalls mid-request is disconnected, the API key is enforced over the network while sites stay public, the server refuses to start without a key, leftovers from a crash mid-upload are cleaned up on startup, and a bad address fails fast |
| `services/recovery_test.go` | Startup recovery: only `uploading` deployments are marked failed, only `.tmp-` folders are removed, and a missing data folder is fine |
| `services/store_test.go` | Each `Store` method on its own: duplicate names give `ErrAlreadyExists`, the deployment lifecycle (`uploading` → `ready`/`failed`), lists are newest first, per site, and `[]` when empty, and activation is refused for uploading, failed, other-site or unknown deployments without changing what's live |
| `services/store_test.go` (deletion, pruning, publishing, site details) | Updating a site's details changes only the fields given and an empty string clears one; Publishing marks ready and, optionally, live in one step and only works on an `uploading` deployment of the same site; Deleting refuses the live deployment, one still uploading, other sites' and unknown ids; pruning keeps the newest N plus the live one, is a no-op with `keep = 0`, and is idempotent |
| `services/names_test.go` | Title and description limits (one-line titles, character not byte counts), site name rules (including `../etc`, `a/b`, capitals and the 63-character limit) and deployment id format, time ordering and uniqueness |
| `services/db_test.go` | Migrating a database with the original schema adds the title and description columns, keeps existing sites, and is safe to run twice; The database settings are really applied, foreign keys are enforced, and sites and the live deployment survive closing and reopening the database (a restart) |
| `routes/api_test.go` (site details) | Creating with and without details, `PATCH` changing only what's sent, details surviving uploads and rollbacks, and 400s for renames, empty or unknown fields, non-JSON and over-long or multi-line titles, with nothing changed by a rejected request |
| `routes/api_test.go` (deletion and pruning) | Over HTTP: deleting the live deployment is 409 and leaves the site up; deleting another removes its row, files and preview; uploads beyond the limit prune the oldest deployments and their files but never the live one, and rollback still works within the window |
| `routes/concurrency_test.go` | 20 simultaneous uploads mixed with reads, duplicate site creation, promote/rollback switches, and 20 simultaneous uploads with a retention limit of 3 (overlapping prunes keep the limit, the site stays up, and every remaining deployment has its files); run with `-race` |
| `routes/errors_test.go` | With the database closed mid-test, every endpoint returns 500 with only `internal server error` (no SQL, driver messages or paths) while the real cause reaches the server log; invalid site names are 404 on every route; the trailing-slash redirect keeps the query string |
| `routes/auth_test.go` | The header check on its own (scheme case-insensitive, key case-sensitive, no prefixes or extras), and over HTTP: Every management endpoint rejects a missing, wrong, malformed or wrong-scheme key with 401 and `WWW-Authenticate`; the correct key works (scheme case-insensitive); a rejected request changes nothing; sites and previews need no key; an empty configured key rejects everything |
| `routes/api_test.go` | The HTTP API end to end on a real SQLite file: creating sites, uploading and serving, upload errors (400, 404, 413), and the full release flow of preview, promote, rollback and refusing a failed deployment, plus deployments being scoped to their own site |

The API tests use the real router, database and storage in a temp folder, so they exercise the same code paths as the manual `curl` checks.

GitHub Actions (`.github/workflows/ci.yml`) runs on every push and pull request on a fresh Ubuntu machine: it checks `gofmt`, runs `go vet`, and runs every test with the race detector, using the Go version from `go.mod`. This proves the project builds and passes outside my machine, on Linux as well as macOS.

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
| Temp folder + rename | A deployment appears all at once or not at all | A crash mid-upload leaves a `.tmp-` folder until the next startup cleans it up |
| Keep failed deployments | Honest, debuggable history | History grows without bound |
| New uploads go live by default | Simplest "deploy" behaviour; `?activate=false` + preview covers review | A client must remember the flag to stage a release |
| Keep the newest 10 deployments plus the live one | Instant rollback within that window; disk use is bounded | Versions older than the window can't be rolled back to; the limit is per site, not by age or total size |
| One shared API key | Simple, and closes the "anyone can deploy" hole | Everyone with the key can manage every site; no per-user audit trail or per-site permissions; rotating it means restarting |
| Path prefix `/s/{name}/` instead of subdomains | Works locally with no DNS or wildcard certificates | All sites share one origin, so one site's scripts could read another's cookies or storage; sites with absolute links (`/style.css`) break |
| Public preview URLs (`/p/{name}/{id}/`) | A preview link can be shared with a reviewer with no key | Anyone with the link can see an unreleased version; ids are unlisted (32 random bits plus a timestamp), not secret |
| No malware or content scanning | Uploads stay fast and simple; files are never executed, so the server itself isn't at risk | A site could serve phishing pages or malicious downloads to its visitors |
| No per-site isolation beyond folders | Cheap: one process serves every site | No per-tenant quotas or rate limits, so one busy or large site can affect the others |
| Generic 500 responses | Internal paths and SQL never leak | Clients get less detail; operators rely on logs |

## With more time

- Object storage (e.g. S3) and a CDN in front instead of local disk, with metadata in Postgres, so servers are stateless and can scale out
- Per-user or per-site API keys stored hashed in the database, with rotation and revocation without a restart
- Tenants that own sites, with every query filtered on the owner so ids from another tenant are a 404 (IDOR protection beyond the current site scoping)
- Signed, expiring preview links instead of public ones
- Malware scanning on upload (e.g. ClamAV), Safe Browsing checks and an abuse-report flow with takedowns
- Per-tenant storage quotas and rate limits, so one tenant can't crowd out the others
- An optional build step for projects that need compiling, run in a throwaway sandbox (e.g. a Firecracker microVM), since it executes customer code
- A startup sweep for deployment folders whose rows were deleted but whose files couldn't be removed
- Retention by age or total size, and configurable per site
- Configurable size and file limits (per site or per plan)
- Request ids inside JSON error bodies, and structured (JSON) logs for a log aggregator
- A subdomain per site (`{name}.example.com`) to isolate sites from each other, then custom domains
- Single-page-app fallback (serve `index.html` for unknown paths) as a per-site setting
- Long-lived caching for fingerprinted assets (e.g. `app.3f9a2c.js`)
- A `/healthz` endpoint that checks the database, for load balancers and container platforms
- A Docker image, so running the project doesn't need a local C compiler for the SQLite driver
- Gzip compression of HTML, CSS and JavaScript responses
