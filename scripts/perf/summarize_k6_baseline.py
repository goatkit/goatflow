#!/usr/bin/env python3
"""Summarize k6 --summary-export JSON into per-endpoint p95 baseline stats."""

from __future__ import annotations

import argparse
import datetime
import json
import sys
from pathlib import Path

ENDPOINT_META = {
    "health": {"method": "GET", "route": "/health"},
    "login_page": {"method": "GET", "route": "/login"},
    "customer_login_page": {"method": "GET", "route": "/customer/login"},
    "tickets_list": {"method": "GET", "route": "/api/v1/tickets"},
    "ticket_detail": {"method": "GET", "route": "/api/v1/tickets/:id"},
    "ticket_articles": {"method": "GET", "route": "/api/v1/tickets/:id/articles"},
    "tickets_search": {"method": "GET", "route": "/api/v1/search/tickets"},
    "queues_list": {"method": "GET", "route": "/api/v1/queues"},
    "dashboard_stats": {"method": "GET", "route": "/api/v1/statistics/dashboard"},
    "ticket_create": {"method": "POST", "route": "/api/v1/tickets"},
}


def metric_values(metrics: dict, name: str) -> dict:
    entry = metrics.get(name) or {}
    if isinstance(entry.get("values"), dict):
        return entry["values"]
    return entry


def num(d: dict, key: str, default: float = 0.0) -> float:
    val = d.get(key)
    if val is None:
        return default
    return float(val)


def round2(v: float) -> float:
    return round(v, 2)


def summarize(raw: dict, args: argparse.Namespace) -> dict:
    metrics = raw.get("metrics") or {}

    vus_max_vals = metric_values(metrics, "vus_max")
    http_reqs = metric_values(metrics, "http_reqs")
    http_failed = metric_values(metrics, "http_req_failed")
    http_dur = metric_values(metrics, "http_req_duration")

    total_requests = int(num(http_reqs, "count"))
    rps = round2(num(http_reqs, "rate"))
    failed_rate = http_failed.get("rate")
    if failed_rate is None:
        failed_rate = http_failed.get("value", 0.0)

    endpoints = {}
    for key in sorted(metrics.keys()):
        if not (key.startswith("gf_ep_") and key.endswith("_ms")):
            continue
        name = key[len("gf_ep_") : -len("_ms")]
        dur = metric_values(metrics, key)
        reqs_vals = metric_values(metrics, f"gf_ep_{name}_reqs")
        errs_vals = metric_values(metrics, f"gf_ep_{name}_errs")

        reqs = int(num(reqs_vals, "count"))
        errs = int(num(errs_vals, "count"))
        err_rate = round(errs / reqs, 4) if reqs > 0 else 0.0
        meta = ENDPOINT_META.get(name, {})

        endpoints[name] = {
            "method": meta.get("method", ""),
            "route": meta.get("route", name),
            "requests": reqs,
            "errors": errs,
            "error_rate": err_rate,
            "avg_ms": round2(num(dur, "avg")),
            "p50_ms": round2(num(dur, "med")),
            "p90_ms": round2(num(dur, "p(90)")),
            "p95_ms": round2(num(dur, "p(95)")),
            "p99_ms": round2(num(dur, "p(99)")),
            "max_ms": round2(num(dur, "max")),
        }

    return {
        "generated_utc": datetime.datetime.now(datetime.timezone.utc).strftime(
            "%Y-%m-%dT%H:%M:%SZ"
        ),
        "commit": args.commit or "",
        "vus_configured": args.vus if args.vus is not None else int(num(vus_max_vals, "max")),
        "vus_max_observed": int(num(vus_max_vals, "max")),
        "duration": args.duration or "",
        "notes": args.notes or "",
        "overall": {
            "total_requests": total_requests,
            "rps": rps,
            "error_rate": round(float(failed_rate), 4),
            "avg_ms": round2(num(http_dur, "avg")),
            "p50_ms": round2(num(http_dur, "med")),
            "p90_ms": round2(num(http_dur, "p(90)")),
            "p95_ms": round2(num(http_dur, "p(95)")),
            "p99_ms": round2(num(http_dur, "p(99)")),
            "max_ms": round2(num(http_dur, "max")),
        },
        "endpoints": endpoints,
    }


def print_markdown_table(summary: dict) -> None:
    ov = summary["overall"]
    print(
        f"Overall: {ov['total_requests']} reqs | {ov['rps']} req/s | "
        f"err={ov['error_rate']*100:.2f}% | p50={ov['p50_ms']}ms | "
        f"p95={ov['p95_ms']}ms | p99={ov['p99_ms']}ms | max={ov['max_ms']}ms\n"
    )
    print(
        "| Endpoint | Route | Reqs | Errors | Err % | Avg ms | p50 ms | p90 ms | p95 ms | p99 ms | Max ms |"
    )
    print(
        "|---|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|"
    )
    ordered = sorted(
        summary["endpoints"].items(),
        key=lambda item: item[1]["p95_ms"],
        reverse=True,
    )
    for name, s in ordered:
        route_label = f"`{s['method']} {s['route']}`".strip()
        print(
            f"| {name} | {route_label} | {s['requests']} | {s['errors']} | "
            f"{s['error_rate']*100:.2f}% | {s['avg_ms']:.2f} | {s['p50_ms']:.2f} | "
            f"{s['p90_ms']:.2f} | {s['p95_ms']:.2f} | {s['p99_ms']:.2f} | {s['max_ms']:.2f} |"
        )


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("input", type=Path, help="k6 summary JSON path")
    parser.add_argument("--json-out", type=Path, help="Optional structured JSON output")
    parser.add_argument("--vus", type=int, default=None, help="Configured peak VUs")
    parser.add_argument("--duration", default="", help="Scenario stage description")
    parser.add_argument("--commit", default="", help="Git commit short SHA")
    parser.add_argument("--notes", default="", help="Optional notes")
    args = parser.parse_args()

    if not args.input.is_file():
        print(f"Summary file not found: {args.input}", file=sys.stderr)
        return 2

    raw = json.loads(args.input.read_text(encoding="utf-8"))
    summary = summarize(raw, args)

    if args.json_out:
        args.json_out.parent.mkdir(parents=True, exist_ok=True)
        args.json_out.write_text(json.dumps(summary, indent=2) + "\n", encoding="utf-8")

    print_markdown_table(summary)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
