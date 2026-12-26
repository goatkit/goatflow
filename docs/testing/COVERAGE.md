# Test Coverage Measurement and Release Targets

Machine-readable schedule: [coverage-targets.json](coverage-targets.json)

GoatFlow measures **combined unit + integration Go statement coverage** in CI and ratchets the minimum passing threshold by **+5.0 percentage points per release** from the `0.13.0` baseline (`45.0%` floor) to **85.0% by `1.0.0-rc`**.

## Measured 0.13.0 Baseline

Recorded on `2026-12-14` (`e5ea2675`) via `make test-coverage` inside the containerized toolbox against `mariadb-test`, `valkey-test`, and `backend-test`:

| Suite | Statement Coverage | Covered / Total Statements | Packages |
|---|---:|---:|---:|
| Unit Tests (`templates` + non-DB + DB) | `43.35%` | `30,665 / 70,737` | 122 |
| Integration Tests (`-tags=integration`, `-coverpkg=./internal/...`) | `8.18%` | `5,038 / 61,589` | 77 |
| **Combined (Unit + Integration)** | **`46.22%`** | **`32,698 / 70,737`** | **122** |

`integration` adds `+2.87` percentage points (`+2,033` uniquely covered statements) over unit tests alone.

## Per-Release Coverage Schedule

Updated by changing `"active_release"` in [coverage-targets.json](coverage-targets.json) at the start of each release cycle:

| Release | Minimum Coverage | Step | Theme |
|---|---:|---:|---|
| `0.13.0` | **45.0%** | Baseline | Documentation and quality (ratchet below `46.22%` measured baseline) |
| `0.14.0` | **50.0%** | +5.0 pp | Calendar & Appointments plugin |
| `0.15.0` | **55.0%** | +5.0 pp | Process engine (core) |
| `0.16.0` | **60.0%** | +5.0 pp | Activity dialogs |
| `0.17.0` | **65.0%** | +5.0 pp | Transitions, actions and pipelines |
| `0.18.0` | **70.0%** | +5.0 pp | Process SLAs and templates |
| `0.19.0` | **75.0%** | +5.0 pp | Process designer plugin, basic |
| `0.20.0` | **73.0%** | re-baselined | Process designer plugin, visual (CI-measured 73.18%) |
| `1.0.0-rc` | **85.0%** | +5.0 pp | Release candidate goal reached |

## Running Locally

All Go execution runs inside the containerized toolbox:

```sh
# 1. Measure unit + integration coverage and write generated/coverage.out
make test-coverage

# 2. Enforce the active milestone floor and write Markdown/JSON reports
make test-coverage-check

# Optional: inspect HTML coverage report in generated/coverage.html
make test-coverage-html
```

Override the milestone or floor for ad-hoc checks:

```sh
python3 scripts/coverage/check_coverage.py \
  --profile generated/coverage.out \
  --unit-profile generated/coverage-unit.out \
  --integration-profile generated/coverage-integration.out \
  --release 0.14.0
```

## Suite Scope & Exclusions

[`scripts/run_coverage.sh`](../../scripts/run_coverage.sh) merges four phases using atomic counters:

1. **Templates** (`./internal/platform/template/...`)
2. **Non-DB unit packages** (`-p $(nproc)`)
3. **DB unit packages** (`-p 1` against `mariadb-test` with `runner-test` paused)
4. **Integration packages** (`-tags=integration -p 1 -coverpkg=./internal/...`):
   - `internal/*` integration packages (`repository`, `services/acl`, `services/ticketattributerelations`, `service/genericinterface`, `service/ticket_number`, `ticketnumber`, `email/inbound/filters`)
   - Database/handler integration tests in `internal/api`
   - End-to-end HTTP integration tests in `./tests/integration/...`

Three external-container test suites require Docker-in-Docker (`testcontainers-go` spawning OpenLDAP, Keycloak, or external search engines) and are run via dedicated targets rather than the main CI coverage job:

- `make test-ldap-integration`
- `make test-oidc-integration`
- `make test-search-integration`

## Priority Gaps to Close First

Top 0% / lowest-coverage packages measured in the `0.13.0` baseline:

1. `internal/platform/services/database` (`0 / 383` statements)
2. `cmd/route-version` (`0 / 296`), `cmd/route-lint` (`0 / 188`), `cmd/route-test` (`0 / 185`)
3. `cmd/goatflow-babelfish` (`0 / 281`), `cmd/xlat-extract` (`0 / 149`), `cmd/add-ticket-translations` (`0 / 126`)
4. `pkg/plugin/grpcutil` (`0 / 239`)
5. `internal/platform/schema` (`0 / 209`), `internal/services/ticket` (`0 / 183`), `internal/platform/components/lambda` (`0 / 175`), `internal/repository/memory` (`0 / 166`), `internal/platform/services/registry` (`0 / 141`)
