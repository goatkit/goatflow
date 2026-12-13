# GoatFlow 0.12.0 Load-Test Baseline (1000 Concurrent Users)

Machine-readable artifact: [baseline-1000vu.json](baseline-1000vu.json)  
Commit: `7387fc33` (recorded `2026-12-13T21:33:02Z`)

## Test Environment

- **Hardware**: 24 vCPU Linux host, 59 GiB RAM
- **Topology**: single `backend-test` container (`goatflow`), single `mariadb-test` container (MariaDB 11), single `valkey-test` container (Valkey 8)
- **Tracing / Rate Limiting**: OpenTelemetry in default noop mode (`OTEL_EXPORTER_OTLP_ENDPOINT` unset); `RATE_LIMIT_ENABLED=false` during load capture so the shared load-test principal (`root@localhost`) can sustain 1000+ concurrent VUs
- **Workload (`tests/load/k6/goatflow_baseline.js`)**:
  - Stages: `20s` ramp up (0 -> 250 -> 1000 VUs), `40s` hold at 1000 VUs, `10s` ramp down, `1s` think sleep per VU iteration
  - Mix: weighted public pages (`/health`, `/login`, `/customer/login`) and authenticated v1 agent read/search/dashboard/write endpoints against a database seeded with 20+ tickets (2,077 additional tickets created during the run)

## Reproduction

```bash
make load-test-baseline
```

The `load-test-baseline` target starts the test stack with `TEST_RATE_LIMIT_ENABLED=false`, runs k6 (`tests/load/k6/goatflow_baseline.js`), and summarizes per-endpoint latency with `scripts/perf/summarize_k6_baseline.py`.

## Overall Summary

| Peak VUs | Total Requests | Throughput | Error Rate | Avg | p50 | p90 | p95 | p99 | Max |
|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| 1000 | 52,911 | 747.01 req/s | 0.00% | 1.20 ms | 0.81 ms | 2.52 ms | 4.03 ms | 5.59 ms | 19.38 ms |

## Per-Endpoint Latency Baseline (Sorted by p95)

| Endpoint | Method & Route | Requests | Errors | Error Rate | Avg ms | p50 ms | p90 ms | p95 ms | p99 ms | Max ms |
|---|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| `tickets_search` | `GET /api/v1/search/tickets` | 6,286 | 0 | 0.00% | 3.64 | 3.63 | 5.49 | 5.79 | 6.90 | 13.17 |
| `dashboard_stats` | `GET /api/v1/statistics/dashboard` | 5,343 | 0 | 0.00% | 1.82 | 1.78 | 2.56 | 2.79 | 3.65 | 19.38 |
| `ticket_create` | `POST /api/v1/tickets` | 2,077 | 0 | 0.00% | 1.34 | 1.23 | 1.74 | 2.13 | 3.00 | 12.70 |
| `tickets_list` | `GET /api/v1/tickets` | 10,484 | 0 | 0.00% | 0.95 | 0.90 | 1.25 | 1.38 | 1.65 | 11.35 |
| `login_page` | `GET /login` | 2,665 | 0 | 0.00% | 0.83 | 0.76 | 1.06 | 1.21 | 1.61 | 9.11 |
| `ticket_detail` | `GET /api/v1/tickets/:id` | 9,536 | 0 | 0.00% | 0.75 | 0.69 | 1.00 | 1.13 | 1.47 | 9.25 |
| `ticket_articles` | `GET /api/v1/tickets/:id/articles` | 5,196 | 0 | 0.00% | 0.71 | 0.66 | 0.95 | 1.09 | 1.36 | 7.54 |
| `customer_login_page` | `GET /customer/login` | 2,649 | 0 | 0.00% | 0.72 | 0.66 | 0.94 | 1.08 | 1.45 | 6.47 |
| `queues_list` | `GET /api/v1/queues` | 4,336 | 0 | 0.00% | 0.62 | 0.57 | 0.83 | 0.97 | 1.36 | 10.95 |
| `health` | `GET /health` | 4,336 | 0 | 0.00% | 0.14 | 0.12 | 0.18 | 0.21 | 0.41 | 9.95 |

## Observed Bottlenecks for Tuning

1. **Ticket search (`GET /api/v1/search/tickets`, p95 5.79 ms)**: slowest endpoint by ~2x over dashboard stats and ~4.2x over ticket list, executing multi-table `LOWER(...) LIKE '%...%'` scans across `ticket`, `article_data_mime`, `customer_user`, and `customer_company`. Latency climbs as ticket/article rows grow (`POST /api/v1/tickets` inserted ~2,077 rows during the 70s run).
2. **Dashboard statistics (`GET /api/v1/statistics/dashboard`, p95 2.79 ms, max 19.38 ms)**: runs repeated aggregate queries across state, queue, and priority counts plus recent tickets on every request without short-TTL Valkey caching.
3. **Auth/session middleware & lookup hot path**: every authenticated API call (`~82%` of total requests) validates sessions, resolves queue permissions, and runs per-request SQL queries; `sql.DB` and Valkey pool defaults (`PoolSize: 10` in `config/default.yaml`) limit burst concurrency on larger datasets.
4. **Database index coverage on read/list paths**: `GET /api/v1/tickets` and `GET /api/v1/tickets/:id/articles` benefit directly from composite indexes covering `ticket (queue_id, create_time)`, `ticket (customer_user_id, create_time)`, and `article (ticket_id, create_time)`.
