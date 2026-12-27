# TrueNAS App — 0.20.0 Validation

Date: 2026-12-27 · App: `goatflow` (community train) · Pinned image: `ghcr.io/goatkit/goatflow:0.20.0`

The previous live evidence (`TRUENAS-LOCAL-TEST-REPORT.md`) was captured against
0.9.0. This note records the re-validation of the 0.20.0 pin, which required
porting the app off render lib 2.3.11.

## Changes required for the current catalog

- **Render lib 2.3.11 → 2.3.24.** The live catalog no longer ships 2.3.11;
  `ci.py` rejected it with "library version 2.3.11 not found in library".
  `app.yaml` now pins `lib_version: 2.3.24` with hash
  `e7d267a3…` (from the catalog's `library/hashes.yaml`), and
  `templates/library/base_v2_3_24/` replaces `base_v2_3_11/`. The
  `templates/docker-compose.yaml` template itself needed no API changes.
- **`container-utils` moved registries.** `ixsystems/container-utils:1.0.2`
  no longer resolves; `ix_values.yaml` now uses
  `ghcr.io/truenas/containers/container-utils:1.1.2` (the metadata updater
  rewrites the repository; 1.1.2 is the latest available tag).
- **README subset.** The metadata gate rejects HTML elements other than
  title / `a`, `b`, `br`, `em`, `i`, `p`, `strong`; `README.md` was rewritten
  in that subset.
- The metadata updater bumped the catalog app version 1.0.0 → 1.0.1 and
  added `risks: []` to `app.yaml`.

## Validation results

| Check | Result |
| --- | --- |
| Port uniqueness (`port_validation.py`) | PASS — 30484/30483 free |
| Render (`ci.py --render-only=true`) | PASS — `x-portals` Web UI :30484 |
| Harness install (fresh, 0.20.0) | PASS — backend/runner/mariadb/valkey all `(healthy)`; `/health` `{"status":"healthy","version":"0.20.0"}` |
| Admin login | PASS — `root@localhost` returns an Admin token |
| Restart persistence | PASS — ticket `2026122710000011` ("Persistence probe 2026-12-27") created via `POST /api/v1/tickets` before restart was still returned by `GET /api/v1/tickets/9` and present in the `ticket` table after restarting backend + runner |

The harness rendered the template with `templates/test_values/basic-values.yaml`,
remapped `/opt/tests/mnt/` host paths to local dirs, and ran the result with
Docker Compose. The app was **not** installed on a TrueNAS host as part of this
validation; the next step is a custom catalog install on ngnas01.
