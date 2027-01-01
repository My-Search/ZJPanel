# ZJPanel

**English** · [简体中文](README.zh-CN.md)

[![Release](https://img.shields.io/github/v/release/My-Search/ZJPanel?sort=semver)](https://github.com/My-Search/ZJPanel/releases)
[![Go 1.27](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white)](https://go.dev)
[![Vue 3](https://img.shields.io/badge/Vue-3-42B883?logo=vuedotjs&logoColor=white)](https://vuejs.org)
[![Docker ready](https://img.shields.io/badge/Docker-ready-2496ED?logo=docker&logoColor=white)](https://github.com/My-Search/ZJPanel/pkgs/container/zjpanel)

Self-hosted server panel written in Go + Vue 3: **nginx sites, SSL automation, SSH terminal, host agents, container management, WAF, virtual mesh networking and an AI ops agent** — shipped as one Go binary embedded with the frontend, deployed as one container.

> Everything is managed by the panel itself: nginx configuration, certificates, docker-compose apps, host firewall rules, file transfers and cross-host port forwarding. No sidecar, no agent install step for the panel itself.

## Preview

**Dashboard** — live CPU / memory / network / disk, GeoIP request map, site health at a glance

![Dashboard](docs/images/dashboard.png)

**Apps** — import docker-compose projects, manage sites, SSL and containers in one place

![Apps](docs/images/apps.png)

## Highlights

- **One container, host-native management.** Runs with `network_mode: host` and talks to the host's nginx, docker and nftables directly — container paths equal host paths (`/opt:/opt`), so imported compose projects just work.
- **Agent-based fleet management.** A single `zjagent` binary (Linux systemd / Windows service / macOS LaunchDaemon) dials **outbound** to the panel, so managed hosts need no inbound port. Interactive terminal, metrics, firewall, port forwarding, file transfer and self-upgrade are included.
- **Real protection, not dashboards.** WAF with content-level rule engine, automatic IP/country bans written into native nginx `geo`, kernel-level L4 detection, and a declared-state host firewall (`inet zjpanel`) with dead-man rollback.
- **SSL done like certd.** ACME pipelines (HTTP-01 / DNS-01 via lego) with pluggable deploy targets (local nginx / SSH upload / custom script) and cron renewal.
- **AI ops agent that acts.** Multi-session workbench running server-side, MCP tool registry, sub-agents, scheduled inspections, long-term memory — with a three-level guard (observe → confirm → auto) for mutating actions.
- **Extensible by design.** A shared Go SDK supports menus, HTTP routes, cron, events, MCP tools, DNS providers and certificate deployment targets. Approved external plugins run in separate worker processes.

## Features

| Module | What it does |
|---|---|
| **Sites** | `sites-available/enabled` workflow with reverse proxy/static presets and raw conf editing; `nginx -t` before reload with automatic rollback; unmatched hostnames are rejected by the catch-all `conf.d/default.conf` (port 80 → 444, port 443 → TLS handshake rejected) instead of falling back to the first site |
| **Maintenance & default pages** | Global + per-site maintenance mode, editable 404/50x/homepage templates |
| **Apps** | Import `docker-compose.yml` from disk, multi-variant projects, up/down/restart, link existing sites, auto reverse-proxy from published ports |
| **Hosts** | SSH + Agent management per machine: metrics, terminal, defense baseline, firewall, port forwarding, events; one-click Agent upgrade, rebind to a new machine |
| **Virtual mesh** | `10.10.0.0/24` overlay, drag-to-create cross-host port forwarding through the panel relay, optional L3 TUN tunnels so hosts can `ping 10.10.0.x` |
| **Cross-host transfer** | Panel-relayed streaming (no disk, no inbound port), SHA256 verified on both ends, single files and recursive directories, path picker |
| **Docker** | Containers, images, networks, volumes, log follow, exec terminal, image pull with progress |
| **Certificates** | certd-style ACME pipeline: request → deploy → cron renew, certificate vault and live run logs |
| **Request map** | Incremental access-log parsing + GeoLite2 city-level aggregation, live map; optional real blocking of regions/countries |
| **[Inline WAF](docs/design-waf.md)** | Nginx checks requests before forwarding via a separate worker using high-confidence precise detectors: dangerous methods, path traversal, sensitive files, query/form SQLi and XSS, command injection, LFI, webshell probes and malformed JSON. JSON bodies are never content-scanned, avoiding false positives on chat/code/article text. Includes rate limits, access rules, argument exceptions and version rollback. Off by default; start in observe mode. Only matching Nginx receipts count as confirmed denials |
| **WAF logs and bans** | Access-log aggregation, libinjection analysis, scan/brute-force/region alerts and L4 metrics; redacted hits, escalating bans, IP/country impact preview and independent global rate limits. Log analysis can only affect subsequent requests |
| **Monitoring** | Per-host overview: live CPU/memory/disk/network with 15-minute trend charts built from stored Agent samples. An htop-style process list lives in each host's Process tab, now including per-process upload/download rate (Linux `inet_diag`, Windows ETW, macOS `nettop`) and disk read/write rate, sortable and searchable |
| **Databases** | Built-in plugin: MySQL/MariaDB, PostgreSQL, SQLite, SQL Server, Oracle, Redis, MongoDB — browse, DDL, row editing, SQL console |
| **Cloudflare** | Built-in plugin: zones, DNS records, Workers read-only view, plus six MCP tools; optionally inherits the official Cloudflare MCP |
| **Browser** | Built-in headless Chromium in the panel container, driven by the AI agent through `browser_admin` — no external browser or extension |
| **MCP** | One `/mcp` endpoint (Streamable HTTP + API key); core tools and the ops agent's built-in capabilities (memory, knowledge base, read-only subagents, `host_exec`, external-MCP management — except session-only `todo_write`/`ask_user`/`ops_context`) are listed directly; plugin tools grouped under `plugin:<id>`; `expand_tools({group:"all"})` returns every tool definition, `call_tool` invokes any registered tool; destructive actions require an admin key and the external MCP destructive-action setting |
| **AI ops agent** | Server-side sessions, streaming output, queued messages, `@`-resources, image/file attachments, sub-agents, scheduled inspections, context compaction, two-way history paging, message fork/rewind, external MCP; approval cards are bound to the exact call (callId + messageId), tool batches are committed before dispatch, and interrupted runs settle from evidence instead of replaying |
| **Plugins** | Per-package approval, sandboxed pages, compatibility checks, upgrade rollback, diagnostics, developer CLI and optional signed catalog |
| **Backup & restore** | Consistent SQLite snapshots, certs, policies, plugin data, nginx configs and Compose apps (excluding the panel itself) → age encryption → WebDAV/Google Drive/OneDrive, with retention and background restore. Verified database restores take effect on restart; other files are restored in place |
| **Updates** | In-app one-click update with durable state machine (image mode for containers, binary replacement otherwise) plus `update.sh` on the host |

The exhaustive per-module description lives in the `docs/` reference set: **[docs/FEATURES.md](docs/FEATURES.md)** (module-by-module detail), **[docs/MCP.md](docs/MCP.md)**, **[docs/PLUGINS.md](docs/PLUGINS.md)**, **[docs/SECURITY.md](docs/SECURITY.md)**, **[docs/OPERATIONS.md](docs/OPERATIONS.md)** and **[docs/CONVENTIONS.md](docs/CONVENTIONS.md)** (Chinese).

## Quick start

**Requirements**

- Linux host with Docker Engine 24+ and Docker Compose v2
- `root` (or a user in the `docker` group) — the panel manages the host's nginx, docker and firewall
- Free ports: `80`, `443`, `9000` (panel), `9100` (ACME HTTP-01), `2022` (reserved)
- Images are published for `linux/amd64` and `linux/arm64`

**Restrict management access before starting the panel.** The first administrator is created directly in the browser without a setup code. Limit the panel port (default `9000`) to a trusted management network in the firewall or security group for both IPv4 and IPv6. Use a VPN or an HTTPS reverse proxy for remote access. Do not expose the raw HTTP port to the public internet.

**Install — no manual file download**

```bash
mkdir -p /opt/zjpanel && cd /opt/zjpanel

curl -fsSLO https://raw.githubusercontent.com/My-Search/ZJPanel/main/deploy/docker-compose.yml
curl -fsSLO https://raw.githubusercontent.com/My-Search/ZJPanel/main/deploy/update.sh
chmod +x update.sh

docker compose up -d
```

From the protected management network, open `http://<server-ip>:9000` and create the admin account on first launch.

Notes:

- **Pin a release** by replacing `main` in the URLs with a tag, e.g. `.../ZJPanel/v1.13.0/deploy/docker-compose.yml`.
- **Slow GitHub access?** Prefix both URLs with a mirror such as `https://ghfast.top/https://raw.githubusercontent.com/...`.
- **Already have the repo cloned?** Copy `deploy/docker-compose.yml` and `deploy/update.sh` next to each other and run `docker compose up -d`.
- Older Docker releases: use `docker-compose up -d` (the update script supports both).

**What the install creates** (everything persists across container recreation):

```
/opt/zjpanel/
├── docker-compose.yml / update.sh
├── data/          # SQLite, certificates, plugins, GeoIP, maintenance templates
├── nginx/conf/    # nginx.conf, sites-available, sites-enabled
├── nginx/logs/    # access/error logs (request map source)
├── nginx/html/    # default pages and static site roots
└── compose/       # optional: your compose projects
```

The container mounts `/opt:/opt`, so any compose project placed anywhere under the host's `/opt` can be imported from the panel. For other directories, append a volume line (e.g. `- /srv/apps:/srv/apps`) and rerun `./update.sh`.

> **Host networking**: nginx listens on the host's `80/443` and the panel on `9000`; compose services reach each other via `127.0.0.1:<published port>`.

## Configuration

All configuration is done through environment variables in `docker-compose.yml`:

| Variable | Default | Purpose |
|---|---|---|
| `ZJPANEL_PORT` | `9000` | Panel HTTP port |
| `ZJPANEL_DATA` | `/data` | Data directory (SQLite, certs, plugins, GeoIP) |
| `ZJPANEL_NGINX_PREFIX` / `_LOGS` / `_HTML` | `/etc/nginx`, `/var/log/nginx`, `/usr/share/nginx/html` | nginx paths managed by the panel |
| `ZJPANEL_COMPOSE_ROOT` | `/opt` | Root scanned by the app import wizard |
| `ZJPANEL_CHALLENGE_PORT` | `9100` | Local ACME HTTP-01 challenge port |
| `ZJPANEL_SECRET_KEY` | _(file `data/secret.key`)_ | Master key for encrypted secrets (`openssl rand -hex 32`); keeps key material outside the data volume |
| `ZJPANEL_TRUSTED_PROXIES` | `127.0.0.1/8,::1/128` | CIDRs allowed to supply `X-Forwarded-For`; `none` when the panel is exposed directly |
| `ZJPANEL_DEPLOY_DIR` | `/opt/zjpanel` | Compose directory used by in-app container updates |
| `ZJPANEL_UPDATE_URL` | GitHub latest release API | Release manifest source |
| `ZJPANEL_GH_MIRROR` | _(empty)_ | Download accelerator for binary-mode updates |
| `ZJPANEL_AGENT_AUTOUPDATE` | `1` | Auto-upgrade agents after a panel upgrade; `0` disables |
| `ZJPANEL_TRANSFER_MAX_MB` | `10240` | Max single-file size for host transfers |

## Upgrade

```bash
cd /opt/zjpanel
./update.sh            # latest: ghcr.io/my-search/zjpanel:latest
./update.sh v1.13.0    # specific version
```

Or use **Settings → Check for updates** in the panel:

- **Container mode** — pulls the new image first (on failure nothing changes), pins the compose file to that version (keeping a `.bak`), prunes the stale local tag, then recreates the container; rebuild failure rolls the compose file back. Sites are briefly interrupted during the rebuild.
- **Binary mode** (running outside Docker) — verified binary is swapped in place and re-exec'd, so sites stay up.
- Every panel start self-heals the compose image pin, so a manual or scripted upgrade does not silently fall back to an older tag.

The update runs as a background job with an on-disk state machine (`data/update-state.json`), so the page shows real phases and survives a restart. Sessions are in-memory: re-login once after the update.

Deeper mechanics (image pinning, state machine, binary mode, release manifest): **[docs/OPERATIONS.md](docs/OPERATIONS.md)**.

## Language & timezone

- **UI language** is stored in settings (`ui.locale`) with modes **manual** (default) and **auto**; the first visit seeds it from the browser. Switch under **Settings → General → Language** — currently 简体中文 / English.
- **Timezone** is stored as an IANA name (`ui.timezone`), seeded from the browser on first visit. It drives cron interpretation (inspections, backups, certificate jobs, cleanups, plugin schedules) and the display of every timestamp, chart and export.

Precedence rules and edge cases: **[docs/OPERATIONS.md](docs/OPERATIONS.md)**.

## MCP

Create an API key on the panel's **MCP** page:

```json
{ "mcpServers": { "zjpanel": { "url": "http://<panel-ip>:9000/mcp", "headers": { "X-Api-Key": "<key>" } } } }
```

Core capabilities are exposed as domain tools selected by an `action` argument: `app_admin`, `site_admin`, `cert_admin`, `host_admin`, `firewall_admin`, `backup_admin`, `portforward_admin`. The ops agent's built-in tools are exposed as well (`memory_save/search/forget`, `kb_search/kb_read`, `subagent`, `subagent_list`, `await`, `cancel`, `host_exec`, `extmcp_list/import/remove/sync`) and run without a panel session; `todo_write`, `ask_user` and `ops_context` stay internal. Keys are scoped `read` / `write` / `admin`; every call is audited.

Plugin tools are grouped as `plugin:<plugin-id>` and stay hidden from `tools/list` until expanded; core tools are always listed. External MCP clients can pull every definition in one call:

1. `expand_tools({ "group": "all" })` (or `group: "core"` / `group: "plugin:browser"`; omit `group` to list expandable groups)
2. `call_tool({ "name": "browser_admin", "arguments": { ... } })` (core tools may also be invoked directly by name)

External MCP is authorized independently of the built-in agent: there is no per-key `auto` flag and no `confirm=true` bypass. Normal changes run directly (write/admin keys); destructive actions (`delete` / `restore` / firewall `apply`, etc.) require an admin-scope key and the AI setting "allow automatic destructive actions" (off by default — rejected with a hint otherwise). Scope boundaries are never relaxed. `host_exec` requires the host command setting (off by default). **Built-in Auto sessions**, including existing scheduled tasks and event handlers, can run commands, destructive actions and enabled third-party writes without further approval. These two settings do not restrict Auto.

Full tool contract, key scopes and inherited-MCP rules: **[docs/MCP.md](docs/MCP.md)**.

## Plugins

Built-in plugins are compiled into the panel. External plugins consist of `plugin.yaml`, `main.go` and an optional `dist/index.html`. Install from a ZIP, a public GitHub repository or an administrator-configured signed catalog.

```sh
zjpanel plugin create my-plugin
zjpanel plugin validate my-plugin
zjpanel plugin test my-plugin
zjpanel plugin build my-plugin my-plugin.zip
```

Use `zjpanel plugin dev my-plugin` for a local preview. `validate`, `test` and `dev` execute code in a temporary environment; use them only with trusted sources.

**Installation neither runs code nor grants permissions.** On the Plugins page, review the source, permissions and content digest, approve the exact package, then enable it. Existing external plugins without a digest approval also require review. Upgrades require a new approval. See **[docs/PLUGINS.md](docs/PLUGINS.md)** for a tested example, runtime limits, the UI SDK and self-hosted catalogs.

## Local development

```bash
# Backend — port 9000, data in ./dev-data (dev mode without nginx/docker on Windows/macOS)
cd backend && go run ./cmd/zjpanel

# Frontend — port 5173, proxies /api and /mcp to :9000
cd frontend && npm run dev

# Production build order matters: frontend first, then Go (dist is embedded)
cd frontend && npm run build
cd backend && go build -o zjpanel ./cmd/zjpanel
```

Building the host agent binaries (embedded into the panel at build time):

```bash
bash scripts/build-agents.sh <version> [--dev]
```

## Security

- Single-admin model with HttpOnly cookie sessions; login rate limited per real IP and username.
- SSH credentials, ACME account keys and DNS credentials are AES-256-GCM encrypted at rest; `ZJPANEL_SECRET_KEY` keeps the master key out of the data volume.
- Session tokens are bound to the password hash — changing the password invalidates other devices.
- MCP keys are stored hashed and cannot access the panel UI or WebSocket; plugin-inherited MCP tokens stay in memory only.
- Host transfers use one-time tickets and stream through the panel — no inbound port and no disk artifact.
- Hint: set `ZJPANEL_TRUSTED_PROXIES=none` when the panel is directly exposed to the internet.
- All mutations are written to the audit log (**Settings → Audit**).

Full security notes: **[docs/SECURITY.md](docs/SECURITY.md)**.

## Repository layout

```
ZJPanel/
├── backend/        # Go monolith: panel API + Yaegi plugin workers + zjagent
├── frontend/       # Vue 3 + TypeScript SPA, build output embedded into the binary
├── deploy/         # docker-compose.yml, update.sh, entrypoint.sh, nginx defaults
├── plugin-assets/  # frontend bundles of built-in plugins
├── docs/           # design docs, feature reference, engineering conventions
├── Dockerfile      # three stages: frontend → Go embed → alpine (nginx + docker cli)
└── .github/        # CI: release.yml (v* tags), verify.yml
```

## Contributing

Start with **[docs/CONVENTIONS.md](docs/CONVENTIONS.md)** — it is the in-repo source of truth for cross-module constraints (toolchain versions, single bootstrap point, embed rules, port contract, release flow). Design notes live in `docs/design-*.md`.

- Run `cd backend && go test ./...` and `cd frontend && npm run build` before opening a PR.
- Third-party attributions: [docs/THIRD_PARTY_NOTICES.md](docs/THIRD_PARTY_NOTICES.md).