# Plugin Author Guide

This guide covers everything you need to know to build plugins for GoatFlow.
For custom fields across GoatKit entities, standalone plugin UIs (`UISpec` / `AppModeSpec`), and enterprise multi-org/RBAC/cascade patterns, see [Advanced Plugin Development](./ADVANCED_PATTERNS.md).

## Overview

GoatFlow supports two plugin runtimes:

| Type | Language | Use Case | Performance |
|------|----------|----------|-------------|
| **WASM** | TinyGo, Rust, AssemblyScript | Sandboxed, portable | Good |
| **gRPC** | Go (native) | Full language features, I/O-heavy | Excellent |

**Note:** gRPC plugins use HashiCorp go-plugin with net/rpc — no protoc or proto files needed.

## Quick Start

### Scaffold a New Plugin

```bash
# WASM plugin (TinyGo)
gk init my-plugin --type wasm

# gRPC plugin (Go)
gk init my-plugin --type grpc
```

### Build & Install

```bash
cd my-plugin
./build.sh                          # Compiles to .wasm or binary
cp -r . /path/to/goatflow/plugins/  # Install
```

## Plugin Metadata

### WASM Plugins

WASM plugins self-describe via their `GKRegister()` export function — no separate manifest file is needed. The returned `GKRegistration` struct declares all capabilities.

### gRPC Plugins

gRPC plugins require a `plugin.yaml` file alongside the binary:

```yaml
name: my-plugin
version: "1.0.0"
runtime: grpc
binary: my-plugin
description: My plugin description
author: Acme Corp
license: Apache-2.0
dependencies: [goatkit-media]       # Other plugins this depends on; list them in your marketplace entry too, which is what installs them
resources:
  memory_mb: 512
  call_timeout: 30s
  init_timeout: 10s
  permissions:
    - type: db
      access: readwrite
    - type: cache
      access: readwrite
    - type: http
      scope: ["api.example.com", "*.cdn.example.com"]
    - type: email
    - type: plugin_call
      scope: ["stats"]
sidecars:                            # Optional companion containers
  - name: my-sidecar
    image: myorg/my-sidecar:latest
    ports: ["8080"]
    healthcheck:
      command: ["curl", "-f", "http://localhost:8080/health"]
```

The plugin also self-describes via `GKRegister()` for routes, widgets, jobs, menu items, i18n, and error codes. See [Sidecar Containers](../PLUGIN_PLATFORM.md#sidecar-containers) for details on declaring companion services.

### Directory Layout

```
plugins/
├── stats.wasm              # WASM plugin (single file)
└── my-plugin/              # gRPC plugin (directory)
    ├── plugin.yaml         # Required manifest
    └── my-plugin           # Executable binary
```

## Registration (GKRegistration)

Both WASM and gRPC plugins return a `GKRegistration` struct from `GKRegister()`:

```go
return &plugin.GKRegistration{
    Name:        "my-plugin",
    Version:     "1.0.0",
    Description: "What this plugin does",
    Author:      "Your Name",
    License:     "Apache-2.0",
    Homepage:    "https://github.com/you/my-plugin",

    Routes: []plugin.RouteSpec{
        {
            Method:      "GET",
            Path:        "/api/plugins/my-plugin/data",
            Handler:     "get_data",
            Middleware:  []string{"auth"},
            Description: "Returns plugin data",
        },
    },

    Widgets: []plugin.WidgetSpec{
        {
            ID:       "my-widget",
            Title:    "My Widget",
            Handler:  "render_widget",
            Location: "agent_home",
            Size:     "medium",
        },
    },

    MenuItems: []plugin.MenuItemSpec{
        {
            ID:       "my-menu",
            Label:    "My Plugin",
            Icon:     "puzzle",
            Path:     "/admin/my-plugin",
            Location: "admin",
        },
    },

    Jobs: []plugin.JobSpec{
        {
            ID:          "daily-sync",
            Schedule:    "0 0 * * *",
            Handler:     "daily_sync",
            Description: "Syncs data daily",
            Enabled:     true,
            Timeout:     "5m",
        },
    },

    I18n: &plugin.I18nSpec{
        Namespace: "my_plugin",
        Languages: []string{"en", "de"},
        Translations: map[string]map[string]string{
            "en": {"title": "My Plugin", "description": "Plugin description"},
            "de": {"title": "Mein Plugin", "description": "Plugin-Beschreibung"},
        },
    },

    ErrorCodes: []plugin.ErrorCodeSpec{
        {Code: "sync_failed", Message: "Sync operation failed", HTTPStatus: 500},
    },

    // Navigation control — hide default menu items and set a custom landing page
    HideMenuItems: []string{"dashboard", "tickets", "queues"},
    LandingPage:   "/my-plugin",

    Resources: &plugin.ResourceRequest{
        MemoryMB:    512,
        CallTimeout: "30s",
        Permissions: []plugin.Permission{
            {Type: "db", Access: "read"},
            {Type: "cache", Access: "readwrite"},
        },
    },
}
```

## Host API

Plugins interact with GoatFlow through the HostAPI interface. See [HOST_API.md](./HOST_API.md) for the full reference.

### Database

```go
// Query (read)
rows, err := host.DBQuery(ctx, "SELECT id, name FROM queues WHERE valid_id = ?", 1)

// Execute (write) — returns rows affected
affected, err := host.DBExec(ctx, "UPDATE tickets SET title = ? WHERE id = ?", "New Title", 123)
```

### Cache

```go
// Cache with TTL (keys are auto-namespaced per plugin)
host.CacheSet(ctx, "stats", statsJSON, 300) // 5 min TTL
data, found, err := host.CacheGet(ctx, "stats")
host.CacheDelete(ctx, "stats")
```

### HTTP Requests

```go
statusCode, body, err := host.HTTPRequest(ctx, "POST", "https://api.example.com/webhook",
    map[string]string{"Content-Type": "application/json", "Authorization": "Bearer token"},
    []byte(`{"event": "ticket.created"}`))
```

### Email

```go
err := host.SendEmail(ctx, "user@example.com", "Subject", "<h1>Hello</h1>", true)
```

### Logging

```go
host.Log(ctx, "info", "Processing ticket", map[string]any{
    "ticket_id": 123,
    "action":    "update",
})
```

### Configuration

```go
appName, err := host.ConfigGet(ctx, "app.name")
```

### i18n

```go
title := host.Translate(ctx, "my_plugin.title")
```

### Time (WASM plugins)

WASM guests get the real system clock, so `time.Now()` is correct, but TinyGo
has no timezone data and reports UTC. Ticket timestamps are stored as the
server's local wall clock, so call the `time_now` host function to get the
server's local time with its offset (`{"now": "2026-10-01T14:03:00.123+02:00"}`)
and compute day boundaries from that. Bind them as `?` parameters rather than
using SQL date functions, whose results depend on the database time zone.

### Whose day is it?

Day boundaries belong to a person, not the server. Requests carry the caller's
time zone preference as `args["_user_timezone"]` (an IANA name; absent when
unset) - resolve `_user_timezone` → `ConfigGet("app.timezone")` → UTC and do
your "today" / "which day was this file recorded" arithmetic in that zone. Store
calendar days as plain `YYYY-MM-DD` strings and instants in UTC; convert
between the two only at these edges.

### Plugin-to-Plugin Calls

```go
result, err := host.CallPlugin(ctx, "other-plugin", "get_stats", args)
```

## Resources & Permissions

### Declaring Resources

Plugins declare their resource needs in `ResourceRequest` (via `GKRegistration.Resources` or `plugin.yaml`):

```go
Resources: &plugin.ResourceRequest{
    MemoryMB:    512,
    CallTimeout: "30s",
    Permissions: []plugin.Permission{
        {Type: "db", Access: "read"},
        {Type: "cache", Access: "readwrite"},
        {Type: "http", Scope: []string{"*.example.com"}},
        {Type: "email"},
        {Type: "plugin_call", Scope: []string{"stats"}},
    },
}
```

### Permission Types

| Type | Access | Scope |
|------|--------|-------|
| `db` | `read`, `write`, `readwrite` | Table patterns (e.g. `["tickets", "queue"]`) |
| `cache` | `read`, `write`, `readwrite` | Auto-namespaced |
| `http` | — | Hosts (`api.example.com`, `*.example.com`, or `*` for any host) |
| `email` | — | Domain patterns (e.g. `["@example.com"]`) |
| `config` | `read` | Key patterns |
| `plugin_call` | — | Plugin names (`["stats", "analytics"]`) |
| `file` | `read`, `write`, `readwrite` | — (own plugin's files only) |
| `article` | `read`, `write`, `readwrite` | — |
| `ticket` | `read`, `write`, `readwrite` | — |
| `entity` | `read`, `write`, `readwrite`, `hard_delete` | Entity types (`["ticket"]`) |

Several entries of the same type add up, each on its own scope. Which HostAPI method needs which permission: [HOST_API.md](HOST_API.md#runtime-support).

### What Happens at Registration

1. Without an admin-stored policy, the plugin gets exactly the permissions it declares (with the default rate limits below). A plugin that declares nothing gets `DefaultResourcePolicy` (DB read-only, cache and own files read/write).
2. `entity` `hard_delete` is never granted from a declaration; an admin must store a policy that grants it.
3. An admin-stored policy (`Plugin::<name>::Policy`) replaces the declarations: it can grant more, grant less, or block the plugin.
4. The `SandboxedHostAPI` enforces the effective policy on every HostAPI call, in both runtimes. Declare everything your plugin uses: an undeclared call fails with `... access not granted`.

### Rate Limits

Default rate limits (configurable by admin per plugin):

- 100 calls/second
- 600 DB queries/minute
- 60 HTTP requests/minute

Exceeding limits returns an error — the call is not executed.

## Security & Sandbox

Every plugin gets a `SandboxedHostAPI` wrapper that enforces:

- **Permission checks** on every HostAPI call
- **DDL blocking** — no DROP/ALTER/TRUNCATE/CREATE without DB write permission
- **SQL table whitelisting** — if your `db` permission has a scope (e.g. `["tickets", "queue"]`), queries touching other tables are rejected. Table names are parsed from the SQL automatically
- **HTTP URL filtering** — outbound requests checked against allowed patterns
- **Cache key namespacing** — keys prefixed with `plugin:<name>:` automatically
- **Plugin call scoping** — can only call plugins listed in scope
- **Call depth limiting** — plugin-to-plugin call chains are limited to depth 10 (prevents infinite recursion)
- **Config key restrictions** — sensitive keys are blocked by default (database credentials, passwords, secrets, tokens, auth config, cloud provider keys). If your `config` permission has a scope, only matching keys are accessible
- **Email domain scoping** — if your `email` permission has a scope (e.g. `["@mycompany.com"]`), recipients are validated against allowed domains. Rate limited to 10 emails/minute
- **Caller identity** — the host stamps your plugin name on all calls; you cannot impersonate other plugins
- **Blocked status** — admin can block a plugin, killing all HostAPI access
- **Rate limiting** — sliding window limiters per resource type
- **Resource accounting** — atomic counters for all operations, visible to admin

### Plugin Signing

GoatFlow loads only signed plugin code. Sign the binary (gRPC) or module (WASM) and ship the signature inside your package:

1. **Generate a key pair** — `gk keygen`. Keep the private key secret (a CI secret for releases)
2. **Sign the binary** — `gk sign bin/my-plugin --key <private>` writes `bin/my-plugin.sig`, the hex ed25519 signature of the file's SHA-256 hash
3. **Package both** — put `my-plugin.sig` in the ZIP next to `my-plugin`, then sign the ZIP too (`gk sign my-plugin.zip`) and publish `my-plugin.zip.sig` with the release; the marketplace checks it before unpacking. goat-kb's `make sign` does all three
4. **Get trusted** — GoatFlow trusts the GoatKit key and the keys an administrator adds with `GOATFLOW_TRUSTED_KEYS`. Publish your public key (the marketplace entry's `public_key`) so administrators can add it

An unsigned or untrusted plugin is refused at install and at every start. While you develop, run GoatFlow with `GOATFLOW_REQUIRE_SIGNATURES=0`; never on a production system.

### gRPC Process Isolation (Linux)

On Linux, gRPC plugins are started with the limits from their policy (see [Plugin Platform](../PLUGIN_PLATFORM.md#os-level-process-isolation-grpc)):

- **Memory and CPU** — `memory_mb` (default 512; a Go plugin needs at least 128) and `cpu_millis` (default 1000, one core). Hard cgroup limits apply where the host delegates a cgroup; otherwise a heap limit, `GOMEMLIMIT`, `GOMAXPROCS` and lower priority
- **Network** — the process can't open network connections unless it declares `{type: network}`; without it, use `HTTPRequest`, which is checked against your `http` scope. Internal addresses (localhost, LAN) are reachable through `HTTPRequest` only when your scope names the host exactly (declare `localhost` for a sidecar) or an administrator allows the host. Responses are capped at 32 MB unless you declare `max_http_response_mb` (up to 1024); allow for it in `memory_mb`
- **Timeouts** — `call_timeout` bounds every call; `init_timeout` (default 10s) bounds `Init`
- **Parent death signal** — plugin is killed if the host process dies
- **Files and other processes** — a Landlock sandbox lets the process read and execute only its own directory and system paths, and write only `TMPDIR` (`HOME`). Keep anything the plugin writes there; data that must last goes through the HostAPI file storage or database. There is no `/proc`: other processes are invisible, and `os.Executable` or other `/proc/self` reads fail. It can't read GoatFlow's files, and from Linux 6.12 can't signal other processes
- **Minimal environment** — only `PATH`, `HOME`, `TMPDIR`, and `TZ` are set (plus `GOATFLOW_NO_NETWORK=1` without the `network` permission). **No database credentials or secrets are passed to plugin processes**

Declare in `plugin.yaml` as well as in your registration: the host reads `plugin.yaml` before starting the process, and restarts it once if the registration asks for different memory, CPU or network.

## Navigation Control

Plugins can customize the GoatFlow navigation to create focused, single-purpose experiences — for example, a plugin that replaces the helpdesk UI entirely with its own interface.

### Menu Item Locations

Pick the location by what the page is for, not by who builds it:

| `Location` | Where it appears | Use for |
|------------|------------------|---------|
| `agent` | Agent top nav + mobile sidebar | Pages agents work in every day |
| `admin` | Card in **Admin → Plugin Administration** | Organisation-wide settings (gate the route with `admin` middleware) |
| `profile` | **Profile → Connected accounts** | Per-user settings an agent sets once, e.g. connecting their own calendar or mailbox |
| `customer` | Customer portal nav (filtered by plugin access) | Customer-facing pages |

A settings page that a user visits once should not take a top-nav slot: a nav entry promises a place to work in. Items are sorted by `Order` (ascending), then plugin name, then `ID`. `Label` may be an i18n key from the plugin's `I18nSpec` (e.g. `calendar.menu.connections`); every location renders it through `t()`, so plain text labels still work.

### Hiding Default Menu Items

Use `HideMenuItems` to remove built-in navigation entries when your plugin is enabled:

```go
HideMenuItems: []string{"dashboard", "tickets", "queues", "phone_ticket", "email_ticket", "admin"},
```

Available menu item IDs:

| ID | Menu Entry |
|----|------------|
| `dashboard` | Agent dashboard |
| `tickets` | Ticket list |
| `queues` | Queue view |
| `phone_ticket` | New phone ticket |
| `email_ticket` | New email ticket |
| `admin` | Admin panel |

Hidden items are removed from both desktop and mobile navigation. Multiple plugins can hide items — the union of all `HideMenuItems` from enabled plugins is applied.

### Custom Landing Page

Use `LandingPage` to redirect users to your plugin's page after login instead of the default dashboard:

```go
LandingPage: "/my-plugin",
```

When set, non-customer users are redirected to this path after successful login. If multiple plugins define a landing page, the first one registered takes effect.

### Example: Plugin-as-App

To make your plugin the primary application (hiding the helpdesk entirely):

```go
return &plugin.GKRegistration{
    Name:          "my-app",
    HideMenuItems: []string{"dashboard", "tickets", "queues", "phone_ticket", "email_ticket"},
    LandingPage:   "/my-app",
    MenuItems: []plugin.MenuItemSpec{
        {ID: "my-app-home", Label: "Home", Icon: "home", Path: "/my-app", Location: "agent"},
    },
    Routes: []plugin.RouteSpec{
        {Method: "GET", Path: "/my-app", Handler: "render_home", Middleware: []string{"auth"}},
    },
}
```

This pattern is ideal for standalone products built on the GoatKit platform — the plugin becomes the entire user experience while still leveraging GoatKit's auth, database, and plugin infrastructure. It applies to **every** agent, administrators included, which suits an instance that runs nothing but your plugin.

### App Mode (per group)

On a mixed instance — helpdesk agents, your plugin's users and administrators side by side — hide the helpdesk only for the agents who live in your plugin. `AppMode` is resolved per user from group membership, so adding someone to a group is the whole switch:

```go
AppMode: &plugin.AppModeSpec{
    Groups:          []string{"coach", "coach_admin"},       // who gets the app; empty = every non-admin agent
    LandingPage:     "/ui/goatcoach_coach/",                 // after login
    HideMenuItems:   []string{"dashboard", "tickets", "queues", "phone_ticket", "email_ticket"},
    HidePluginMenus: true,                                   // other plugins' agent menu entries go too
    Branding:        &plugin.UIBrandingSpec{AppName: "GoatCoach", Icon: "fa-bullseye", Favicon: "data:image/svg+xml;base64,..."},
},
```

What the platform does for an agent in one of the groups:

- redirects them to `LandingPage` after login (password, second factor, passkey and SSO logins alike);
- hides the listed menu items and, with `HidePluginMenus`, every other plugin's agent menu entry — your own entries stay;
- shows your `Branding` in the standard shell: logo linking to the landing page — or, without a `Logo`, the `Icon` and `AppName` as a wordmark in the theme's own colours — favicon, page title, and `Color` as `--gk-ui-brand`.

What it never does:

- **touch administrators** — anyone in the `admin` group keeps the full helpdesk and the Administration menu, whatever other groups they hold, and `"admin"` in `HideMenuItems` is ignored;
- **block pages** — navigation is hidden, not locked; `/tickets` and the rest stay reachable by URL, so links from your app into tickets and attachments keep working. Gate your own routes as usual;
- **take over the login page or the customer portal**.

Administrators can switch a plugin's app mode off without disabling the plugin (**Admin → Plugin Administration → plugin details → App mode**, stored as `Plugin::<name>::AppMode`). When several enabled plugins declare an app mode for the same agent, the first by plugin name wins. Hosts older than the version that introduced `AppMode` ignore the field, so you can declare it before raising `MinHostVersion`.

The standard shell is the right one for an app-mode UI: the agent keeps the user menu, so they can still reach their profile (time zone, connected accounts, security) and log out.

## Routes

Register HTTP endpoints your plugin handles:

```go
Routes: []plugin.RouteSpec{
    {Method: "GET", Path: "/api/plugins/stats/overview", Handler: "stats_overview", Middleware: []string{"auth", "admin"}},
    {Method: "POST", Path: "/api/plugins/stats/refresh", Handler: "stats_refresh", Middleware: []string{"auth", "admin"}},
}
```

### Middleware Options

- `auth`: any authenticated caller (session cookie, Bearer JWT or API token), agent or customer
- `admin`: authenticated admin
- `agent`: authenticated agent; customers get 403
- `customer`: authenticated customer; agents get 403
- `group:<name>`: authenticated agent in the group (admins bypass, customers refused)
- `plugin:<plugin>:<agentGroup>`: admins, agents in `agentGroup`, or customers whose organisation was granted the plugin
- `webhook`: no session; rate limited and HMAC-signature verified

A route with no middleware is public. A route listing any other name (a typo, or an unsupported entry) is not registered: the host logs an error rather than serve it without the gate you asked for.

Every call carries the caller in reserved args set by the host: `_user_id`, `_user_login`, `_user_email`, `_user_role`, `_customer_login`, `_is_admin` (always present), `_org_id`, `_lang`, `_method`, `_path`, and `_body` / `_content_type` for non-JSON bodies. Values a client sends under these names are dropped. `_user_id` is a `customer_user` id when `_user_role` is `Customer`; never treat it as an agent id.

The same middleware applies when a route is called as an MCP tool. Declared `MCPTools` use the middleware of the routes that share their handler, or `agent` when no route does; `webhook` routes are not callable through MCP. `POST /api/v1/plugins/:name/call/:fn` bypasses route middleware and is admin-only.

### UI Auth

`UISpec.Auth.Method` is `session` (default for `admin_page`, `agent_app`, `customer_app`), `token`, or `none` (default for `public_page`, `kiosk`). `session` and `token` both accept a session cookie, Bearer JWT or API token; `admin_page` and `agent_app` UIs then admit agents only and `customer_app` UIs customers only. `Auth.Groups` lists agent groups the caller must all belong to (admins bypass), e.g. `[]string{"admin"}` for an admin-only page. A UI with any other method, or with groups on a `none` or `customer_app` UI, is not registered.

A public UI (auth method `none`) is rate limited per client IP: `UISpec.RateLimit` requests per minute, 60 when unset. Requests over the budget get `429 Too Many Requests` with `Retry-After`. `RateLimit` has no effect on authenticated UIs.

## Live Events (SSE)

`HostAPI.PublishEvent(ctx, channel, eventType, data)` pushes an event to browsers subscribed to `GET /api/v1/plugins/{name}/events/{channel}` (Server-Sent Events). Only authenticated agents can subscribe.

To decide per caller and channel who may subscribe, name an authorizer function in the registration:

```go
return &plugin.GKRegistration{
    Name:            "my-plugin",
    EventAuthorizer: "authorize_events",
    // ...
}
```

Before opening a stream the host calls it with `{"channel": "<channel>"}` plus the caller envelope (`_user_id`, `_user_login`, `_user_role`, `_is_admin`, `_org_id`, ...). Return `{"allow": true}` to admit the subscription; `{"allow": false}` (or any other answer) is a `403`, and an error from the function is a `502`. Without an `EventAuthorizer` every authenticated agent can subscribe to every channel of the plugin, so don't publish data on a channel that not all agents may see unless you declare one.

## Widgets

Dashboard widgets return HTML from their handler:

```go
Widgets: []plugin.WidgetSpec{
    {ID: "ticket-stats", Title: "Ticket Statistics", Handler: "render_ticket_stats", Location: "agent_home", Size: "large"},
}
```

### Widget Locations

- `agent_home` — Agent dashboard
- `admin_home` — Admin dashboard
- `customer_home` — Customer portal dashboard

### Widget Sizes

- `small` — 1/4 width
- `medium` — 1/2 width
- `large` — 3/4 width
- `full` — Full width

## Scheduled Jobs

```go
Jobs: []plugin.JobSpec{
    {ID: "hourly-cleanup", Schedule: "0 * * * *", Handler: "cleanup_old_data", Description: "Removes stale cache entries", Enabled: true, Timeout: "5m"},
}
```

Schedule format is standard cron. Jobs are registered with GoatFlow's scheduler service automatically.

## Internationalization (i18n)

Provide translations inline or via files. Translations are namespaced per plugin:

```go
I18n: &plugin.I18nSpec{
    Namespace: "my_plugin",
    Translations: map[string]map[string]string{
        "en": {"widget_title": "My Widget", "no_data": "No data available"},
        "de": {"widget_title": "Mein Widget", "no_data": "Keine Daten verfügbar"},
    },
}
```

Access in handlers:

```go
title := host.Translate(ctx, "my_plugin.widget_title")
```

Every plugin call from a route or UI page carries the user's resolved
language in `args["_lang"]` (`?lang=`, cookie, user preference,
Accept-Language). gRPC plugins should look strings up locally with it: their
`host.Translate` callback crosses the RPC boundary without the request
context, so it always resolves the default language (`en`). Declaring the
same maps in `I18nSpec` still registers them with the host catalogue.

## Plugin UI Offline Caching

Plugin UIs can enable PWA support and ask GoatFlow's root service worker to
pre-cache selected UI routes for offline use:

```go
UIs: []plugin.UISpec{
    {
        ID:    "app",
        Name:  "Field App",
        Type:  "agent_app",
        Shell: "minimal",
        Routes: []plugin.UIRouteSpec{
            {Path: "/", Handler: "render_home"},
            {Path: "/jobs", Handler: "render_jobs"},
        },
        PWA: &plugin.UIPWASpec{
            Enabled:     true,
            Display:     "standalone",
            CacheRoutes: []string{"/", "/jobs"},
        },
    },
}
```

`CacheRoutes` are relative to the UI base path (`/ui/{plugin}_{ui}/`) and must be
same-origin GET routes. GoatFlow ignores external URLs, `..` path escapes,
disabled/PWA-disabled UIs, and cache routes that target UI routes declared with a
non-GET method. Global operators can combine plugin routes with core app rules
through `ServiceWorker::*` sysconfig settings; supported strategies are
`network-first`, `cache-first`, `stale-while-revalidate`, and `network-only`.

## Packaging

### ZIP Package Structure

```
my-plugin.zip
├── plugin.yaml       # Plugin metadata (required)
├── <binary>          # gRPC plugin binary (name from plugin.yaml)
├── assets/           # Optional static files
└── i18n/             # Optional translation files
```

### Install

Upload via Admin → Plugins, or copy to the `plugins/` directory. Hot reload will pick up changes automatically.

## Health & Auto-Recovery

The plugin manager probes every loaded plugin every 60s by invoking the reserved function name `__health_ping__` on the plugin's `Call` path. There is no separate `Ping()` interface method — handle the function name in your normal `Call` dispatch.

### What the manager treats as healthy

Any response within 5s — including an "unknown function" error — counts as healthy: the round-trip itself proves the plugin process is alive and responsive. Only `context.DeadlineExceeded` after three consecutive probes flips a plugin to unhealthy. Plugins that don't recognise the function name therefore stay healthy out of the box; you don't have to do anything.

### Optional: returning a rich payload

If your plugin wants to surface custom health detail (queue depth, downstream connectivity, version, last-sync time), handle the function name and return a JSON object. The manager validates and stores it on `PluginHealth.Payload` for the admin UI to render.

```go
func (p *MyPlugin) Call(ctx context.Context, fn string, args json.RawMessage) (json.RawMessage, error) {
    if fn == "__health_ping__" {
        return json.Marshal(map[string]any{
            "queue_depth":    len(p.workQueue),
            "version":        p.version,
            "downstream_ok":  p.checkDownstream(ctx),
        })
    }
    // … your normal dispatch …
}
```

Non-JSON bodies are silently dropped (the plugin still counts as healthy — the dashboard just shows no payload). Keep the handler fast: it shares the 5s probe budget with the round-trip.

### Auto-restart

When a plugin is marked unhealthy, the loader is asked to `Reload` it with exponential backoff (5s → 5min) and a crash-loop guard (>5 attempts in a 10-minute window → abandoned, requires admin reset via Admin → Plugins → Reset). Plugins that recover after a Reload reset their backoff state automatically. Operators can disable auto-restart with `GOATFLOW_PLUGIN_AUTO_RESTART=false` if they want health observation without recovery.

## Hot Reload (Development)

The plugin loader watches the `plugins/` directory via fsnotify:

- **WASM**: Drop a new `.wasm` file → auto-loaded. Modify → auto-reloaded. Delete → auto-unloaded.
- **gRPC**: Add a directory with `plugin.yaml` → auto-discovered and loaded. Rebuild the binary → auto-reloaded (500ms debounce for build tools).

No environment variable or restart needed.

## Best Practices

### 1. Handle Errors Gracefully

```go
result, err := host.DBQuery(ctx, query, args...)
if err != nil {
    host.Log(ctx, "error", "Query failed", map[string]any{"error": err.Error()})
    return nil, fmt.Errorf("database error: %w", err)
}
```

### 2. Use Caching

```go
cached, found, _ := host.CacheGet(ctx, "expensive_stats")
if found {
    return cached, nil
}
stats := computeExpensiveStats()
host.CacheSet(ctx, "expensive_stats", stats, 300)
return stats, nil
```

### 3. Request Minimal Permissions

Only request what you actually need. Plugins start with restrictive defaults — requesting less means faster admin approval.

### 4. Version Your API

```go
Routes: []plugin.RouteSpec{
    {Path: "/api/plugins/my-plugin/v1/data", Handler: "get_data_v1"},
    {Path: "/api/plugins/my-plugin/v2/data", Handler: "get_data_v2"},
}
```

### 5. Document Your Plugin

Include a README.md with what the plugin does, configuration options, API endpoints, and changelog.

## Debugging

### View Logs

Admin → Plugins → View Logs. Plugin name is automatically added to all log entries.

### Hot Reload

Modify your plugin file/binary and the platform reloads it automatically with 500ms debounce.

## Example Plugins

See the source tree for examples:

- `plugins/stats/` — WASM plugin with dashboard widgets, API routes and a scheduled job
- `internal/platform/plugin/grpc/example/` — gRPC plugin with routes and widgets

## Getting Help

- [Advanced Plugin Development](./ADVANCED_PATTERNS.md)
- [Host API Reference](./HOST_API.md)
- [WASM Plugin Tutorial](./WASM_TUTORIAL.md)
- [gRPC Plugin Tutorial](./GRPC_TUTORIAL.md)
- [Plugin Platform Overview](../PLUGIN_PLATFORM.md)
