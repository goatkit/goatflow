# OWASP Top 10 (2021) Security Review

**Review date:** 2026-12-13  
**Target:** GoatFlow (`0.12.0-dev` on `dev` after commit `77e4d905`)  
**Scope:** Static source-code audit across `cmd/`, `internal/`, `pkg/`, `routes/`, `templates/`, `modules/`, `static/js/`, `config/`, Dockerfiles, and GitHub Actions workflows.

## Summary

| Category | Status | Fixed in this pass | Recorded / Follow-up |
|----------|--------|--------------------|----------------------|
| **A01:2021 — Broken Access Control** | Reviewed; Critical/High fixed | 3 | 5 |
| **A02:2021 — Cryptographic Failures** | Reviewed; High default fixed | 1 | 4 |
| **A03:2021 — Injection** | Reviewed; Highs fixed | 3 | 6 |
| **A04:2021 — Insecure Design** | Reviewed; Highs fixed | 2 | 4 |
| **A05:2021 — Security Misconfiguration** | Reviewed; High fixed | 1 | 4 |
| **A06:2021 — Vulnerable and Outdated Components** | Reviewed; CI gate fixed | 1 | 4 |
| **A07:2021 — Identification and Authentication Failures** | Reviewed; Highs fixed | 4 | 4 |
| **A08:2021 — Software and Data Integrity Failures** | Reviewed; Critical/High fixed | 4 | 2 |
| **A09:2021 — Security Logging and Monitoring Failures** | Reviewed; High fixed | 1 | 4 |
| **A10:2021 — Server-Side Request Forgery (SSRF)** | Reviewed; Highs fixed | 2 | 2 |

---

## A01:2021 — Broken Access Control

### Verified Existing Controls
- **Customer vs. agent principal separation:** `internal/platform/middleware/principal.go` (`IsCustomerPrincipal`, `RequireAgent`, `RequireCustomer`) and `internal/platform/routing/handlers.go` branch customer vs. agent lookups so overlapping ID spaces (`users.id` and `customer_user.id`) cannot escalate privileges.
- **Route authorization matrix:** `internal/api/route_authz_test.go` (`TestRouteAuthorizationMatrix`) exercises every route against anonymous, customer, and non-admin agent callers.
- **Queue, ticket, article, and attachment RBAC:** `internal/platform/middleware/queue_access.go` checks queue permissions and rejects conflicting `queue_id` values; customer attachment and article handlers enforce ownership and `is_visible_for_customer = 1`.
- **MCP bridge:** `internal/platform/mcp/api_bridge.go` replays route RBAC and plugin middleware chains on every tool call.

### Fixed in This Pass
1. **[High] Plugin packaging path traversal & unsigned template ZIP upload** (`internal/platform/plugin/packaging/package.go`, `internal/api/plugin_handlers.go`):
   - Added `validatePluginName` (`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`, no `..` or path separators), `validateSubpath` for `Binary`/`WASMFile`, `targetDir` containment verification in `ExtractPlugin`, and `io.LimitReader` bounds on `plugin.yaml`.
   - Required ZIP archive Ed25519 signature verification (`pluginVerifier.Check(zipPath)`) for template/asset-only ZIP uploads when signatures are required.
2. **[High] Schema discovery arbitrary `.yaml` write & state-changing GET** (`internal/components/dynamic/handler.go`):
   - Restricted `GET /admin/modules/_schema?action=save` to `POST` only (`405 Method Not Allowed` for GET), enforced `^[a-zA-Z0-9_]+$` table validation, blocked sensitive auth/secret/audit tables, required the table to exist in `discovery.GetTables()`, and checked `h.modulesPath` containment before `os.WriteFile`.
3. **[High] Legacy `/api/v1/sse` customer-to-agent isolation bypass** (`internal/api/core_routes.go`, `internal/api/route_authz_test.go`):
   - Added `middleware.RequireAgent()` on `GET /api/v1/sse` and removed it from `authzSharedRoutes` so customers cannot subscribe to agent/plugin SSE streams.

### Recorded Findings (Follow-Up)
- **[Medium] Missing CSRF protection on cookie-authenticated endpoints & remaining state-changing GETs:** Auth cookies default to `SameSite=Lax` without a CSRF token or `Origin`/`Sec-Fetch-Site` middleware; `/logout`, `/customer/logout`, and `/admin/modules/sysconfig/:name/reset` remain `GET` routes (`routes/auth.yaml`, `routes/admin.yaml`, `internal/platform/httpcookie/auth.go`). Planned: global CSRF middleware for cookie-authenticated unsafe methods + migrate state-changing GETs to `POST`.
- **[Medium] BOLA in agent template & queue signature variable substitution:** `GET /agent/api/templates/:id?ticket_id=...` and `GET /agent/api/signatures/queue/:queue_id?ticket_id=...` (`internal/api/agent_templates_handlers.go`, `internal/api/agent_signatures_handlers.go`) check only `queue_ro` rather than `ro` access on the target `queue_id` / `ticket_id`. Planned: enforce `queue_access_ro` and per-ticket `ro` check before calling `GetTicketTemplateVariables`.
- **[Medium] Cross-principal preference ID collision in wallpaper/coachmarks:** `HandleSetWallpaper` (`internal/api/wallpaper_handler.go`) and `HandleDismissCoachmark` (`internal/api/coachmarks_handler.go`) on `/customer/api/preferences/*` write to `user_preferences` by numeric `user_id` without branching on `IsCustomerPrincipal`. Planned: branch customer preferences to `customer_preferences` keyed by `customer_login`.
- **[Low] `admin_home` widget gating, fail-open plugin SSE channels, canned-response `team_id`, demo-mode `is_demo` on dynamic engine, bulk-options queue scope, static dir listing:** (`internal/api/plugin_handlers.go`, `internal/api/canned_response_handler.go`, `internal/api/dynamic_router.go`, `internal/api/agent_ticket_bulk_actions.go`, `internal/api/basic_handlers.go`). Also remove unused legacy helpers `RequireAdminGroup` (`internal/platform/middleware/admin.go`) and `RequireTicketAccess` (`internal/platform/middleware/session.go`).

---

## A02:2021 — Cryptographic Failures

### Verified Existing Controls
- **AES-256-GCM secrets:** `internal/platform/secureconfig/crypto.go` uses AES-256-GCM with `crypto/rand` 12-byte nonces.
- **Password & API token hashing:** `internal/platform/auth/password_hash.go` defaults to `bcrypt` (cost 10) and uses `subtle.ConstantTimeCompare` on legacy hash checks; `internal/service/api_token_service.go` generates 256-bit `crypto/rand` tokens stored as bcrypt hashes.
- **JWT & LDAP TLS:** `internal/platform/auth/jwt.go` pins HMAC signing methods and rejects weak/missing production `JWT_SECRET`s; `internal/platform/ldap/provider.go` enforces TLS >= 1.2 and defaults `SkipTLSVerify: false`.

### Fixed in This Pass
1. **[High] Outbound SMTP TLS certificate verification disabled by default** (`config/default.yaml`):
   - Changed `email.smtp.skip_verify` from `true` to `false`.

### Recorded Findings (Follow-Up)
- **[High] Plaintext TOTP secrets/recovery codes and `mail_account.pw` at rest:** `internal/platform/service/totp_service.go` stores TOTP secrets and recovery codes in plaintext (with non-constant-time `==` comparison), and `internal/repository/email_account_repository.go` / `internal/email/inbound/adapter/account.go` store IMAP/POP3 passwords in plaintext in `mail_account.pw`. Planned: encrypt TOTP seeds and `mail_account.pw` with `secureconfig` + backward-compatible migration, hash recovery codes, and use constant-time comparison.
- **[Medium] `GOATFLOW_SECURE_KEY` not enforced in production startup:** `internal/platform/config/validator.go` does not require `GOATFLOW_SECURE_KEY` in production, allowing `internal/repository/identity_provider_secrets.go` to fall back to plaintext IdP secrets or ephemeral process keys. Planned: fail production startup if `GOATFLOW_SECURE_KEY` is unset.
- **[Low] `secureconfig.ValueHint` exposes `<= 4`-char secrets verbatim** (`internal/platform/secureconfig/crypto.go`).
- **[Low] `generateSessionID` time fallback & `totp_session.go` ignored `rand.Read` error & `static_provider.go` string `==`** (`internal/service/session_service.go`, `internal/platform/auth/totp_session.go`, `internal/platform/auth/static_provider.go`).

---

## A03:2021 — Injection

### Verified Existing Controls
- **Parameterized SQL & `gk-lint`:** SQL queries use `?` placeholders converted via `database.ConvertPlaceholders`, checked by `cmd/gk-lint/` (`sql-unconverted`, `sql-last-insert-id`, `sql-mysql-only`, `sql-postgres-only`, `sql-unknown-table`, `sql-unknown-column`).
- **Dynamic `ORDER BY` allowlists:** Ticket and admin list handlers validate sort columns and directions against explicit allowlists.
- **Command & LDAP injection:** `exec.Command` callers (`internal/pdfthumb/pdfthumb.go`, sandbox helpers) avoid shells; LDAP uses `ldap.EscapeFilter` and disables anonymous binds.

### Fixed in This Pass
1. **[High] Stacked-query guard bypass & read-only gap in Admin SQL** (`internal/platform/database/sql_safety.go`, `internal/api/admin_sql_handler.go`):
   - Fixed `CheckStackedQuery` so any non-whitespace/non-comment token after the **first** unquoted `;` is rejected (and handled `--`, `/* */`, and `\'` escapes).
   - Rejected stacked queries and `EXPLAIN ANALYZE` in `isAllowedStatement`, and executed `HandleAdminExecuteSQL` inside a read-only transaction (`sql.TxOptions{ReadOnly: true}`).
2. **[High] Stored XSS via unclosed-tag sanitizer bypass on customer ticket view** (`internal/api/customer_routes.go`, `templates/pages/customer/ticket_view.pongo2`):
   - Sanitized any article body containing `<` in Go and passed an explicit `is_html` flag to `ticket_view.pongo2`, replacing the template's unclosed-tag prefix heuristic with `{% if article.is_html %}`.
3. **[High] Stored XSS via inline preview of unrestricted standard attachments** (`internal/api/admin_attachment_handler.go`):
   - Enforced `inlineSafe` and RFC 6266 `contentDisposition` in `handleAdminAttachmentPreview`, forcing non-PDF/non-raster-image uploads (such as HTML/SVG) to `attachment` with `X-Content-Type-Options: nosniff` and `Content-Security-Policy: default-src 'none'; script-src 'none'; sandbox`.

### Recorded Findings (Follow-Up)
- **[Medium] Dynamic module lambda `|safe` XSS** (`templates/pages/admin/dynamic_module.pongo2`, `modules/users.yaml`, `modules/sysconfig.yaml`): add `escapeHTML` helper / sanitize lambda HTML output.
- **[Medium] Stored XSS in email identities (`|safe` inside `<textarea>`) & queue preview (`innerHTML`)** (`templates/pages/admin/email_identities.pongo2`, `templates/pages/admin/queues.pongo2`).
- **[Medium] Second-order SQLi pattern in `processLookups`** (`internal/components/dynamic/handler.go:1765-1774`): replace quoted string interpolation with `?` placeholders.
- **[Medium] DOM XSS via `innerHTML` sinks** (`static/js/ticket-zoom.js`, `static/js/common.js`, `static/js/goatkit-validate.js`).
- **[Medium] Goja lambda `isReadOnlyQuery` keyword filter hardening** (`internal/platform/components/lambda/engine.go`; DB writes are now also blocked by `ReadOnly: true` transactions).
- **[Low] Bluemonday `style` attribute and global `data:` scheme** (`internal/platform/utils/html_sanitizer.go`).

---

## A04:2021 — Insecure Design

### Verified Existing Controls
- **Self-service anti-enumeration & token hashing:** `internal/selfservice/` uses 256-bit random tokens stored as SHA-256 hashes, single-use consumption, `Cache-Control: no-store`, `Referrer-Policy: no-referrer`, and `BASE_URL` link construction.
- **API rate limiting:** Login/2FA/passkey throttling (`internal/platform/auth/login_ratelimit.go`), per-token limits, self-service limits, webhook/plugin-UI limits, and general JWT/session API rate limiting (`internal/platform/middleware/rate_limit.go`).

### Fixed in This Pass
1. **[High] State-changing `GET` schema YAML persistence** (`internal/components/dynamic/handler.go`): restricted `action=save` to `POST` with table allowlisting and path containment.
2. **[High] Goja lambda runaway execution & missing read-only tx** (`internal/platform/components/lambda/engine.go`, `internal/components/dynamic/handler.go`): added `runtime.Interrupt("execution timeout")` on timeout and executed `SafeDBInterface` queries inside read-only transactions (`BeginTx(..., &sql.TxOptions{ReadOnly: true})`).

### Recorded Findings (Follow-Up)
- **[Medium] Global CSRF design & remaining GET state-changers** (see A01).
- **[Medium] Dynamic module `read_only`, `permissions`, non-form field mass assignment, and `type: password` response redaction** (`internal/components/dynamic/handler.go`).
- **[Low] Fail-open plugin SSE channels when `EventAuthorizer` is omitted** (`internal/api/plugin_handlers.go`).
- **[Low] Unenforced `LambdaConfig.MemoryLimitMB`** (`internal/platform/components/lambda/engine.go`).

---

## A05:2021 — Security Misconfiguration

### Verified Existing Controls
- **Non-root execution & production secret gates:** `cmd/goats/main.go` refuses UID 0, enables Gin `ReleaseMode` in production, and runs `config.ValidateSecrets`; containers run as non-root UID 1000.
- **Security headers:** `internal/platform/middleware/security_headers.go` sets CSP (`frame-ancestors 'none'`), `X-Frame-Options: DENY`, `X-Content-Type-Options: nosniff`, `Referrer-Policy`, and `Permissions-Policy`.

### Fixed in This Pass
1. **[High] Unconfigured Gin `SetTrustedProxies` allowing `X-Forwarded-For` spoofing** (`internal/platform/middleware/trusted_proxies.go`, `cmd/goats/main.go`, `internal/api/dynamic_router.go`, `internal/api/yaml_router_loader.go`, `internal/api/routes_watcher.go`):
   - Configured `SetTrustedProxies(nil)` by default on all Gin engines, with explicit CIDR opt-in via `GOATFLOW_TRUSTED_PROXIES`.

### Recorded Findings (Follow-Up)
- **[Medium] Swagger UI auth bypass & ignored `server.swagger.{enabled,public}` config** (`internal/platform/routing/handlers.go`, `routes/swagger.yaml`, `internal/api/swagger.go`).
- **[Medium] Raw `err.Error()` leakage in HTTP 5xx responses** across ~20 handlers in `internal/api/`.
- **[Low] Missing HSTS header & hardcoded `Secure: false` on `active_org_id`/preference cookies** (`internal/platform/middleware/security_headers.go`, `internal/platform/organisation/handlers.go`, `internal/api/preferences_handler.go`).
- **[Low] Dead `server.cors` / `maintenance.allowed_ips` config blocks & plugin hot-reload enabled in production by default** (`config/default.yaml`, `cmd/goats/main.go`).

---

## A06:2021 — Vulnerable and Outdated Components

### Verified Existing Controls
- **Go toolchain & CI scanners:** Running Go `1.26.12`; `.github/workflows/test.yml` runs `gitleaks`, `gosec` (blocking), `govulncheck` on both root and `sdk/go` (blocking), and `go vet`; `.github/dependabot.yml` tracks Go, Bun, Actions, Docker, Compose, and Helm.

### Fixed in This Pass
1. **[High/Medium] CI workflow security gate** (`.github/workflows/test.yml`): gated the `docker` job on `needs: [secrets, security, test]` instead of `[test]` alone (and disabled unattested pushes from `test.yml`—see A08).

### Recorded Findings (Follow-Up)
- **[High] EOL base image `alpine:3.19`** (`Dockerfile`, `Dockerfile.*`): upgrade to a supported Alpine release (`3.21+`) so `libvips`, `libheif`, `poppler-utils`, and `musl` receive security patches.
- **[Medium] Missing container (`trivy`) and JS (`bun audit`) CI gates** in `.github/workflows/test.yml` and `.github/workflows/build.yml`.
- **[Medium] Unverified CDN downloads & `migrate@latest` in `Dockerfile`** (add SHA-256 verification / vendor via `bun.lock`, pin `migrate` version).
- **[Low] Outdated modules & Dependabot coverage** (`sdk/go/go.mod`, `go-github/v53`, `bluemonday`, `goja`, `go-imap`, `/sdk/typescript` in `.github/dependabot.yml`).

---

## A07:2021 — Identification and Authentication Failures

### Verified Existing Controls
- **Session-backed JWTs:** `middleware.VerifySession` verifies every JWT's `sid` against the `sessions` table; refresh tokens rotate on use and reload account status.
- **SSO CSRF / replay protections:** Browser-binding cookie (`sso_login`) in `auth_sso_browser_binding.go`; SAML `AllowIDPInitiated: false` + single-use `RequestID`; OIDC PKCE S256 + single-use `state`.

### Fixed in This Pass
1. **[High] Customer 2FA bypass on `POST /api/auth/login`** (`internal/api/auth_handlers.go`):
   - Branched MFA lookup and pending-session creation on `strings.EqualFold(user.Role, "customer")`, using `customerMFAStatus` / `CreateCustomerSession` / `customer_2fa_pending` and expiring opposite-role auth cookies.
2. **[High] SAML2 `UserTable: "customer"` privilege escalation & SSO customer MFA/cookie handling** (`internal/platform/auth/saml2_provider.go`, `internal/api/auth_oidc_handlers.go`, `internal/api/auth_saml_handlers.go`):
   - Implemented `lookupOrProvisionCustomer` on `customer_user` (never inserting customers into `users` or `group_user`), added `needs2FAForUser` / `redirect2FAStep`, and branched `createSession` on `user.Role` for customer cookies and `/customer` redirect.
3. **[High] Password reset session-revocation `UserType` mismatch** (`internal/platform/service/auth_service.go`, `internal/selfservice/repository.go`):
   - Normalized `AuthService.IssueTokens` session `UserType` to `"User"` / `"Customer"` and updated `selfservice.killSessions` to revoke `UserType IN ('User', 'Agent', 'Admin')` for agent resets.
4. **[Medium] Login rate-limiter backoff integer overflow & case-sensitive keying** (`internal/platform/auth/login_ratelimit.go`):
   - Replaced `1 << (failures - maxAttempts)` with an overflow-safe doubling loop capped at `maxBackoff` and lowercased usernames in the limiter key.
   - *(Also resolved `X-Forwarded-For` spoofing of `c.ClientIP()` via `ConfigureTrustedProxies` under A05.)*

### Recorded Findings (Follow-Up)
- **[Medium] OIDC `email_verified` & `nonce` checks** (`internal/platform/auth/oidc_provider.go`; also fix or remove unwired `github_provider.go`).
- **[Low] `DemoGuard` unvalidated `Referer` redirect & `BuildRedirectURL` host trust** (`internal/platform/middleware/demo.go`, `internal/platform/shared/url_helpers.go`).
- **[Low] `ValidateToken` `ExpiresAt == nil` check & customer logout JWT session cleanup** (`internal/platform/auth/jwt.go`, `internal/api/auth_htmx_handlers.go`).

---

## A08:2021 — Software and Data Integrity Failures

### Verified Existing Controls
- **Mandatory Ed25519 plugin signatures:** `GOATFLOW_REQUIRE_SIGNATURES` defaults to enabled; signatures are verified on install and startup/restart.
- **Release provenance & signing:** `.github/workflows/build.yml` signs release images with Cosign and generates SLSA provenance + SBOMs.

### Fixed in This Pass
1. **[Critical] Plugin ZIP path traversal & unsigned template ZIP upload** (`internal/platform/plugin/packaging/package.go`, `internal/api/plugin_handlers.go`) — see A01.
2. **[High] `WebhookAuth` broken `SecureConfigGet` plugin context & Stripe verification** (`internal/api/plugin_handlers.go`):
   - Passed `plugin.PluginCallerKey` in context to `SecureConfigGet`, disabled `GOATFLOW_WEBHOOK_ALLOW_UNSIGNED` in production, rejected future Stripe timestamps beyond 5 minutes, and verified all `v1=` signatures in `Stripe-Signature`.
3. **[High] Goja timeout interrupt & DB-enforced read-only transaction** (`internal/platform/components/lambda/engine.go`, `internal/components/dynamic/handler.go`) — see A04.
4. **[High] CI image push race overwriting signed/attested images** (`.github/workflows/test.yml`):
   - Disabled pushing `:latest`/`:main` from `test.yml` (`push: false`) so `build.yml` remains the sole publisher of signed/attested release images.

### Recorded Findings (Follow-Up)
- **[Medium] Pin GitHub Actions to commit SHAs & tighten workflow job permissions** (`.github/workflows/build.yml`, `.github/workflows/test.yml`).
- **[Medium] Cap marketplace index/ZIP download sizes (`io.LimitReader`) and consider signing `marketplace.json`** (`internal/platform/marketplace/client.go`).

---

## A09:2021 — Security Logging and Monitoring Failures

### Verified Existing Controls
- **Unified audit log:** `internal/platform/audit` records `auth`, `admin`, `access`, and `system` events to `gk_audit_event` and `slog`, redacting secrets and neutralizing CSV formula injection on export.

### Fixed in This Pass
1. **[High] `BROWSERLESS_TOKEN` exposed in `*url.Error` returned to plugins/logs** (`internal/platform/plugin/pdf_renderer.go`):
   - Unwrapped `*url.Error` in `RenderMarkdownToPdf` so `?token=<secret>` is stripped from returned error messages.

### Recorded Findings (Follow-Up)
- **[Medium] Text-mode log injection (`LOG_FORMAT=text`)** (`internal/platform/middleware/customer_portal.go`, `internal/api/db_error_response.go`, `internal/api/auth_handlers.go`, `internal/platform/api/auth_api.go`, `internal/platform/push/dispatcher.go`, `internal/api/ticket_notes_handlers.go`, `internal/platform/plugin/hostapi_prod.go`): quote untrusted strings with `%q` or switch to `slog`.
- **[Medium] Audit/warning logging on invalid/revoked API tokens and `RequireScope` denials** (`internal/platform/middleware/api_token.go`).
- **[Low] Mount `middleware.RequestID()` globally and add structured HTTP access logging** (`cmd/goats/main.go`).
- **[Low] Replace `?token=` query auth on SSE/WS transports with short-lived single-use tickets** (`internal/platform/middleware/api_token.go`).

---

## A10:2021 — Server-Side Request Forgery (SSRF)

### Verified Existing Controls
- **Webhook & IdP HTTP client (`internal/platform/webhook/target.go`):** Resolves DNS directly, blocks loopback/RFC 1918/link-local/`169.254.169.254`/CGNAT/IPv4-mapped IPv6, pins dialed IP to prevent DNS rebinding, disables redirects, and ignores proxy env vars.
- **Plugin HostAPI HTTP (`internal/platform/plugin/hostapi_http.go`):** Blocks metadata IPs unconditionally, pins resolved IPs, caps redirects/body size, and enforces domain allowlists.
- **Browserless PDF renderer (`internal/platform/plugin/pdf_renderer.go`):** Rewrites non-`data:` `<img src>` to `data:,` before Chromium renders HTML.

### Fixed in This Pass
1. **[High] Any-agent Web Push SSRF** (`internal/platform/push/send.go`, `internal/platform/push/repository.go`, `internal/api/push_handlers.go`):
   - Added `push.ValidateEndpoint` (requires `https://`, non-empty host, and `webhook.CheckTargetHost`) on subscription save/API and passed `webhook.NewHTTPClient(10 * time.Second)` into `webpush.Options.HTTPClient`.
2. **[High] GenericInterface REST & SOAP SSRF, path injection, body cap, and timeout race** (`internal/service/genericinterface/transport_rest.go`, `internal/service/genericinterface/transport_soap.go`, `internal/api/admin_webservice_handlers.go`):
   - Switched `RESTTransport`, `SOAPTransport`, and `TestConnection` to `webhook.NewHTTPClient(...)`, replaced shared `t.client.Timeout` mutation with per-request `context.WithTimeout`, bounded response reads (`10 MiB`), truncated error previews (`512` bytes), `url.PathEscape`'d REST `:param` substitutions, and validated `Host` on webservice create/update.

### Recorded Findings (Follow-Up)
- **[Medium] Admin-configured IMAP/POP3 mail accounts (`internal/platform/email/inbound/connector/{imap,pop3}.go`):** validate host against `webhook.CheckTargetHost`, pin DNS on dial, and use `net.JoinHostPort`.
- **[Low] Minor HTTP hardening:** add `io.LimitReader` in `marketplace/client.go` and `saml2_provider.go`, add timeout/no-redirect client in `plugin/filestorage.go`, and strip `Authorization`/`Cookie` on HTTPS->HTTP scheme downgrades in `hostapi_http.go`.
