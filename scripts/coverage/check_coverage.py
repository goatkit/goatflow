#!/usr/bin/env python3
"""Merge Go coverprofiles and enforce per-release unit + integration coverage floors."""

from __future__ import annotations

import argparse
import datetime
import json
import re
import sys
from collections import defaultdict
from pathlib import Path

MODE_RE = re.compile(r"^mode:\s*(\S+)\s*$")


class CoverageInputError(ValueError):
    """Raised when a coverprofile or targets file cannot be read or parsed."""


def read_module_name(go_mod_path: Path = Path("go.mod")) -> str:
    """Return the Go module path from go.mod if available."""
    if not go_mod_path.is_file():
        return ""
    for line in go_mod_path.read_text(encoding="utf-8").splitlines():
        line = line.strip()
        if line.startswith("module "):
            return line[len("module ") :].strip()
    return ""


def parse_coverprofile(path: Path) -> tuple[str, dict[tuple[str, int], int]]:
    """Parse a Go coverprofile file into (mode, {(location, num_stmts): count})."""
    if not path.is_file():
        raise CoverageInputError(f"Coverage profile not found: {path}")

    try:
        lines = path.read_text(encoding="utf-8").splitlines()
    except OSError as exc:
        raise CoverageInputError(f"Failed to read {path}: {exc}") from exc

    mode: str | None = None
    blocks: dict[tuple[str, int], int] = defaultdict(int)

    for idx, raw_line in enumerate(lines, start=1):
        line = raw_line.strip()
        if not line:
            continue
        if mode is None:
            match = MODE_RE.match(line)
            if not match:
                raise CoverageInputError(
                    f"Invalid coverprofile header in {path}:{idx}: {raw_line!r}"
                )
            mode = match.group(1)
            continue

        # Support repeated headers when raw files were concatenated externally.
        if line.startswith("mode:"):
            header_match = MODE_RE.match(line)
            if not header_match or header_match.group(1) != mode:
                raise CoverageInputError(
                    f"Mismatched mode header in {path}:{idx}: {raw_line!r}"
                )
            continue

        parts = line.rsplit(None, 2)
        if len(parts) != 3:
            raise CoverageInputError(
                f"Malformed coverage block in {path}:{idx}: {raw_line!r}"
            )
        location, stmts_str, count_str = parts
        try:
            num_stmts = int(stmts_str)
            count = int(count_str)
        except ValueError as exc:
            raise CoverageInputError(
                f"Invalid integer in {path}:{idx}: {raw_line!r}"
            ) from exc

        if num_stmts < 0 or count < 0:
            raise CoverageInputError(
                f"Negative coverage count in {path}:{idx}: {raw_line!r}"
            )
        key = (location, num_stmts)
        if mode == "set":
            blocks[key] = 1 if (blocks[key] > 0 or count > 0) else 0
        else:
            blocks[key] += count

    if mode is None:
        raise CoverageInputError(f"Empty coverprofile (missing mode header): {path}")

    return mode, dict(blocks)


def merge_coverprofiles(
    inputs: list[Path], output: Path, *, ignore_missing: bool = False
) -> tuple[str, int]:
    """Merge multiple Go coverprofiles into output, summing overlapping counts."""
    merged_mode: str | None = None
    merged: dict[tuple[str, int], int] = defaultdict(int)
    loaded = 0

    for path in inputs:
        if ignore_missing and (not path.is_file() or path.stat().st_size == 0):
            continue
        mode, blocks = parse_coverprofile(path)
        if merged_mode is None:
            merged_mode = mode
        elif mode != merged_mode:
            raise CoverageInputError(
                f"Cannot merge mode '{mode}' from {path} into mode '{merged_mode}'"
            )
        for key, count in blocks.items():
            if merged_mode == "set":
                merged[key] = 1 if (merged[key] > 0 or count > 0) else 0
            else:
                merged[key] += count
        loaded += 1

    if loaded == 0 or merged_mode is None:
        raise CoverageInputError("No valid coverprofiles found to merge")

    output.parent.mkdir(parents=True, exist_ok=True)
    with output.open("w", encoding="utf-8") as fh:
        fh.write(f"mode: {merged_mode}\n")
        for (location, num_stmts) in sorted(merged.keys()):
            fh.write(f"{location} {num_stmts} {merged[(location, num_stmts)]}\n")

    return merged_mode, len(merged)


def package_of_location(location: str, module_name: str) -> str:
    """Extract normalized Go package path from a coverprofile block location."""
    file_path = location.rsplit(":", 1)[0]
    if "/" in file_path:
        pkg = file_path.rsplit("/", 1)[0]
    else:
        pkg = "."
    if module_name and pkg.startswith(module_name + "/"):
        return pkg[len(module_name) + 1 :]
    if module_name and pkg == module_name:
        return "."
    return pkg


def summarize_profile(
    blocks: dict[tuple[str, int], int], module_name: str = ""
) -> dict:
    """Compute statement-weighted total and per-package coverage statistics."""
    total_stmts = 0
    covered_stmts = 0
    pkg_stats: dict[str, list[int]] = defaultdict(lambda: [0, 0])

    for (location, num_stmts), count in blocks.items():
        if num_stmts <= 0:
            continue
        total_stmts += num_stmts
        pkg = package_of_location(location, module_name)
        pkg_stats[pkg][1] += num_stmts
        if count > 0:
            covered_stmts += num_stmts
            pkg_stats[pkg][0] += num_stmts

    pct = (covered_stmts / total_stmts * 100.0) if total_stmts > 0 else 0.0
    packages = []
    for pkg, (cov, tot) in pkg_stats.items():
        pkg_pct = (cov / tot * 100.0) if tot > 0 else 0.0
        packages.append(
            {
                "package": pkg,
                "covered_statements": cov,
                "total_statements": tot,
                "coverage_pct": round(pkg_pct, 2),
            }
        )
    packages.sort(key=lambda item: (item["coverage_pct"], -item["total_statements"], item["package"]))

    return {
        "covered_statements": covered_stmts,
        "total_statements": total_stmts,
        "coverage_pct": round(pct, 2),
        "package_count": len(packages),
        "packages": packages,
    }


def load_targets(path: Path) -> dict:
    if not path.is_file():
        raise CoverageInputError(f"Coverage targets file not found: {path}")
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        raise CoverageInputError(f"Failed to parse targets JSON {path}: {exc}") from exc
    if not isinstance(data, dict):
        raise CoverageInputError(f"Invalid targets JSON root in {path}")
    return data


def resolve_floor(
    targets_path: Path | None,
    release_override: str | None,
    min_coverage_override: float | None,
) -> tuple[str, float, list[dict]]:
    """Determine active release name, required coverage floor, and milestone schedule."""
    milestones: list[dict] = []
    active_release = release_override or "custom"

    if targets_path is not None and (min_coverage_override is None or targets_path.is_file()):
        data = load_targets(targets_path)
        active_release = release_override or str(data.get("active_release") or "")
        raw_milestones = data.get("milestones") or []
        if isinstance(raw_milestones, dict):
            for rel, val in raw_milestones.items():
                if isinstance(val, dict):
                    milestones.append({"release": rel, **val})
                else:
                    milestones.append({"release": rel, "min_coverage_pct": float(val)})
        elif isinstance(raw_milestones, list):
            milestones = [dict(m) for m in raw_milestones]

    if min_coverage_override is not None:
        return active_release or "custom", float(min_coverage_override), milestones

    if not active_release:
        raise CoverageInputError("No active_release specified in coverage targets")

    for entry in milestones:
        if str(entry.get("release")) == active_release:
            return active_release, float(entry["min_coverage_pct"]), milestones

    raise CoverageInputError(
        f"Release '{active_release}' not found in coverage targets {targets_path}"
    )


def render_markdown(report: dict) -> str:
    badge = "PASS" if report["passed"] else "FAIL"
    comb = report["combined"]
    lines = [
        f"## Test Coverage Report: **{badge}**",
        "",
        (
            f"- Active milestone: `{report['release']}` | "
            f"Combined coverage: **{comb['coverage_pct']:.2f}%** "
            f"({comb['covered_statements']}/{comb['total_statements']} statements) | "
            f"Required floor: **{report['min_coverage_pct']:.2f}%**"
        ),
        "",
        "| Suite | Coverage | Covered / Total Statements | Packages |",
        "|---|---:|---:|---:|",
    ]
    if report.get("unit"):
        u = report["unit"]
        lines.append(
            f"| Unit Tests | {u['coverage_pct']:.2f}% | {u['covered_statements']} / {u['total_statements']} | {u['package_count']} |"
        )
    if report.get("integration"):
        ig = report["integration"]
        lines.append(
            f"| Integration Tests | {ig['coverage_pct']:.2f}% | {ig['covered_statements']} / {ig['total_statements']} | {ig['package_count']} |"
        )
    lines.append(
        f"| **Combined (Unit + Integration)** | **{comb['coverage_pct']:.2f}%** | **{comb['covered_statements']} / {comb['total_statements']}** | **{comb['package_count']}** |"
    )

    if report["milestones"]:
        lines.extend(
            [
                "",
                "### Per-Release Coverage Targets",
                "",
                "| Release | Minimum Coverage | Status | Notes |",
                "|---|---:|---|---|",
            ]
        )
        for ms in report["milestones"]:
            rel = str(ms.get("release", ""))
            floor_val = float(ms.get("min_coverage_pct", 0.0))
            note = str(ms.get("note", ""))
            marker = "active" if rel == report["release"] else ""
            if comb["coverage_pct"] >= floor_val:
                state = "met" if not marker else "PASS (active)"
            else:
                state = "FAIL (active)" if marker else "upcoming"
            lines.append(f"| `{rel}` | {floor_val:.1f}% | {state} | {note} |")

    lowest = report.get("lowest_packages") or []
    if lowest:
        lines.extend(
            [
                "",
                f"### Lowest-Coverage Packages (Top {len(lowest)})",
                "",
                "| Package | Coverage | Covered / Total Statements |",
                "|---|---:|---:|",
            ]
        )
        for pkg in lowest:
            lines.append(
                f"| `{pkg['package']}` | {pkg['coverage_pct']:.2f}% | {pkg['covered_statements']} / {pkg['total_statements']} |"
            )

    if not report["passed"]:
        gap = report["min_coverage_pct"] - comb["coverage_pct"]
        lines.extend(
            [
                "",
                "### Threshold Failure",
                f"- Combined statement coverage {comb['coverage_pct']:.2f}% is {gap:.2f} percentage points below `{report['release']}` floor ({report['min_coverage_pct']:.2f}%).",
            ]
        )

    lines.append("")
    return "\n".join(lines)


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--merge",
        nargs="+",
        metavar="PATH",
        help="Merge coverprofiles: --merge OUT FILE [FILE ...]",
    )
    parser.add_argument(
        "--ignore-missing",
        action="store_true",
        help="With --merge, skip missing or empty input coverprofile files",
    )
    parser.add_argument(
        "--profile",
        type=Path,
        default=Path("generated/coverage.out"),
        help="Combined Go coverprofile to evaluate (default: generated/coverage.out)",
    )
    parser.add_argument(
        "--unit-profile",
        type=Path,
        default=None,
        help="Optional unit-only Go coverprofile for breakdown reporting",
    )
    parser.add_argument(
        "--integration-profile",
        type=Path,
        default=None,
        help="Optional integration-only Go coverprofile for breakdown reporting",
    )
    parser.add_argument(
        "--targets",
        type=Path,
        default=Path("docs/testing/coverage-targets.json"),
        help="JSON file defining per-release minimum coverage steps",
    )
    parser.add_argument(
        "--release",
        default=None,
        help="Release key to check against --targets (defaults to active_release)",
    )
    parser.add_argument(
        "--min-coverage",
        type=float,
        default=None,
        help="Override minimum statement coverage percentage",
    )
    parser.add_argument(
        "--top-lowest",
        type=int,
        default=15,
        help="Number of lowest-coverage packages to show (default: 15)",
    )
    parser.add_argument(
        "--markdown-out",
        type=Path,
        default=None,
        help="Optional path to write Markdown summary report",
    )
    parser.add_argument(
        "--json-out",
        type=Path,
        default=None,
        help="Optional path to write JSON coverage report",
    )
    return parser


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)

    if args.merge is not None:
        if len(args.merge) < 2:
            print("--merge requires OUT followed by at least one input file", file=sys.stderr)
            return 2
        out_path = Path(args.merge[0])
        in_paths = [Path(p) for p in args.merge[1:]]
        try:
            mode, count = merge_coverprofiles(
                in_paths, out_path, ignore_missing=args.ignore_missing
            )
        except CoverageInputError as exc:
            print(str(exc), file=sys.stderr)
            return 2
        print(f"Merged {count} blocks (mode: {mode}) into {out_path}")
        return 0

    if args.min_coverage is not None and (args.min_coverage < 0 or args.min_coverage > 100):
        print("--min-coverage must be between 0 and 100", file=sys.stderr)
        return 2

    try:
        module_name = read_module_name()
        _, combined_blocks = parse_coverprofile(args.profile)
        combined_summary = summarize_profile(combined_blocks, module_name)

        unit_summary = None
        if args.unit_profile is not None and args.unit_profile.is_file():
            _, u_blocks = parse_coverprofile(args.unit_profile)
            unit_summary = summarize_profile(u_blocks, module_name)

        integration_summary = None
        if args.integration_profile is not None and args.integration_profile.is_file():
            _, i_blocks = parse_coverprofile(args.integration_profile)
            integration_summary = summarize_profile(i_blocks, module_name)

        release, floor_pct, milestones = resolve_floor(
            args.targets, args.release, args.min_coverage
        )
    except CoverageInputError as exc:
        print(str(exc), file=sys.stderr)
        return 2

    passed = combined_summary["coverage_pct"] >= floor_pct
    lowest = (
        combined_summary["packages"][: max(0, args.top_lowest)]
        if args.top_lowest > 0
        else []
    )
    report = {
        "generated_utc": datetime.datetime.now(datetime.timezone.utc).strftime(
            "%Y-%m-%dT%H:%M:%SZ"
        ),
        "status": "PASS" if passed else "FAIL",
        "passed": passed,
        "release": release,
        "min_coverage_pct": round(floor_pct, 2),
        "combined": {
            k: v for k, v in combined_summary.items() if k != "packages"
        },
        "unit": (
            {k: v for k, v in unit_summary.items() if k != "packages"}
            if unit_summary
            else None
        ),
        "integration": (
            {k: v for k, v in integration_summary.items() if k != "packages"}
            if integration_summary
            else None
        ),
        "milestones": milestones,
        "lowest_packages": lowest,
        "packages": combined_summary["packages"],
    }

    markdown = render_markdown(report)
    print(markdown)

    if args.markdown_out:
        args.markdown_out.parent.mkdir(parents=True, exist_ok=True)
        args.markdown_out.write_text(markdown, encoding="utf-8")
    if args.json_out:
        args.json_out.parent.mkdir(parents=True, exist_ok=True)
        args.json_out.write_text(json.dumps(report, indent=2) + "\n", encoding="utf-8")

    return 0 if passed else 1


if __name__ == "__main__":
    raise SystemExit(main())
