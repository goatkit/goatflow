# GoatFlow Security Hardening Guide

This guide describes how to deploy, configure, and operate GoatFlow securely in
production. It complements:

- [SECURITY.md](SECURITY.md) — built-in security controls and CI verification
- [SECRETS_MANAGEMENT.md](SECRETS_MANAGEMENT.md) — secret generation and rotation workflows
- [security/OWASP_TOP_10_REVIEW.md](security/OWASP_TOP_10_REVIEW.md) — 0.12.0 OWASP Top 10 audit findings and remediations
- [HIGH_AVAILABILITY.md](HIGH_AVAILABILITY.md) — multi-replica topology and scaling constraints

## Pre-Production Hardening Checklist

| Area | Control | Target State |
|---|---|---|
| Environment | `APP_ENV`, `GIN_MODE` | `APP_ENV=production`, `GIN_MODE=release` |
| Images | Container tags & signatures | Pinned release tags verified with `cosign` and `gh attestation verify` |
| Secrets | `JWT_SECRET`, `GOATFLOW_SECURE_KEY`, DB/Valkey passwords | Unique random values injected via Secret store; zero default placeholders |
| Transport | Inbound TLS & `BASE_URL` | TLS 1.2+ terminated at reverse proxy; `BASE_URL=https://...`; HSTS enabled |
| Proxy Trust | `GOATFLOW_TRUSTED_PROXIES` | Restricted strictly to reverse proxy IPs/CIDRs (or unset if direct) |
| Outbound TLS | SMTP & LDAP verification | `email.smtp.skip_verify: false`, `LDAP_USE_TLS=true` / `LDAP_USE_SSL=true`, `LDAP_SKIP_TLS_VERIFY=false` |
| SSRF Guard | `GOATFLOW_WEBHOOK_ALLOW_PRIVATE_TARGETS` | Unset (private/loopback/link-local/metadata addresses blocked) |
| Plugins | Signatures & hot reload | `GOATFLOW_REQUIRE_SIGNATURES=1` (default); `GOATFLOW_PLUGIN_HOT_RELOAD=false` |
| Network | DB, Valkey, `METRICS_PORT`, sidecars | Internal/cluster-only network; never exposed publicly |
| Backups | DB, `STORAGE_PATH`, `GOATFLOW_SECURE_KEY` | Automated encrypted backups, separated encryption key, tested restores |

---

## 1. Deployment Hardening

### 1.1 Production Mode and Pinned Artifacts

Always set production runtime variables on all application services (`backend` / `app`,
`customer-fe`, and `runner`):

- `APP_ENV=production`: enables `Secure` flags on authentication cookies, switches
  Gin into release mode, and enforces startup validation that refuses to boot if
  `JWT_SECRET` is missing, shorter than 32 characters, or uses a placeholder value,
  or if database / `SESSION_SECRET` / `ZINC_PASSWORD` use example defaults.
  (Note: the runner `-mode runner` does not run the HTTP startup validator, so
  ensure the same secret validation is applied before deployment.)
- `GIN_MODE=release`: disables verbose debug route banners and Gin debug logs.
- `LOG_FORMAT=json` and `LOG_LEVEL=warn` (or `info`): emits structured JSON logs
  suitable for centralized ingestion (see [OBSERVABILITY.md](OBSERVABILITY.md)).

Pin explicit release versions instead of mutable tags such as `:latest` or `:dev`:

- Docker Compose (`deploy/.env.example`): set `GOATFLOW_TAG=0.12.0` (the matching tag
  for both `ghcr.io/goatkit/goatflow` and `ghcr.io/goatkit/goatflow-runner`).
- Helm (`charts/goatflow/values.yaml`): leave defaults matched to chart `appVersion` or
  pin both `backend.image.tag` and `runner.image.tag`.

Verify container image signatures and SLSA v1.0 provenance before deploying or mirroring
into an internal registry:

```bash
cosign verify ghcr.io/goatkit/goatflow:<version> \
  --certificate-identity=https://github.com/goatkit/goatflow/.github/workflows/build.yml@refs/tags/v<version> \
  --certificate-oidc-issuer=https://token.actions.githubusercontent.com

gh attestation verify oci://ghcr.io/goatkit/goatflow:<version> --repo goatkit/goatflow
gh attestation verify oci://ghcr.io/goatkit/charts/goatflow:<version> --repo goatkit/goatflow
gh attestation verify goatflow-airgap-container-bundle-<version>.tar.gz --repo goatkit/goatflow
```

### 1.2 Container and OS Isolation

GoatFlow's `goats` binary refuses to start as `root` (UID 0). Shipped containers run
non-root:

- `goatflow`, `customer-fe`, `runner`: UID `1000` (`appuser`)
- MariaDB: UID `999`; PostgreSQL: UID `70`; Valkey: UID `999` (Compose) / `1000` (Helm subchart)
- Caddy (`deploy/docker-compose.yml`): rebuilt unprivileged at UID `1000` with
  `cap_net_bind_service`

The Helm chart (`charts/goatflow/templates/backend/deployment.yaml`) already runs pods
with `runAsNonRoot: true`, `readOnlyRootFilesystem: true`,
`allowPrivilegeEscalation: false`, and `capabilities.drop: [ALL]`, mounting writable
volumes only at `/tmp`, `/app/tmp`, and `config.storage.path`.

When running Docker Compose in production, apply an override (`compose.override.yml`)
with equivalent container hardening:

```yaml
services:
  app:
    read_only: true
    cap_drop:
      - ALL
    security_opt:
      - no-new-privileges:true
    tmpfs:
      - /tmp:noexec,nosuid,nodev,size=128m
      - /app/tmp:noexec,nosuid,nodev,size=64m

  customer-fe:
    read_only: true
    cap_drop:
      - ALL
    security_opt:
      - no-new-privileges:true
    tmpfs:
      - /tmp:noexec,nosuid,nodev,size=128m
      - /app/tmp:noexec,nosuid,nodev,size=64m

  runner:
    read_only: true
    cap_drop:
      - ALL
    security_opt:
      - no-new-privileges:true
    tmpfs:
      - /tmp:noexec,nosuid,nodev,size=128m
      - /app/tmp:noexec,nosuid,nodev,size=64m
```

If using `STORAGE_TYPE=fs` or plugins in Compose with `read_only: true`, mount a
persistent volume at `STORAGE_PATH` (`/app/storage` by default). On SELinux hosts,
add `:Z` to bind mounts.

### 1.3 Network Segmentation

- **Publish only the reverse proxy**: expose ports `80` and `443` only on Caddy,
  nginx, Traefik, or your Kubernetes Ingress controller. Never publish backend port
  `8080`, MariaDB (`3306`), PostgreSQL (`5432`), or Valkey (`6379`) to the internet.
- **Protect the standalone metrics listener**: when `METRICS_ENABLED=true`, GoatFlow
  serves unauthenticated Prometheus metrics on `:9090` (`METRICS_PORT`, all
  interfaces). Keep it on an internal network/VLAN and restrict access with firewall
  rules or a Kubernetes `NetworkPolicy`. On the main HTTP port (`8080`), `/metrics`
  and `/health/detailed` require an admin session.
- **Isolate auxiliary sidecars**: keep optional PDF rendering (`BROWSERLESS_TOKEN` /
  Browserless), Tika, and search backends (Zinc / Elasticsearch) on backend-only
  internal networks.
- **Separate the customer portal (Docker Compose / dual-deployment)**: `deploy/docker-compose.yml`
  runs a dedicated `customer-fe` service with `CUSTOMER_FE_ONLY=true`. That mode restricts
  the HTTP router to an explicit allowlist of customer, portal-auth, and `/health` paths,
  disables the background scheduler, and rejects agent/admin/metrics routes with `404`.
- **Kubernetes `NetworkPolicy`**: deny ingress to database, Valkey, and metrics pods
  except from GoatFlow `backend`, `runner`, and Prometheus namespaces/labels, and
  restrict egress from `backend` and `runner` to DNS, DB, Valkey, SMTP/IMAP, IdP,
  and approved webhook destinations.

### 1.4 Plugin and SSRF Hardening

- **Require plugin signatures**: `GOATFLOW_REQUIRE_SIGNATURES` defaults to required
  (`1`). Keep it enabled in production so every gRPC binary and WASM module (at upload,
  install, and startup) must carry a valid ed25519 signature from the built-in GoatKit
  key or an explicit key configured in `GOATFLOW_TRUSTED_KEYS` (comma-separated hex) or
  `GOATFLOW_TRUSTED_KEYS_FILE`. Never set `GOATFLOW_REQUIRE_SIGNATURES=0` in production.
- **Disable plugin hot-reload in production**: plugin hot-reload is enabled by default
  for development convenience. Set `GOATFLOW_PLUGIN_HOT_RELOAD=false` so runtime pods
  do not watch the filesystem or reload plugin binaries dynamically.
- **Verify OS sandbox enforcement**: check **Admin -> Plugins -> Limits** after
  deploying to confirm kernel Landlock, seccomp network blocking, and cgroup resource
  caps are active for gRPC plugins (see [PLUGIN_PLATFORM.md](PLUGIN_PLATFORM.md#os-level-process-isolation-grpc)).
- **Keep private-network SSRF protection enabled**: leave
  `GOATFLOW_WEBHOOK_ALLOW_PRIVATE_TARGETS` unset in production. By default GoatFlow
  rejects loopback, RFC 1918/4193 private, link-local, and cloud metadata (`169.254.169.254`)
  destinations on outbound webhooks, OIDC discovery/JWKS URLs, SAML metadata URLs,
  GenericInterface REST/SOAP transports, and Web Push endpoints (including after DNS
  resolution and redirects). If an internal on-premises integration requires private IP
  reachability, set `GOATFLOW_WEBHOOK_ALLOW_PRIVATE_TARGETS=true` only in an environment
  with strict egress firewall / `NetworkPolicy` controls blocking link-local metadata IPs.

### 1.5 Authentication and Admin Surface Hygiene

- **Rotate the bootstrap admin password immediately**: `GOATFLOW_ADMIN_PASSWORD` is
  applied once on first boot while `root@localhost` is still factory-disabled. Change
  the password in GoatFlow immediately after first login (and remove the bootstrap env
  var/key afterward), or create individual named admin accounts and disable `root@localhost`.
- **Enforce strong passwords and 2FA**: configure `/admin/password-policy`
  (`PreferencesGroups###Password`) and require every agent—especially members of the
  `admin` group—to enroll TOTP or a Passkey (WebAuthn). If users reach GoatFlow across
  multiple hostnames or behind proxies, set `GOATFLOW_WEBAUTHN_RP_ID` and
  `GOATFLOW_WEBAUTHN_ORIGINS`.
- **Keep self-registration off unless needed**: `features.registration` defaults to
  `false`. Enable it only when public self-service customer signup is an explicit
  requirement.
- **Keep test/demo switches disabled**: ensure `GOATFLOW_APP_DEMO_MODE=false` (never
  `true` in production), ensure `AUTH_PROVIDERS` / `Config.yaml` `Auth::Providers` does
  not include `static`, and do not set `GOATFLOW_STATIC_USERS`.
- **Minimize `admin` group membership**: membership in the `admin` group grants access
  to Admin SQL (`/admin/sql`, read-only transaction), schema discovery (`/admin/dynamic`),
  identity providers, webhooks, and plugin installation. Assign routine agents to
  queue/role groups instead.

---

## 2. Secrets Management

### 2.1 Production Secrets Inventory

Never store production secrets in `config/config.yaml`, `config/default.yaml`, Helm
`values.yaml` committed to Git, or container images. Supply all secrets via environment
variables backed by a secret manager (for generation and scanning commands, see
[SECRETS_MANAGEMENT.md](SECRETS_MANAGEMENT.md)).

| Env Variable | Helm Reference | Format / Requirement | Used By | Impact if Weak / Leaked |
|---|---|---|---|---|
| `JWT_SECRET` | `secrets.appSecretKey` (key `app-secret-key`) | >= 32 random chars (`openssl rand -hex 32`) | `backend`, `customer-fe`, `runner` | Forging arbitrary agent/customer/admin JWTs and sessions |
| `GOATFLOW_SECURE_KEY` | `secrets.secureKey` (key `secure-key`) | Exact 64 hex chars (32-byte AES-256 key, `openssl rand -hex 32`) | `backend`, `customer-fe`, `runner` | Decrypting stored webhook signing secrets, custom webhook headers, and plugin secure settings; empty generates an ephemeral key |
| `DB_MYSQL_PASSWORD` / `DB_PGSQL_PASSWORD` | `database.*.existingSecret` | Strong random password | `backend`, `customer-fe`, `runner` | Full ticket, user, PII, and audit database compromise |
| `DB_ROOT_PASSWORD` | `database.mysql.existingSecret` (`mysql-root-password`) | Strong random password | MariaDB container | Full DBMS administration; never share with app user |
| `GOATFLOW_VALKEY_PASSWORD` / `VALKEY_PASSWORD` | `valkey.auth.*` or `externalValkey.existingSecret` | Long random password | `backend`, `customer-fe`, `runner`, Valkey | Session/cache poisoning or cache inspection |
| `GOATFLOW_EMAIL_SMTP_PASSWORD` | `config.email.smtp.existingSecret` | Credential / app password | `backend`, `runner` | Unauthorized outbound email using your domain |
| `LDAP_BIND_PASSWORD` | `config.ldap.existingSecret` | Read-only service account password | `backend`, `customer-fe` | Directory enumeration; use a dedicated least-privilege bind account |
| `ZINC_PASSWORD` / `ELASTICSEARCH_PASSWORD` | `backend.extraEnv` / Secret | Strong random password | `backend`, search backend | Ticket search index disclosure |
| `BROWSERLESS_TOKEN` | `backend.extraEnv` / Secret | Long random bearer token | `backend` (PDF plugin renderer) | Unauthenticated remote headless Chromium usage |
| `GOATFLOW_ADMIN_PASSWORD` | `secrets.adminPassword` | Strong initial password (first boot only) | `backend` | Initial admin takeover before setup completes |

### 2.2 Secret Storage and Least Privilege

- **Docker / Podman hosts**: store `.env` outside any web-served path with `chmod 600 .env`
  owned by root or the service user. Never commit `.env` (`.githooks/pre-commit` enforces
  `gitleaks`).
- **Database least privilege**: grant the application database user (`DB_MYSQL_USER` /
  `DB_PGSQL_USER`) privileges only on the GoatFlow database schema. Do not configure
  GoatFlow to connect as `root` or PostgreSQL `postgres`.
- **Kubernetes / GitOps**: set `secrets.create=false` and reference externally provisioned
  Secrets (`secrets.existingSecret`, `database.mysql.existingSecret` or
  `database.postgresql.existingSecret` or `database.external.existingSecret`,
  `externalValkey.existingSecret`, `config.email.smtp.existingSecret`,
  `config.ldap.existingSecret`) managed by External Secrets Operator, Vault, Sealed
  Secrets, or SOPS. Helm-generated random values (`secrets.create=true`) cannot be read
  back consistently by `helm template` or Argo CD.
- **Valkey authentication**: in Helm, `valkey.auth.enabled` defaults to `false`. Enable it
  (defining the `default` ACL user as documented in [charts/goatflow/README.md](../charts/goatflow/README.md#valkey-redis-compatible-cache))
  or use `externalValkey` with authentication when Valkey runs on a shared network.

### 2.3 Secret Rotation and Caveats

- **`JWT_SECRET`**: rotating this secret immediately invalidates all issued JWTs and active
  user sessions. Plan rotation during a maintenance window or brief rollout where all
  replicas and `customer-fe` receive the new value together.
- **Database, Valkey, SMTP, and LDAP credentials**: create the new credential alongside
  the old one (dual-credential cutover where supported by the service), roll the pods/containers
  with the updated secret, then revoke the old credential.
- **`GOATFLOW_SECURE_KEY`**: **do not rotate casually.** GoatFlow uses this single 256-bit
  key to encrypt stored webhook signing secrets, webhook custom headers, and plugin secure
  settings at rest in the database. Changing it renders existing encrypted values unreadable
  (and breaks signed webhooks / runner delivery) until each secret is re-entered in the UI
  or re-encrypted cleanly. Every replica of `backend`, `customer-fe`, and `runner` must
  always hold the identical value.

---

## 3. TLS & Reverse Proxy Configuration

GoatFlow listens on plain HTTP (`APP_PORT`, default `8080`). Always terminate TLS 1.2+
(prefer TLS 1.3) at a reverse proxy or Kubernetes Ingress in front of GoatFlow.

### 3.1 `BASE_URL` and `GOATFLOW_TRUSTED_PROXIES`

1. Set `BASE_URL=https://tickets.example.com` (your canonical public `https://` URL).
   Password-reset and customer registration emails build absolute links solely from
   `BASE_URL`, never from the inbound `Host` header.
2. Configure `GOATFLOW_TRUSTED_PROXIES` explicitly to the IP addresses or CIDRs of your
   reverse proxy (comma-separated, e.g., `172.16.0.0/12` for a local Docker bridge or
   your ingress controller subnet in Kubernetes; in Helm use `config.trustedProxies`).
   - When `GOATFLOW_TRUSTED_PROXIES` is **unset**, Gin ignores `X-Forwarded-For` and
     `X-Real-IP` so untrusted clients cannot spoof IP addresses used for rate limiting,
     login backoff, or audit logs.
   - Never set `GOATFLOW_TRUSTED_PROXIES=0.0.0.0/0` on an internet-facing node; only
     list networks controlled exclusively by your trusted proxy tier.
3. Ensure your proxy overwrites (rather than appends to client-supplied) `X-Forwarded-Proto`,
   `X-Forwarded-Host`, and `X-Forwarded-For`, which WebAuthn origin checks and rate
   limiters rely on.

### 3.2 Hardened Proxy Examples

#### Caddy (`deploy/docker-compose.yml`)

`deploy/docker-compose.yml` configures Caddy with automatic ACME HTTPS. Add HSTS (once
HTTPS is verified working) and restrict external access to `/swagger/` if public API docs
are not desired:

```caddyfile
tickets.example.com {
    tls admin@example.com

    # Optional: block public access to Swagger UI
    @swagger path /swagger/*
    respond @swagger 404

    @customer {
        path /customer/*
        path /auth/customer
        path /api/auth/customer/*
    }
    handle @customer {
        reverse_proxy customer-fe:8080
    }

    handle {
        reverse_proxy app:8080
    }

    encode gzip
    header {
        Strict-Transport-Security "max-age=31536000; includeSubDomains"
        X-Content-Type-Options nosniff
        X-Frame-Options DENY
        Referrer-Policy strict-origin-when-cross-origin
        -Server
    }
}
```

#### nginx

```nginx
server {
    listen 443 ssl http2;
    server_name tickets.example.com;

    ssl_certificate     /etc/letsencrypt/live/tickets.example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/tickets.example.com/privkey.pem;
    ssl_protocols       TLSv1.2 TLSv1.3;
    ssl_prefer_server_ciphers off;

    # Match GoatFlow storage.attachments.max_size (default 10 MiB) plus multipart overhead
    client_max_body_size 12m;

    # Enable only after verifying HTTPS on all subdomains if using includeSubDomains
    add_header Strict-Transport-Security "max-age=31536000; includeSubDomains" always;
    server_tokens off;

    # Optional: restrict Swagger UI if public API documentation is not required
    location ^~ /swagger/ {
        return 404;
    }

    # Avoid logging query-string tokens if any legacy links arrive
    set $sanitized_uri $request_uri;

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
        proxy_set_header Host              $host;
        proxy_set_header X-Real-IP         $remote_addr;
        proxy_set_header X-Forwarded-For   $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header X-Forwarded-Host  $host;
        proxy_set_header Upgrade           $http_upgrade;
        proxy_set_header Connection        $http_connection;
        proxy_read_timeout 60s;
    }
}
```

> **Access logging note:** Password-reset, confirmation, and SSE URLs should not expose
> persistent credentials, and GoatFlow uses short-lived HTTP-only cookies or `Authorization`
> headers for normal calls. Regardless, configure your proxy/SIEM to redact `?token=` query
> strings and `Authorization` / `Cookie` headers from access logs.

#### Kubernetes Ingress (`nginx` IngressClass)

```yaml
ingress:
  enabled: true
  className: nginx
  annotations:
    nginx.ingress.kubernetes.io/ssl-redirect: "true"
    nginx.ingress.kubernetes.io/force-ssl-redirect: "true"
    nginx.ingress.kubernetes.io/proxy-body-size: "12m"
    nginx.ingress.kubernetes.io/configuration-snippet: |
      more_set_headers "Strict-Transport-Security: max-age=31536000; includeSubDomains";
    cert-manager.io/cluster-issuer: "letsencrypt-prod"
  hosts:
    - host: tickets.example.com
      paths:
        - path: /
          pathType: Prefix
  tls:
    - secretName: goatflow-tls
      hosts:
        - tickets.example.com
```

### 3.3 Outbound and Internal TLS

- **Outbound SMTP**: keep `GOATFLOW_EMAIL_SMTP_TLS=true` (`email.smtp.tls: true`, STARTTLS
  on port 587) and `email.smtp.skip_verify: false` (default in 0.12.0; Helm
  `config.email.smtp.skipVerify: false`). Never disable certificate verification in
  production.
- **LDAP / Active Directory**: enforce StartTLS (`LDAP_USE_TLS=true`) or LDAPS
  (`LDAP_USE_SSL=true`, port 636), keep `LDAP_SKIP_TLS_VERIFY=false`, and supply internal
  enterprise CA certificates via `LDAP_TLS_CA_FILE` (Helm `config.ldap.caCert`). See
  [LDAP.md](LDAP.md).
- **PostgreSQL**: `DB_PGSQL_SSLMODE` defaults to `disable`. Set
  `DB_PGSQL_SSLMODE=require` (or `verify-ca` / `verify-full` with mounted root CAs via
  PostgreSQL `PGSSLROOTCERT` env/DSN) when connecting over shared or cloud networks.
- **MariaDB / MySQL & Valkey**: GoatFlow's `DB_MYSQL_*` and `GOATFLOW_VALKEY_*`
  environment variables do not yet expose dedicated TLS certificate flags. For managed or
  multi-node deployments across untrusted networks, either pass MySQL TLS parameters via
  `DATABASE_URL` or run DB and Valkey connections over private VPC subnets, encrypted
  WireGuard/IPsec tunnels, or a service-mesh / mTLS sidecar.

---

## 4. HTTP Security Headers, Cookies, and Rate Limiting

### 4.1 Security Headers Applied by GoatFlow

`internal/platform/middleware/security_headers.go` sets the following headers on every
response:

| Header | Value Set by GoatFlow | Purpose |
|---|---|---|
| `Content-Security-Policy` | `default-src 'self'; script-src 'self' 'unsafe-inline' 'unsafe-eval'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob: *.giphy.com *.tenor.com media.tenor.com; media-src 'self' blob:; font-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'` | Restricts script/network origins and prevents clickjacking (`frame-ancestors 'none'`) |
| `X-Frame-Options` | `DENY` | Legacy framing block alongside `frame-ancestors 'none'` |
| `X-Content-Type-Options` | `nosniff` | Prevents MIME-type sniffing |
| `X-XSS-Protection` | `1; mode=block` | Legacy browser XSS auditor hint |
| `Referrer-Policy` | `strict-origin-when-cross-origin` | Limits cross-origin referrer leakage |
| `Permissions-Policy` | `interest-cohort=()` | Opts out of FLoC / Topics cohorts |

Notes for operators:

- `'unsafe-inline'` and `'unsafe-eval'` are required for HTMX and Alpine.js templates.
  XSS protection relies primarily on server-side `bluemonday` HTML sanitization and
  default template escaping.
- **Attachment downloads & previews** (`internal/api/admin_attachment_handler.go`): inline
  viewing (`?inline=1`) is allowed only for safe raster images and `application/pdf` with
  a strict sandbox header (`Content-Security-Policy: default-src 'none'; script-src 'none'; sandbox`)
  and `X-Content-Type-Options: nosniff`. HTML, SVG, scripts, and other active formats are
  forced to `Content-Disposition: attachment`.
- **Headers your proxy should manage**: GoatFlow intentionally leaves
  `Strict-Transport-Security` to the TLS-terminating proxy so plain-HTTP local dev works;
  enable HSTS on the proxy and strip the `Server` header.
- **CORS (`server.cors`)**: `config/default.yaml` includes local development origins
  (`http://localhost:3000`, `http://localhost:5173`). Override `server.cors.enabled: false`
  in `config/config.yaml` when the UI and API are served from the same origin, or restrict
  `server.cors.origins` strictly to trusted production origins.

### 4.2 Cookies

- **`Secure`**: forced `true` on all auth/session cookies whenever `APP_ENV=production`
  (or `GOATFLOW_AUTH_SESSION_SECURE=true`). HTTPS is mandatory in production—browsers
  will drop login cookies over plain HTTP when `APP_ENV=production`.
- **`HttpOnly` and `SameSite`**: session cookies (`goatflow_session`, access/refresh
  cookies) are `HttpOnly` and default to `auth.session.same_site: lax` (CSRF defense on
  state-changing requests). Cross-site SAML 2.0 POST callbacks temporarily use
  `SameSite=None; Secure` only where required by browser POST flows.

### 4.3 Multi-Layer Rate Limiting

GoatFlow enforces application-layer rate limits across both authentication and API routes
(see [SECURITY.md](SECURITY.md) for implementation details):

| Surface | Scope | Default Budget | Configuration / Notes |
|---|---|---|---|
| Password login & 2FA | Per IP + username | 5 failures / 300s -> 2s..60s exponential backoff | Built-in (`internal/platform/auth/login_ratelimit.go`); separate counter for 2FA & password re-checks |
| Self-service forms | Per IP / per recipient | 10 POSTs / hr / IP; 3 emails / hr / recipient | `/forgot-password`, `/customer/forgot-password`, reset, `/customer/register` |
| Token refresh | Per client IP | 30 req / min / IP | `POST /api/v1/auth/refresh` (requires accurate `GOATFLOW_TRUSTED_PROXIES` behind proxies) |
| JWT / session APIs | Per authenticated principal (`agent` vs `customer` isolated) | 300 req / min / user | `RATE_LIMIT_ENABLED=true`, `RATE_LIMIT_REQUESTS_PER_MINUTE=300`; Valkey-backed across replicas |
| Personal `gf_*` API tokens | Per token | Configured `user_api_tokens.rate_limit` / hour | Checked against token record |
| Public plugin UIs (`auth: none`) | Per client IP | 60 req / min / IP (or plugin `UISpec.RateLimit`) | Returns `429` when exceeded |

In production:

- Connect all backend and `customer-fe` replicas to a **shared Valkey instance** so the
  general API token bucket (`RATE_LIMIT_REQUESTS_PER_MINUTE`) is enforced globally across
  replicas rather than per pod.
- Monitor Prometheus counter `goatflow_api_rate_limit_exceeded_total` to tune
  `RATE_LIMIT_REQUESTS_PER_MINUTE` or detect abusive clients.
- Add edge rate limiting and connection/request timeouts at Caddy, nginx, WAF, or Ingress
  for anonymous HTML/static floods before requests hit the Go application.

---

## 5. Backups, Restore Verification, and Audit Readiness

### 5.1 What Must Be Backed Up

A complete, recoverable GoatFlow backup requires **four coordinated assets**:

1. **Primary database** (tickets, articles metadata/bodies, users, roles, audit log,
   sysconfig, `mail_queue`, encrypted webhook/plugin records, and DB-stored attachments
   when `STORAGE_TYPE=db`).
2. **Filesystem storage (`STORAGE_PATH`, default `/app/storage` or Helm `/data/storage`)**:
   - `<STORAGE_PATH>/plugins` (installed plugin binaries, manifests, and signatures)
   - `<STORAGE_PATH>/var/article` (all attachment blobs and `plain.txt` emails when
     `STORAGE_TYPE=fs`)
3. **`GOATFLOW_SECURE_KEY` and deployment secrets** (`.env` / KMS / Kubernetes Secret).
4. **Custom configuration files**: `config/config.yaml`, `config/Config.yaml` overrides,
   Helm `values.yaml`, and any custom `GOATFLOW_TRUSTED_KEYS_FILE`.

> **Critical rule:** Back up `GOATFLOW_SECURE_KEY` in an encrypted vault **separate from**
> your database dumps. Anyone with both a database backup and `GOATFLOW_SECURE_KEY` can
> decrypt stored webhook signing secrets and plugin credentials; conversely, restoring a
> database without the original `GOATFLOW_SECURE_KEY` makes those secrets unrecoverable.

### 5.2 Database & Filesystem Backup Procedures

#### MariaDB / MySQL

```bash
# Consistent point-in-time logical dump (Docker Compose example)
docker compose exec -T mariadb mariadb-dump \
  -u "${DB_USER}" -p"${DB_PASSWORD}" \
  --single-transaction --routines --triggers --quick \
  "${DB_NAME}" | gzip > "goatflow-db-$(date -u +%Y%m%dT%H%M%SZ).sql.gz"
```

#### PostgreSQL

```bash
# Custom-format dump suitable for pg_restore
PGPASSWORD="${DB_PASSWORD}" pg_dump \
  -h "${DB_HOST}" -U "${DB_USER}" -d "${DB_NAME}" \
  --format=custom --no-owner --no-acl \
  --file="goatflow-db-$(date -u +%Y%m%dT%H%M%SZ).dump"
```

For managed databases (RDS, Cloud SQL, Azure Database), enable automated daily snapshots
plus write-ahead/binlog point-in-time recovery (PITR) with encryption at rest enabled.

#### Filesystem Attachments & Plugins (`STORAGE_TYPE=fs`)

Because attachment writes on disk are not part of the SQL transaction (see
[ARTICLE_STORAGE.md](ARTICLE_STORAGE.md)), **capture the database snapshot first, then
sync `STORAGE_PATH`**, so any new attachment referenced in the dump already exists on disk.
Verify attachment completeness periodically using GoatFlow's built-in storage tool:

```bash
docker compose exec app ./goatflow-storage status
```

When switching or replicating storage with `goatflow-storage migrate -target FS`, run
`./goatflow-storage verify -target FS` to verify every attachment byte-for-byte before
retiring the source.

### 5.3 Restore Drills and Integrity Verification

Encrypt all off-host backups (GPG / age / cloud KMS) and follow 3-2-1 retention. Run a
quarterly restore test into an isolated staging environment and confirm:

1. Database and `STORAGE_PATH` restore cleanly without schema errors.
2. `GOATFLOW_SECURE_KEY` decrypts existing webhook signing secrets and plugin secure
   settings without startup or runner errors.
3. With `STORAGE_TYPE=fs`, `./goatflow-storage verify` (or spot-checking older/newer
   ticket attachments) confirms attachment reads succeed.
4. Agent sign-in (including 2FA / SSO), ticket creation, and runner health work normally.

### 5.4 Audit Logging and Off-Host Log Shipping

- **Database audit log (`gk_audit_event`)**: records authentication events, admin changes,
  refused admin requests, and (when "Record read access" is enabled) ticket/attachment
  reads (see [SECURITY.md](SECURITY.md#audit)). Default retention is 365 days; set it
  to `0` at **Admin -> Audit Log** to retain indefinitely inside the database.
- **External log shipping**: every audit event is also emitted to the application log with
  `"audit"` metadata. Because a database administrator could modify rows in
  `gk_audit_event`, always set `LOG_FORMAT=json` and ship container stdout logs off-host to
  an append-only SIEM or write-once object store for tamper-evident retention.

---

## 6. 1.0.0-rc Third-Party Security Audit Readiness

Before engaging an external assessor for the 1.0.0 release candidate security audit:

- [ ] **Architecture & security package ready**: provide [SECURITY.md](SECURITY.md),
  [security/OWASP_TOP_10_REVIEW.md](security/OWASP_TOP_10_REVIEW.md),
  [security/TOTP_THREAT_MODEL.md](security/TOTP_THREAT_MODEL.md), and this hardening guide.
- [ ] **Production-like test environment**: deploy a dedicated hardened staging instance
  matching Section 1-4 (HTTPS proxy, `APP_ENV=production`, `GOATFLOW_TRUSTED_PROXIES`,
  Valkey enabled, signed plugins, OIDC/SAML test IdP if used, representative data).
- [ ] **Scoped accounts**: provision test accounts for every trust boundary—unauthenticated,
  customer user, non-admin agent, `admin` agent, and API token scopes—without sharing real
  production PII or keys.
- [ ] **Out-of-band dependency & CI snapshot**: verify `make gosec`, `make govulncheck`,
  `make lint-platform`, `make scan-secrets`, and `TestRouteAuthorizationMatrix` pass cleanly
  on the release-candidate commit.
- [ ] **Escalation & disclosure path**: confirm vulnerability triage ownership and
  [SECURITY.md](../SECURITY.md) disclosure workflow before testing begins.
