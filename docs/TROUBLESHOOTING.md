# GoatFlow Troubleshooting Guide

> **Container-first workflow:** Always run operational and build commands through the Makefile (`make up`, `make toolbox-exec`, `make logs`) or `./scripts/compose.sh` rather than raw `docker`/`podman`/`go` commands on the host.

This guide diagnoses common startup, authentication, database, email, runner, webhook, plugin, and container issues in GoatFlow.

---

## Quick Triage Checklist

Before diving into logs or container restarts, run these quick checks:

1. **Liveness & readiness:** `GET /health` (fast process check) and `GET /health/detailed` (database, Valkey, storage, and subsystem checks).
2. **Effective configuration:** Sign in as an admin and inspect `GET /admin/debug/config-sources` to confirm whether a value came from `default.yaml`, `config.yaml`, `GOATFLOW_*`, or an environment variable.
3. **Prometheus metrics:** Inspect `/metrics` (or `METRICS_LISTEN_ADDR` if separated from the public listener) for DB pool waits, rate-limit drops, email polling, and open circuit breakers.
4. **Logs & environment:**
   ```bash
   make debug-env
   make logs
   ./scripts/compose.sh ps
   ```

---

## 1. Startup and Configuration Errors

### Production Server Refuses to Start (`JWT_SECRET` or Placeholder Secrets)

- **Symptom:** With `APP_ENV=production`, the backend exits immediately with an error such as:
  - `JWT_SECRET is not set (or set GOATFLOW_AUTH_JWT_SECRET / auth.jwt.secret)`
  - `JWT_SECRET must be at least 32 characters long`
  - `JWT_SECRET is a published placeholder value; set a random secret of at least 32 characters`
  - Placeholder rejection for database password, `SESSION_SECRET`, or `ZINC_PASSWORD`.
- **Cause:** `internal/platform/config/validator.go` enforces production secret hygiene when `APP_ENV=production`.
- **Solution:**
  1. Generate a 32+ character secret (for example `openssl rand -hex 32`) and set `JWT_SECRET`.
  2. Replace any default/example password values for the database, `SESSION_SECRET`, and `ZINC_PASSWORD`.
  3. Re-run `make restart` or redeploy the updated Secret.

### Invalid `GOATFLOW_SECURE_KEY` Format

- **Symptom:** HTTP `500` when saving webhook secrets, webhook headers, or plugin/IdP secrets, with logs showing `GOATFLOW_SECURE_KEY must be 32 bytes (64 hex chars)` or `secure config key: invalid GOATFLOW_SECURE_KEY`.
- **Cause:** `GOATFLOW_SECURE_KEY` was set to a base64 string, passphrase, or truncated key instead of 64 hexadecimal characters.
- **Solution:** Generate an exact 32-byte hex key with `openssl rand -hex 32` (64 hex characters) and apply it identically to **both** the backend and runner containers. Never change an active key without re-saving encrypted secrets afterwards.

### `DRAIN_TIMEOUT` Warning Logged at Startup

- **Symptom:** Startup log warns `invalid DRAIN_TIMEOUT "<val>": want a positive Go duration such as 5s or 1m; using the default 5s`.
- **Cause:** `DRAIN_TIMEOUT` was given a bare integer (such as `30`), `0s`, or a negative duration.
- **Solution:** Set `DRAIN_TIMEOUT` to a positive Go duration string such as `15s` or `1m`. If you raise `DRAIN_TIMEOUT`, keep your orchestrator's stop grace period at least `DRAIN_TIMEOUT` + 40 seconds so plugins finish shutting down cleanly ([Observability](OBSERVABILITY.md#graceful-shutdown)).

### Startup Aborts on `LDAP_*` Configuration

- **Symptom:** Backend exits during startup when `LDAP_ENABLED=true`.
- **Cause:** Invalid or incomplete `LDAP_*` environment variables (missing bind DN, base DN, host, or malformed filter).
- **Solution:** Verify all required `LDAP_*` settings against [LDAP.md](LDAP.md) and confirm network reachability from the backend container to the directory server.

### Port Already in Use (`8080`, `3306`, `5432`, `6379`)

- **Symptom:** Container startup fails binding a host port.
- **Solution:** Identify the process holding the port (`ss -tulpn` or `lsof -i :8080`) and stop the conflicting service or adjust port mappings in your `.env` / Compose override.

---

## 2. Authentication, Sessions, SSO, and Rate Limiting

### `root@localhost` Disabled on Fresh Install

- **Symptom:** Login as `root@localhost` fails on a newly provisioned database.
- **Cause:** New installations seed `root@localhost` disabled with a random password unless `GOATFLOW_ADMIN_PASSWORD` is provided before the first boot.
- **Solution:**
  - If the database has not booted yet (or in a fresh dev environment), set `GOATFLOW_ADMIN_PASSWORD` before starting the backend. Note that `GOATFLOW_ADMIN_PASSWORD` is applied **once only** (recorded as `admin.bootstrap.applied` in `sysconfig_modified`) and ignored on subsequent boots.
  - On an already initialized database, update the password or promote an existing agent via the `admin` group directly in SQL/CLI tools and then disable/rotate `root@localhost`.

### Users Logged Out After Every Restart

- **Symptom:** Valid sessions and JWTs fail immediately after a container restart.
- **Cause:** In non-production (`APP_ENV` unset or `development`), omitting `JWT_SECRET` causes GoatFlow to generate an ephemeral in-memory signing key per process start.
- **Solution:** Set a persistent `JWT_SECRET` (32+ chars) in `.env` or your secret store.

### Login Redirect Loops Behind a Reverse Proxy

- **Symptom:** Submitting `/login` or `/customer/login` succeeds (`200`/`302`) and immediately redirects back to the login page.
- **Cause:**
  1. `APP_ENV=production` (or `GOATFLOW_AUTH_SESSION_SECURE=true`) marks session cookies `Secure`, so browsers drop cookies over plain HTTP or when the TLS-terminating proxy omits `X-Forwarded-Proto: https`.
  2. `GOATFLOW_TRUSTED_PROXIES` does not trust your reverse proxy IP/CIDR, or the reverse proxy strips `Cookie` / `Set-Cookie` headers.
- **Solution:**
  1. Serve production traffic strictly over HTTPS and ensure your proxy forwards `X-Forwarded-Proto: https` and `X-Forwarded-Host`.
  2. Set `GOATFLOW_TRUSTED_PROXIES` to the exact reverse-proxy IP/CIDR range ([Security Hardening](SECURITY_HARDENING.md#31-base_url-and-goatflow_trusted_proxies)).

### API Token Returns `401` / `403` on Admin Endpoints

- **Symptom:** An API token under `/settings/tokens` works on `/api/v1/tickets` but receives `403 Forbidden` on admin routes (such as `/api/v1/webhooks`).
- **Cause:** Calling admin routes with an API token requires **both** conditions simultaneously: the token owner is currently in the `admin` group, *and* the token has `*`, `admin:*`, or empty scopes.
- **Solution:** Verify the owner's membership under **Admin -> Groups** (`admin`) and recreate the token with appropriate scopes under `/settings/tokens`.

### OIDC or Passkey (WebAuthn) Sign-In Fails

- **OIDC mismatch:** Check the IdP redirect URI matches `<BASE_URL>/auth/oidc/callback` (see [OIDC Integration](admin-guide/OIDC_INTEGRATION.md)), and confirm `GOATFLOW_SECURE_KEY` is set so stored client secrets decrypt after restart.
- **Passkey origin/RP mismatch:** Behind multiple hostnames or proxies, set `GOATFLOW_WEBAUTHN_RP_ID` to your base domain and `GOATFLOW_WEBAUTHN_ORIGINS` to the exact comma-separated HTTPS origin(s) ([Configuration](configuration.md#passkeys-webauthn)).

### `429 Too Many Requests` Under Normal Usage or Load

- **Symptom:** Legitimate bursts from CI integrations, reverse proxies, or test suites receive HTTP `429`.
- **Cause:** Rate limiting is active (`RATE_LIMIT_ENABLED=true`, default `RATE_LIMIT_REQUESTS_PER_MINUTE=300` per principal/IP), or `GOATFLOW_TRUSTED_PROXIES` is unset behind a single shared NAT/ingress proxy causing all users to share one client IP bucket.
- **Solution:**
  1. Monitor `goatflow_api_rate_limit_exceeded_total` in `/metrics`.
  2. Set `GOATFLOW_TRUSTED_PROXIES` so `c.ClientIP()` reflects real downstream clients instead of the ingress node.
  3. Tune `RATE_LIMIT_REQUESTS_PER_MINUTE` if legitimate traffic warrants a higher ceiling ([Security Hardening](SECURITY_HARDENING.md#43-multi-layer-rate-limiting)).

---

## 3. Database and Valkey Cache

### `FATAL: database "..." does not exist` or Driver Mismatch

- **Cause:** `.env` mismatch between `DB_DRIVER` and `DB_MYSQL_*` / `DB_PGSQL_*` variables (note PostgreSQL requires `DB_DRIVER=postgres` verbatim, whereas MariaDB/MySQL uses `mariadb` or `mysql`).
- **Solution:**
  ```bash
  # Inspect active DB settings
  grep -E '^(DB_|DATABASE_URL)' .env

  # Repair local dev DB mismatches or reinitialize cleanly
  ./scripts/fix-database.sh
  ```
  Wait for database readiness (`./scripts/compose.sh ps`) and verify connectivity with `GET /health/detailed`.

### Database Connection Pool Exhaustion

- **Symptom:** Requests stall and eventually time out; Prometheus shows rising `go_sql_db_wait_count_total` and `go_sql_db_wait_duration_seconds_total` while `go_sql_db_in_use` equals `DB_MAX_OPEN_CONNS` (default `50`).
- **Solution:**
  1. Inspect slow queries and open transactions on MariaDB/PostgreSQL.
  2. Tune `DB_MAX_OPEN_CONNS`, `DB_MAX_IDLE_CONNS` (default `25`), `DB_CONN_MAX_LIFETIME` (`15m`), and `DB_CONN_MAX_IDLE_TIME` (`5m`) within your database server's total connection budget (remember to count both backend replicas and runner processes).

### Valkey Connection or Pool Saturation

- **Symptom:** Increased session/dashboard latency or `valkey` unhealthy in `/health/detailed`.
- **Solution:** Verify `valkey.host` (`GOATFLOW_VALKEY_HOST`), port, and password match your Valkey/Redis instance; monitor connection counts and tune `GOATFLOW_VALKEY_POOL_SIZE` (default `64`) and `GOATFLOW_VALKEY_MIN_IDLE_CONNS` (default `16`).

### Migration Failures or PostgreSQL Sequence Drift

- **Symptom:** Migrations fail on boot or inserts fail with duplicate primary key errors (`pq: duplicate key value violates unique constraint`) after manual imports or OTRS migration.
- **Solution:**
  1. Check `./scripts/compose.sh logs backend` around startup migration logs.
  2. For local dev resets, run `make clean && make up && make db-migrate`.
  3. For PostgreSQL `serial`/identity sequence mismatches after data loads, follow [PREVENTING_SEQUENCE_ISSUES.md](PREVENTING_SEQUENCE_ISSUES.md).

---

## 4. Email Delivery, Inbound Polling, and Background Runner

### Outgoing Email Stays Pending in `/admin/email-queue`

- **Symptom:** Ticket replies, notifications, or password-reset emails remain queued or accumulate delivery failures.
- **Causes & Fixes:**
  1. **Runner not running:** `goats -mode runner` drains `mail_queue`. Ensure the `runner` service (`./scripts/compose.sh ps`) or Helm `<fullname>-runner` Deployment is healthy and running.
  2. **SMTP credentials or TLS mismatch:** Verify `email.enabled`, `email.smtp.host`, `port`, `user`, `password`, and `auth_type` on **both** backend and runner environments.
  3. **Open SMTP circuit breaker:** Inspect `goatflow_circuit_breaker_open` in `/metrics` and retry affected messages in **Admin -> Email Queue** (`/admin/email-queue`) after restoring SMTP reachability.

### Password-Reset or Registration Emails Are Never Sent

- **Cause:** `BASE_URL` (Compose `APP_URL`, Helm `config.baseUrl`) is unset or is not an absolute `http://` / `https://` URL. GoatFlow intentionally refuses to use the unverified `Host` header to construct security links.
- **Solution:** Set `BASE_URL=https://helpdesk.example.com` identically on backend and runner, restart them, and verify `features.lost_password` / `features.registration`.

### Inbound Email Not Appearing as Tickets

- **Cause & Diagnosis:**
  1. Remember inbound POP3/IMAP polling runs in the **web server**, not the runner.
  2. Check `email.inbound.enabled` and verify mailbox accounts under `/admin/mail-accounts`.
  3. Check Prometheus counters `goatflow_scheduler_email_poll_runs_total` and `goatflow_scheduler_email_poll_accounts_total{status="failure"}` plus backend logs for auth, TLS, or circuit-breaker trips.

### Ticket Notification Rules Never Fire

- **Checklist:**
  1. Confirm the runner is active (rules under `/admin/notification-events` are evaluated every 10 seconds by the runner).
  2. Remember rules only apply to events occurring **after** the runner started (no retroactive triggers).
  3. Events require a matching `ticket_history` row (bulk mutations performed directly by Generic Agent jobs do not emit `ticket_history` rows).
  4. If importing legacy OTRS notification rules with unsupported filters (for example dynamic-field conditions), check runner logs—unsupported rules are skipped cleanly and logged.

---

## 5. Webhooks, Circuit Breakers, and External Dependencies

### `cannot decrypt webhook secret` / `cannot decrypt webhook header values`

- **Cause:** `GOATFLOW_SECURE_KEY` is unset (each process generates its own random key), differs between the web backend and runner, or was changed after saving the webhook.
- **Solution:** Set the exact same 64-hex-character `GOATFLOW_SECURE_KEY` on every backend and runner process, restart both, edit the affected webhook(s) under `/admin/webhooks` to re-enter the secret and header values, and click **Redeliver** ([WEBHOOKS.md](WEBHOOKS.md)).

### Outbound Webhooks or Webservices Blocked

- **Cause:** Production SSRF protection blocks outbound calls to loopback, link-local, metadata (`169.254.169.254`), and RFC1918 private networks by default.
- **Solution:** Target routable HTTPS endpoints in production and inspect delivery/execution traces under `/admin/webhooks` and `/admin/webservices/:id/history`.

### Circuit Breakers Fast-Failing (`goatflow_circuit_breaker_open == 1`)

- **Cause:** `5` consecutive failures (`CIRCUIT_BREAKER_FAILURE_THRESHOLD`) against mail, LDAP, IdP, search, or webhook dependencies open the circuit for `30s` (`CIRCUIT_BREAKER_COOLDOWN`) before allowing Half-Open probes (`2` consecutive successes close it).
- **Solution:**
  1. Fix the underlying upstream outage (network ACL, expired cert, overloaded SMTP/LDAP host).
  2. Inspect `goatflow_circuit_breaker_open`, `goatflow_circuit_breaker_trips_total`, and `goatflow_circuit_breaker_rejections_total` in `/metrics`.
  3. Adjust `CIRCUIT_BREAKER_FAILURE_THRESHOLD` / `CIRCUIT_BREAKER_COOLDOWN`, or set `CIRCUIT_BREAKER_ENABLED=false` only when temporarily isolating a flaky dependency ([Observability](OBSERVABILITY.md#circuit-breakers)).

---

## 6. Attachments, Storage, and Plugins

### Attachment Upload Fails or Returns `413` / Validation Error

- **Causes & Fixes:**
  1. Exceeds `storage.attachments.max_size` (default `10485760` = 10 MiB) or disallowed MIME type under `storage.attachments.allowed_types`.
  2. Reverse proxy body limit is smaller than GoatFlow's limit (raise nginx `client_max_body_size` / Ingress `proxy-body-size` to match).

### Filesystem Storage (`STORAGE_TYPE=fs`) Errors

- **Cause:** Missing persistent volume mount, wrong directory ownership (`appuser` UID 1000), or backend vs. runner not sharing the same `STORAGE_PATH` volume (`<STORAGE_PATH>/var/article`).
- **Solution:** Mount one shared RWX/persistent volume at `STORAGE_PATH` when running `STORAGE_TYPE=fs`, and follow [ARTICLE_STORAGE.md](ARTICLE_STORAGE.md) when migrating with `goatflow-storage`.

### Plugin Failures or Slow Shutdown Kills

- **Diagnosis:** Inspect **Admin -> Plugins** (`/admin/plugins`) and **Plugin Logs** (`/admin/plugins/logs`).
- **Container kills during rollout:** GoatFlow allows up to `max(DRAIN_TIMEOUT, 5s) + 30s` for HTTP drain and plugin shutdown; set container/Pod `terminationGracePeriodSeconds` to at least `DRAIN_TIMEOUT` + `40s`.

---

## 7. Local Development, Containers, and Tests

### `docker-compose: No such file or directory`

- **Solution:** Run `make debug-env` to see which container/compose runtime (`docker compose`, `podman compose`, etc.) was detected, and use `make` targets or `./scripts/compose.sh <args>` instead of calling `docker-compose` directly.

### Container Build/Permission/Disk Errors

- **Docker socket permissions:** Add your user to the `docker` group (`sudo usermod -aG docker "$USER"`) and re-login.
- **Podman (rootless + SELinux):** Keep `:Z` volume mount flags on bind mounts and check [PODMAN.md](PODMAN.md).
- **Disk exhaustion:** Reclaim unused images/build cache with `docker system df` and `docker system prune` (add `--volumes` only if you want to wipe disposable volumes).

### Missing Go Tooling or Stale Frontend CSS

- **Raw host `go` commands:** Do not run `go` directly on the host (`./scripts/tools/check-container-go.sh` flags this). Always wrap via:
  ```bash
  make toolbox-exec ARGS="go mod download"
  make toolbox-exec ARGS="go test ./internal/..."
  ```
- **Stale Tailwind CSS / JS bundle:** Run `make css-build` (or `make css-watch` during UI development).

### Test Suite / Playwright E2E Failures

- **Unit & coverage tests:** Run sequentially (never run `lint-platform`, `gosec`, and `test-unit` concurrently—they share `toolbox-build`):
  ```bash
  make test-unit
  make test-coverage
  ```
- **E2E stack out of date after code/template changes:** Always rebuild the test stack before Playwright runs:
  ```bash
  make test-stack-up
  make test-e2e-playwright-go
  ```

---

## 8. Useful Diagnostic Commands

```bash
# Container and runtime detection
make debug-env
./scripts/compose.sh ps

# Interactive shell / database CLI via compose wrapper
./scripts/compose.sh exec backend sh
./scripts/compose.sh exec mariadb mysql -u "$$DB_MYSQL_USER" -p"$$DB_MYSQL_PASSWORD" "$$DB_MYSQL_NAME"
./scripts/compose.sh exec postgres psql -U "$$DB_PGSQL_USER" -d "$$DB_PGSQL_NAME"

# Verify Valkey responsiveness
./scripts/compose.sh exec valkey valkey-cli ping
```

For production incident deep dives, set `LOG_FORMAT=json` (`LOG_LEVEL=debug` temporarily if reproducing a specific issue) and enable OpenTelemetry (`OTEL_EXPORTER_OTLP_ENDPOINT`) so structured log `trace_id` values correlate directly with HTTP, SQL, Valkey, outbound HTTP, and runner spans ([Observability](OBSERVABILITY.md)).

---

## Related Documentation

- [Administrator Guide](admin-guide/README.md) & [Administrator Best Practices](admin-guide/BEST_PRACTICES.md)
- [Configuration Reference](configuration.md)
- [Observability Guide](OBSERVABILITY.md)
- [Security Hardening Guide](SECURITY_HARDENING.md)
- [High Availability Guide](HIGH_AVAILABILITY.md)
- [Webhooks Guide](WEBHOOKS.md) & [LDAP Guide](LDAP.md)
- [Article Storage](ARTICLE_STORAGE.md) & [Preventing Sequence Issues](PREVENTING_SEQUENCE_ISSUES.md)
