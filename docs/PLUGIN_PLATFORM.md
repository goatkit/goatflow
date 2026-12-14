# GoatKit Plugin Platform

## Overview

GoatKit provides a full plugin platform that enables third-party developers to extend GoatFlow without modifying core code. The platform supports two runtimes — WASM for portable, sandboxed plugins and gRPC for native, I/O-heavy workloads — managed uniformly through a single `Plugin` interface.

## Clean Plugin Runtime Boundary

The plugin runtime is built exclusively on platform packages under `internal/platform/`. It has zero dependencies on product-specific code (anything under `internal/` not under `internal/platform/`). This ensures that plugins can be developed and executed without pulling in the full GoatFlow product, making the runtime suitable for other products built on the GoatKit platform.
## Architecture

```
┌──────────────────────────────────────────────────────────────────┐
│                        GoatKit Core                              │
│  ┌─────────────┐  ┌─────────────┐  ┌──────────────────────────┐  │
│  │   Router    │  │  Template   │  │     Plugin Runtime       │  │
│  │   (Gin)     │  │  (Pongo2)   │  │  ┌──────┐  ┌──────────┐  │  │
│  │             │  │             │  │  │ WASM │  │   gRPC   │  │  │
│  └─────────────┘  └─────────────┘  │  │wazero│  │go-plugin │  │  │
│                                    │  └──────┘  └──────────┘  │  │
│                                    └──────────────────────────┘  │
│  ┌──────────────────────────────────────────────────────────┐    │
│  │              Plugin Manager                              │    │
│  │  register │ unregister │ enable/disable │ lazy loading   │    │
│  │  policy CRUD │ per-plugin stats │ sandboxed HostAPI      │    │
│  └──────────────────────────────────────────────────────────┘    │
│  ┌──────────────────────────────────────────────────────────┐    │
│  │         SandboxedHostAPI (per-plugin isolation)          │    │
│  │  permission enforcement │ rate limiting │ accounting     │    │
│  └──────────────────────────────────────────────────────────┘    │
│  ┌──────────────────────────────────────────────────────────┐    │
│  │              Host Function API (ProdHostAPI)             │    │
│  │  DBQuery │ DBExec │ HTTPRequest │ SendEmail │ Cache      │    │
│  │  Log │ ConfigGet │ Translate │ CallPlugin                │    │
│  └──────────────────────────────────────────────────────────┘    │
└──────────────────────────────────────────────────────────────────┘
                              │
        ┌─────────────────────┼─────────────────────┐
        ▼                     ▼                     ▼
┌───────────────┐   ┌───────────────┐   ┌───────────────┐
│ Stats Plugin  │   │  Hello gRPC   │   │ 3rd Party     │
│   (WASM)      │   │  (gRPC/RPC)   │   │   (either)    │
└───────────────┘   └───────────────┘   └───────────────┘
```

## Dual Runtime Support

### WASM Plugins (Default)

Portable, sandboxed plugins using [wazero](https://wazero.io/) (pure Go, no CGO):

- **Single binary distribution** — one `.wasm` file runs everywhere
- **Sandboxed execution** — memory limits, call timeouts, no direct I/O
- **Cross-platform** — no OS/arch-specific builds
- **Best for**: Most plugins, especially UI extensions and business logic

Implementation: `internal/platform/plugin/wasm/`

### gRPC Plugins (Power Users)

Native Go plugins running as separate processes via [HashiCorp go-plugin](https://github.com/hashicorp/go-plugin) with **net/rpc** (not protobuf/gRPC wire protocol):

- **Full Go stdlib** — all packages, goroutines, channels
- **Process isolation** — plugin crashes don't affect core
- **Bidirectional RPC** — plugins can call back to the HostAPI via MuxBroker
- **Hot reload** — fsnotify watches binaries and auto-reloads on change
- **Best for**: Heavy integrations, native dependencies, I/O-heavy workloads

Implementation: `internal/platform/plugin/grpc/`, `pkg/plugin/grpcutil/`

**Note:** Despite the package name "grpc", the actual wire protocol is HashiCorp's net/rpc — no protoc or proto files are needed.

## Plugin Interface

Both runtimes implement a unified interface (`pkg/plugin/plugin.go`):

```go
type Plugin interface {
    GKRegister() GKRegistration            // Self-describe capabilities
    Init(ctx context.Context, host HostAPI) error  // Initialize with host services
    Call(ctx context.Context, fn string, args json.RawMessage) (json.RawMessage, error)
    Shutdown(ctx context.Context) error
}
```

## Self-Describing Registration

Plugins return a `GKRegistration` from `GKRegister()` declaring their identity and capabilities:

- **Identity**: Name, version, description, author, license, homepage
- **Routes**: HTTP endpoints the plugin handles (method, path, handler, middleware)
- **Widgets**: Dashboard widgets (location, size, handler, refresh settings)
- **Menu Items**: Navigation entries — `agent` (top nav), `admin` (admin dashboard card), `profile` (Profile → Connected accounts, per-user settings), `customer` (portal nav); sorted by `Order`, labels may be i18n keys
- **Navigation Control**: Hide default menu items (`HideMenuItems`) and set custom landing page (`LandingPage`) for everyone — enables plugin-as-app experiences on a single-purpose instance
- **App Mode**: `AppMode` does the same per agent group (landing page, hidden items, other plugins' menus, branding), resolved per user; administrators always keep the full helpdesk; switchable per plugin by an administrator
- **Jobs**: Scheduled cron tasks (schedule, handler, timeout)
- **Templates**: Template overrides/additions
- **I18n**: Translations with namespace support
- **Error Codes**: API error codes (auto-prefixed with plugin name)
- **Resources**: Requested resource limits and permissions (`ResourceRequest`)

## Plugin Manager

The Manager (`internal/platform/plugin/manager.go`) handles the full plugin lifecycle:

- **Register/Unregister** — loads plugins, creates sandboxed HostAPI, initializes
- **Enable/Disable** — state persisted to sysconfig tables (not separate files)
- **Lazy Loading** — plugins discovered on startup but loaded on first use
- **Policy CRUD** — admin can set/get resource policies per plugin
- **Stats** — per-plugin resource usage counters (DB queries, HTTP requests, cache ops, errors)
- **Plugin-to-plugin calls** — `CallPlugin()` and `CallFrom()` with caller tracking

## Plugin UIs, PWA, and Offline Caching

Plugin UIs can opt into PWA support with `UISpec.PWA`. GoatFlow serves the root
service worker at `/sw.js` for both core pages and plugin UI pages, while each UI
keeps its own generated manifest at `/ui/{plugin}_{ui}/manifest.json`.

`PWA.CacheRoutes` declares same-origin UI routes to pre-cache for offline use.
Routes are relative to the UI base path, so `"/"` and `"/tasks"` in a UI with
full ID `fieldkit_app` become `/ui/fieldkit_app/` and
`/ui/fieldkit_app/tasks`. External URLs, parent-directory escapes, disabled UIs,
PWA-disabled UIs, and routes declared as non-GET UI routes are ignored.

Global service-worker behavior is configured through sysconfig:

- `ServiceWorker::Enabled`
- `ServiceWorker::DefaultNavigationStrategy`
- `ServiceWorker::Routes`

The route strategy enum is fixed for v1: `network-first`, `cache-first`,
`stale-while-revalidate`, and `network-only`. `/sw-config.json` combines global
rules with enabled plugin UI cache routes and gives the service worker a version
hash so old GoatFlow caches can be retired when configuration changes.

Administrators manage registered plugin UI surfaces from `/admin/plugin-uis`.
The screen lists every `gk_plugin_ui` record, links to the mounted UI and PWA
manifest, enables/disables UIs, and lets admins set `custom_domain` plus
branding overrides (`app_name`, `logo`, `favicon`, `color`). Branding changes
are merged into the stored UI config, preserving plugin-owned routes, auth,
navigation, and PWA settings.

## Loader & Discovery

The Loader (`internal/platform/plugin/loader/loader.go`) handles filesystem discovery:

- Scans `plugins/` directory for `.wasm` files and subdirectories with `plugin.yaml`
- Supports lazy loading (discover without loading) or eager loading
- Hot reload via fsnotify file watcher with 500ms debounce:
  - WASM: watches for `.wasm` file create/modify/delete
  - gRPC: watches `plugin.yaml` and binary files for changes
  - New `plugin.yaml` files trigger discovery and loading
  - Binary changes trigger unload → reload
  - Removed files trigger unload

### gRPC Plugin Layout

gRPC plugins are deployed as directories with a `plugin.yaml` manifest:

```
plugins/
├── stats.wasm              # WASM plugin (single file)
└── hello-grpc/             # gRPC plugin (directory)
    ├── plugin.yaml         # Required manifest
    └── hello-grpc          # Executable binary
```

### plugin.yaml Format

```yaml
name: hello-grpc
version: "1.0.0"
runtime: grpc
binary: hello-grpc
description: My plugin description
author: Acme Corp
license: Apache-2.0
dependencies: [goatkit-media]    # Other plugins this depends on
resources:
  memory_mb: 512
  call_timeout: 30s
  permissions:
    - type: db
      access: readwrite
    - type: http
      scope: ["*.tenor.com"]
sidecars:                         # Optional sidecar containers (gRPC only)
  - name: my-sidecar
    image: myorg/my-sidecar:latest
    ports: ["8080"]
    env:
      MY_VAR: "value"
    volumes:
      - /dev/bus/usb:/dev/bus/usb
    privileged: false
    memory_mb: 128
    cpu_millis: 200
    healthcheck:
      command: ["curl", "-f", "http://localhost:8080/health"]
      interval: 10s
```

### Sidecar Containers

gRPC plugins can declare sidecar containers they require. Sidecars are companion services that run alongside the plugin — for example, an ADB server for device management or a local inference engine.

**How sidecars are deployed depends on the isolation mode:**

| Mode | Sidecar Deployment | Communication |
|------|-------------------|---------------|
| Local (default) | Sidecars not auto-managed — deploy manually or via compose overlay | Via configured host/port |
| Docker Compose | `GenerateComposeFragment()` produces service definitions on the same network | Via container name |
| Kubernetes | Sidecars injected into the plugin pod spec as additional containers | Via `localhost` (shared pod network) |

**Example:** goatkit-devices declares an ADB server sidecar:

```yaml
sidecars:
  - name: adb-server
    image: goatkit/adb-server:latest
    ports: ["5037"]
    privileged: true              # USB device access
    env:
      ADB_SERVER_HOST: "0.0.0.0"
    volumes:
      - /dev/bus/usb:/dev/bus/usb
    healthcheck:
      command: ["adb", "devices"]
      interval: 10s
```

In K8s mode, this becomes a second container in the goatkit-devices pod. The plugin connects to `localhost:5037` — no cross-pod networking needed.

**SidecarSpec fields:**

| Field | Type | Description |
|-------|------|-------------|
| `name` | string | Container name |
| `image` | string | Container image (required) |
| `ports` | []string | Exposed ports |
| `env` | map | Environment variables |
| `volumes` | []string | Volume mounts (`host:container` format) |
| `privileged` | bool | Run with elevated privileges (e.g. USB access) |
| `memory_mb` | int | Memory limit (default: 128Mi) |
| `cpu_millis` | int | CPU limit in millicores (default: 200m) |
| `healthcheck` | object | Health check command and interval |

## Host API

The HostAPI interface (`pkg/plugin/plugin.go`) provides access to host services:

| Function | Signature | Description |
|----------|-----------|-------------|
| `DBQuery` | `(ctx, query, args...) → ([]map[string]any, error)` | SELECT queries with `?` placeholders |
| `DBExec` | `(ctx, query, args...) → (int64, error)` | INSERT/UPDATE/DELETE, returns rows affected |
| `CacheGet` | `(ctx, key) → ([]byte, bool, error)` | Retrieve cached value |
| `CacheSet` | `(ctx, key, value, ttlSeconds) → error` | Store with TTL |
| `CacheDelete` | `(ctx, key) → error` | Remove cached value |
| `HTTPRequest` | `(ctx, method, url, headers, body) → (int, []byte, error)` | Outbound HTTP calls |
| `SendEmail` | `(ctx, to, subject, body, html) → error` | Email via configured provider |
| `Log` | `(ctx, level, message, fields)` | Structured logging (debug/info/warn/error) |
| `ConfigGet` | `(ctx, key) → (string, error)` | Read host config values |
| `Translate` | `(ctx, key, args...) → string` | i18n translation |
| `CallPlugin` | `(ctx, pluginName, fn, args) → (json.RawMessage, error)` | Plugin-to-plugin calls |

The production implementation (`ProdHostAPI` in `internal/platform/plugin/hostapi_prod.go`) wires these to real database, cache (Redis/Valkey), email, and other services. It supports multiple named databases with `@dbname:` query prefix syntax.

## Request & Response Conventions

When the platform routes an HTTP request to a plugin handler, it builds the
`args` payload (`buildPluginArgs` in `internal/api/plugin_handlers.go`) from:

- **URL path params** — e.g. `:id` → `args["id"]`
- **Query params** — single values become strings; repeated values become arrays
- **Request body** —
  - JSON bodies (`Content-Type: application/json`) are merged into `args` field by field, so handlers that unmarshal into a struct pick fields up for free.
  - Non-JSON bodies (XML, CSV, plain text) are passed through verbatim as `args["_body"]` with `args["_content_type"]`, capped at 4 MiB (`maxPluginBodySize`). Use this for imports and webhook-style payloads that aren't JSON.
- **Request metadata** — `_method`, `_path`
- **Authenticated user** — `_user_id`, `_user_email`, `_user_login`, `_customer_login`, `_user_role`, `_is_admin`
- **Org context** — `_org_id` and `org_id` (int64) from the active session, unless the plugin sets `SkipOrgInjection: true`
- **Language** — `_lang`, the user's resolved UI language code (e.g. `de`); also sent to plugin UI page handlers

Client-supplied values under the underscore keys above are dropped before the
host writes its own, and the same envelope goes with every request-driven
plugin call (widgets, plugin UI pages, setup tasks, MCP tools, event
authorizers). The host runs the call with `_user_id` as the acting user,
`_org_id` as the organisation (HostAPI `OrgID`, per-org secrets and files,
sandbox scoping of organisation-owned tables) and `_lang` as the `Translate`
language. See [HOST_API.md](plugins/HOST_API.md#call-context-and-acting-user).

The handler returns `(json.RawMessage, error)`. The dynamic router
(`internal/api/dynamic_router.go`) interprets the JSON response as follows:

- **Error response** — `{"error": "<msg>", "status": <N>}` with `N` in 400–599 maps to the matching HTTP status. Without a `status` field, a Go `error` return becomes HTTP 500. Use this to signal 400/404/502 etc. without every error surfacing as 200-OK-with-body.
- **Redirect** — `{"redirect": "<url>", "status": <303>}` issues an HTTP redirect (default 303 See Other).
- **HTML page** — `{"html": "<markup>", "title": "...", "active_page": "..."}` wraps the HTML in the platform's `plugin_wrapper.pongo2` layout. Set `"raw": true` to emit the HTML without the layout.
- **Binary** — `{"_binary": true, "content_type": "...", "data": "<base64>"}` streams the decoded bytes with the given content type. Optional `"content_disposition"` sets the `Content-Disposition` header (for example `attachment; filename="report.pdf"`); without it the browser's default applies. Responses always carry `X-Content-Type-Options: nosniff`.
- **JSON** (default) — any other JSON object is served as `application/json` with HTTP 200.

## Sandbox & Security Model

Every plugin receives a **SandboxedHostAPI** (`internal/platform/plugin/sandbox.go`) that wraps the real HostAPI with per-plugin enforcement:

### OS-Level Process Isolation (gRPC)

On Linux, gRPC plugin processes are started through `goatflow-plugin-exec` (shipped next to `goats`; `GOATFLOW_PLUGIN_LAUNCHER` overrides the path), which applies the plugin's policy and then runs the plugin binary. If the launcher is missing, or any limit can't be applied, the plugin is not started.

- **Memory** — `memory_mb` (default 512) caps the process heap (`RLIMIT_DATA`); `GOMEMLIMIT` is set to 90% of it. A Go plugin needs at least 128 MB
- **CPU** — `cpu_millis` (default 1000, one core) sets `GOMAXPROCS` (rounded up) and the process runs at lower priority (nice +10)
- **Hard CPU and memory limits** — when GoatFlow can write a delegated cgroup v2 (for example a systemd service with `Delegate=yes`, or a Kubernetes/Docker setup that hands the container its own writable cgroup), each plugin gets its own cgroup with `cpu.max` and `memory.max` from the same values. Otherwise only the limits above apply; the start-up log says which
- **Network** — without the `network` permission the process can't open network sockets (a seccomp filter allows only Unix sockets, which the host connection uses), so all its traffic goes through the host HTTP API and its URL patterns. `GOATFLOW_NO_NETWORK=1` is set in that case. Plugins that talk to services directly declare `{type: network}`
- **Timeouts** — `call_timeout` (default 30s) bounds every call and changes take effect immediately; `init_timeout` (default 10s) bounds `Init`, and a plugin that doesn't finish is not registered
- **Pdeathsig** — `SIGKILL` ensures plugin processes die when the host dies (no orphans)
- **Minimal environment** — plugins receive a stripped-down environment: `PATH`, `HOME` and `TMPDIR` (plugin-specific under `/app/tmp/goatflow-plugin-<name>`), and `TZ`. No database credentials, secrets, or host environment variables are passed through
- **Sandbox (Landlock)** — the launcher confines the plugin with Landlock, which needs no privileges and works for the non-root user in standard containers. The plugin can read and execute only its own directory and system paths (`/usr`, `/lib`, `/bin`, `/sbin`, `/etc`, and the cgroup and CPU files some libraries size themselves from), and write only its `TMPDIR` and `/dev/null`. It has no access to `/proc`, so other processes are invisible to it (no process list, command lines or status) and their memory and environment are closed; `os.Executable` and anything else that reads `/proc/self` fails, and the Go runtime takes `GOMAXPROCS` and `GOMEMLIMIT` from the environment instead. It cannot read GoatFlow's files, and from Linux 6.12 it cannot signal processes outside the sandbox. Without the `network` permission Landlock also refuses TCP bind and connect (Linux 6.7). On a kernel without Landlock (before 5.13, or not enabled) the plugin still starts, the launcher logs a warning, and the Limits page shows the sandbox as not enforced with the kernel version that enables it
- **Never root** — `goats` refuses to start as root (uid 0), so neither GoatFlow nor its plugins run with root privileges
- **GoatFlow's own process** — `goats` marks itself non-dumpable at start-up, so its `/proc` files (environment, memory, open files) belong to root and no process running as the same user can read them, with or without Landlock

Memory, CPU and network are fixed when the plugin starts: changing them in Admin -> Plugins -> Limits restarts the plugin. WASM plugins get the same `memory_mb` as their linear-memory limit and the same call timeout, and a call that runs past it is stopped; they have no network access other than the host API.

The policy comes from, in order: what an administrator saved in Admin -> Plugins -> Limits (`GET`/`PUT`/`DELETE /api/v1/plugins/:name/policy`), what the plugin declares in its registration (or `plugin.yaml` for gRPC), and the defaults. If a plugin's registration asks for different start-time limits than it was started with, it is restarted once with them.

On non-Linux platforms, process sandboxing is not available and a warning is logged. Use containers or limit gRPC plugins to trusted code on these platforms.

### Host HTTP Requests

`HTTPRequest` goes to a URL only if its host matches the plugin's `http` permission scope (`*`, `*.example.com` for the domain and its subdomains, an exact hostname or an IP literal; no ports). In addition:

- **Internal addresses** (loopback, private, link-local, CGNAT, unspecified, multicast and other reserved ranges, including IPv4 addresses inside IPv6 forms) are reachable only when the scope names that host exactly, or an administrator lists it under "Allowed internal hosts" on the plugin's Limits page (`allowed_internal_hosts` in the policy; up to 20 hostnames or IP addresses, no ports or wildcards, applied at once). Wildcards never reach them. The check runs on every resolved address when connecting, so DNS can't be used to slip past it. A plugin that talks to a sidecar on `localhost` declares it, for example `scope: ["*", "localhost"]`
- **Cloud metadata addresses** (169.254.169.254, 169.254.170.2, 100.100.100.200, fd00:ec2::254) are always refused
- **Redirects** — at most 5; every hop must match the scope and passes the same address check; credentials headers are dropped when the host or port changes
- **Response size** — 32 MiB by default; a larger response is an error, never truncated. A plugin can declare `max_http_response_mb` in its resources and an administrator can change it on the Limits page (1 to 1024, applied at once). The response is held in the plugin's memory, so its `memory_mb` must allow for it
- **No proxy** — proxy environment variables are ignored for plugin requests, because the destination has to be checked

### Kubernetes Pod Isolation

When `GOATFLOW_PLUGIN_ISOLATION=k8s`, gRPC plugins run as Kubernetes pods instead of local processes. Each plugin gets:

- **Dedicated Deployment** — auto-generated with resource limits from `ResourcePolicy`
- **Service** — DNS-addressable within the cluster
- **NetworkPolicy** — only GoatFlow can connect to the plugin's gRPC port
- **Sidecar injection** — if the plugin declares sidecars in `plugin.yaml`, they are added as additional containers in the same pod (shared localhost network)
- **Auto-restart** — Kubernetes Deployment controller handles crashes

The generated manifests (`internal/platform/plugin/grpc/k8s_isolation.go`) include Deployment + Service + NetworkPolicy. Sidecars are rendered as additional containers within the pod spec, sharing the pod network — so the plugin connects to its sidecars via `localhost`.

### Health Monitoring & Auto-Recovery

Independent of the K8s controller-managed restarts, the in-process plugin manager runs its own liveness loop suitable for both single-binary and clustered deployments:

- **Probe** — every 60s the manager invokes the reserved function `__health_ping__` on each loaded plugin via the standard `Call` path. Any response within 5s counts as alive (including "unknown function" errors from plugins that don't implement the handler); only a context deadline being exceeded three consecutive times flips a plugin unhealthy. Plugins can opt into rich JSON payloads — see [AUTHOR_GUIDE.md](plugins/AUTHOR_GUIDE.md#health--auto-recovery).
- **Auto-restart** — when wired to a `Restarter` (the loader implements it via `Reload`), unhealthy plugins are restarted with exponential backoff (5s → 5min). Successful recovery resets the backoff state.
- **Crash-loop guard** — more than five restart attempts inside a 10-minute rolling window flips `PluginHealth.CrashLoopAbandoned` true and stops further auto-restarts. Admins clear the flag from `/admin/plugins` (Reset button) or via `POST /api/v1/plugins/:name/reset-crashloop`, which is the signal that the underlying problem has been fixed.
- **Visibility** — `Manager.AllHealthStatuses()` returns per-plugin health (healthy flag, last error, restart attempts, payload, abandonment state) and is rendered as a Health column plus summary cards on the admin Plugins page. The same data is available as JSON at `GET /api/v1/plugins/health`.
- **Toggles** — disable health checking entirely with `GOATFLOW_PLUGIN_HEALTH_CHECK=false`; observe-only mode (probe + log, no restarts) with `GOATFLOW_PLUGIN_AUTO_RESTART=false`.

### Plugin Signing

Plugin code must be signed (`internal/platform/plugin/signing`). Every gRPC binary and WASM module needs a `<file>.sig` next to it: the hex ed25519 signature of the file's SHA-256 hash, made with `gk sign <file>` (or `SignBinary()`).

- **Trusted keys** — the GoatKit publisher key is built in; `GOATFLOW_TRUSTED_KEYS` (comma-separated hex) and `GOATFLOW_TRUSTED_KEYS_FILE` (one key per line) add other publishers. An invalid key stops `goats` from starting. A key named in the marketplace index is not trusted by itself: the error for such a plugin names it so an administrator can add it
- **When it is checked** — on every load (a plugin that fails is not started and the error is logged), and before an install replaces anything: marketplace installs check the package's `.zip.sig` and then the binary's own `.sig` in the staging directory; uploads check a `.zip` package's binary, or a `.wasm` file against the separate signature file uploaded with it. A refused upload is a 400, a refused marketplace install a 422
- **Bundled plugins** — release images ship them signed with the GoatKit key (the `bundled-plugins` Dockerfile stage signs them with the `plugin_signing_key` build secret; release builds fail without it). Local builds ship them unsigned
- **Development** — `GOATFLOW_REQUIRE_SIGNATURES=0` (or `false`) loads unsigned plugins and `goats` logs a warning at start-up; use it only on a system running plugins built from source. The test stack sets it, as its images are local builds
- **Not covered** — template plugins (HTML and YAML only) have no binary to sign; a marketplace install still checks their package signature, an upload does not

### Permission System

Plugins declare what they need via `ResourceRequest` with `Permission` entries. Without an admin-stored `ResourcePolicy` the host grants exactly the declared permissions (never entity `hard_delete`); a stored policy replaces them. Full method-to-permission table: [plugins/HOST_API.md](plugins/HOST_API.md#runtime-support).

Permission types:

| Type | Access Levels | Scope |
|------|--------------|-------|
| `db` | `read`, `write`, `readwrite` | Table allowlist patterns |
| `cache` | `read`, `write`, `readwrite` | Auto-namespaced keys |
| `http` | (any) | URL patterns, e.g. `["*.tenor.com"]` |
| `email` | (any) | Domain allowlist, e.g. `["@example.com"]` |
| `config` | `read` | Key patterns (sensitive keys blocked) |
| `plugin_call` | (any) | Plugin name allowlist |
| `file` | `read`, `write`, `readwrite` | Own plugin's files |
| `article` | `read`, `write`, `readwrite` | — |
| `ticket` | `read`, `write`, `readwrite` | — |
| `entity` | `read`, `write`, `readwrite`, `hard_delete` | Entity types |

### Enforcement

- **Permission checks** — every HostAPI call from either runtime goes through the plugin's `SandboxedHostAPI` (gRPC callbacks are bound to it at `Init`)
- **DDL blocking** — plugins without write access cannot execute DROP, ALTER, TRUNCATE, CREATE, GRANT, REVOKE
- **SQL table scoping** — `sqlTables()` lexes the SQL (joins, comma lists, quoted and schema-qualified names, CTEs); written tables need a `db` write grant, all others a `db` read grant
- **HTTP URL filtering** — outbound requests checked against allowed URL patterns (wildcard subdomain matching)
- **Cache namespacing** — keys auto-prefixed with `plugin:<name>:` to prevent cross-plugin collisions
- **Plugin call scoping** — CallPlugin checks which target plugins are in the caller's allowed scope
- **Call depth limiting** — plugin-to-plugin calls are tracked via context; maximum depth of 10 prevents infinite recursion
- **Config key blacklist** — sensitive configuration keys are blocked by default (patterns: `database.*`, `password`, `secret`, `token`, `key`, `auth`, `ldap.*`, `smtp.*`, `aws.*`, `gcp.*`, `azure.*`, etc.)
- **Email domain scoping** — if the `email` permission has a scope (e.g. `["@example.com"]`), recipients are validated against the allowed domains
- **Email rate limiting** — 10 emails per minute per plugin (hardcoded sliding window)
- **Caller identity stamping** — the host sets the authenticated caller name on all gRPC HostAPI calls; plugins cannot impersonate other plugins
- **Blocked status** — a "blocked" policy kills all HostAPI access

### Rate Limiting

Sliding window rate limiters per plugin:

- **DB queries/min** — limits DBQuery + DBExec combined
- **HTTP requests/min** — limits outbound HTTP calls
- **Calls/sec** — limits overall call rate
- **Emails/min** — 10 per minute per plugin

Default policy (`DefaultResourcePolicy`):
- Status: `pending_review`
- Memory: 256 MB
- Call timeout: 30s
- Permissions: DB read-only + cache read/write + own files read/write (used only when the plugin declares no permissions)
- Rate limits: 100 calls/sec, 600 DB queries/min, 60 HTTP requests/min

### Resource Accounting

Atomic counters track per-plugin usage:
- DB queries, DB execs, cache operations, HTTP requests, plugin calls, errors
- Last call timestamp
- Accessible via `Manager.PluginStats()` and `Manager.AllPluginStats()`

### Atomic Plugin Reload

`ReplacePlugin()` in the Manager performs blue-green replacement: the new plugin is fully initialized before the old one is shut down, with the swap happening under a single mutex lock. This eliminates request-dropping windows during hot reload.

### Live Policy Updates

Policies can be updated at runtime via `SandboxedHostAPI.UpdatePolicy()`. The sandbox uses a `sync.RWMutex` to protect the policy pointer — reads acquire RLock, updates acquire full Lock. Changes take effect immediately on the next HostAPI call without requiring plugin restart.

### Policy Persistence

Policies are serialized as JSON and stored in the `sysconfig_modified` table (key: `Plugin::<name>::Policy`). Policies survive restarts and are loaded when the plugin is registered.

### Policy Lifecycle

1. Plugin registers → gets its declared permissions (or `DefaultResourcePolicy` when it declares none); declared `hard_delete` is dropped
2. Admin reviews plugin's `ResourceRequest`
3. Admin sets `ResourcePolicy` via `Manager.SetPolicy()` — approving, restricting, or blocking
4. Policy persisted to database and sandbox updated immediately via `UpdatePolicy()`

### ZIP Package Security

Plugin ZIP extraction (`internal/platform/plugin/packaging/`) enforces strict limits:

- **Symlink rejection** — symlinks in archives are rejected (prevents path traversal)
- **File size limit** — 100 MB per file maximum
- **Total size limit** — 500 MB total extracted content
- **File count limit** — maximum 1,000 files per archive

## Scheduler Integration

Plugin-defined cron jobs are registered with the scheduler (`internal/platform/plugin/scheduler.go`). Jobs declared in `GKRegistration.Jobs` are automatically wired to the scheduler service with configurable timeouts.

## Packaging

Plugin packages (`internal/platform/plugin/packaging/`) support ZIP distribution:

```
my-plugin.zip
├── manifest.yaml
├── plugin.wasm (or binary for gRPC)
├── templates/
├── static/
└── i18n/
```

## Template Integration

Plugin functions are callable from Pongo2 templates via the `{% use %}` directive:

```html
{% use "my_plugin" %}
```

The directive is idempotent — first encounter triggers lazy loading; subsequent calls are no-ops.

## Admin UI

Plugin management is available at `/admin/plugins`:

- Enable/disable plugins with state persisted to sysconfig
- View plugin logs (in-memory ring buffer per plugin)
- Inspect registered routes, widgets, jobs, and menu items
- JWT-authenticated API endpoints for programmatic management

## Example Plugins

- **Stats** (`plugins/stats/`) — WASM plugin providing dashboard widgets
- **Hello gRPC** (`internal/platform/plugin/grpc/example/`) — gRPC plugin demonstrating routes and widgets

## Developer Experience

- **CLI scaffolding**: `gk init my-plugin --type wasm|grpc`
- **Hot reload**: File watcher auto-reloads on plugin changes (no env var needed)
- **Public SDK types**: `pkg/plugin/` for the Plugin interface and types; `pkg/plugin/grpcutil/` for gRPC plugin serving
- **Documentation**: Author Guide, Host API Reference, WASM Tutorial, gRPC Tutorial

## See Also

- [Plugin Author Guide](plugins/AUTHOR_GUIDE.md) — How to build plugins
- [Advanced Plugin Development](plugins/ADVANCED_PATTERNS.md) — Custom fields, plugin UIs (`UISpec`/`AppMode`), and enterprise patterns
- [Host API Reference](plugins/HOST_API.md) — Full API documentation
- [gRPC Tutorial](plugins/GRPC_TUTORIAL.md) — Step-by-step gRPC plugin guide
- [WASM Tutorial](plugins/WASM_TUTORIAL.md) — Step-by-step WASM plugin guide
- [ROADMAP](../ROADMAP.md) — Release timeline
