# GoatFlow 0.12.0 Load-Test Baseline (1000 Concurrent Users)

Machine-readable artifact: [baseline-1000vu.json](baseline-1000vu.json)  
Commit: `3e55d54a+tuning` (recorded `2026-12-14T10:46:02Z`; pre-tuning baseline `7387fc33` recorded `2026-12-13T21:33:02Z`)

## Test Environment

- **Hardware**: 24 vCPU Linux host, 59 GiB RAM
- **Topology**: single `backend-test` container (`goatflow`), single `mariadb-test` container (MariaDB 11), single `valkey-test` container (Valkey 8)
- **Tracing / Rate Limiting**: OpenTelemetry in default noop mode (`OTEL_EXPORTER_OTLP_ENDPOINT` unset); `RATE_LIMIT_ENABLED=false` during load capture so the shared load-test principal (`root@localhost`) can sustain 1000+ concurrent VUs
- **Workload (`tests/load/k6/goatflow_baseline.js`)**:
  - Stages: `20s` ramp up (0 -> 250 -> 1000 VUs), `40s` hold at 1000 VUs, `10s` ramp down, `1s` think sleep per VU iteration
  - Mix: weighted public pages (`/health`, `/login`, `/customer/login`) and authenticated v1 agent read/search/dashboard/write endpoints against a freshly seeded 20-ticket database (`2,096` additional tickets created during the post-tuning run)

## Reproduction

```bash
make load-test-baseline
```

The `load-test-baseline` target starts the test stack with `TEST_RATE_LIMIT_ENABLED=false`, runs k6 (`tests/load/k6/goatflow_baseline.js`), and summarizes per-endpoint latency with `scripts/perf/summarize_k6_baseline.py`.

## Before vs After Tuning (1000 VUs)

Comparison between the pre-tuning baseline (`7387fc33`) and the post-tuning run (`3e55d54a+tuning`, both starting from 20 seeded tickets):

| Metric / Endpoint | Pre-Tuning (`7387fc33`) | Post-Tuning (`3e55d54a+tuning`) | Delta |
|---|---:|---:|---:|
| Total Requests | 52,911 | 52,920 | +0.0% |
| Throughput | 747.01 req/s | 747.02 req/s | +0.0% |
| Error Rate | 0.00% | 0.00% | 0.00 pp |
| Overall Avg | 1.20 ms | 1.11 ms | -7.5% |
| Overall p50 | 0.81 ms | 0.75 ms | -7.4% |
| Overall p90 | 2.52 ms | 2.42 ms | -4.0% |
| Overall p95 | 4.03 ms | 3.26 ms | -19.1% |
| Overall p99 | 5.59 ms | 5.16 ms | -7.7% |
| Overall Max | 19.38 ms | 18.81 ms | -2.9% |
| `dashboard_stats` p95 | 2.79 ms | 0.67 ms | -76.0% |
| `dashboard_stats` max | 19.38 ms | 2.77 ms | -85.7% |
| `ticket_create` p95 | 2.13 ms | 1.83 ms | -14.1% |
| `tickets_search` avg | 3.64 ms | 3.17 ms | -12.9% |
| `tickets_search` p95 | 5.79 ms | 5.47 ms | -5.5% |
| `tickets_list` p95 | 1.38 ms | 2.50 ms | +81.2% |
| `ticket_detail` p95 | 1.13 ms | 1.11 ms | -1.8% |
| `ticket_articles` p95 | 1.09 ms | 1.08 ms | -0.9% |
| `queues_list` p95 | 0.97 ms | 0.95 ms | -2.1% |
| `health` p95 | 0.21 ms | 0.20 ms | -4.8% |

## Overall Summary (Post-Tuning)

| Peak VUs | Total Requests | Throughput | Error Rate | Avg | p50 | p90 | p95 | p99 | Max |
|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| 1000 | 52,920 | 747.02 req/s | 0.00% | 1.11 ms | 0.75 ms | 2.42 ms | 3.26 ms | 5.16 ms | 18.81 ms |

## Per-Endpoint Latency Baseline (Post-Tuning, Sorted by p95)

| Endpoint | Method & Route | Requests | Errors | Error Rate | Avg ms | p50 ms | p90 ms | p95 ms | p99 ms | Max ms |
|---|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| `tickets_search` | `GET /api/v1/search/tickets` | 6,416 | 0 | 0.00% | 3.17 | 2.92 | 5.02 | 5.47 | 6.73 | 14.55 |
| `tickets_list` | `GET /api/v1/tickets` | 10,437 | 0 | 0.00% | 1.47 | 1.34 | 2.23 | 2.50 | 3.20 | 10.86 |
| `ticket_create` | `POST /api/v1/tickets` | 2,096 | 0 | 0.00% | 1.33 | 1.26 | 1.67 | 1.83 | 2.58 | 6.95 |
| `login_page` | `GET /login` | 2,669 | 0 | 0.00% | 0.84 | 0.78 | 1.08 | 1.22 | 1.58 | 11.88 |
| `ticket_detail` | `GET /api/v1/tickets/:id` | 9,472 | 0 | 0.00% | 0.73 | 0.68 | 0.98 | 1.11 | 1.50 | 5.46 |
| `customer_login_page` | `GET /customer/login` | 2,696 | 0 | 0.00% | 0.74 | 0.67 | 0.96 | 1.08 | 1.36 | 18.79 |
| `ticket_articles` | `GET /api/v1/tickets/:id/articles` | 5,290 | 0 | 0.00% | 0.70 | 0.65 | 0.94 | 1.08 | 1.42 | 4.05 |
| `queues_list` | `GET /api/v1/queues` | 4,292 | 0 | 0.00% | 0.61 | 0.56 | 0.83 | 0.95 | 1.26 | 6.34 |
| `dashboard_stats` | `GET /api/v1/statistics/dashboard` | 5,294 | 0 | 0.00% | 0.43 | 0.40 | 0.57 | 0.67 | 0.95 | 2.77 |
| `health` | `GET /health` | 4,255 | 0 | 0.00% | 0.13 | 0.12 | 0.18 | 0.20 | 0.30 | 18.81 |

## Phase 2 Tuning Applied

1. **Composite database indexes (`000036_performance_indexes`)**: Added dual-dialect MySQL/PostgreSQL migrations creating 8 composite indexes across `ticket` (`queue_id, create_time`, `queue_id, ticket_state_id`, `queue_id, ticket_priority_id`, `customer_user_id, create_time`), `article` (`ticket_id, create_time`), `group_user` (`user_id, permission_key, group_id`), `group_role` (`role_id, permission_value, permission_key, group_id`), and `queue` (`valid_id, group_id, name`).
2. **Database connection pool tuning & metrics**: Tuned `sql.DB` pool defaults to `50` max open connections, `25` max idle connections (clamped to max open), `15m` max connection lifetime, and `5m` max idle time (applied in both direct `openAndPing` connections and registry adapters), and registered Prometheus `go_sql_db_*` pool stats (`db_name="goatflow"`).
3. **Valkey pool & dashboard statistics cache**: Increased default Valkey pool settings (`pool_size: 64`, `min_idle_conns: 16` in `config/default.yaml`) and added a 10-second Valkey read-through cache in `GET /api/v1/statistics/dashboard` keyed by deterministic RBAC queue scope (`statsScope.cacheKey()`), reducing dashboard p95 by 76.0% (`2.79 ms` -> `0.67 ms`) and max latency by 85.7% (`19.38 ms` -> `2.77 ms`).
4. **Single-pass ticket search**: Consolidated `runTicketSearch` count + pagination into a single `COUNT(*) OVER() AS total_count` query (falling back to a separate `SELECT COUNT(*)` only when empty on `page > 1`), reducing average search latency by 12.9% (`3.64 ms` -> `3.17 ms`). Leading-wildcard `LOWER(...) LIKE '%...%'` SQL filters remain linear in ticket row count; Zinc/Elasticsearch full-text search remains the recommended path at larger dataset scales.
