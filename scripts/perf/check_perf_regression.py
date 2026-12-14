#!/usr/bin/env python3
"""Compare a candidate k6 performance summary against the checked-in baseline."""

from __future__ import annotations

import argparse
import datetime
import json
import sys
from pathlib import Path

SCRIPT_DIR = Path(__file__).resolve().parent
if str(SCRIPT_DIR) not in sys.path:
    sys.path.insert(0, str(SCRIPT_DIR))

import summarize_k6_baseline  # noqa: E402


class InputDataError(ValueError):
    """Raised when baseline or candidate JSON cannot be loaded or parsed."""


def load_summary(path: Path) -> dict:
    """Load either a summarized JSON or raw k6 --summary-export JSON."""
    if not path.is_file():
        raise InputDataError(f"Summary file not found: {path}")
    try:
        raw = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        raise InputDataError(f"Failed to parse JSON {path}: {exc}") from exc

    if not isinstance(raw, dict):
        raise InputDataError(f"Unexpected JSON root type in {path}: expected object")

    if "metrics" in raw:
        dummy_args = argparse.Namespace(commit="", vus=None, duration="", notes="")
        return summarize_k6_baseline.summarize(raw, dummy_args)

    if "overall" in raw and "endpoints" in raw:
        return raw

    raise InputDataError(
        f"Unrecognized summary format in {path}: expected 'metrics' or 'overall'+'endpoints'"
    )


def calc_p95_budget(baseline_p95: float, ratio: float, min_delta_ms: float) -> float:
    return max(baseline_p95 * ratio, baseline_p95 + min_delta_ms)


def pct_delta(baseline_val: float, candidate_val: float) -> str:
    if baseline_val <= 0:
        return "n/a"
    delta = ((candidate_val - baseline_val) / baseline_val) * 100.0
    sign = "+" if delta > 0 else ""
    return f"{sign}{delta:.1f}%"


def evaluate_regression(
    baseline: dict,
    candidate: dict,
    *,
    max_p95_ratio: float,
    max_overall_p95_ratio: float,
    min_p95_delta_ms: float,
    max_error_rate: float,
    min_requests: int,
    allow_missing_endpoints: bool,
) -> dict:
    """Evaluate candidate performance against baseline and return a structured report."""
    failures: list[str] = []

    base_ov = baseline.get("overall") or {}
    cand_ov = candidate.get("overall") or {}

    base_ov_p95 = float(base_ov.get("p95_ms", 0.0))
    cand_ov_p95 = float(cand_ov.get("p95_ms", 0.0))
    cand_ov_reqs = int(cand_ov.get("total_requests", 0))
    cand_ov_err = float(cand_ov.get("error_rate", 0.0))
    ov_budget = calc_p95_budget(base_ov_p95, max_overall_p95_ratio, min_p95_delta_ms)

    ov_reasons: list[str] = []
    if cand_ov_reqs < min_requests:
        ov_reasons.append(f"total_requests {cand_ov_reqs} < min {min_requests}")
    if cand_ov_err > max_error_rate:
        ov_reasons.append(
            f"error_rate {cand_ov_err * 100:.2f}% > max {max_error_rate * 100:.2f}%"
        )
    if cand_ov_p95 > ov_budget:
        ov_reasons.append(f"p95 {cand_ov_p95:.2f} ms > budget {ov_budget:.2f} ms")
    if ov_reasons:
        failures.append(f"overall: {'; '.join(ov_reasons)}")

    overall_result = {
        "baseline_p95_ms": round(base_ov_p95, 2),
        "candidate_p95_ms": round(cand_ov_p95, 2),
        "budget_p95_ms": round(ov_budget, 2),
        "delta_pct": pct_delta(base_ov_p95, cand_ov_p95),
        "total_requests": cand_ov_reqs,
        "error_rate": round(cand_ov_err, 4),
        "rps": round(float(cand_ov.get("rps", 0.0)), 2),
        "status": "FAIL" if ov_reasons else "PASS",
        "reasons": ov_reasons,
    }

    base_eps = baseline.get("endpoints") or {}
    cand_eps = candidate.get("endpoints") or {}

    endpoint_results: list[dict] = []
    for name in sorted(base_eps.keys()):
        b_ep = base_eps[name] or {}
        base_p95 = float(b_ep.get("p95_ms", 0.0))
        budget = calc_p95_budget(base_p95, max_p95_ratio, min_p95_delta_ms)
        route = f"{b_ep.get('method', '')} {b_ep.get('route', name)}".strip()

        c_ep = cand_eps.get(name)
        if c_ep is None:
            status = "SKIP" if allow_missing_endpoints else "FAIL"
            reasons = [] if allow_missing_endpoints else ["missing from candidate"]
            if reasons:
                failures.append(f"{name}: missing from candidate")
            endpoint_results.append(
                {
                    "name": name,
                    "route": route,
                    "baseline_p95_ms": round(base_p95, 2),
                    "candidate_p95_ms": None,
                    "budget_p95_ms": round(budget, 2),
                    "delta_pct": "n/a",
                    "requests": 0,
                    "error_rate": None,
                    "status": status,
                    "reasons": reasons,
                }
            )
            continue

        cand_p95 = float(c_ep.get("p95_ms", 0.0))
        cand_reqs = int(c_ep.get("requests", 0))
        cand_err = float(c_ep.get("error_rate", 0.0))

        ep_reasons: list[str] = []
        if cand_reqs < min_requests:
            ep_reasons.append(f"requests {cand_reqs} < min {min_requests}")
        if cand_err > max_error_rate:
            ep_reasons.append(
                f"error_rate {cand_err * 100:.2f}% > max {max_error_rate * 100:.2f}%"
            )
        if cand_p95 > budget:
            ep_reasons.append(f"p95 {cand_p95:.2f} ms > budget {budget:.2f} ms")
        if ep_reasons:
            failures.append(f"{name}: {'; '.join(ep_reasons)}")

        endpoint_results.append(
            {
                "name": name,
                "route": route,
                "baseline_p95_ms": round(base_p95, 2),
                "candidate_p95_ms": round(cand_p95, 2),
                "budget_p95_ms": round(budget, 2),
                "delta_pct": pct_delta(base_p95, cand_p95),
                "requests": cand_reqs,
                "error_rate": round(cand_err, 4),
                "status": "FAIL" if ep_reasons else "PASS",
                "reasons": ep_reasons,
            }
        )

    passed = len(failures) == 0
    return {
        "generated_utc": datetime.datetime.now(datetime.timezone.utc).strftime(
            "%Y-%m-%dT%H:%M:%SZ"
        ),
        "status": "PASS" if passed else "FAIL",
        "passed": passed,
        "baseline_commit": baseline.get("commit", ""),
        "thresholds": {
            "max_p95_ratio": max_p95_ratio,
            "max_overall_p95_ratio": max_overall_p95_ratio,
            "min_p95_delta_ms": min_p95_delta_ms,
            "max_error_rate": max_error_rate,
            "min_requests": min_requests,
            "allow_missing_endpoints": allow_missing_endpoints,
        },
        "overall": overall_result,
        "endpoints": endpoint_results,
        "failures": failures,
    }


def render_markdown(report: dict) -> str:
    """Format the comparison report as Markdown suitable for CLI and GitHub Step Summary."""
    th = report["thresholds"]
    ov = report["overall"]
    badge = "PASS" if report["passed"] else "FAIL"
    lines = [
        f"## Performance Regression Check: **{badge}**",
        "",
        (
            f"- Baseline commit: `{report['baseline_commit'] or 'unknown'}`  "
            f"- Budgets: overall <= `max(base * {th['max_overall_p95_ratio']:.2f}, base + {th['min_p95_delta_ms']:.2f} ms)`, "
            f"endpoint <= `max(base * {th['max_p95_ratio']:.2f}, base + {th['min_p95_delta_ms']:.2f} ms)`, "
            f"max error rate `<= {th['max_error_rate'] * 100:.2f}%`"
        ),
        "",
        "| Scope | Reqs | Err % | Baseline p95 | Candidate p95 | Budget p95 | Delta | Status |",
        "|---|---:|---:|---:|---:|---:|---:|---|",
        (
            f"| **overall** | {ov['total_requests']} | {ov['error_rate'] * 100:.2f}% | "
            f"{ov['baseline_p95_ms']:.2f} ms | {ov['candidate_p95_ms']:.2f} ms | "
            f"{ov['budget_p95_ms']:.2f} ms | {ov['delta_pct']} | {ov['status']} |"
        ),
    ]

    for ep in report["endpoints"]:
        cand_str = (
            f"{ep['candidate_p95_ms']:.2f} ms"
            if ep["candidate_p95_ms"] is not None
            else "n/a"
        )
        err_str = (
            f"{ep['error_rate'] * 100:.2f}%" if ep["error_rate"] is not None else "n/a"
        )
        lines.append(
            f"| `{ep['name']}` (`{ep['route']}`) | {ep['requests']} | {err_str} | "
            f"{ep['baseline_p95_ms']:.2f} ms | {cand_str} | "
            f"{ep['budget_p95_ms']:.2f} ms | {ep['delta_pct']} | {ep['status']} |"
        )

    if report["failures"]:
        lines.extend(["", "### Regressions / Failures"])
        for failure in report["failures"]:
            lines.append(f"- {failure}")

    lines.append("")
    return "\n".join(lines)


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--baseline",
        type=Path,
        default=Path("docs/performance/baseline-1000vu.json"),
        help="Path to checked-in baseline JSON",
    )
    parser.add_argument(
        "--candidate",
        type=Path,
        required=True,
        help="Path to candidate k6 raw summary or summarized JSON",
    )
    parser.add_argument(
        "--max-p95-ratio",
        type=float,
        default=1.5,
        help="Maximum allowed candidate/baseline p95 ratio per endpoint (default: 1.5)",
    )
    parser.add_argument(
        "--max-overall-p95-ratio",
        type=float,
        default=None,
        help="Maximum allowed candidate/baseline overall p95 ratio (defaults to --max-p95-ratio)",
    )
    parser.add_argument(
        "--min-p95-delta-ms",
        type=float,
        default=5.0,
        help="Minimum absolute p95 headroom in ms so sub-millisecond endpoints do not flake (default: 5.0)",
    )
    parser.add_argument(
        "--max-error-rate",
        type=float,
        default=0.01,
        help="Maximum allowed error rate fraction (default: 0.01 = 1%%)",
    )
    parser.add_argument(
        "--min-requests",
        type=int,
        default=1,
        help="Minimum required requests per baseline endpoint (default: 1)",
    )
    parser.add_argument(
        "--allow-missing-endpoints",
        action="store_true",
        help="Do not fail when a baseline endpoint is absent from the candidate run",
    )
    parser.add_argument(
        "--markdown-out",
        type=Path,
        default=None,
        help="Optional path to write Markdown report (e.g. for GITHUB_STEP_SUMMARY)",
    )
    parser.add_argument(
        "--json-out",
        type=Path,
        default=None,
        help="Optional path to write structured JSON comparison report",
    )
    return parser


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    if args.max_p95_ratio <= 0 or args.min_p95_delta_ms < 0 or args.max_error_rate < 0 or args.min_requests < 0:
        print("Invalid negative/non-positive threshold argument", file=sys.stderr)
        return 2
    max_overall_ratio = (
        args.max_overall_p95_ratio
        if args.max_overall_p95_ratio is not None
        else args.max_p95_ratio
    )
    if max_overall_ratio <= 0:
        print("--max-overall-p95-ratio must be > 0", file=sys.stderr)
        return 2

    try:
        baseline = load_summary(args.baseline)
        candidate = load_summary(args.candidate)
    except InputDataError as exc:
        print(str(exc), file=sys.stderr)
        return 2

    report = evaluate_regression(
        baseline,
        candidate,
        max_p95_ratio=args.max_p95_ratio,
        max_overall_p95_ratio=max_overall_ratio,
        min_p95_delta_ms=args.min_p95_delta_ms,
        max_error_rate=args.max_error_rate,
        min_requests=args.min_requests,
        allow_missing_endpoints=args.allow_missing_endpoints,
    )
    markdown = render_markdown(report)
    print(markdown)

    if args.markdown_out:
        args.markdown_out.parent.mkdir(parents=True, exist_ok=True)
        args.markdown_out.write_text(markdown, encoding="utf-8")

    if args.json_out:
        args.json_out.parent.mkdir(parents=True, exist_ok=True)
        args.json_out.write_text(json.dumps(report, indent=2) + "\n", encoding="utf-8")

    return 0 if report["passed"] else 1


if __name__ == "__main__":
    raise SystemExit(main())
