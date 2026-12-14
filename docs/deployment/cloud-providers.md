# Cloud Provider Deployment Guide

This guide covers deploying GoatFlow on managed cloud platforms (AWS, GCP, Azure) with the Helm chart (`charts/goatflow/`) as well as single-VM cloud deployments (`deploy/docker-compose.yml`).

For chart fundamentals and local/self-hosted container installs, start with [Kubernetes Deployment](kubernetes.md), [Docker Deployment](docker.md), and the [Helm Chart Reference](../../charts/goatflow/README.md).

---

## Shared Cloud Architecture

In any multi-node cloud cluster, deploy GoatFlow's stateless web pods in front of managed database and cache services while keeping the background runner strictly single-instance:

```text
Internet HTTPS
   │
   ▼
Cloud Load Balancer / Ingress (TLS termination, X-Forwarded-For / X-Forwarded-Proto)
   │
   ▼
GoatFlow Backend Deployment (replicaCount >= 2, port 8080, GET /health)
   ├── Managed MariaDB / MySQL or PostgreSQL (database.external.enabled=true)
   ├── Managed Valkey / Redis (valkey.enabled=false, externalValkey.enabled=true)
   └── Shared RWX File Storage (required only if config.storage.type=fs)

GoatFlow Runner Deployment (replicaCount = 1, goats -mode runner)
   └── Connects to the same DB, Valkey, SMTP relay, and GOATFLOW_SECURE_KEY
```

### Non-Negotiable Production Rules

1. **Runner stays at `replicaCount: 1`:** Runner tasks (`mail_queue`, webhook dispatch, ticket notifications, session cleanup) take no distributed lock. The Helm chart rejects `runner.replicaCount > 1`.
2. **External Secrets (`secrets.create: false`):** Use pre-created Kubernetes Secrets synced from your cloud secret manager rather than auto-generating Helm secrets, especially under Argo CD / Flux GitOps:
   - `secrets.existingSecret` keys: `app-secret-key` (`JWT_SECRET`, 32+ chars), `secure-key` (`GOATFLOW_SECURE_KEY`, exact 64 hex chars shared by backend and runner), optional `admin-password`, and `smtp-password`.
   - `database.external.existingSecret` keys: `mysql-user` + `mysql-password` (for `database.type: mysql`) or `postgres-user` + `postgres-password` (for `database.type: postgresql`).
   - `externalValkey.existingSecret` key: `valkey-password` (`externalValkey.existingSecretPasswordKey`, default `valkey-password`).
   - Back up `secure-key` securely; changing or losing it makes stored webhook secrets, plugin secure settings, and IdP client secrets unreadable.
3. **Storage mode vs. multi-replica pods:**
   - `config.storage.type: db` (default) requires no shared cluster filesystem across backend replicas.
   - `config.storage.type: fs` with `backend.replicaCount > 1` **requires** a `ReadWriteMany` (`RWX`) StorageClass (AWS EFS, GCP Filestore, Azure Files, NFS/CephFS) via `config.storage.persistence.accessModes: [ReadWriteMany]`. Block volumes (`ReadWriteOnce`) fail multi-node attachment.
4. **Database connection pool budget:** Default `DB_MAX_OPEN_CONNS` is `50` per process. Ensure `(backend.maxReplicas + 1) * DB_MAX_OPEN_CONNS` stays safely below your managed database's `max_connections` limit (plus headroom for maintenance/migrations).
5. **Trusted proxies & TLS cookies:** GoatFlow enforces `Secure` session cookies under `APP_ENV=production`. Terminate TLS at the cloud LB/Ingress, set `config.baseUrl` to the public `https://...` origin, and configure `config.trustedProxies` (`GOATFLOW_TRUSTED_PROXIES`) to your VPC / load-balancer CIDR.
6. **Graceful termination:** Keep `backend.terminationGracePeriodSeconds` and `runner.terminationGracePeriodSeconds` at least `DRAIN_TIMEOUT` + `40s` (chart default `45s` matches default `5s` drain + up to `30s` plugin shutdown).

### Sizing Reference

| Tier | Agents | Backend Replicas / HPA | Backend Requests / Limits | Managed DB Baseline | 1000-VU Reference |
|---|---|---|---|---|---|
| **Small** | `< 50` | `2` fixed | `250m` / `256Mi` req, `1` / `1Gi` lim | 2 vCPU, 4 GiB RAM | — |
| **Medium** | `50–200` | `3–6` HPA | `500m` / `512Mi` req, `2` / `2Gi` lim | 4 vCPU, 8–16 GiB RAM | See [High Availability](../HIGH_AVAILABILITY.md#resource-sizing) |
| **Large** | `200+` | `5–10` HPA | `1000m` / `1Gi` req, `4` / `4Gi` lim | 8+ vCPU, 32 GiB RAM | Verified at 1000 VUs in [0.12 Baseline](../performance/BASELINE_0_12.md) |

---

## 1. Amazon Web Services (AWS — EKS)

### Recommended AWS Service Mapping

- **Compute:** Amazon EKS with **AWS Load Balancer Controller** (ALB + ACM certificate)
- **Database:** Amazon RDS for MariaDB 11 or PostgreSQL 16 (Multi-AZ in private subnets)
- **Cache:** Amazon ElastiCache for Valkey (Redis OSS-compatible cluster in private subnets)
- **Attachments (only if `storage.type: fs`):** Amazon EFS via EFS CSI driver (`efs-sc` StorageClass, `ReadWriteMany`)
- **Secrets:** AWS Secrets Manager synced to Kubernetes Secrets (`goatflow-app`, `goatflow-db`, `goatflow-valkey`) via External Secrets Operator or CSI driver
- **Email:** Amazon SES (SMTP credentials in `smtp-password`)

### Example `values-aws.yaml`

```yaml
backend:
  replicaCount: 3
  autoscaling:
    enabled: true
    minReplicas: 3
    maxReplicas: 6
  resources:
    requests:
      cpu: "500m"
      memory: "512Mi"
    limits:
      cpu: "2"
      memory: "2Gi"
  terminationGracePeriodSeconds: 45
  extraEnv:
    - name: DB_MAX_OPEN_CONNS
      value: "40"

runner:
  replicaCount: 1
  terminationGracePeriodSeconds: 45
  extraEnv:
    - name: DB_MAX_OPEN_CONNS
      value: "15"

database:
  type: postgresql
  external:
    enabled: true
    host: "goatflow-prod.xxxxxx.eu-west-2.rds.amazonaws.com"
    port: "5432"
    database: "goatflow"
    existingSecret: "goatflow-db" # keys: postgres-user, postgres-password

valkey:
  enabled: false

externalValkey:
  enabled: true
  host: "goatflow-valkey.xxxxxx.euw2.cache.amazonaws.com"
  port: 6379
  existingSecret: "goatflow-valkey" # omit if transit/auth password is unused
  existingSecretPasswordKey: valkey-password

secrets:
  create: false
  existingSecret: "goatflow-app" # keys: app-secret-key, secure-key, admin-password, smtp-password

ingress:
  enabled: true
  className: alb
  annotations:
    alb.ingress.kubernetes.io/scheme: internet-facing
    alb.ingress.kubernetes.io/target-type: ip
    alb.ingress.kubernetes.io/listen-ports: '[{"HTTPS":443}]'
    alb.ingress.kubernetes.io/certificate-arn: arn:aws:acm:eu-west-2:123456789012:certificate/xxxxxxxx
    alb.ingress.kubernetes.io/healthcheck-path: /health
  hosts:
    - host: helpdesk.example.com
      paths:
        - path: /
          pathType: Prefix

config:
  baseUrl: "https://helpdesk.example.com"
  trustedProxies:
    - "10.0.0.0/8" # VPC CIDR for ALB target group health/client forwarding
  storage:
    type: fs # use "db" to omit EFS completely
    persistence:
      enabled: true
      storageClass: efs-sc
      size: 50Gi
      accessModes:
        - ReadWriteMany
  email:
    enabled: true
    from: "support@example.com"
    fromName: "Example Support"
    smtp:
      host: "email-smtp.eu-west-2.amazonaws.com"
      port: 587
      username: "<SES_SMTP_USERNAME>"
      existingSecret: "goatflow-app"
      existingSecretKey: smtp-password
      startTLS: true
      authType: plain

metrics:
  enabled: true
  port: 9090

extraResources:
  - apiVersion: policy/v1
    kind: PodDisruptionBudget
    metadata:
      name: "{{ .Release.Name }}-backend-pdb"
    spec:
      minAvailable: 1
      selector:
        matchLabels:
          app.kubernetes.io/name: goatflow
          app.kubernetes.io/component: backend
```

Install or upgrade cleanly:

```bash
helm upgrade --install goatflow oci://ghcr.io/goatkit/charts/goatflow \
  --version 0.10.0 \
  --namespace goatflow --create-namespace \
  -f values-aws.yaml
```

> **Note on RDS TLS:** For RDS PostgreSQL requiring TLS verification, add `DB_PGSQL_SSLMODE=require` to `backend.extraEnv` and `runner.extraEnv` (plus `verify-full` with your RDS CA bundle mounted if strict hostname verification is mandated).

---

## 2. Google Cloud Platform (GCP — GKE)

### Recommended GCP Service Mapping

- **Compute:** GKE Standard or Autopilot with GKE Ingress / Gateway API + Google-managed SSL certificate
- **Database:** Cloud SQL for PostgreSQL 16 or MySQL 8/MariaDB via Private Services Access (Private IP)
- **Cache:** Memorystore for Valkey / Redis in the same VPC
- **Attachments (only if `storage.type: fs`):** Cloud Filestore CSI (`standard-rwx` StorageClass)
- **Secrets:** GCP Secret Manager synced into Kubernetes Secrets via External Secrets Operator

### Example `values-gcp.yaml`

```yaml
backend:
  replicaCount: 3
  autoscaling:
    enabled: true
    minReplicas: 3
    maxReplicas: 6
  extraEnv:
    - name: DB_PGSQL_SSLMODE
      value: "require"

runner:
  replicaCount: 1
  extraEnv:
    - name: DB_PGSQL_SSLMODE
      value: "require"

database:
  type: postgresql
  external:
    enabled: true
    host: "10.24.0.10" # Cloud SQL Private IP
    port: "5432"
    database: "goatflow"
    existingSecret: "goatflow-db"

valkey:
  enabled: false

externalValkey:
  enabled: true
  host: "10.24.1.15" # Memorystore Private IP
  port: 6379
  existingSecret: "goatflow-valkey"
  existingSecretPasswordKey: valkey-password

secrets:
  create: false
  existingSecret: "goatflow-app"

ingress:
  enabled: true
  className: gce
  annotations:
    networking.gke.io/managed-certificates: "goatflow-managed-cert"
    kubernetes.io/ingress.allow-http: "false"
  hosts:
    - host: helpdesk.example.com
      paths:
        - path: /
          pathType: Prefix

config:
  baseUrl: "https://helpdesk.example.com"
  trustedProxies:
    - "130.211.0.0/22"
    - "35.191.0.0/16" # GKE L7 HTTP(S) load balancer health/proxy ranges
  storage:
    type: db
    persistence:
      enabled: true
      storageClass: standard-rwx
      accessModes:
        - ReadWriteMany
  email:
    enabled: true
    from: "support@example.com"
    smtp:
      host: "smtp-relay.gmail.com"
      port: 587
      username: "relay@example.com"
      existingSecret: "goatflow-app"
      existingSecretKey: smtp-password
      startTLS: true
      authType: plain

metrics:
  enabled: true
  port: 9090
```

> **GKE Health Check note:** Because GCE Ingress expects `200 OK` on `/` by default unless a `BackendConfig` points health checks to `/health`, either create a `BackendConfig` with `requestPath: /health` or deploy NGINX Ingress (`className: nginx`) with cert-manager so Kubernetes pod readiness directly uses `probes.readiness.path: /health`.

---

## 3. Microsoft Azure (AKS)

### Recommended Azure Service Mapping

- **Compute:** AKS across Availability Zones with Application Gateway Ingress Controller (`azure-application-gateway`) or NGINX Ingress + cert-manager
- **Database:** Azure Database for PostgreSQL / MySQL Flexible Server (Private VNet Integration)
- **Cache:** Azure Managed Redis / Valkey (Enterprise or Standard with Private Endpoint)
- **Attachments (only if `storage.type: fs`):** Azure Files CSI (`azurefile-csi` StorageClass, `ReadWriteMany`)
- **Secrets:** Azure Key Vault via Secrets Store CSI Driver or External Secrets Operator

### Example `values-azure.yaml`

```yaml
backend:
  replicaCount: 3
  autoscaling:
    enabled: true
    minReplicas: 3
    maxReplicas: 6

runner:
  replicaCount: 1

database:
  type: mysql
  external:
    enabled: true
    host: "goatflow-db.mysql.database.azure.com"
    port: "3306"
    database: "goatflow"
    existingSecret: "goatflow-db" # keys: mysql-user, mysql-password

valkey:
  enabled: false

externalValkey:
  enabled: true
  host: "goatflow-cache.redis.cache.windows.net"
  port: 6380
  existingSecret: "goatflow-valkey"
  existingSecretPasswordKey: valkey-password

secrets:
  create: false
  existingSecret: "goatflow-app"

ingress:
  enabled: true
  className: nginx
  annotations:
    cert-manager.io/cluster-issuer: "letsencrypt-prod"
    nginx.ingress.kubernetes.io/ssl-redirect: "true"
  hosts:
    - host: helpdesk.example.com
      paths:
        - path: /
          pathType: Prefix
  tls:
    - secretName: goatflow-tls
      hosts:
        - helpdesk.example.com

config:
  baseUrl: "https://helpdesk.example.com"
  trustedProxies:
    - "10.240.0.0/16" # AKS node/ingress subnet CIDR
  storage:
    type: fs
    persistence:
      enabled: true
      storageClass: azurefile-csi
      size: 50Gi
      accessModes:
        - ReadWriteMany
  email:
    enabled: true
    from: "support@example.com"
    smtp:
      host: "smtp.office365.com"
      port: 587
      username: "helpdesk@example.com"
      existingSecret: "goatflow-app"
      existingSecretKey: smtp-password
      startTLS: true
      authType: login

metrics:
  enabled: true
  port: 9090
```

---

## 4. Single-VM Cloud Deployments (Hetzner, DigitalOcean, Linode, AWS/GCP/Azure VMs)

For smaller deployments (`< 50–100` agents) that do not require Kubernetes multi-node HA:

1. Provision a hardened Linux VM (`4+ GiB` RAM, `2+` vCPU, `20+ GiB` NVMe/SSD volume; see [Docker Deployment](docker.md)).
2. Restrict host firewall rules so **only** ports `80/tcp`, `443/tcp`, `443/udp` (Caddy HTTPS/HTTP3) and SSH (restricted by VPN/allowlist) are reachable publicly. Never publish MariaDB (`3306`), Valkey (`6379`), or Prometheus (`9090`) to the internet.
3. Deploy `deploy/docker-compose.yml` with pinned release tags (`GOATFLOW_TAG=0.10.0`), `JWT_SECRET`, `GOATFLOW_SECURE_KEY`, `BASE_URL=https://<DOMAIN>`, and `GOATFLOW_TRUSTED_PROXIES` matching Caddy's bridge subnet.
4. Schedule automated off-host database dumps (plus `/data/storage/var/article` snapshots if `STORAGE_TYPE=fs`) to S3/GCS/B2 object storage as described in [Security Hardening — Backups](../SECURITY_HARDENING.md#5-backups-restore-verification-and-audit-readiness).

---

## Post-Deployment Verification Checklist

Run these checks immediately after every new cloud install or major upgrade:

1. **Pod health:** Confirm `backend` replicas are `Ready` (`GET /health` -> `200`) and exactly `1` `runner` pod is running.
2. **Initial login & break-glass hygiene:** Sign in as `root@localhost` using your vault password, create named admin accounts, and rotate/disable `root@localhost` ([Administrator Best Practices](../admin-guide/BEST_PRACTICES.md)).
3. **Config verification:** Open `GET /admin/debug/config-sources` and verify `BASE_URL`, `APP_ENV=production`, `DB_*`, `GOATFLOW_VALKEY_HOST`, and `GOATFLOW_TRUSTED_PROXIES`.
4. **Email & runner loop:** Trigger a forgotten-password email from `/forgot-password` (verifies `BASE_URL`) and confirm `/admin/email-queue` drains promptly via the runner.
5. **Metrics & shutdown safety:** Confirm Prometheus scrapes `<fullname>-metrics:9090/metrics` cleanly and keep `terminationGracePeriodSeconds` at least `DRAIN_TIMEOUT` + `40s`.
6. **Restore drill:** Restore a database + `secure-key` backup into a staging namespace before putting production traffic live.

---

## Related Documentation

- [Kubernetes Deployment Guide](kubernetes.md) & [Helm Chart README](../../charts/goatflow/README.md)
- [Docker Deployment Guide](docker.md)
- [High Availability Guide](../HIGH_AVAILABILITY.md)
- [Security Hardening Guide](../SECURITY_HARDENING.md)
- [Observability Guide](../OBSERVABILITY.md)
- [Troubleshooting Guide](../TROUBLESHOOTING.md)
