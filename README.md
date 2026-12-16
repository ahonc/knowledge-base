# kb-mcp-go

Go rewrite of `kb-mcp`: a PostgreSQL-backed Model Context Protocol (MCP) server for a personal, project-aware knowledge base.

PostgreSQL is canonical. Markdown files are a deterministic export for humans and tools that expect files; they are not synchronized back into the database as a second source of truth. A full export writes both chunk-backed documents and the git-derived `changelog/<project>.md` projections.

## Why Go

The original implementation is Crystal. Go keeps the same operational shape — one static binary, stdio or HTTP MCP transport, PostgreSQL storage — while using the official MCP Go SDK and a mainstream deployment/debugging toolchain. Rust is a good fit for a parser-heavy rewrite, but here most complexity is SQL, protocol behavior, and operational integration; Go is the lower-cost port.

## Compatibility contract

The rewrite is intended to be database-compatible with the Crystal `kb-mcp` schema:

- `chunk_id` is the only chunk identity.
- `content_hash` is globally unique; identical content is one chunk, potentially placed on several pages.
- Documents and chunks are many-to-many through `chunk_placements`.
- Project membership belongs to documents, not chunks.
- Tags and aliases live in PostgreSQL; `tags.json` is only an import seed in the old system.
- MCP tools return plain text/markdown-shaped content for compatibility with existing agent workflows.

Core compatibility is always on: chunks, documents, placements, tags, topics, projects, search/read/write/update/delete, tickets, and items.

Personal extensions are isolated and can be disabled without changing the database schema: handbook/assets, CV entries, timelog, usage/weekly/triage helpers, changelog helpers, and project merge.

Large non-MCP surfaces from the Crystal app — the web dashboard, questions JSON API, curation CLI, duplicate-scan CLI, markdown importer, and rotating `pg_dump` backup automation — are not part of this MCP server cut. The HTTP server **does** keep the incremental dirty-document markdown export sweeper, because the markdown mirror is part of normal MCP write behavior.

### Optional personal extensions

Crystal compatibility is the default: all 42 tools are registered. For a generic deployment without the author's personal workflows, set `KB_PERSONAL_EXTENSIONS=false` or `personal_extensions: false` in YAML. The server then exposes the 30 core tools and hides:

- handbook: `kb_keywords`, `kb_assets`, `kb_asset`
- project maintenance: `kb_project_merge`
- CV: `kb_cv`
- time tracking: `kb_timelog`, `kb_timelog_report`
- analytics/review: `kb_usage`, `kb_weekly`, `kb_triage`
- changelog: `kb_changelog`, `kb_changelog_scan`

This is a registration filter, not a schema migration: the tables remain compatible and the tools can be re-enabled at any time.

### Intentional compatibility fixes

Live Crystal/Go comparisons covered the tool schemas, representative read outputs, validation errors, zero-value arguments, malformed dates, and a parallel write transcript. These differences are deliberate bug or security fixes rather than accidents:

- `kb_keywords` preserves comma-separated multiword aliases. Crystal accidentally split aliases on whitespace, even though the production handbook depends on phrases such as `500 metrów`.
- Ticket search results preview the ticket body. Crystal could preview an unrelated chunk because ticket and chunk numeric ids share the same headline lookup shape.
- `kb_asset` rejects `../` traversal outside `KB_PATH` before touching the filesystem. Crystal reported such paths as ordinary missing assets.
- Typed writes reject path separators in project/topic/doc path segments, and the exporter refuses any database row whose path escapes the export root. Crystal could render such a row outside `KB_PATH` during a dirty-document sweep.

## Requirements

- Go 1.27.1+ (pinned in `.mise.toml`; run commands through `mise exec --`)
- PostgreSQL 15+
- An existing `kb_mcp` database, or a fresh database initialized with `kb-mcp migrate`

## Docker Compose

Run from the repository root with Docker Engine, Compose v2 with `--wait`,
and OpenSSL. The build installs the Go version from `.mise.toml` via mise.

```bash
# First installation only. Keep this file with your private deployment settings.
( set -eC; umask 077; password=$(openssl rand -hex 32); printf 'KB_DB_PASSWORD=%s\n' "$password" > kb-compose.conf )
docker compose --env-file kb-compose.conf up -d --build --wait
curl -fsS http://127.0.0.1:2137/health/ready
```

Connect to `http://127.0.0.1:2137/mcp`. Compose keeps PostgreSQL private.
The `postgres` volume holds the canonical data and the `markdown` volume
holds the export at `/export`. Back up PostgreSQL before updates.
Keep the password file. Changing it alone will prevent access to an existing
database. Avoid `down -v` unless you intend to delete both volumes.

Update the application from the tracked branch without replacing the password file.

```bash
git pull --ff-only
docker compose --env-file kb-compose.conf up -d --build --wait kb
```

For LAN access set `KB_BIND_IP` to the host's LAN IP in `kb-compose.conf`
and repeat the Compose command. Set `KB_PORT` to change the published port.
Restrict access to trusted clients first. Set a Bearer token and use TLS for network access.

The server applies pending migrations at startup. Inspect failures with
`docker compose --env-file kb-compose.conf logs --tail=100 kb db`.
Set `KB_PERSONAL_EXTENSIONS=false` in `kb-compose.conf` for core tools only.
Git scans need a separately mounted checkout visible inside the container.

## Native Proxmox VE LXC

This installation runs PostgreSQL 17 and a Go binary under systemd in an
unprivileged Debian 13 LXC without Docker. The helper enables `nesting=1`
to avoid systemd credential failures that can leave the console blank.
The hostname defaults to `kb.local`. Override it with `CT_HOSTNAME`.
Avahi advertises the first hostname label under `.local` via mDNS.
For example, both `CT_HOSTNAME=kb` and `CT_HOSTNAME=kb.local` advertise
`kb.local`. Use a unique name on the LAN. No Pi-hole record is needed.

The installer sets an empty root password inside the new guest. Restrict console
access to trusted administrators since anyone with access may be able to log in
as root. Check with `pct exec <CTID> -- passwd -S root` and look for `NP` in
the second field. The installer leaves PAM and SSH policies unchanged.

On an amd64
Proxmox VE host, use a full Git clone on a trusted branch and run as root.

```bash
./scripts/proxmox.sh
# Example with an explicit free ID and storage settings
# CTID=220 STORAGE=local-lvm TEMPLATE_STORAGE=local BRIDGE=vmbr0 ./scripts/proxmox.sh
```

Each run creates a new guest. Defaults are the next free ID, the storage and
bridge above, DHCP and autostart. Override `CORES=2`, `RAM_MB=4096` and
`DISK_GB=24` as needed. Allow outbound internet access for package downloads.
Failed guests remain available for inspection. This installer does not convert
an existing Docker deployment or import its data.

The installer transfers the current committed branch and its history via Git
bundle. It excludes uncommitted changes and host SSH keys. Inside the guest,
`kbbuild` owns the clone in `/opt/knowledge-base` and builds with mise.
The service runs as `kb` using PostgreSQL peer authentication over a Unix socket.
PostgreSQL holds the canonical data in `kb_mcp`. The Markdown export lives in
`/var/lib/knowledge-base/markdown`.

### Updates

The guest needs read access to the Git remote for updates. GitHub SSH
remotes default to HTTPS. For private repositories, set
`KB_REPO_URL=git@github.com:OWNER/REPO.git` when running the installer
and configure a separate read-only deploy key and verified host key for
`kbbuild` inside the guest before the first update.

Back up PostgreSQL before updating. Replace 220 with the actual container ID.

```bash
pct exec 220 -- runuser -u postgres -- pg_dump -Fc kb_mcp > "kb-$(date +%Y%m%d-%H%M%S).dump"
pct exec 220 -- /usr/local/bin/kb-update
pct exec 220 -- journalctl -u kb-mcp -n 50 --no-pager
```

Inside the guest, run `kb-update` as root. It pulls with `--ff-only`, builds
before replacing the binary, restarts the service and checks readiness.
Systemd applies pending migrations before each start. A failed migration
can leave the service offline. There is no automatic database rollback.
The updater handles application code only. Review changes to the installed
unit or updater separately.

### Access

New LXC installations listen on `0.0.0.0:2137` by default. Restrict TCP 2137
to trusted clients before deployment. Set a Bearer token and use TLS for network access.
Connect to `http://kb.local:2137/mcp` from an mDNS client on the same LAN.
Test with `curl -fsS http://kb.local:2137/health/ready` from that client.
If only the guest IP works, check multicast UDP 5353 and inspect
`journalctl -u avahi-daemon -b` in the guest for name conflicts.

To limit access to the guest, set `KB_HTTP_HOST=127.0.0.1` in
`/etc/default/kb-mcp` and run `systemctl restart kb-mcp`. On older installations,
set `KB_HTTP_HOST=0.0.0.0` there and restart to enable LAN access.
The updater checks loopback, so keep that interface reachable. The same file accepts
`KB_PERSONAL_EXTENSIONS=false` for core tools only.

## Setup

```bash
mise install
mise exec -- go build ./cmd/kb-mcp
```

Initialize or update the schema:

```bash
DATABASE_URL=postgres://$USER@localhost:5432/kb_mcp \
  mise exec -- go run ./cmd/kb-mcp migrate
```

Run over stdio:

```bash
DATABASE_URL=postgres://$USER@localhost:5432/kb_mcp \
KB_PATH=$HOME/projects/claude \
  ./kb-mcp
```

Run the HTTP MCP endpoint:

```bash
DATABASE_URL=postgres://$USER@localhost:5432/kb_mcp \
KB_PATH=$HOME/projects/claude \
  ./kb-mcp --http 2137
```

The endpoint is `POST/GET/DELETE http://localhost:2137/mcp`.

Health endpoints in HTTP mode:

- `GET /health/live` — process is serving HTTP
- `GET /health/ready` — PostgreSQL schema and connectivity check

## HTTP Bearer authentication

Set `mcp_token` in the active YAML file to a unique random value, for example
one generated with `openssl rand -hex 32`. Store the value without the
`Bearer` prefix. Treat this as a shared secret granting access to all MCP tools.
Configure clients to send `Authorization: Bearer <token>` on every request.
The HTTP listener serves plaintext. Use a TLS reverse proxy for network access
and restrict direct access to the backend port.

- New Proxmox guests use `/etc/kb-mcp/config.yaml`. Edit the file as root,
  then run `systemctl restart kb-mcp`. The unit also accepts `KB_MCP_TOKEN`
  from an optional root-only `/etc/kb-mcp/.env`.
- On existing guests, update the binary with `kb-update`. Create
  `/etc/kb-mcp/config.yaml` owned by `root:kb` with mode `0640` and set
  `KB_MCP_CONFIG=/etc/kb-mcp/config.yaml` in `/etc/default/kb-mcp`.
  Restart the service. The updater does not replace the installed unit.
- Compose mounts `./kb-config/` read-only. Put `config.yaml` there and
  ensure the container user can read it. Restart with
  `docker compose --env-file kb-compose.conf restart kb`. Alternatively add
  `KB_MCP_TOKEN` to `kb-compose.conf` or pass a separate file with
  `docker compose --env-file kb-compose.conf --env-file .env up -d --build --wait kb`.
  Repeat both flags on subsequent deployments when using a separate file.

A nonempty `KB_MCP_TOKEN` overrides YAML. If both values are empty or absent,
HTTP starts with a warning and anyone who can reach `/mcp` can use it.
A malformed token, invalid YAML or missing explicitly selected config stops
HTTP startup. Keep credentials outside the Markdown export. The stdio
transport is unchanged.

With authentication enabled, an unauthenticated request to `/mcp` returns
`401` with a Bearer challenge. Both health endpoints remain public.

```bash
curl -i http://127.0.0.1:2137/mcp
curl -fsS http://127.0.0.1:2137/health/ready
```

## Configuration

Precedence: command line > environment > YAML config > defaults.

Environment variables:

| Variable | Purpose | Default |
| --- | --- | --- |
| `DATABASE_URL` | PostgreSQL connection URL | `postgres://$USER@localhost:5432/kb_mcp` |
| `KB_MCP_TOKEN` | Bearer token for HTTP /mcp | unset |
| `KB_HTTP_HOST` | HTTP listen address | all interfaces |
| `KB_PATH` | markdown export root | `~/projects/claude` |
| `KB_MCP_CONFIG` | explicit YAML config path | unset |
| `KB_PERSONAL_EXTENSIONS` | register personal extension tools (`true`/`false`) | `true` |

YAML config lookup order:

1. `$KB_MCP_CONFIG`
2. `$KB_PATH/.kb-mcp.yaml`
3. `~/.config/kb-mcp/config.yaml`

Example:

```yaml
database_url: postgres://olek@localhost:5432/kb_mcp
kb_root: /Users/olek/projects/claude
http_port: 2137
mcp_token: "" # Empty allows unauthenticated access.
log_level: info
personal_extensions: true
```

## Integrating with the LLM ecosystem

### OMP / Paseo-style MCP config

The existing user ecosystem uses the HTTP transport. Edit `~/.omp/agent/mcp.json`:

```json
{
  "mcpServers": {
    "kb-mcp": {
      "type": "http",
      "url": "http://localhost:2137/mcp"
    }
  }
}
```

Start the server before launching agents, or install it as a launchd service as shown below.

### Claude Code / Claude Desktop stdio config

For clients that launch a subprocess directly:

```json
{
  "mcpServers": {
    "kb-mcp": {
      "command": "/Users/olek/projects/llm/knowledge/knowledge-base.go/kb-mcp",
      "env": {
        "DATABASE_URL": "postgres://olek@localhost:5432/kb_mcp",
        "KB_PATH": "/Users/olek/projects/claude"
      }
    }
  }
}
```

Use the absolute binary path. Do not put secrets in shared project settings; user-local settings are the right place for machine-specific paths and database URLs.

### Generic MCP client

- stdio: execute `kb-mcp` with no arguments.
- streamable HTTP: connect to `http://localhost:2137/mcp`.
- server name: `kb-mcp`.
- capabilities: tools.

### launchd on macOS

Create `~/Library/LaunchAgents/org.homeio.kb-mcp.plist` (adjust paths/user):

```xml
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>org.homeio.kb-mcp</string>
  <key>ProgramArguments</key>
  <array>
    <string>/Users/olek/projects/llm/knowledge/knowledge-base.go/kb-mcp</string>
    <string>--http</string>
    <string>2137</string>
  </array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>KB_PATH</key><string>/Users/olek/projects/claude</string>
    <key>DATABASE_URL</key><string>postgres://olek@localhost:5432/kb_mcp</string>
  </dict>
  <key>WorkingDirectory</key>
  <string>/Users/olek/projects/llm/knowledge/knowledge-base.go</string>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>ProcessType</key><string>Background</string>
  <key>StandardOutPath</key><string>/Users/olek/Library/Logs/kb-mcp.out.log</string>
  <key>StandardErrorPath</key><string>/Users/olek/Library/Logs/kb-mcp.err.log</string>
</dict>
</plist>
```

Then:

```bash
launchctl unload ~/Library/LaunchAgents/org.homeio.kb-mcp.plist 2>/dev/null || true
launchctl load ~/Library/LaunchAgents/org.homeio.kb-mcp.plist
curl -fsS http://localhost:2137/health/ready
```

## MCP tool conventions

The write surface is intentionally typed. There is no arbitrary markdown write tool.

- `kb_finding` → `findings/<topic>.md`
- `kb_lesson` → `lessons/<topic>.md`; multiple topics place the same chunk on multiple files
- `kb_about` → `about/<project>.md`, one chunk updated in place
- `kb_handoff` → `sessions/<project>-<date>.md`
- `kb_plan` → `plans/<project>.md`
- `kb_doc` → `docs/<project>/<file>.md`
- `kb_cv` → `cv/DEMO.md` or `cv/TECHNOLOGIES.md`

Every content write requires a summary of at most 180 characters. Findings require a nonempty `**Source:**` citation. Lessons require `**Why:**` and `**How to apply:**`. Plan bodies reject checkbox lines; use item/ticket tools for tasks.

## Development

```bash
mise exec -- go test ./...
mise exec -- go vet ./...
mise exec -- go build ./cmd/kb-mcp
```

Database-backed tests must use temporary `kb_mcp_test_*` databases. Do not test writes against the production knowledge base.

## Migration from Crystal kb-mcp

Because PostgreSQL is canonical, migration is deliberately boring:

1. Keep the existing `kb_mcp` database.
2. Build the Go binary.
3. Run `kb-mcp migrate`; already-applied migrations are skipped.
4. Start the Go server on the same port.
5. Point existing clients at the same stdio command or HTTP URL.
6. Run the Crystal and Go servers against the same database only for read-only comparison, not concurrent write production use.

The copied migrations in `db/migrations` preserve schema evolution exactly; do not “clean them up” into a fresh schema unless a separate compatibility migration is written.

## License

GNU General Public License v3.0. See [LICENSE](LICENSE).
