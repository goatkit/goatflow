#!/usr/bin/env bash
#
# prepare-release.sh — DRY version-bump for a GoatFlow release.
#
# Usage:
#   make prepare-release VERSION=0.10.0
#   scripts/prepare-release.sh 0.10.0
#
# What it does (all mechanical, no content edits):
#   1. CHANGELOG.md   rename '## [X.Y.Z] - Unreleased' -> '## [X.Y.Z] - <date>'
#                     and insert a fresh '## [Unreleased]' section above it.
#                     If the changelog has no [Unreleased] section AND X.Y.Z
#                     already exists in the changelog, the rename is skipped
#                     and all other edits still run (per release policy).
#   2. version.go     version constant -> X.Y.Z (the version every build
#                     reports; CI fails a release tag that does not match it)
#   3. Chart.yaml     appVersion -> X.Y.Z
#   4. TrueNAS        app.yaml app_version + ix_values.yaml image tag -> X.Y.Z
#   5. README.md      TrueNAS pin line -> X.Y.Z
#   6. ROADMAP.md     **Version** header -> 'X.Y.Z (released <date>).
#                     Previous release: <old>'; the planned Version Summary
#                     row is marked '🚧 In review' (or added below 1.0.0)
#   7. coverage-targets.json  active_release -> X.Y.Z, so the coverage gate
#                     (make test-coverage-check, no --release override)
#                     enforces this release's floor, not a stale one
#
# It NEVER commits or tags. Review the diff, commit, then tag vX.Y.Z and
# let CI build. A Go test (internal/platform/version/version_consistency_test.go)
# fails CI if any of these pins drift apart afterwards.
#
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"

VERSION="${1:-${VERSION:-}}"
if [[ -z "$VERSION" ]]; then
  echo "Usage: $0 <semver>   (or: make prepare-release VERSION=<semver>)" >&2
  exit 2
fi
if ! [[ "$VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo "error: VERSION must be semver X.Y.Z (no 'v' prefix), got '$VERSION'" >&2
  exit 2
fi
DATE="$(date +%F)"

say()  { printf '\033[0;36m▸\033[0m %s\n' "$*"; }
warn() { printf '\033[0;33m⚠\033[0m %s\n' "$*"; }

# ---------------------------------------------------------------- changelog
say "CHANGELOG.md"
CL=CHANGELOG.md
UNREL_HEADER="## [${VERSION}] - Unreleased"
PLAIN_UNREL="## [Unreleased]"

if grep -qxF "$UNREL_HEADER" "$CL"; then
  # Rename the in-development header to a dated release header.
  python3 - "$VERSION" "$DATE" <<'PY'
import sys
version, date = sys.argv[1], sys.argv[2]
lines = open("CHANGELOG.md").read().split("\n")
for i, l in enumerate(lines):
    if l == f"## [{version}] - Unreleased":
        lines[i] = f"## [{version}] - {date}"
        lines.insert(i, "## [Unreleased]\n")  # fresh section goes ABOVE (trailing \n = blank line)
        break
open("CHANGELOG.md", "w").write("\n".join(lines))
PY
  say "  renamed '$UNREL_HEADER' -> '## [${VERSION}] - ${DATE}' + fresh [Unreleased] above it"
  warn "  review the [Unreleased] section content + roadmap theme/summary row"
elif grep -qF "## [${VERSION}]" "$CL"; then
  # Release tag already in the changelog (dated entry) — per release policy,
  # skip the changelog rename but continue with every other edit.
  warn "'${VERSION}' already exists in the changelog and there is no '$UNREL_HEADER' — skipping changelog edit (other edits continue)"
elif grep -qxF "$PLAIN_UNREL" "$CL"; then
  python3 - "$VERSION" "$DATE" <<'PY'
import sys
version, date = sys.argv[1], sys.argv[2]
lines = open("CHANGELOG.md").read().split("\n")
for i, l in enumerate(lines):
    if l == "## [Unreleased]":
        # Fresh [Unreleased] section first, then the dated release header;
        # the pending entries that follow now belong to the released version.
        lines[i] = f"## [Unreleased]\n\n## [{version}] - {date}"
        break
open("CHANGELOG.md", "w").write("\n".join(lines))
PY
  say "  renamed '[Unreleased]' -> '## [${VERSION}] - ${DATE}' + fresh [Unreleased] above it"
else
  warn "no [Unreleased] section and '${VERSION}' not in changelog — skipping changelog edit (other edits continue)"
fi

# ------------------------------------------------------------ version pins
pin_version_go() {
  say "internal/platform/version/version.go"
  python3 - "$VERSION" <<'PY'
import re, sys
version = sys.argv[1]
p = "internal/platform/version/version.go"
src = open(p).read()
new, n = re.subn(r'(Version\s*=\s*)"[^"]+"', rf'\g<1>"{version}"', src, count=1)
if n == 0: sys.exit(f"no 'Version = ...' constant found in {p}")
open(p, "w").write(new)
PY
}
pin_version_go

say "charts/goatflow/Chart.yaml"
python3 - "$VERSION" <<'PY'
import re, sys
version = sys.argv[1]
p = "charts/goatflow/Chart.yaml"
src = open(p).read()
new, n = re.subn(r'^appVersion:.*$', f'appVersion: "{version}"', src, count=1, flags=re.M)
if n == 0: sys.exit(f"no appVersion line in {p}")
open(p, "w").write(new)
PY

say "docs/truenas-app/goatflow/app.yaml"
python3 - "$VERSION" <<'PY'
import re, sys
version = sys.argv[1]
p = "docs/truenas-app/goatflow/app.yaml"
src = open(p).read()
new, n = re.subn(r'^app_version:.*$', f'app_version: {version}', src, count=1, flags=re.M)
if n == 0: sys.exit(f"no app_version line in {p}")
open(p, "w").write(new)
PY

say "docs/truenas-app/goatflow/ix_values.yaml (goatflow image tag only)"
python3 - "$VERSION" <<'PY'
import sys
version = sys.argv[1]
p = "docs/truenas-app/goatflow/ix_values.yaml"
out, in_gf = [], False
changed = 0
for line in open(p):
    if "ghcr.io/goatkit/goatflow" in line:
        in_gf = True
    if in_gf and "tag:" in line and changed == 0:
        line = line[:line.index("tag:")] + f'tag: "{version}"\n'
        changed = 1
    out.append(line)
if changed == 0: sys.exit(f"no image tag line under ghcr.io/goatkit/goatflow in {p}")
open(p, "w").write("".join(out))
PY

say "README.md (TrueNAS pin)"
python3 - "$VERSION" <<'PY'
import re, sys
version = sys.argv[1]
p = "README.md"
src = open(p).read()
if f"ghcr.io/goatkit/goatflow:{version}" in src:
    print("  already pinned")
else:
    # Tag = leading non-whitespace run of alphanumerics/dots (stops at the
    # closing backtick of `...:0.10.0`).
    new = re.sub(
        r"ghcr\.io/goatkit/goatflow:[0-9][0-9a-zA-Z.~_+-]*",
        f"ghcr.io/goatkit/goatflow:{version}",
        src, count=1,
    )
    if new == src:
        sys.exit("no ghcr.io/goatkit/goatflow:<tag> pin found in README.md TrueNAS section")
    open(p, "w").write(new)
PY

say "docs/testing/coverage-targets.json (active_release)"
python3 - "$VERSION" <<'PY'
import json, sys
version = sys.argv[1]
p = "docs/testing/coverage-targets.json"
data = json.load(open(p))
changed = False
if data.get("active_release") != version:
    data["active_release"] = version
    changed = True
    print(f"  active_release -> {version}")
milestones = data.get("milestones", [])
if not any(m.get("release") == version for m in milestones):
    prev = [m for m in milestones if m.get("release") != "1.0.0-rc"]
    floor = prev[-1]["min_coverage_pct"] if prev else 0.0
    entry = {"release": version, "min_coverage_pct": floor, "note": f"Release {version}"}
    rc_idx = next((i for i, m in enumerate(milestones) if m.get("release") == "1.0.0-rc"), len(milestones))
    milestones.insert(rc_idx, entry)
    data["milestones"] = milestones
    changed = True
    print(f"  added milestone {version} (floor {floor}%)")
if changed:
    open(p, "w").write(json.dumps(data, indent=2) + "\n")
else:
    print("  active_release and milestone already at version")
PY

# ------------------------------------------------------------- roadmap
say "ROADMAP.md"
python3 - "$VERSION" "$DATE" <<'PY'
import sys, re
version, date = sys.argv[1], sys.argv[2]
p = "ROADMAP.md"
lines = open(p).read().split("\n")
out, header, row_added = [], None, False
# Header line, as the release cut leaves it:
#   **Version**: 0.10.0 (released 2026-10-04). Previous release: 0.9.0 (2026-08-06).
header_re = re.compile(r"\*\*Version\*\*: ([0-9]+\.[0-9]+\.[0-9]+) \(released ([0-9-]+)\)\. Previous release: .*$")
for l in lines:
    m = header_re.match(l)
    if m and header is None:
        if m.group(1) == version:
            header = "already"
            out.append(l)
        else:
            header = "bumped"
            out.append(f"**Version**: {version} (released {date}). Previous release: {m.group(1)} ({m.group(2)}).")
        continue
    # Version Summary table: the 1.0.0 'Future' row sits at the top. A
    # planned row for this version ('| — | 🔮 Future |') is marked in review;
    # with no row yet, one goes directly BELOW the 1.0.0 row.
    if l.startswith(f"| {version} |") and "| 🔮 Future |" in l:
        out.append(re.sub(r"^\| [^|]+ \| [^|]+ \| 🔮 Future \|", f"| {version} | Unreleased | 🚧 In review |", l))
        print(f"  Version Summary row for {version} marked in review")
        continue
    if not row_added and l.startswith("| 1.0.0 |"):
        out.append(l)
        if not any(x.startswith(f"| {version} |") for x in lines):
            out.append(f"| {version} | Unreleased | 🚧 In review | — |")
            print(f"  added Version Summary row for {version}")
        row_added = True
        continue
    out.append(l)
open(p, "w").write("\n".join(out))
if header == "bumped":
    print(f"  header -> {version} (released {date})")
elif header == "already":
    print(f"  header already at {version}")
else:
    print(f"  WARNING: no '**Version**: X.Y.Z (released YYYY-MM-DD). Previous release: ...' line found — update the header to {version} manually")
theme = next((l for l in lines if re.match(r"[0-9]+\.[0-9]+\.[0-9]+ theme: ", l)), None)
if theme and not theme.startswith(f"{version} theme: "):
    print(f"  review the theme line: it still describes {theme.split(' ', 1)[0]}")
if not row_added:
    print(f"  WARNING: no '| 1.0.0 |' row found in Version Summary table — add the {version} row manually")
PY

# ------------------------------------------------------------- done
echo
say "Done. Changed files:"
git status --short
echo
say "Review the diff, commit, then tag 'v${VERSION}' — CI derives everything else from the tag."
say "Run 'go test ./internal/platform/version/...' to verify pins agree."
