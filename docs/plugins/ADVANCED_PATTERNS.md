# Advanced Plugin Development: Custom Fields, UIs, and Enterprise Patterns

This guide covers the advanced platform capabilities exposed in `pkg/plugin/plugin.go`: custom fields across GoatKit entities, standalone and app-mode plugin UIs, and enterprise patterns (multi-organisation isolation, licensing entitlements, encrypted secrets, GDPR deletion cascades, setup tasks, SSE streams, and MCP tools).

Start with the [Plugin Author Guide](AUTHOR_GUIDE.md), [WASM Tutorial](WASM_TUTORIAL.md), or [gRPC Tutorial](GRPC_TUTORIAL.md) if you have not yet scaffolded and loaded a basic plugin.

---

## 1. Custom Fields in Plugins

Plugins can declare structured fields on core GoatKit entities without altering SQL schemas. The platform automatically validates inputs, persists values in the `gk_custom_field_*` EAV tables, indexes searchable/spatial fields, and renders them in forms and views.

### Declaring Fields in `GKRegistration.CustomFields`

Each entry uses `plugin.CustomFieldSpec`:

```go
CustomFields: []plugin.CustomFieldSpec{
    {
        Name:        "account_tier", // auto-prefixed by host -> "<plugin>_account_tier"
        Label:       "Account Tier", // plain label or plugin i18n key
        EntityType:  "organisation",
        FieldType:   "select",
        Section:     "crm",
        Order:       10,
        Required:    false,
        Description: "Commercial support tier synchronised from billing",
        Config:      json.RawMessage(`{"options":[{"value":"gold","label":"Gold"},{"value":"silver","label":"Silver"}],"searchable":true}`),
    },
    {
        Name:       "site_location",
        Label:      "Site Coordinates",
        EntityType: "ticket",
        FieldType:  "point",
        Section:    "location",
        Order:      20,
        Config:     json.RawMessage(`{"default_zoom":12,"default_center":{"lat":51.5074,"lng":-0.1278}}`),
    },
}
```

#### Supported `EntityType` Values

| `entity_type` | Target Entity |
|---|---|
| `ticket` | Helpdesk tickets |
| `article` | Ticket articles |
| `contact` | Customer users (`customer_user`) |
| `agent` | Agent users (`users`) |
| `group` | Agent groups |
| `customer_group` | Customer companies / groups |
| `queue` | Queues |
| `organisation` | Organisations |

#### Supported `FieldType` Values & `Config` JSON Options

| `field_type` | Config Keys (`FieldConfig`) | Notes |
|---|---|---|
| `text`, `textarea` | `max_length`, `regex`, `regex_error`, `searchable` | String text (`searchable: true` indexes for full-text lookup) |
| `integer`, `decimal` | `min`, `max`, `step` | Numeric types; supports atomic `increment` ops |
| `boolean` | — | Supports atomic `toggle` ops |
| `date`, `datetime` | `min_date`, `max_date`, `future_only` | ISO date / RFC3339 timestamps |
| `select`, `multi_select` | `options` (`[{"value","label"}]`), `allow_empty`, `min_selected`, `max_selected` | `multi_select` supports atomic `append` / `remove` ops |
| `url` | `allowed_schemes` | Validated HTTP/HTTPS/custom URL schemes |
| `email`, `phone` | — | Contact format validation |
| `point` | `default_zoom`, `default_center` (`{"lat","lng"}`) | Supports `near` radius queries (km) |
| `polygon` | — | GeoJSON polygon geometry |
| `address` | `countries`, `geocode_provider` | Structured postal address JSON |

**Ownership & prefixing:**
- The host automatically prefixes declared `Name` values with `<plugin>_` to prevent cross-plugin collisions. Inside your plugin code, always pass the **short name** (`"account_tier"`) to Host API custom-field methods.
- Plugin-declared definitions appear in **Admin -> Custom Fields** (`/admin/custom-fields`) with `owner_type="plugin"` and are read-only/non-deletable in the UI so administrators cannot accidentally break plugin schemas.

### Reading, Writing, Atomic Updates, and Querying

```go
// Read selected fields (pass nil slice to read all fields for the plugin on that object)
vals, err := host.CustomFieldsGet(ctx, "ticket", ticketID, []string{"account_tier", "retry_count"})

// Standard overwrite + atomic FieldOp updates in one call
err = host.CustomFieldsSet(ctx, "ticket", ticketID, map[string]any{
    "account_tier": "gold",
    "retry_count": plugin.FieldOp{
        Op:      "increment",
        Value:   1,
        Ceiling: ptrFloat(10), // rejected if resulting value > 10
    },
    "tags": plugin.FieldOp{
        Op:    "append",
        Value: "vip",
    },
    "escalated": plugin.FieldOp{
        Op: "toggle",
    },
    "lock_token": plugin.FieldOp{
        Op:     "cas",
        Expect: oldToken,
        Value:  newToken,
    },
})

// Query matching object IDs
ids, err := host.CustomFieldsQuery(ctx, "ticket", []plugin.CustomFieldFilter{
    {Field: "account_tier", Operator: "in", Value: []string{"gold", "platinum"}},
    {Field: "site_location", Operator: "near", Value: map[string]float64{"lat": 51.5, "lng": -0.12}, Value2: 25.0},
})
```

Available query operators: `eq`, `neq`, `gt`, `lt`, `gte`, `lte`, `like`, `in`, `between` (`Value2` = upper bound), and `near` (`Value2` = radius in km). Custom-field Host API calls count against the plugin's `MaxDBQueriesPerMin` rate limit (`600/min` by default).

---

## 2. Building Plugin UIs (`UISpec` and `AppModeSpec`)

GoatFlow provides four ways to expose user interfaces. Pick the lightest option that fits your workflow:

| Mechanism | URL / Location | Best For |
|---|---|---|
| `MenuItems` + `Routes` | Mounted route + nav link (`agent`, `admin`, `profile`, `customer`) | Settings pages (`admin`), connected accounts (`profile`), single utility screens |
| `Widgets` | `agent_home`, `admin_home`, `customer_home` | Dashboard KPI cards and summary panels (`small`/`medium`/`large`/`full`) |
| `UISpec` | `/ui/{plugin}_{id}/...` | Multi-route applications, custom navigation, PWA apps, customer portals, kiosks |
| `AppModeSpec` | Per-group agent post-login workspace | Replacing helpdesk navigation for domain-specific agent teams while keeping admins untouched |

### Standalone & Multi-Route UIs (`UISpec`)

Each `plugin.UISpec` registers an isolated application mounted under `/ui/{plugin}_{id}/`:

```go
UIs: []plugin.UISpec{
    {
        ID:          "planner",
        Name:        "Field Planner",
        Description: "Dispatch and schedule field engineers",
        Type:        "agent_app",   // admin_page | agent_app | customer_app | public_page | kiosk
        Shell:       "standard",    // none | minimal | standard
        Icon:        "fa-calendar-check",
        Nav: &plugin.UINavSpec{
            Position: "top", // bottom | top | side
            Items: []plugin.UINavItem{
                {Label: "Schedule", Icon: "fa-calendar", Path: "/", Order: 1},
                {Label: "Pending", Icon: "fa-clock", Path: "/pending", Badge: "pending_count_badge", Order: 2},
                // Optional link into another enabled plugin's UI:
                {Label: "Reports", Icon: "fa-chart-bar", Path: "/ui/stats_overview/", Order: 3},
            },
        },
        Branding: &plugin.UIBrandingSpec{
            AppName: "Field Planner",
            Icon:    "fa-calendar-check",
            Color:   "#0ea5e9",
        },
        Auth: &plugin.UIAuthSpec{
            Method: "session",               // session | token | none
            Groups: []string{"dispatchers"}, // agent groups required (admins bypass)
        },
        TicketView: &plugin.UITicketViewSpec{
            Path:  "/job",
            Param: "ticket_id",
            Label: "Open in Field Planner",
        },
        PWA: &plugin.UIPWASpec{
            Enabled:     true,
            Display:     "standalone",
            ThemeColor:  "#0ea5e9",
            CacheRoutes: []string{"/"},
        },
        Routes: []plugin.UIRouteSpec{
            {Method: "GET", Path: "/", Handler: "render_planner_home"},
            {Method: "GET", Path: "/job", Handler: "render_planner_job"},
            {Method: "POST", Path: "/api/assign", Handler: "assign_job"},
        },
    },
}
```

#### UI Auth, Rate Limits, and Data Scope Rules

- `Auth.Method`:
  - `session` (default for `admin_page`, `agent_app`, `customer_app`) and `token` accept session cookie, Bearer JWT, or API token. `admin_page`/`agent_app` admit agents only; `customer_app` admits customers only.
  - `none` (default for `public_page`, `kiosk`) serves public pages and enforces IP rate limiting (`UISpec.RateLimit` req/min, `60` when unset, returning `429` + `Retry-After`).
  - Declaring any unknown auth method, or specifying `Auth.Groups` on a `none` or `customer_app` UI, prevents that UI from registering.
- `DataScope` (`customer_app`): `"self"`, `"org"`, or `"all"`.
- **Deep-linking into ticket views (`TicketView`):** When a UI sets `TicketView`, other plugins can discover all active ticket-view URLs via `HostAPI.ListTicketViews(ctx)` (returns `{PluginName, UIID, Label, URL}` containing `{ticket_id}`).
- **Cross-plugin nav items:** Absolute `Nav.Items[].Path` entries pointing to `/ui/<other>_<id>/...` are shown automatically only when that target plugin and UI are enabled.

### Per-Group Workspace Switching (`AppModeSpec`)

On shared instances where helpdesk agents, domain-specific agents, and administrators coexist, use `AppMode` rather than global `HideMenuItems`:

```go
AppMode: &plugin.AppModeSpec{
    Groups:          []string{"dispatchers"}, // empty = every non-admin agent
    LandingPage:     "/ui/myplugin_planner/",
    HideMenuItems:   []string{"dashboard", "tickets", "queues", "phone_ticket", "email_ticket"},
    HidePluginMenus: true,
    Branding: &plugin.UIBrandingSpec{
        AppName: "Field Planner",
        Icon:    "fa-calendar-check",
        Color:   "#0ea5e9",
    },
}
```

- Administrators (`admin` group) **never** enter app mode and always keep full navigation; `"admin"` inside `HideMenuItems` is ignored.
- Navigation entries are hidden rather than URL-blocked, so deep links into `/tickets/:id` or attachments keep functioning.
- Admins can toggle app mode per plugin at runtime (`Plugin::<name>::AppMode`).

### UI Engineering Hygiene

- **Theme compatibility:** Style custom HTML using GoatFlow's CSS custom properties (`var(--gk-bg-surface)`, `var(--gk-text-primary)`, `var(--gk-primary)`, `var(--gk-border-default)`) instead of hardcoding colours.
- **Locale handling:** Every UI/route call receives `args["_lang"]`. WASM plugins can use `host.Translate(ctx, key, ...)`, whereas gRPC plugins should perform local dictionary lookup using `args["_lang"]` because gRPC callbacks do not carry request locale context.
- **Trusted caller envelope:** Always inspect host-injected `_user_id`, `_user_login`, `_user_role`, `_is_admin`, and `_org_id`. Check `_user_role == "Customer"` before assuming `_user_id` refers to `users.id`.

---

## 3. Enterprise Plugin Patterns

### Choosing the Runtime: WASM vs. gRPC vs. Sidecar

| Criterion | WASM (TinyGo) | Local gRPC (`goatflow-plugin-exec`) | External gRPC Sidecar Pod |
|---|---|---|---|
| **Isolation** | In-process WebAssembly memory sandbox | OS child process + Linux/Landlock filesystem & network restrictions | Separate container / Kubernetes Pod |
| **Language / Dependencies** | TinyGo / WASM-compatible libraries | Full Go stdlib, OAuth2/SDKs, SQL/crypto libraries | Any language speaking HashiCorp `go-plugin` / gRPC |
| **Outbound Network** | Host API `HTTPRequest` only (allowlisted) | Host API `HTTPRequest`, or direct sockets if `network` permission is granted | Container-level network policies + Host API |
| **Operational Footprint** | Single `.wasm` file, zero extra processes | Binary packaged in plugin ZIP | Dedicated container image / Compose or Helm sidecar |
| **Best Use Cases** | Field validators, dashboard widgets, webhooks/transformers, self-contained apps | Calendar/CRM/billing connectors requiring SDKs or concurrency | Heavy ML/LLM inference, external binary dependencies |

### RBAC, Plugin Groups, and Customer Entitlements

1. Declare domain groups in `GKRegistration.Groups`—GoatFlow automatically creates missing groups at load time:
   ```go
   Groups: []plugin.GroupSpec{
       {Name: "dispatchers", Description: "Access Field Planner agent workspace"},
   }
   ```
2. Choose the right route middleware chain in `RouteSpec`:
   - `["auth", "admin"]`: Admin-only configuration endpoints.
   - `["auth", "group:dispatchers"]`: Agent routes requiring `dispatchers` (or `admin`) membership.
   - `["auth", "plugin:field-planner:dispatchers"]`: Ideal for licensed/per-organisation enterprise features—admits admins, agents in `dispatchers`, or customer users whose active organisation is enabled in `gk_org_plugin_access`.
   - `["webhook"]`: Unauthenticated webhook receiver guarded by rate limiting and HMAC verification.

### Multi-Organisation Isolation

- Read `host.OrgID(ctx)` (or `args["_org_id"]`); it returns `0` in single-org mode or scheduled background jobs.
- **Automatic host scoping:**
  - `SecureConfigGet` / `SecureConfigSet` keys are automatically partitioned per `(plugin, org_id)`.
  - `StoreFile` / `GetFile` / `ListFiles` store assets under `<plugin>/org-<id>/<key>` when an organisation is active.
  - `DBQuery` and `DBExec` against `gk_org_plugin_access`, `gk_user_organisation`, `sysconfig_org`, and `gk_identity_provider_org` automatically inject `org_id = ?`.
- **Plugin responsibility:** Core tables (`ticket`, `queue`, `article`, `customer_user`) and plugin-created tables are **not** automatically filtered by `org_id`. Every plugin-owned table in multi-org plugins must include an `org_id` column and filter every `SELECT`/`UPDATE`/`DELETE` explicitly on `host.OrgID(ctx)`. Set `SkipOrgInjection: true` only for intentional cross-organisation administration handlers.

### Secrets, Rate Limits, and Outbound HTTP Safety

- Store OAuth refresh tokens, third-party API keys, and signing secrets with `host.SecureConfigSet` / `SecureConfigGet` (AES-256 encrypted via `GOATFLOW_SECURE_KEY`), never in plaintext sysconfig rows or logs.
- Declare only minimal `ResourceRequest.Permissions` (`db` table patterns, exact `http` domains, `cache` prefixes, `entity` scopes). Remember admins can tighten limits at runtime via `ResourcePolicy` (`Status`, `MaxCallsPerSecond`, `MaxDBQueriesPerMin`, `MaxHTTPReqPerMin`, `MaxFileStorageBytes`, `AllowedInternalHosts`).
- Outbound `HTTPRequest` blocks loopback/private/link-local/metadata IP targets by default unless explicitly allowlisted by an admin in `ResourcePolicy.AllowedInternalHosts` (cloud metadata stays blocked).

### Entity Lifecycle & GDPR Cascades

Implement `GKRegistration.Cascades` so soft-deletes (anonymisation to `/admin/recycle-bin`) and hard-deletes remove or scrub corresponding records inside plugin tables and `Plugin Files`:

```go
Cascades: []plugin.CascadeSpec{
    {
        EntityType:   "ticket",
        OnSoftDelete: "cascade_soft_delete_ticket",
        OnHardDelete: "cascade_hard_delete_ticket",
    },
}
```

- When calling `EntitySoftDelete` / `EntityRestore` / `EntityHardDelete` on core entities, use the acting user context where available so audit attribution is preserved.
- `EntityHardDelete` requires the explicit `entity` `"hard_delete"` permission, which cannot be self-granted by plugin declarations—an administrator must approve it in `ResourcePolicy`.

### Setup Assistant Tasks, Live SSE, Interop, and MCP Tools

- **Guided admin onboarding (`SetupTasks`):** Add interactive configuration steps directly inside **Admin -> Setup Assistant** (`/admin/setup/assistant`) using `SetupTaskSpec` (`ID`, `Title`, `Description`, `Icon`, `Handler`, `Category`). Returning `{"html": "..."}` or `{"form": [...], "submit_handler": "..."}` integrates natively with the setup wizard.
- **Scoped SSE streams (`EventAuthorizer` + `PublishEvent`):** Browser clients subscribe to `GET /api/v1/plugins/{name}/events/{channel}`. **Always** set `GKRegistration.EventAuthorizer` whenever channel payloads vary by team or organisation—without an authorizer, any authenticated agent can subscribe to any channel of that plugin.
- **Plugin interop (`CallPlugin`):** Requires explicit `plugin_call` permission scoped to target plugin names (`Scope: ["stats"]`).
- **AI / MCP integration (`MCPTools`):** Declare explicit `MCPToolSpec` entries with JSON Schema `InputSchema` rather than relying on auto-generated route schemas when parameters need LLM-friendly descriptions. `MCPTools` inherit the middleware of routes sharing their `Handler` (defaulting to `agent` when none matches; `webhook` handlers are excluded from MCP).

### Versioning, Signing, Health, and Diagnostics

- Set `MinHostVersion` when relying on newer registration fields (`AppMode`, `SetupTasks`, `TicketView`, `PDF` branding).
- Sign distribution `.zip` packages before publishing (see [Plugin Platform — Plugin Signing](../PLUGIN_PLATFORM.md#plugin-signing)) so production instances can enforce signature verification.
- Keep `HealthCheck` fast and deterministic: GoatFlow monitors health periodically and automatically restarts unhealthy gRPC plugins. Keep `Shutdown` within `ShutdownTimeout` (default `5s`) so rolling container restarts complete cleanly.
- Never log decrypted secrets, bearer tokens, or raw PII in `host.Log(...)` because entries are surfaced directly in `/admin/plugins/logs`.

---

## See Also

- [Plugin Platform Overview](../PLUGIN_PLATFORM.md) — Runtime sandbox, policy lifecycle, and packaging
- [Plugin Author Guide](AUTHOR_GUIDE.md) — Core plugin structure, routes, widgets, jobs, and nav basics
- [Host API Reference](HOST_API.md) — Complete Host API method signatures and error semantics
- [WASM Plugin Tutorial](WASM_TUTORIAL.md) & [gRPC Plugin Tutorial](GRPC_TUTORIAL.md) — Step-by-step examples
