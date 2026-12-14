# GoatFlow Administrator Best Practices

This guide covers recommended operational practices for configuring, securing, scaling, and maintaining a GoatFlow helpdesk instance in production.

For a task-by-task map of admin screens and outside-UI configuration sources, start with the [Administrator Guide](README.md) and [Configuration Reference](../configuration.md).

---

## 1. Day-1 Bootstrap and Baseline Configuration

### Complete First-Boot Admin Setup Safely

1. Set `GOATFLOW_ADMIN_PASSWORD` before starting the database/backend for the first time. GoatFlow applies this password once on initial startup (`admin.bootstrap.applied` in `sysconfig_modified`) to enable `root@localhost`.
2. Sign in as `root@localhost`, create individual named administrator accounts under **Admin -> User Management** (`/admin/users`), and add them to the `admin` group.
3. Disable or rotate `root@localhost` to a long break-glass passphrase stored in your password vault. Never share `root@localhost` credentials across operators.
4. Walk through **Admin -> Setup Assistant** (`/admin/setup/assistant`) to verify baseline groups, queues, email identities, and SLAs before onboarding agents.

### Lock In Required Production Settings

Before exposing GoatFlow to agents or customers, verify these environment and configuration settings (see [Configuration](../configuration.md) and [Security Hardening](../SECURITY_HARDENING.md)):

| Setting | Production Recommendation | Why It Matters |
|---------|--------------------------|----------------|
| `APP_ENV` / `app.env` | `production` | Enables Gin release mode, `Secure` session cookies, and startup secret checks (fails if `JWT_SECRET` is missing/weak or DB/`ZINC_PASSWORD` use example placeholders). |
| `BASE_URL` | Exact public HTTPS origin (`https://helpdesk.example.com`) | Password-reset emails, registration confirmations, and WebAuthn/OIDC callbacks rely on it; reset and sign-up emails are not sent when unset. |
| `JWT_SECRET` | Unique 32+ random characters (`openssl rand -hex 32`) | Signs JWT and session tokens; omitting it in non-production falls back to an ephemeral key that invalidates logins on restart. |
| `GOATFLOW_SECURE_KEY` | Unique 64 hex characters, **identical** on backend and runner | AES-256 key encrypting stored webhook signing secrets, webhook headers, IdP client secrets, and plugin secure settings. Changing or omitting it makes saved secrets unreadable to the runner or after restarts. |
| `GOATFLOW_TRUSTED_PROXIES` | Explicit reverse-proxy IPs/CIDRs (or unset if direct) | Ensures `X-Forwarded-For` / `X-Real-IP` cannot be spoofed for audit logs, maintenance IP allowlists, or rate limiting. |
| `GOATFLOW_APP_TIMEZONE` | Your primary operations timezone (for example `Europe/London`) | Drives scheduler triggers, business hours, and SLA calendars when an agent has not chosen a personal preference. |
| `GOATFLOW_AUTH_SESSION_SECURE` | `true` behind HTTPS (also enabled automatically when `APP_ENV=production`) | Ensures `goatflow_session` cookies carry the `Secure` attribute. |
| `GOATFLOW_SERVER_CORS_ORIGINS` | Explicit trusted front-end origin(s) | Avoid leaving localhost dev origins active in production. |

Verify the effective resolved settings after startup using `/admin/debug/config-sources`.

---

## 2. Identity, Access Control, and Permissions

### Model Access Around Groups and Roles, Not One-Off Users

- **Separate queue teams from platform administration:** Reserve the `admin` group strictly for trusted system administrators. Nothing else confers admin rights (not username or user ID).
- **Prefer Roles (`/admin/roles`) over direct user permissions (`/admin/permissions`):** Map job functions (for example *Tier 1 Support*, *Billing Team*, *Queue Supervisor*) to roles with explicit group permissions (`ro`, `move_into`, `create`, `note`, `owner`, `priority`, `rw`), then assign agents to roles. Onboarding, team transfers, and offboarding become single-step updates.
- **Remember how queue visibility works:** An agent only sees and searches tickets belonging to queues whose backing group they hold read (`ro`) or read-write (`rw`) permission on.

### Apply Least Privilege to API Tokens

- Issue personal or integration API tokens under `/settings/tokens` with explicit, narrow scopes rather than leaving scopes empty (which inherits all rights of the token owner).
- Remember that admin API endpoints (such as `/api/v1/webhooks` or `/admin/api/...`) require **both** current membership in the `admin` group *and* `*`, `admin:*`, or empty token scopes. Removing an administrator from the `admin` group immediately revokes their tokens' administrative privileges.
- Rotate integration tokens periodically and review active users and tokens during offboarding.

### Harden Authentication Providers

- **Password hashing migration:** When importing accounts from OTRS/Znuny or SHA-256 stores, keep `PASSWORD_HASH_TYPE=bcrypt` and enable `MIGRATE_PASSWORD_HASHES=true` so valid legacy hashes automatically upgrade to `bcrypt` upon next sign-in.
- **LDAP / Active Directory ([LDAP.md](../LDAP.md)):** Configure `AUTH_PROVIDERS=ldap,database` rather than `ldap` alone if you need a local break-glass admin account when the directory service is unreachable.
- **OIDC / SAML ([OIDC_INTEGRATION.md](OIDC_INTEGRATION.md)):** Configure providers under `/admin/identity-providers` using `https://` redirect URIs and `GOATFLOW_SECURE_KEY` set so stored client secrets survive restarts.
- **Passkeys (WebAuthn):** If users reach GoatFlow through a proxy or custom hostname, set `GOATFLOW_WEBAUTHN_RP_ID` and `GOATFLOW_WEBAUTHN_ORIGINS` explicitly so browser origins match proxy headers.
- **2FA Enforcement:** Enable TOTP two-factor authentication for all `admin` and agent accounts; monitor `/admin/audit-log` for repeated failed logins and lockout events.

### Constrain Ticket Workflows Cleanly

- Use **Access Control Lists** (`/admin/acl`) and **Ticket Attribute Relations** (`/admin/ticket-attribute-relations`) to prevent invalid transitions (such as closing a ticket without a required state or picking disallowed queue/service pairs).
- Test every new ACL or relation in a staging queue before applying it globally so agents cannot get locked out of closing or reassigning active tickets.

---

## 3. Queues, Services, SLAs, and Tenancy Design

### Keep Queue Hierarchies Shallow and Purpose-Built

- Every queue belongs to one permission group (`/admin/queues`, `/admin/groups`). Create queues around operational workflows and routing boundaries—not fine-grained reporting labels that can live in **Types**, **Services**, or **Dynamic/Custom Fields**.
- **Deactivate rather than delete:** When retiring a queue, priority, state, type, or service, switch its status (`valid_id`) to `invalid` instead of deleting it so closed historical tickets and reports (`/admin/reports`) remain accurate. Use `/admin/recycle-bin` only when intentionally recovering or purging soft-deleted items.

### Align Services and SLAs with Real Support Commitments

- Define a clean customer-facing catalog in **Services** (`/admin/services`) and attach response, update, and solution thresholds in **SLAs** (`/admin/sla`).
- Scope which services specific customers may request via **Customer User Services** (`/admin/customer-user-services`); check `ticket.service.default_unknown_customer` in `config/default.yaml` depending on whether unlinked/unknown customers should inherit `<DEFAULT>` services.
- Keep escalation calendars aligned with `GOATFLOW_APP_TIMEZONE`.

### Understand Multi-Department vs. Multi-Tenant Isolation

GoatFlow follows the Znuny permission model:

- **Multiple departments in one organization:** Separate visibility by assigning distinct **Groups** to each queue (`/admin/queues`) and linking customer companies to allowed groups (`/admin/customer-groups`).
- **Multiple independent clients / hard tenant isolation:** Run a dedicated GoatFlow backend, runner, and database per client. Per-organization settings (`/admin/customer/companies`, plugin org scopes) do not enforce hard database/ticket isolation across unrelated tenants.

---

## 4. Email Operations and Background Runner Reliability

### Keep the Runner Healthy at All Times

The background runner (`goats -mode runner`) drains `mail_queue`, delivers webhooks, cleans up expired sessions, and evaluates ticket notifications every 10 seconds:

- Never run the web server in production without an active runner (`runner` in Compose or `<fullname>-runner` in Helm; see [High Availability](../HIGH_AVAILABILITY.md)).
- Keep the runner environment aligned with the backend: same database credentials, `JWT_SECRET`, `BASE_URL`, `SMTP`/email config, and identical `GOATFLOW_SECURE_KEY`.
- Check **Email Queue** (`/admin/email-queue`) regularly when diagnosing delivery complaints; failed messages expose error details and can be retried individually or in bulk (`retry-all`).

### Configure Inbound and Outbound Mail Cleanly

- **Email Identities (`/admin/email-identities`):** Ensure sending addresses match your SMTP relay's authorized domain (SPF, DKIM, and DMARC configured) so replies and notifications do not land in spam.
- **Inbound Mail Accounts (`/admin/mail-accounts`):** Remember inbound polling runs in the web server (controlled by `email.inbound.poll_interval` and `email.inbound.worker_count`). Keep `email.inbound.max_accounts` sized appropriately, and prefer **Postmaster Filters** (`/admin/postmaster-filters`) for deterministic header routing before enabling LLM triage (`/admin/postmaster-decision-filter`).
- **Avoid Mail Loops:** Keep `Auto-Submitted: auto-generated` intact on automated replies, filter out mailer-daemon/auto-reply subjects in Postmaster Filters, and keep **Auto Responses** (`/admin/auto-responses` + `/admin/queue-auto-responses`) concise and free of sensitive ticket body echoes on unauthenticated inbound channels.
- **External Dependency Resilience:** Outbound SMTP, inbound IMAP/POP3 polling, LDAP, OIDC, Search, and Webhooks are protected by circuit breakers (`internal/platform/circuitbreaker`). Monitor `goatflow_circuit_breaker_open`, `goatflow_circuit_breaker_trips_total`, and `goatflow_circuit_breaker_rejections_total` in Prometheus ([Observability](../OBSERVABILITY.md)) to spot failing upstream mail relays before `mail_queue` backs up.

### Choose the Right Attachment Storage Backend

- Start with `STORAGE_TYPE=db` for smaller deployments where single-database backups cover everything.
- Migrate to `STORAGE_TYPE=fs` (via `goatflow-storage`, backed by persistent volume storage at `STORAGE_PATH`) once attachment volume grows large enough to slow down SQL backups, restores, or replication. Never store unbacked local container filesystem uploads in ephemeral container layers. See [Article Storage](../ARTICLE_STORAGE.md).

---

## 5. Notifications, Templates, Generic Agent, and Webhooks

### Prevent Notification Fatigue and Gaps

- **Ticket Notifications (`/admin/notification-events`):**
  - Restrict every notification rule by queue, state, priority, or type so supervisors and agents only receive actionable mail.
  - Enable `OncePerDay` on recurring escalation warning rules.
  - Remember two key design rules from the notification engine: rules only trigger for events occurring *after* runner startup (not retroactively), and they rely on `ticket_history` rows (bulk changes made directly by Generic Agent jobs do not emit `ticket_history` entries today).
- **Templates & Signatures:** Maintain standard responses under **Templates** (`/admin/templates`), map them per queue (`/admin/queue-templates`), attach standard documents via `/admin/template-attachments`, and enforce branded sign-offs via **Signatures** (`/admin/signatures`). Verify `<GOATFLOW_*>` / `<OTRS_*>` placeholders render properly in HTML and plain-text modes.

### Operate Automation and Integrations Safely

- **Generic Agent (`/admin/generic-agent`):** Always test filter criteria against a narrow queue/date slice first before enabling recurring cleanup, auto-close, or reassignment schedules.
- **Webhooks (`/admin/webhooks`, [WEBHOOKS.md](../WEBHOOKS.md)):**
  - Use HTTPS endpoints in production and configure a per-webhook signing secret so receivers can verify HMAC signatures.
  - Leave private-IP SSRF blocking enabled outside controlled test labs.
- **Webservices (`/admin/webservices`):** Inspect execution logs (`/admin/webservices/:id/history`) after schema or upstream API changes.

---

## 6. Customer Portal and Custom Fields Governance

### Keep Customer Registration and Organization Access Tight

- Keep `features.registration=false` unless you intentionally run a public self-service helpdesk; otherwise provision organizations (`/admin/customer/companies`) and accounts (`/admin/customer-users`) explicitly, or bulk-import vetted rosters via `/admin/customer-users/import`.
- Control company-level queue access via **Customer Groups** (`/admin/customer-groups`) and individual overrides via **Customer User Groups** (`/admin/customer-user-groups`).
- Review **Customer Portal Settings** (`/admin/customer/portal/settings`, [CUSTOMER_PORTAL.md](../CUSTOMER_PORTAL.md)) and verify `BASE_URL` matches the customer portal edge URL when running a separate `customer-fe` service.

### Dynamic Fields vs. PaaS Custom Fields

- Use **Dynamic Fields** (`/admin/dynamic-fields`, plus screen placement at `/admin/dynamic-fields/screens` and YAML import/export at `/admin/dynamic-fields/import`) for OTRS-compatible Ticket and Article form fields mapped directly onto ticket screens.
- Use **Custom Fields** (`/admin/custom-fields`) for GoatKit PaaS typed definitions across entities (including organizations, customer users, and plugin-extensible schemas) and structured API access (`/api/v1/custom-fields/*`).
- Prefer descriptive stable machine names (`^[a-zA-Z][a-zA-Z0-9_]*$`) because external integrations, webhooks, and reports reference field names over time.

---

## 7. Ongoing Operations, Performance, and Lifecycle Management

### Scheduled Maintenance and Session Hygiene

- Post advance banners under **System Maintenance** (`/admin/system-maintenance`) before upgrades, migrations, or planned downtime (`maintenance.time_notify_upcoming_minutes` defaults to 30 minutes).
- Inspect active logins under **Session Management** (`/admin/sessions`) during security reviews or suspected account compromise, and pair with Valkey persistence if sessions must survive cache restarts.
- Export and ship **Audit Log** (`/admin/audit-log`) entries off-host into your SIEM / log archive and define clear retention expectations.

### Govern Plugins and Marketplace Extensions

- Install only reviewed plugins from **Marketplace** (`/admin/marketplace`) or pinned signed artifacts, and inspect permissions and runtime state in **Plugins** (`/admin/plugins`).
- Always run `APP_ENV=production` with plugin/webhook SSRF hardening ([Security Hardening](../SECURITY_HARDENING.md)) and review **Plugin Logs** (`/admin/plugins/logs`) immediately after plugin installation or backend upgrades.

### Monitor Health, Tune Pools, and Drill Backups

- **Health & Metrics ([Observability](../OBSERVABILITY.md)):** Route orchestrator readiness/liveness probes appropriately (`GET /health` for fast liveness; `GET /health/detailed` selectively so transient dependency blips do not trigger crash loops), and scrape Prometheus `/metrics` (ideally on `METRICS_LISTEN_ADDR` instead of the public ingress).
- **Database & Valkey Tuning ([0.12.0 Baseline](../performance/BASELINE_0_12.md)):** Watch `go_sql_db_*` pool wait/open metrics. Tune `DB_MAX_OPEN_CONNS` (default `50`), `DB_MAX_IDLE_CONNS` (default `25`), and `GOATFLOW_VALKEY_POOL_SIZE` (default `64`) alongside your database tier's max connections before scaling out backend replicas.
- **Graceful Shutdown & Rolling Upgrades:** Set `DRAIN_TIMEOUT` shorter than your orchestrator's `terminationGracePeriodSeconds` so in-flight HTTP requests finish cleanly without dropped 502s.
- **OpenTelemetry Tracing:** Set `OTEL_EXPORTER_OTLP_ENDPOINT` with disciplined sampling (`OTEL_TRACES_SAMPLER=parentbased_traceidratio` and `OTEL_TRACES_SAMPLER_ARG=0.1`) to correlate slow requests across SQL, Valkey, outbound HTTP, runner jobs, and logs without flooding trace storage.
- **Backups & Disaster Recovery ([Security Hardening](../SECURITY_HARDENING.md)):** Back up the SQL database, `STORAGE_PATH` (if `STORAGE_TYPE=fs`), `config/config.yaml`, `config/Config.yaml`, and secrets (`JWT_SECRET`, `GOATFLOW_SECURE_KEY`), and run scheduled restore drills into an isolated staging environment—including an upgrade/migration dry run before touching production.

---

## Related Documentation

- [Administrator Guide](README.md) — Admin dashboard cards and configuration entry points
- [OIDC Integration Guide](OIDC_INTEGRATION.md) — Configuring OpenID Connect identity providers
- [Security Hardening Guide](../SECURITY_HARDENING.md) — TLS, secrets, headers, rate limits, and backup procedures
- [Observability Guide](../OBSERVABILITY.md) — Health endpoints, Prometheus metrics, OTel tracing, circuit breakers, and logs
- [High Availability Guide](../HIGH_AVAILABILITY.md) — Multi-replica backend, runner, database, and Valkey architecture
- [Troubleshooting Guide](../TROUBLESHOOTING.md) — Diagnosing common setup and runtime issues
