# GoatFlow Roadmap

Current status, upcoming releases, and future plans for GoatFlow. Full release history: [CHANGELOG.md](CHANGELOG.md).

## 🚀 Current Status

**Version**: 0.20.1 (released 2026-12-27). Previous release: 0.20.0 (2026-12-26).

0.20.0 theme: OTRS-compatible core process engine (YAML import/export, agent and customer activity dialogs, conditional transitions, automated actions, multi-stage pipelines replacing `goatkit-workflows`, per-step SLAs, ticket templates), first-party Process Designer WASM plugin (forms + visual drag-and-drop SVG canvas) and Calendar & Appointments WASM plugin, security hardening & performance (general authenticated API rate limiting, OWASP Top 10 fixes, OpenTelemetry tracing, circuit breakers, 1000-VU k6 baseline, Go 1.26.12 & dependency updates), full 163-endpoint OpenAPI 3.0 coverage, and Playwright full-page coverage.

0.20.1 fixes: dependency security updates (`excelize/v2` v2.11.1, `klauspost/compress` v1.20.2, `golang.org/x/image` v0.45.0, `mxschmitt/playwright-go` v0.6201.1 dropping EOL `go-jose/v3`, and `postcss-selector-parser` 6.1.6) plus optional certificate picker and non-root Caddy TLS sidecar for the TrueNAS app.

0.11.0 theme: security basics (signed plugins required, a Landlock sandbox and enforced per-plugin CPU, memory and network limits, an audit log of sign-ins and admin changes, non-root containers and GoatFlow refusing to run as root, signed and attested release artifacts, govulncheck in CI), plus the inbound mail decision filter, agent time zones, plugin app mode and marketplace dependency installs.

0.11.1 fixes: plugin signatures are checked on every start (hot reload and automatic restarts skipped the check), tickets can be permanently deleted, and a daily job empties the recycle bin after 60 days.

0.11.2 fixes: the SAML library updated for GO-2026-6909 and the Go toolchain updated to 1.26.11 for GO-2026-6859.

GoatFlow is an ITSM and helpdesk system built on the GoatKit platform. It is written in Go as a modular monolith. It covers support ticketing, ITSM features and customization through plugins.

- **GoatKit Plugin Platform** — Dual-runtime (WASM + gRPC), HostAPI, admin UI, CLI tooling, hot reload, signed plugins, periodic health checks, bounded graceful shutdown
- **Plugin Sandbox & Security** — Per-plugin isolation, resource policies, SQL whitelisting, namespace isolation, blue-green reload
- **Custom Fields** — Universal EAV on all entities, 15 field types including GIS, plugin registration, admin UI, REST API, MCP tools
- **Plugin UI System** — Independent plugin UIs with 3 shell types, PWA manifests, per-UI branding, auth, and navigation
- **Organisations & Multi-Tenancy** — Org entity with hierarchy, user membership, per-org sysconfig; plugin calls run in the caller's organisation (per-org plugin secrets and files, sandbox scoping of org-owned tables). Core tickets, queues and customers are not separated by organisation: separate departments with queue/group permissions and separate clients with their own instance, as in Znuny (see docs/admin-guide/README.md). Organisation-scoped queues and tickets are planned under L211
- **Secure Settings** — AES-256-GCM encrypted plugin secrets via HostAPI, org-scoped, platform-managed key
- **Entity Deletion** — Soft delete with recycle bin, PII anonymisation, hard delete with cascade, tombstone logging, auto-purge
- **Plugin Marketplace** — `gk install/update/search` CLI, GitHub Releases backend, dependency resolution, theme-as-plugin
- **LDAP / Active Directory Login** — agent login against a directory, optional auto-create and name/email sync, group-based access and admin mapping, provider order via `AUTH_PROVIDERS` (see [docs/LDAP.md](docs/LDAP.md))
- **Self-Service Authentication** — forgotten-password reset for agents and customers (one-hour, single-use links), customer self-registration with email confirmation (`features.registration`, off by default), per-IP and per-recipient rate limits
- **Reusable UI Components** — 7 components: daily-queue, week-calendar, progress-bar, stat-card, quick-action, file-dropzone, presence-indicator
- **Statistics & Reporting** — Admin → Reports & Analytics (`/admin/reports`), statistics API (`/api/v1/statistics/*`), CSV and JSON export, results limited to queues the viewer can read
- **Two-Factor Authentication** — TOTP and passkeys (WebAuthn) for agents and customers, per-key management, recovery codes, admin override
- **API Tokens** — Personal access tokens with scoped permissions and configurable expiration; admin API access needs the `admin:*` scope
- **REST API v1** — OpenAPI 3.0, Swagger UI, refresh tokens
- **Outbound Webhooks** — Admin → Webhooks, 10 ticket and article events, HMAC-signed deliveries, retries with backoff, delivery log with redeliver
- **MCP Server v2** — Dynamic API discovery with SSE transport, auto-generated tools from REST API + plugins, API bridge with full RBAC
- **Granular RBAC** — OTRS-compatible permission service; every route's access is checked by a route-table test (`TestRouteAuthorizationMatrix`)
- **Databases** — MySQL/MariaDB and PostgreSQL, same migrations and the same test suite on both
- **OTRS Compatibility** — attachments stored in the database or in an OTRS ArticleStorageFS tree (`goatflow-storage` CLI), OTRS 6 / Znuny 6 importer (`goatflow-migrate`)
- **Demo Mode** — Restricted mode for public demos (session-only prefs, blocked password/MFA changes)
- **Coachmarks** — Declarative onboarding tooltips (7 tips) with view tracking, dismissal persistence, and i18n
- **Wallpaper Toggle** — Per-theme background wallpaper control with cookie persistence
- **Mobile Optimization** — Responsive tables, GridStack breakpoints, touch targets, mobile ticket creation, compact modals
- **PWA & Push Notifications** — Web app manifest, service worker with offline fallback, VAPID push subscriptions, browser notification delivery
- **Setup Assistant** — first-run wizard + re-runnable task catalog, plugin-extensible (`GKRegistration.SetupTasks`), JSON API at `/api/v1/admin/setup/*`
- **Identity Providers (SAML2 + OIDC)** — SAML2 via `crewjam/saml`, OIDC client (Google + generic), per-org IdP config, login-page IdP buttons
- **Platform/Product Decoupling** — plugin runtime separated from product code into `internal/platform/` (Phases 1–8), boundary linter enforced
- **Customer Knowledge Base Pages** — list, search, and article view in the customer portal (served by the goat-kb plugin)
- **Customer Company Pages** — customers see their own company and its users; admins see each company's users, tickets and services
- **Ops Hardening** — Prometheus `/metrics` (+ optional dedicated `METRICS_PORT` listener), structured JSON logging, `/health` checks the database, graceful shutdown with connection draining
- **HostAPI Expansion** — markdown/PDF rendering, article + attachment management, ticket views, ticket-state changes for first-party plugin consumers
- **Security Cleanup** — all 11 open Dependabot alerts cleared (7 high), tooling on bun 1.3

### What Works
- Agent Interface: Full ticket management with bulk actions and multi-theme UI (4 themes with wallpaper toggle)
- Customer Portal: self-service with profile management, password changes, **forgotten-password reset**, **self-registration with email confirmation (opt-in)**, **company info pages**
- Email Integration: POP3/IMAP + RFC-compliant threading + auto-responses
- Database: MySQL/MariaDB and PostgreSQL (full PostgreSQL support from 0.10.0). Oracle and SQL Server are not implemented.
- Automation: GenericAgent, ACLs, SLA escalations, ticket attribute relations
- Integration: GenericInterface with outbound REST/SOAP invokers, webservice dynamic fields, **outbound webhooks**
- Security: Group-based queue permissions, session management, auth middleware, **LDAP login**, **API tokens**, **RBAC-filtered statistics**, **TOTP and passkey 2FA**, **CSP headers**, **secure plugin secrets**
- i18n: 15 languages including RTL support (ar, he, fa, ur)
- Deployment: Docker Compose, TrueNAS SCALE app and a Kubernetes Helm chart (backend, background runner, MariaDB or PostgreSQL, Valkey; see [charts/goatflow/README.md](charts/goatflow/README.md)); multi-arch images, **demo mode**, **K8s pod isolation for plugins**
- Admin Modules: 30+ admin interfaces including ticket attribute relations, dynamic fields, templates, **custom fields**, **recycle bin**, **organisation management**
- **Plugins**: Dual-runtime (WASM + gRPC) plugin system with admin UI, sandbox isolation, signed verification, state persistence, **custom fields**, **plugin UIs**, **marketplace**, **dependency resolution**, **theme-as-plugin**
- **PaaS Core**: Universal custom fields, plugin UI system, organisations (per-organisation settings, plugins and sign-in; tickets are separated by queue permissions, not by organisation), secure settings, entity deletion with GDPR anonymisation
- **API Documentation**: OpenAPI 3.0 spec with Swagger UI, regenerated from `routes/*.yaml` with `make api-docs`
- **RBAC**: Granular permission service, route authorization matrix test, **entity.hard_delete permission**
- **Accessibility**: WCAG 2.1 AA keyboard navigation, skip-to-content, focus management, screen reader announcements
- **Mobile**: Responsive tables with column hiding, touch-friendly controls (44px targets), mobile ticket creation, compact modals
- **PWA**: Web app manifest, service worker, offline fallback page, push notifications for ticket reminders

---

## 🔮 Future Roadmap

### 0.10.0 - Released 2026-10-04

**Sign-in and self-service, PostgreSQL, OTRS storage and import, webhooks, reports, route-level authorization, plugin platform, ops hardening**

First release since the platform/product split. Full list of changes:
[CHANGELOG.md](CHANGELOG.md) section `[0.10.0]`.

**Sign-in and self-service**
- [x] LDAP / Active Directory agent login (`LDAP_*` variables, Helm
      `config.ldap.*`); provider order with `AUTH_PROVIDERS=ldap,database`;
      invalid LDAP settings stop the server at startup
- [x] Forgotten-password reset for agents (`/forgot-password`) and customers
      (`/customer/forgot-password`): one-hour, single-use links; links are
      built from `BASE_URL` and are not sent while it is unset
- [x] Customer self-registration (`/customer/register`) with a 24-hour email
      confirmation link; off by default (`features.registration`)
- [x] The agent "Sign up" page and the `POST /api/auth/register` stub are
      removed: administrators create agents
- [x] Passkey management in Profile (list, last used, remove), recovery
      codes for passkey-only users, "Other ways to sign in" on the 2FA step
- [x] "Disable 2FA" removes the authenticator app, every passkey and the
      recovery codes; recovery codes work without an authenticator app

**Admin and reporting**
- [x] Admin → Reports & Analytics (`/admin/reports`): totals, trend chart,
      per-queue counts, agent activity, top customers, CSV and JSON export
- [x] Admin → Webhooks (`/admin/webhooks`) and the `/api/v1/webhooks` API:
      10 ticket and article events, HMAC-signed deliveries
      (`X-Webhook-Signature`), retries with backoff, delivery log and
      redeliver. Sent by the runner's `webhook-dispatch` task
- [x] Customer company pages: `/customer/company` and
      `/customer/company/users` in the portal;
      `/admin/customer/companies/:id/users`, `/tickets` and `/services` for
      admins
- [x] Canned responses read and write the `canned_response` table (create,
      update, delete, share, import, export)
- [x] Admin pages fixed: Clone Permissions, Groups search/filter/sort,
      agent editing with the agent password policy, web service dynamic
      fields, disabled queues listed, admin writes record the signed-in admin

**Databases and OTRS compatibility**
- [x] PostgreSQL fully supported: about 470 queries moved onto the
      conversion layer, 70 `LastInsertId()` calls removed, Go test suite
      passes on MySQL/MariaDB and PostgreSQL
- [x] MySQL and PostgreSQL migration sets aligned (29 versions each);
      migration `000027` adds the 267 missing PostgreSQL foreign keys
- [x] `database.ConvertUpsert` for portable upserts
- [x] SQL lint in `cmd/gk-lint` (`make lint-platform`, pre-commit):
      `sql-unconverted`, `sql-last-insert-id`, `sql-mysql-only`,
      `sql-postgres-only`, `sql-unknown-table`, `sql-unknown-column`
- [x] OTRS-compatible article storage: database (`storage.type: db`,
      default) or an OTRS ArticleStorageFS tree (`fs`);
      `goatflow-storage status|migrate|verify` copies between them (see
      [docs/ARTICLE_STORAGE.md](docs/ARTICLE_STORAGE.md))
- [x] OTRS importer (`goatflow-migrate`) covers the whole OTRS 6 / Znuny 6
      schema, reads a database directly (`-source`) or a mysqldump (`-sql`),
      runs in one transaction and sets the ticket number counters
- [x] `POST /api/v1/search` uses a portable `database` backend that works on
      both databases
- [x] Oracle and SQL Server are declared but not implemented: they return
      `ErrDatabaseNotImplemented`

**Authorization and security**
- [x] Every route's access is checked by `TestRouteAuthorizationMatrix`; a
      new `agent` middleware keeps customer logins off agent routes
- [x] An API token is admin only with the `admin:*` scope and a current
      admin owner
- [x] Admin status comes only from admin-group membership
- [x] Plugin routes, plugin UIs, the plugin API and MCP enforce the caller's
      permissions; public plugin UIs are rate limited (`UISpec.RateLimit`,
      default 60 per minute); plugins can authorize event subscriptions
      (`EventAuthorizer`)
- [x] Internal notes are no longer shown to customers
- [x] Script injection fixed in Admin → Groups and the dashboard
      recent-tickets fragment
- [x] Test and demo login shortcuts deleted

**Real data or a clear error**
- [x] Ticket write APIs save what they report (`/api/tickets/:id/reply`,
      messages, internal notes, `PUT /api/tickets/:id`); ticket history,
      search and filter read real data
- [x] Dashboard widgets show "currently unavailable" instead of fake zeros
- [x] Placeholder pages and stub endpoints removed (`/admin/settings`,
      `/admin/backup`, canned dashboard endpoints, in-memory merge
      endpoints); unused GraphQL scaffold deleted

**Plugin platform (HostAPI + shared editors)**
- [x] Shared Tiptap editor partial for plugins (`gk-editor.js`
      + `tiptap_editor.pongo2`) — one promise-based `GoatKitEditor` API
      instead of copy-pasted script tags + retry dance; markdown canonical
      round-trip with GFM table support so rich-editor content survives
      save/reload
- [x] `POST /api/v1/markdown/render` — canonical goldmark+bluemonday renderer
      for plugin preview panes (auth, 1 MiB cap)
- [x] Importable `pkg/markdown` renderer (one canonical goldmark+bluemonday
      stack; `api.RenderMarkdown` delegates to it)
- [x] HostAPI `RenderMarkdownToPdf` — branded, sanitised markdown-to-PDF via
      the Browserless headless-Chromium sidecar (`PdfRenderOptions`: page
      size, margins, title, brand name, color, logo)
- [x] HostAPI `CreateArticle` + article attachment trio
      (`CreateArticleAttachment` / `ListArticleAttachments` /
      `DeleteArticleAttachment`) — transcript/deliverable articles and their
      files through the platform, OTRS invariants in one transaction
- [x] HostAPI `ListTicketViews` — plugin-declared ticket views; board-style
      plugin UIs deep-link cards into the declaring plugin's ticket page
      (standard view fallback when the plugin is disabled)
- [x] HostAPI `ChangeTicketStatus` / `ListTicketStates` + shared
      `ticketstate` service (pending states require `until_time`; the core
      agent status handler is refactored onto it)
- [x] Standard plugin shell renders `ui_nav_items` (label, icon, active
      state, `badge_count`); cross-plugin nav links gate on the target
      UI + plugin being enabled
- [x] Plugin UI routes carry the authenticated identity (`_user_id`,
      `_is_admin`, `_user_role`, ...) via session-auth middleware; the
      minimal shell now gets the base theme bootstrap so plugin pages
      resolve light/dark themes
- [x] Plugin menu location `profile` (Profile → Connected accounts) for
      per-user settings pages, such as connecting your own calendar
- [x] Plugins receive the user's language as `_lang` on route and plugin
      UI calls; plugin pages and YAML routes now see the user's language
- [x] Plugin menu items sort by `Order` and translate their labels
- [x] WASM plugins get the real system clock and a `time_now` host function

**Attachments & customer portal**
- [x] PDF page-1 thumbnails via the attachment thumbnail routes
      (`pdftoppm` at ≤400px; raw-file redirect fallback when the tool is
      unavailable)
- [x] ICS calendar attachments render as structured event cards in the
      inline viewer
- [x] Customer portal renders markdown articles as HTML (same sniff rule as
      the agent ticket view); article tables themed via the platform prose
      CSS stack
- [x] Static assets stay fresh across deploys: `no-cache` on `/static/`,
      network-first service-worker policy (offline cache kept), and the
      image build copies the whole `static/js` tree instead of a fixed file
      list
- [x] Dead pre-plugin customer KB handlers removed (the customer KB is
      served entirely by the goat-kb plugin)

**Ops hardening**
- [x] Prometheus metrics endpoint with custom metrics — real exposition format on `/metrics` (default registerer; cache metrics via `promauto`) + `goatflow_up` / `goatflow_process_start_time_seconds` gauges; optional dedicated listener on `METRICS_PORT` when `METRICS_ENABLED=true`
- [x] Structured JSON logging (configurable levels) — `internal/platform/logging` drives both `slog` and legacy stdlib `log` from `LOG_FORMAT` / `LOG_LEVEL` / `LOG_OUTPUT` (`LOG_FILE_PATH` legacy alias)
- [x] Health probes — `GET /health` (and `/healthz`, same handler) does a short-timeout database ping and answers 503 when the database is unreachable; used for liveness and readiness. Admin-only `GET /health/detailed` adds the cache check, version and uptime. Wired to the Dockerfile `HEALTHCHECK`, the TrueNAS app and the Helm probes
- [x] Graceful shutdown handling with connection draining — `http.Server` + SIGTERM/SIGINT: stop accepting, drain in-flight requests up to `DRAIN_TIMEOUT` (default 5 s) while the scheduler stops, then the existing bounded plugin shutdown; the runner cancels running tasks and waits up to `DRAIN_TIMEOUT`
- [x] Scheduled jobs run once per tick across backend replicas (per-job database lock, `gk_scheduler_job_lock`); startup migrations run under a cross-process database lock
- [x] First-boot admin bootstrap honours `GOATFLOW_ADMIN_PASSWORD` (one-shot,
      race-safe; a later password change makes it a permanent no-op)
- [x] Health/metrics endpoints de-fingerprinted and admin-gated on the app
      port; Prometheus scrapers use the unauthenticated `METRICS_PORT`
      listener

**Security & dependency cleanup**
- [x] All 11 open Dependabot alerts cleared (7 high): `postcss-selector-parser`
      pinned to 6.1.4, `grpc` v1.83.2, `moby/go-archive` v0.3.3,
      `golang.org/x/net` v0.58.0, `postcss` 8.5.26, `js-yaml` 4.3.2,
      `@tiptap/*` 3.31.0, `nanoid` 3.3.18
- [x] Tooling: text `bun.lock` (bun 1.3) adopted across `Dockerfile`,
      `Makefile` and gitleaks; toolbox image pinned to bun 1.3.14 +
      staticcheck v0.7.0 so the unit-test stage can no longer fail silently

**Packaging, docs and tests**
- [x] API license metadata aligned to Apache-2.0 (OpenAPI specs, Swagger
      docs, swagger annotation)
- [x] Route YAML schema normalised (`apiVersion: goatflow.io/v1`);
      `make api-docs` regenerates the OpenAPI and Swagger docs from
      `routes/*.yaml`
- [x] TrueNAS SCALE added to the supported platforms list; app template
      pinned to 0.10.0
- [x] Helm chart: `appVersion` 0.10.0 + `kubeVersion` gate, real
      `ghcr.io/goatkit/goatflow` image reference, the `v`-prefix stripped
      from the CI-published appVersion, `config.baseUrl`, `config.ldap.*`
      and `config.authProviders` values
- [x] E2E make targets `test-e2e-go` and `test-e2e-playwright-go` (own
      tmpfs for `/tmp`); MariaDB and PostgreSQL test DB init scripts apply
      every migration
- [x] Helm chart gives a working install: background runner (outgoing
      email, webhook delivery, session cleanup), Ingress for the whole agent
      UI, shared `GOATFLOW_SECURE_KEY`, environment names GoatFlow reads, and
      a persistent `storage` volume for fs attachments and plugin files. See
      [charts/goatflow/README.md](charts/goatflow/README.md)

---

### The road to 1.0.0

1.0.0 is the production release. We get there in small releases, each one shipped, tested and deployed to the demo on its own, so that 1.0.0 itself adds almost nothing new: it is the release candidate once it has held up. Each release below takes over the 1.0.0 items that fit its theme. Sizes and order may change as we learn; nothing on this list has a date until its release is next.

Already done towards 1.0.0:
- [x] FAQ / Knowledge Base plugin — goat-kb (`github.com/goatkit/goat-kb`, Apache-2.0) serves the customer portal KB pages
- [x] Statistics & Reporting — in core, not as a plugin: Admin → Reports & Analytics (`/admin/reports`) and `/api/v1/statistics/*` (0.10.0)
- [x] Migration guide from OTRS 6.x with automation scripts — [docs/OTRS_MIGRATION_GUIDE.md](docs/OTRS_MIGRATION_GUIDE.md), `goatflow-migrate`, `make migrate-analyze` / `migrate-import` / `otrs-import` (0.10.0)
- [x] Automated smoke test on the production demo after every release deploy (`build.yml`, job `deploy-demo`)

#### 0.11.0 - Security basics (released 2026-11-01)

Full list of changes: [CHANGELOG.md](CHANGELOG.md) section `[0.11.0]`.

- [x] Security response policy and CVE process (`SECURITY.md`: GitHub private reporting with email fallback, response targets by severity, advisory and CVE flow)
- [x] Dependency vulnerability scanning in CI: govulncheck on GoatFlow and the plugin SDK fails the build when the code calls a known vulnerability; Dependabot alerts are on and `.github/dependabot.yml` opens weekly update PRs against `dev`. Go 1.26.10, with 25 reachable vulnerabilities fixed
- [x] Plugins must be signed: every gRPC binary and WASM module needs a signature from a trusted publisher (GoatKit key built in), checked at install and on every start; release images ship the bundled plugins signed
- [x] Plugin sandbox: Landlock confines gRPC plugins to their own files (no access to GoatFlow's files, memory, environment or other processes); per-plugin memory, CPU, network and timeout limits with an admin page; host HTTP requests reach internal addresses only when named
- [x] Audit log of sign-ins, credential changes and every admin change, with viewer, CSV export and retention
- [x] Every container runs as a non-root user, and GoatFlow refuses to start as root
- [x] Signed release artifacts: cosign on the images, SLSA build provenance on images, Helm chart, air-gapped bundle and first-party plugins
- [x] Also: inbound mail decision filter, agent time zone, plugin app mode, marketplace dependency installs

#### 0.12.0 - Security review, performance and observability

Moved from 0.11.0:
- [x] General rate limit for JWT/session API calls (per-principal API rate limiting middleware backed by Valkey with in-memory fallback)
- [x] OWASP Top 10 review, with findings fixed or recorded — [docs/security/OWASP_TOP_10_REVIEW.md](docs/security/OWASP_TOP_10_REVIEW.md)
- [x] Security hardening guide (deployment, secrets, TLS, headers, backups) — [docs/SECURITY_HARDENING.md](docs/SECURITY_HARDENING.md)
- [ ] Book the third-party security audit for the 1.0.0 release candidate

Performance and observability:
- [x] Load-test harness in the repo, with a baseline for 1000+ concurrent users and p95 per endpoint — `make load-test-baseline`, [tests/load/k6/goatflow_baseline.js](tests/load/k6/goatflow_baseline.js), [docs/performance/BASELINE_0_12.md](docs/performance/BASELINE_0_12.md), [docs/performance/baseline-1000vu.json](docs/performance/baseline-1000vu.json)
- [x] Database index, Valkey cache and connection pool tuning, driven by the baseline — `000036_performance_indexes`, DB/Valkey pool tuning with `go_sql_db_*` metrics, 10s Valkey dashboard stats cache, single-pass `COUNT(*) OVER()` search (overall 1000-VU p95 `4.03 ms` -> `3.26 ms`, dashboard p95 `2.79 ms` -> `0.67 ms`)
- [x] Performance regression check in CI against the baseline — `make perf-regression-check`, [scripts/perf/check_perf_regression.py](scripts/perf/check_perf_regression.py), [.github/workflows/perf-regression.yml](.github/workflows/perf-regression.yml)
- [x] Distributed tracing (OpenTelemetry) — `internal/platform/tracing` (HTTP, SQL, Valkey, outbound HTTP, runner, scheduler, trace-correlated logs), [docs/OBSERVABILITY.md](docs/OBSERVABILITY.md)
- [x] Circuit breakers for external dependencies (mail, LDAP, identity providers, search backends, webhooks) — `internal/platform/circuitbreaker` with Prometheus state/transition metrics, [docs/OBSERVABILITY.md](docs/OBSERVABILITY.md)

#### 0.13.0 - Documentation and quality

- [x] API reference (OpenAPI 3.0) for every v1 endpoint — [api/openapi.yaml](api/openapi.yaml) (`163` operations, version `0.20.0`), [api/openapi.bundle.yaml](api/openapi.bundle.yaml), `TestOpenAPISpecMatchesRoutes`, `make openapi-lint` in CI
- [x] Administrator guide with best practices — [docs/admin-guide/README.md](docs/admin-guide/README.md), [docs/admin-guide/BEST_PRACTICES.md](docs/admin-guide/BEST_PRACTICES.md)
- [x] Troubleshooting guide with common issues — [docs/TROUBLESHOOTING.md](docs/TROUBLESHOOTING.md)
- [x] Plugin development guide (custom fields, UIs, enterprise plugin patterns) — [docs/plugins/ADVANCED_PATTERNS.md](docs/plugins/ADVANCED_PATTERNS.md), [docs/plugins/AUTHOR_GUIDE.md](docs/plugins/AUTHOR_GUIDE.md), [docs/PLUGIN_PLATFORM.md](docs/PLUGIN_PLATFORM.md)
- [x] Cloud provider deployment guide — [docs/deployment/cloud-providers.md](docs/deployment/cloud-providers.md) (AWS EKS, GCP GKE, Azure AKS, single-VM Compose; Helm chart dry-run verified)
- [x] Measure unit + integration test coverage in CI and set the per-release steps to 85% by the release candidate — `make test-coverage`, `make test-coverage-check`, [scripts/run_coverage.sh](scripts/run_coverage.sh), [scripts/coverage/check_coverage.py](scripts/coverage/check_coverage.py), [docs/testing/coverage-targets.json](docs/testing/coverage-targets.json), [docs/testing/COVERAGE.md](docs/testing/COVERAGE.md), [.github/workflows/test.yml](.github/workflows/test.yml) (baseline `46.22%` combined; `45.0%` floor stepping `+5.0 pp/release` to `85.0%` by `1.0.0-rc`)
- [x] Playwright E2E coverage of every agent and customer page — [tests/e2e/playwright/page_coverage_test.go](tests/e2e/playwright/page_coverage_test.go) (`118` static routes verified + 4 uncovered admin UI bugs fixed)

#### 0.14.0 - Calendar & Appointments plugin

A first-party open source plugin. The enterprise goatkit-calendar plugin stays separate: it only pushes events one way into Google and Microsoft 365 calendars.

- [x] Agent calendar view (day / week / month) — `/calendar` UI, `calendar_upcoming` dashboard widget, and cold-start route fallback ([plugins/calendar/main.go](plugins/calendar/main.go), [plugins/calendar/README.md](plugins/calendar/README.md), [tests/e2e/playwright/calendar_plugin_test.go](tests/e2e/playwright/calendar_plugin_test.go))
- [x] Ticket-linked appointments with reminders — `calendar_appointment_ticket` links and idempotent `calendar-reminders` scheduled job ([plugins/calendar/main.go](plugins/calendar/main.go), [internal/platform/plugin/loader/calendar_plugin_db_test.go](internal/platform/plugin/loader/calendar_plugin_db_test.go))
- [x] Recurring events (daily, weekly, monthly) — interval/count/until expansion and single-date exclusions ([plugins/calendar/main.go](plugins/calendar/main.go), [internal/platform/plugin/loader/calendar_plugin_db_test.go](internal/platform/plugin/loader/calendar_plugin_db_test.go))
- [x] Calendar sharing between agents and teams — owning group permissions plus explicit per-user and per-group `ro`/`rw` grants ([plugins/calendar/main.go](plugins/calendar/main.go), [internal/platform/plugin/loader/calendar_plugin_db_test.go](internal/platform/plugin/loader/calendar_plugin_db_test.go))
- [x] iCal export and subscription — RFC 5545 `.ics` export endpoints and token-authenticated `/api/plugins/calendar/ical/:id/:token` subscription feeds with token rotation ([plugins/calendar/main.go](plugins/calendar/main.go), [tests/e2e/playwright/calendar_plugin_test.go](tests/e2e/playwright/calendar_plugin_test.go))
- [x] Appointments tied to ticket escalations — `calendar-escalation-sync` scheduled job and `/sync-escalations` upserting and pruning open-ticket escalation appointments ([plugins/calendar/main.go](plugins/calendar/main.go), [internal/platform/plugin/loader/calendar_plugin_db_test.go](internal/platform/plugin/loader/calendar_plugin_db_test.go))

#### 0.15.0 - Process engine (core)

Process management is part of core, using the OTRS data model whose tables (`pm_process`, `pm_activity`, `pm_activity_dialog`, `pm_transition`, `pm_transition_action`) are already in the schema. The designer is a community plugin (0.19.0 / 0.20.0).

- [x] Load process definitions from the `pm_*` tables — canonical YAML persistence with tolerant YAML/JSON decoding and full process graph loader ([internal/process/models.go](internal/process/models.go), [internal/process/repository.go](internal/process/repository.go))
- [x] Start a process on a ticket; track its current activity in ticket fields and record each step in ticket history — idempotent `ProcessManagementProcessID` / `ProcessManagementActivityID` dynamic fields, `S1`/`S2`/`S3` lifecycle checks, and dual `TicketDynamicFieldUpdate` + `ProcessStart`/`ProcessStep` history entries ([internal/process/service.go](internal/process/service.go), [internal/history/format.go](internal/history/format.go), [internal/process/service_test.go](internal/process/service_test.go))
- [x] Agents step through a process with plain buttons — ticket detail sidebar process card, agent `/agent/tickets/:id/process/*` & REST `/api/v1/processes*` / `/api/v1/tickets/:id/process*` endpoints, and Playwright E2E coverage ([internal/api/process_handlers.go](internal/api/process_handlers.go), [templates/partials/ticket_detail/sidebar.pongo2](templates/partials/ticket_detail/sidebar.pongo2), [tests/e2e/playwright/process_engine_test.go](tests/e2e/playwright/process_engine_test.go))
- [x] Import OTRS process exports (YAML) — OTRS/Znuny YAML & JSON parser/validator with dry-run, overwrite, and admin UI (`/admin/processes`, `/admin/processes/import`) ([internal/process/importer.go](internal/process/importer.go), [templates/pages/admin/process_import.pongo2](templates/pages/admin/process_import.pongo2), [templates/pages/admin/processes.pongo2](templates/pages/admin/processes.pongo2))

#### 0.16.0 - Activity dialogs

- [x] One form per process step, built from the dialog definition: ticket fields and custom fields — `GetActivityDialog` & `SubmitActivityDialog` supporting ticket scalars, `Article`, OTRS `DynamicField_*`, GoatKit `CustomField_*`, and hidden `Display: 0` defaults ([internal/process/dialog.go](internal/process/dialog.go), [internal/process/models.go](internal/process/models.go), [internal/process/dialog_test.go](internal/process/dialog_test.go))
- [x] Required fields and validation — server-side `DisplayRequired` checks, dynamic field `MaxLength`/`RegExList`/`PossibleValues`/`Date`, custom field type & schema validation returning HTTP `422` `field_errors`, and inline UI field errors ([internal/process/dialog.go](internal/process/dialog.go), [templates/partials/ticket_detail/modals/process_dialog.pongo2](templates/partials/ticket_detail/modals/process_dialog.pongo2), [internal/api/process_handlers.go](internal/api/process_handlers.go))
- [x] Agent interface first, then the customer portal — `AgentInterface` ticket detail modal & REST v1 dialog endpoints plus ownership-verified `CustomerInterface` portal dialog UI with agent-only field filtering ([internal/api/process_handlers.go](internal/api/process_handlers.go), [templates/pages/ticket_detail.pongo2](templates/pages/ticket_detail.pongo2), [templates/pages/customer/ticket_view.pongo2](templates/pages/customer/ticket_view.pongo2), [tests/e2e/playwright/process_engine_test.go](tests/e2e/playwright/process_engine_test.go))

#### 0.17.0 - Transitions, actions and pipelines

- [x] Conditional transitions based on ticket data — OTRS `pm_transition.config` condition evaluator (`and`/`or`/`xor`, string/regex/in/contains/empty/numeric operators) enforced on manual stepping, dialog auto-advance, and `POST /agent/tickets/:id/process/evaluate` / `POST /api/v1/tickets/:id/process/evaluate` ([internal/process/transition.go](internal/process/transition.go), [internal/process/service.go](internal/process/service.go), [internal/process/transition_actions_test.go](internal/process/transition_actions_test.go))
- [x] Transition actions: set state, queue, owner or field, add a note — automated `pm_transition_action` execution for ticket state, queue, owner, responsible, priority, type, title, service, SLA, dynamic/custom fields, and article notes with `<OTRS_TICKET_*>` token interpolation and history entries ([internal/process/actions.go](internal/process/actions.go), [internal/process/service.go](internal/process/service.go), [internal/process/transition_actions_test.go](internal/process/transition_actions_test.go))
- [x] goatkit-workflows moves into core: its multi-stage pipelines and progress tracking become part of the process engine, and the enterprise plugin is retired — `CreatePipeline` compiling multi-stage pipelines into `pm_*` + `pm_process_preferences`, `PipelineProgress` tracking on agent/customer ticket views, admin pipeline board (`/admin/processes/:entity_id/pipeline`), REST v1 pipeline endpoints, OpenAPI specs, and Playwright E2E coverage ([internal/process/pipeline.go](internal/process/pipeline.go), [internal/api/process_handlers.go](internal/api/process_handlers.go), [templates/pages/admin/process_pipeline.pongo2](templates/pages/admin/process_pipeline.pongo2), [tests/e2e/playwright/process_engine_test.go](tests/e2e/playwright/process_engine_test.go))

#### 0.18.0 - Process SLAs and templates

- [x] Per-step deadlines tied to ticket escalation — `StepSLAConfig` / `StepSLAStatus` stored per activity (`pm_activity.config` & `pm_process_preferences`), synchronized into `ticket.escalation_time` via `internal/services/escalation` (`ProcessStep`, `EscalationStepTimeStart`/`NotifyBefore`/`Stop` history, webhook & notification events), admin SLA editor (`/admin/processes/:entity_id/sla`), REST v1 `/api/v1/processes/:entity_id/sla`, and ticket sidebar/board badges ([internal/process/sla.go](internal/process/sla.go), [internal/services/escalation/service.go](internal/services/escalation/service.go), [templates/pages/admin/process_sla.pongo2](templates/pages/admin/process_sla.pongo2))
- [x] Process ticket templates with pre-filled data — `pm_process_template` migration (`000037`) with canonical YAML storage, CRUD & `InstantiateTemplate` supporting `{{variable}}` interpolation, pre-filled ticket/article/dynamic/custom fields and auto-enrollment, admin UI (`/admin/process-templates`), `/tickets/new` launcher, REST v1 `/api/v1/process-templates*`, OpenAPI specs, and Playwright E2E coverage ([internal/process/templates.go](internal/process/templates.go), [internal/api/process_handlers.go](internal/api/process_handlers.go), [templates/pages/admin/process_templates.pongo2](templates/pages/admin/process_templates.pongo2), [tests/e2e/playwright/process_engine_test.go](tests/e2e/playwright/process_engine_test.go))

#### 0.19.0 - Process designer plugin, basic

A first-party open source plugin.

- [x] Admin screens to list, create and edit processes, activities, dialogs and transitions as forms, with validation — Apache-2.0 TinyGo WASM plugin (`plugins/process-designer`) mounted at `/admin/process-designer` with scoped `pm_*` DB access, canonical YAML persistence (`_bytes_b64` binary args in `hostcall.go`), `422` `field_errors` validation and `409` delete guards for processes, activities (dialogs + step SLA), dialogs, transitions, and transition actions, plus Playwright E2E and core process engine interop tests ([plugins/process-designer/main.go](plugins/process-designer/main.go), [internal/platform/plugin/hostcall.go](internal/platform/plugin/hostcall.go), [internal/api/dynamic_router.go](internal/api/dynamic_router.go), [internal/process/process_designer_plugin_integration_test.go](internal/process/process_designer_plugin_integration_test.go), [tests/e2e/playwright/process_designer_plugin_test.go](tests/e2e/playwright/process_designer_plugin_test.go))
- [x] Read-only process diagram drawn from the definition — `api_process_diagram` layout engine (stored `pm_process.layout` with BFS topological fallback and non-blocking warnings) rendered in an interactive SVG viewer with zoom controls and node/edge inspector ([plugins/process-designer/main.go](plugins/process-designer/main.go), [templates/pages/admin/processes.pongo2](templates/pages/admin/processes.pongo2))

#### 0.20.0 - Process designer plugin, visual

- [x] Drag-and-drop editing on the process diagram — interactive SVG visual designer in `plugins/process-designer` (`v1.1.0`) with draggable activity palette and quick-create, free node repositioning with 20px grid snapping, drag-to-connect transition handles with inline wire preview, dynamic edge routing, node/edge inspector editing, BFS auto-layout, undo/redo, canonical YAML `pm_process.layout` + `pm_process.config` persistence via `POST /api/plugins/process-designer/processes/:entity_id/canvas`, plus core process engine interop and Playwright E2E coverage ([plugins/process-designer/main.go](plugins/process-designer/main.go), [plugins/process-designer/README.md](plugins/process-designer/README.md), [internal/process/process_designer_plugin_integration_test.go](internal/process/process_designer_plugin_integration_test.go), [tests/e2e/playwright/process_designer_plugin_test.go](tests/e2e/playwright/process_designer_plugin_test.go))

#### 1.0.0-rc - Release candidate

- Every OTRS core module checked one by one and working
- GoatKit PaaS platform GA (WASM + gRPC runtimes, custom fields, plugin UIs, multi-tenancy) — multi-tenancy as shipped: organisation separation by queue permissions; one organisation per queue comes later (see After 1.0.0)
- Third-party security audit run, and its findings fixed
- 85% test coverage reached
- Chaos engineering tests for resilience
- Theme & UX: sound events (notifications, alerts, ticket actions), custom CSS per theme, theme preview in admin

#### 1.0.0 - Production release

- No new features: the release candidate, once it has held up on the demo and in real installs

#### After 1.0.0

- Process analytics and bottleneck reports
- Stronger organisation separation: tickets, queues and customers belong to an organisation and are scoped to it, on top of today's queue and group permissions
- Resource scheduling in the calendar plugin (meeting rooms, equipment)
- CDN integration for static assets
- Video tutorials and screencasts

---

## 🏢 Enterprise Plugins

Enterprise plugins are paid, reusable horizontal capabilities built on GoatKit core. They extend the platform with configurable business logic that any vertical plugin can consume.

| Plugin | Description |
|--------|-------------|
| goatkit-subscriptions | Recurring service agreements, auto-ticket generation |
| goatkit-invoicing | Invoice generation, numbering, lifecycle, PDF delivery |
| goatkit-payments | Payment recording, reconciliation, Stripe, GoCardless |
| goatkit-billing | Usage-based metering, credit/token balance, Stripe top-ups |
| goatkit-media | Universal media management — file storage, GIF search, thumbnails |
| goatkit-llm | LLM provider management, prompt templates, completion API |
| goatkit-devices | Physical device fleet management, provisioning pipeline |
| goatkit-workflows | Multi-stage job orchestration, DAG pipelines, progress tracking — *moving into core with the process engine in 0.17.0, then retired* |
| goatkit-audit | Immutable audit logging, compliance, tamper-evident records |
| goatkit-content-feeds | RSS/scraping/API content ingestion, caching, RAG feeds |
| goatkit-maps | Geocoding, route optimisation, area/territory management |
| goatkit-notify | Templated SMS/WhatsApp/email notifications |
| goatkit-chat | Realtime 1:1 chat between customers and agents over SSE, with a pluggable virtual-agent seam |
| goatkit-memory | Org-scoped long-term memory — ingest/query/reflect, documents, mental models |
| goatkit-rag | RAG pipeline — document extraction (Tika sidecar), Hindsight indexing, bank routing |
| goatkit-tts | Text-to-speech with voice cloning (OmniVoice) and speech-to-text |
| goatkit-calendar | One-way push of events into each user's own Google Calendar or Microsoft 365 calendar (per-user OAuth2, set up under Profile → Connected accounts); nothing is read back |

**Status (October 2026):**

| Status | Plugins |
|--------|---------|
| Released (v1.0.0) | goatkit-llm, goatkit-chat, goatkit-rag |
| In development | goatkit-media, goatkit-billing, goatkit-devices, goatkit-audit, goatkit-content-feeds, goatkit-notify, goatkit-memory, goatkit-tts, goatkit-calendar |
| Moving into core | goatkit-workflows (0.17.0) |
| In planning | goatkit-subscriptions, goatkit-invoicing, goatkit-payments, goatkit-maps |

**Enterprise enquiries:** Enterprise plugins are available as paid add-ons. Contact us at [hello@goatflow.io](mailto:hello@goatflow.io) for enterprise enquiries, licensing, and support.

---

## 📊 Version Summary

| Version | Date | Status | Theme |
|---------|------|--------|-------|
| 1.0.0 | — | 🔮 Future | Production Release (the 1.0.0-rc, once it has held up) |
| 1.0.0-rc | — | 🔮 Future | Release candidate: OTRS module check, third-party audit fixes, 85% coverage, chaos tests |
| 0.20.1 | Dec 2026 | 🚀 Current | Fixes: dependency security updates and TrueNAS Caddy TLS sidecar |
| 0.20.0 | Dec 2026 | ✅ Released | Process designer plugin, visual (consolidates 0.12.0–0.20.0 milestones) |
| 0.19.0 | Dec 2026 | ✅ Shipped in 0.20.0 | Process designer plugin, basic |
| 0.18.0 | Dec 2026 | ✅ Shipped in 0.20.0 | Process SLAs and templates |
| 0.17.0 | Dec 2026 | ✅ Shipped in 0.20.0 | Process transitions and actions; goatkit-workflows into core |
| 0.16.0 | Dec 2026 | ✅ Shipped in 0.20.0 | Process activity dialogs |
| 0.15.0 | Dec 2026 | ✅ Shipped in 0.20.0 | Process engine (core), OTRS process import |
| 0.14.0 | Dec 2026 | ✅ Shipped in 0.20.0 | Calendar & Appointments plugin |
| 0.13.0 | Dec 2026 | ✅ Shipped in 0.20.0 | Documentation and quality |
| 0.12.0 | Dec 2026 | ✅ Shipped in 0.20.0 | Security review (general API rate limit, OWASP Top 10, hardening guide), performance and observability |
| 0.11.2 | Dec 2026 | ✅ Released | Fixes: SAML library GO-2026-6909, Go 1.26.11 for GO-2026-6859 |
| 0.11.1 | Nov 2026 | ✅ Released | Fixes: plugin signature check on every start, ticket permanent delete, recycle bin retention |
| 0.11.0 | Nov 2026 | ✅ Released | Security basics: signed plugins, plugin sandbox and limits, audit log, non-root, signed release artifacts |
| 0.10.0 | Oct 2026 | ✅ Released | Sign-in and self-service, PostgreSQL, OTRS storage and import, webhooks, reports, route-level authorization |
| 0.9.0 | Aug 2026 | ✅ Released | Setup Assistant, SAML2 + OIDC identity providers, platform/product decoupling, customer KB pages |
| 0.8.3 | May 2026 | ✅ Released | Plugin Auto-Restart, Plugin UI Offline, WebAuthn, Quality |
| 0.8.2 | Apr 2026 | ✅ Released | **MCP v2** + Plugin Manager Resilience (health checks, bounded shutdown) |
| 0.8.1 | Apr 2026 | ✅ Released | Mobile, PWA & Security |
| 0.8.0 | Mar 2026 | ✅ Released | **PaaS Core** — Custom Fields, Plugin UIs, Multi-Tenancy, Deletion |
| 0.7.0 | Mar 2026 | ✅ Released | Plugin Platform Complete, Sandbox & Security, Statistics API |
| 0.6.5 | Feb 2026 | ✅ Released | 2FA, API Tokens, RBAC, Demo Mode, Plugin Platform, MCP Server |
| 0.6.4 | Feb 2026 | ✅ Released | Plugin Platform Roadmap |
| 0.6.3 | Jan 2026 | ✅ Released | Stability & Testing |
| 0.6.2 | Jan 2026 | ✅ Released | Multi-Theme System |
| 0.6.1 | Jan 2026 | ✅ Released | Automation & ACLs |
| 0.6.0 | Jan 2026 | ✅ Released | Admin modules (system maintenance, sessions), GenericAgent engine |
| 0.5.1 | Jan 2026 | ✅ Released | Polish & Portability |
| 0.5.0 | Jan 2026 | ✅ Released | MVP Release |
| 0.4.0 | Oct 2025 | ✅ Released | Filters & Typeahead |
| 0.3.0 | Sep 2025 | ✅ Released | Rich Text & Dark Mode |
| 0.2.0 | Sep 2025 | ✅ Released | YAML Routing |
| 0.1.0 | Aug 2025 | ✅ Released | Foundation |

0.8.4 was planned but never tagged. Its OIDC client work shipped in 0.9.0.

---

## Get Involved

Want to influence the roadmap? Open a [GitHub Discussion](https://github.com/goatkit/goatflow/discussions).
