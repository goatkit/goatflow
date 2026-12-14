# Performance Benchmarks and Load Testing

GoatFlow keeps two lightweight performance harnesses in-repo:

- Go microbenchmarks for hot-path packages and utilities.
- A k6 smoke load-test profile for deployed HTTP behavior.

Generated benchmark and load-test artifacts are written under `generated/`, which is intentionally ignored by git.

## Go Benchmarks

Run the curated baseline suite:

```sh
make bench
```

By default this runs existing benchmarks across routing, middleware, API shell setup, config, models and HTML sanitizing. The output is written to `generated/benchmarks/go-<timestamp>.txt`.

Useful knobs:

```sh
make bench BENCH_COUNT=5 BENCH_TIME=2s
make bench BENCH_OUT=generated/benchmarks/baseline.txt
make bench BENCH_REGEX='BenchmarkRouting|BenchmarkTemplateLoading'
make bench BENCH_PACKAGES='./internal/api ./internal/platform/routing'
```

Compare two captures with benchstat:

```sh
make bench BENCH_OUT=generated/benchmarks/base.txt
# make the change you want to measure
make bench BENCH_OUT=generated/benchmarks/candidate.txt
make bench-compare BASE=generated/benchmarks/base.txt CANDIDATE=generated/benchmarks/candidate.txt
```

When adding new benchmarks, keep them deterministic and fast enough for the default suite. Prefer benchmarks that exercise a stable boundary: routing setup, permission checks, serialization, parser logic, template rendering, cache access, or service helpers. Benchmarks requiring external services should stay opt-in.

## k6 Load Tests

Run the default smoke profile against the containerized test stack:

```sh
make load-test
```

The target starts the test stack, waits for `/health`, then runs `tests/load/k6/goatflow_smoke.js` with k6. The default profile exercises public, same-origin routes:

- `/health`
- `/manifest.json`
- `/sw.js`
- `/login`
- `/customer/login`

Useful knobs:

```sh
make load-test LOAD_TEST_VUS=25 LOAD_TEST_DURATION=3m
make load-test LOAD_TEST_BASE_URL=http://localhost:8080 LOAD_TEST_PREPARE_STACK=0
make load-test LOAD_TEST_SUMMARY=generated/load-tests/local.json
make load-test LOAD_TEST_ENDPOINTS='/health,/login,/customer/login'
```

For weighted endpoint profiles, pass JSON:

```sh
make load-test LOAD_TEST_ENDPOINTS='[{"name":"health","path":"/health","weight":5},{"name":"login","path":"/login","weight":2}]'
```

Default k6 thresholds are intentionally conservative for the smoke profile:

- HTTP failure rate below 1%.
- p95 request duration below 750 ms.
- p99 request duration below 1500 ms.

Override them with:

```sh
make load-test K6_MAX_ERROR_RATE=0.02 K6_P95_LIMIT=1000 K6_P99_LIMIT=2500
```

### 1000+ VU Authenticated Baseline Profile

Run the mixed public + authenticated v1 API profile (`tests/load/k6/goatflow_baseline.js`) and print a per-endpoint p95 table via `scripts/perf/summarize_k6_baseline.py`:

```sh
make load-test-baseline
```

Defaults: `LOAD_BASELINE_VUS=1000`, `LOAD_BASELINE_RAMP_UP=20s`, `LOAD_BASELINE_HOLD=40s`, `LOAD_BASELINE_RAMP_DOWN=10s`, and `TEST_RATE_LIMIT_ENABLED=false` on the test stack so the shared test account can drive 1000+ VUs without triggering per-user throttling. Useful overrides:

```sh
make load-test-baseline LOAD_BASELINE_VUS=1200 LOAD_BASELINE_HOLD=60s
make load-test-baseline LOAD_TEST_PREPARE_STACK=0 LOAD_TEST_SUMMARY=generated/load-tests/run.json
```

The recorded 0.12.0 baseline report and JSON artifact are checked in at [BASELINE_0_12.md](BASELINE_0_12.md) and [baseline-1000vu.json](baseline-1000vu.json).

### CI Performance Regression Check

Compare a k6 baseline run against [baseline-1000vu.json](baseline-1000vu.json) via `scripts/perf/check_perf_regression.py` or `make perf-regression-check`:

```sh
make perf-regression-check
```

Each endpoint and overall `p95` must stay within the budget formula `max(baseline_p95 * ratio, baseline_p95 + min_delta_ms)` and below the error-rate ceiling:

- Local strict defaults (`Makefile`): `PERF_MAX_P95_RATIO=1.5`, `PERF_MIN_P95_DELTA_MS=5.0` ms, `PERF_MAX_ERROR_RATE=0.01` (`1%`).
- Shared CI runner workflow ([`.github/workflows/perf-regression.yml`](../../.github/workflows/perf-regression.yml)): runs `200` VUs for `20s` hold (`10s` ramp up, `5s` ramp down) on PRs touching backend/database/load-test paths, weekly schedule, or `workflow_dispatch`, using wider shared-runner budgets (`max_p95_ratio=3.0`, `min_p95_delta_ms=25.0` ms, `max-error-rate=0.01`).

Compare an existing raw k6 summary without re-running k6:

```sh
make perf-regression-check PERF_CANDIDATE_SUMMARY=generated/load-tests/tuned-1000vu-raw.json
```
