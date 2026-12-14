#!/usr/bin/env python3
"""Unit tests for check_perf_regression.py."""

from __future__ import annotations

import copy
import json
import sys
import tempfile
import unittest
from pathlib import Path

SCRIPT_DIR = Path(__file__).resolve().parent
if str(SCRIPT_DIR) not in sys.path:
    sys.path.insert(0, str(SCRIPT_DIR))

import check_perf_regression  # noqa: E402


def sample_summary() -> dict:
    return {
        "commit": "abc1234",
        "overall": {
            "total_requests": 1000,
            "rps": 500.0,
            "error_rate": 0.0,
            "p95_ms": 4.0,
        },
        "endpoints": {
            "health": {
                "method": "GET",
                "route": "/health",
                "requests": 200,
                "error_rate": 0.0,
                "p95_ms": 0.2,
            },
            "tickets_search": {
                "method": "GET",
                "route": "/api/v1/search/tickets",
                "requests": 300,
                "error_rate": 0.0,
                "p95_ms": 6.0,
            },
        },
    }


def sample_raw_k6() -> dict:
    return {
        "metrics": {
            "vus_max": {"values": {"max": 100}},
            "http_reqs": {"values": {"count": 500, "rate": 250.0}},
            "http_req_failed": {"values": {"rate": 0.0}},
            "http_req_duration": {
                "values": {
                    "avg": 1.0,
                    "med": 0.8,
                    "p(90)": 2.5,
                    "p(95)": 3.5,
                    "p(99)": 5.0,
                    "max": 10.0,
                }
            },
            "gf_ep_health_ms": {
                "values": {
                    "avg": 0.15,
                    "med": 0.12,
                    "p(90)": 0.2,
                    "p(95)": 0.3,
                    "p(99)": 0.5,
                    "max": 1.0,
                }
            },
            "gf_ep_health_reqs": {"values": {"count": 200}},
            "gf_ep_health_errs": {"values": {"count": 0}},
            "gf_ep_tickets_search_ms": {
                "values": {
                    "avg": 2.5,
                    "med": 2.4,
                    "p(90)": 4.0,
                    "p(95)": 5.5,
                    "p(99)": 7.0,
                    "max": 12.0,
                }
            },
            "gf_ep_tickets_search_reqs": {"values": {"count": 300}},
            "gf_ep_tickets_search_errs": {"values": {"count": 0}},
        }
    }


class CheckPerfRegressionTests(unittest.TestCase):
    def _write_json(self, tmpdir: Path, name: str, payload: dict) -> Path:
        path = tmpdir / name
        path.write_text(json.dumps(payload), encoding="utf-8")
        return path

    def test_passing_baseline_and_subms_headroom(self) -> None:
        base = sample_summary()
        cand = copy.deepcopy(base)
        # 0.20 ms -> 1.50 ms exceeds 1.5x ratio (0.30 ms) cleanly but fits inside +5.0 ms delta floor.
        cand["endpoints"]["health"]["p95_ms"] = 1.5

        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            b_path = self._write_json(root, "base.json", base)
            c_path = self._write_json(root, "cand.json", cand)
            md_path = root / "out" / "report.md"
            json_path = root / "out" / "report.json"

            rc = check_perf_regression.main(
                [
                    "--baseline",
                    str(b_path),
                    "--candidate",
                    str(c_path),
                    "--max-p95-ratio",
                    "1.5",
                    "--min-p95-delta-ms",
                    "5.0",
                    "--markdown-out",
                    str(md_path),
                    "--json-out",
                    str(json_path),
                ]
            )
            self.assertEqual(rc, 0)
            self.assertTrue(md_path.is_file())
            self.assertTrue(json_path.is_file())
            report = json.loads(json_path.read_text(encoding="utf-8"))
            self.assertTrue(report["passed"])
            self.assertIn("**PASS**", md_path.read_text(encoding="utf-8"))

    def test_overall_and_endpoint_p95_regression_fail(self) -> None:
        base = sample_summary()
        cand = copy.deepcopy(base)
        cand["overall"]["p95_ms"] = 12.0  # > max(4.0*1.5, 4.0+5.0) = 9.0
        cand["endpoints"]["tickets_search"]["p95_ms"] = 15.0  # > max(6.0*1.5, 6.0+5.0) = 11.0

        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            b_path = self._write_json(root, "base.json", base)
            c_path = self._write_json(root, "cand.json", cand)
            md_path = root / "report.md"
            json_path = root / "report.json"

            rc = check_perf_regression.main(
                [
                    "--baseline",
                    str(b_path),
                    "--candidate",
                    str(c_path),
                    "--markdown-out",
                    str(md_path),
                    "--json-out",
                    str(json_path),
                ]
            )
            self.assertEqual(rc, 1)
            report = json.loads(json_path.read_text(encoding="utf-8"))
            self.assertFalse(report["passed"])
            self.assertEqual(len(report["failures"]), 2)
            self.assertIn("**FAIL**", md_path.read_text(encoding="utf-8"))

    def test_error_rate_failures_overall_and_endpoint(self) -> None:
        base = sample_summary()
        cand = copy.deepcopy(base)
        cand["overall"]["error_rate"] = 0.02
        cand["endpoints"]["health"]["error_rate"] = 0.05

        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            b_path = self._write_json(root, "base.json", base)
            c_path = self._write_json(root, "cand.json", cand)
            json_path = root / "report.json"

            rc = check_perf_regression.main(
                [
                    "--baseline",
                    str(b_path),
                    "--candidate",
                    str(c_path),
                    "--max-error-rate",
                    "0.01",
                    "--json-out",
                    str(json_path),
                ]
            )
            self.assertEqual(rc, 1)
            report = json.loads(json_path.read_text(encoding="utf-8"))
            self.assertEqual(len(report["failures"]), 2)

    def test_missing_endpoint_strict_vs_allowed(self) -> None:
        base = sample_summary()
        cand = copy.deepcopy(base)
        del cand["endpoints"]["tickets_search"]

        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            b_path = self._write_json(root, "base.json", base)
            c_path = self._write_json(root, "cand.json", cand)

            rc_fail = check_perf_regression.main(
                ["--baseline", str(b_path), "--candidate", str(c_path)]
            )
            self.assertEqual(rc_fail, 1)

            rc_pass = check_perf_regression.main(
                [
                    "--baseline",
                    str(b_path),
                    "--candidate",
                    str(c_path),
                    "--allow-missing-endpoints",
                ]
            )
            self.assertEqual(rc_pass, 0)

    def test_raw_k6_summary_ingestion(self) -> None:
        base = sample_summary()
        raw_k6 = sample_raw_k6()

        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            b_path = self._write_json(root, "base.json", base)
            c_path = self._write_json(root, "raw.json", raw_k6)
            json_path = root / "report.json"

            rc = check_perf_regression.main(
                [
                    "--baseline",
                    str(b_path),
                    "--candidate",
                    str(c_path),
                    "--json-out",
                    str(json_path),
                ]
            )
            self.assertEqual(rc, 0)
            report = json.loads(json_path.read_text(encoding="utf-8"))
            self.assertEqual(report["overall"]["candidate_p95_ms"], 3.5)

    def test_missing_file_returns_exit_2(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            b_path = self._write_json(root, "base.json", sample_summary())
            rc = check_perf_regression.main(
                ["--baseline", str(b_path), "--candidate", str(root / "nope.json")]
            )
            self.assertEqual(rc, 2)


if __name__ == "__main__":
    unittest.main()
