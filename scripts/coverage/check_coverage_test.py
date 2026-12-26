#!/usr/bin/env python3
"""Unit tests for check_coverage.py."""

from __future__ import annotations

import json
import sys
import tempfile
import unittest
from pathlib import Path

SCRIPT_DIR = Path(__file__).resolve().parent
if str(SCRIPT_DIR) not in sys.path:
    sys.path.insert(0, str(SCRIPT_DIR))

import check_coverage  # noqa: E402


class CheckCoverageTests(unittest.TestCase):
    def _write_targets(self, root: Path) -> Path:
        targets = {
            "active_release": "0.13.0",
            "target_rc": "1.0.0-rc",
            "target_rc_pct": 85.0,
            "milestones": [
                {"release": "0.13.0", "min_coverage_pct": 55.0, "note": "Baseline"},
                {"release": "0.14.0", "min_coverage_pct": 60.0, "note": "Step 1"},
                {"release": "1.0.0-rc", "min_coverage_pct": 85.0, "note": "RC goal"},
            ],
        }
        p = root / "targets.json"
        p.write_text(json.dumps(targets), encoding="utf-8")
        return p

    def test_merge_sums_overlapping_and_preserves_unique_blocks(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            p1 = root / "unit.out"
            p2 = root / "int.out"
            merged = root / "merged.out"

            p1.write_text(
                "mode: atomic\n"
                "github.com/goatkit/goatflow/internal/a/a.go:10.1,12.2 4 1\n"
                "github.com/goatkit/goatflow/internal/a/a.go:14.1,16.2 6 0\n",
                encoding="utf-8",
            )
            p2.write_text(
                "mode: atomic\n"
                "github.com/goatkit/goatflow/internal/a/a.go:10.1,12.2 4 2\n"
                "github.com/goatkit/goatflow/internal/a/a.go:14.1,16.2 6 3\n"
                "github.com/goatkit/goatflow/internal/b/b.go:5.1,8.2 10 0\n",
                encoding="utf-8",
            )

            rc = check_coverage.main(["--merge", str(merged), str(p1), str(p2)])
            self.assertEqual(rc, 0)
            mode, blocks = check_coverage.parse_coverprofile(merged)
            self.assertEqual(mode, "atomic")
            self.assertEqual(
                blocks[("github.com/goatkit/goatflow/internal/a/a.go:10.1,12.2", 4)], 3
            )
            self.assertEqual(
                blocks[("github.com/goatkit/goatflow/internal/a/a.go:14.1,16.2", 6)], 3
            )
            self.assertEqual(
                blocks[("github.com/goatkit/goatflow/internal/b/b.go:5.1,8.2", 10)], 0
            )

            summary = check_coverage.summarize_profile(
                blocks, "github.com/goatkit/goatflow"
            )
            # 10 covered out of 20 total = 50.0%
            self.assertEqual(summary["covered_statements"], 10)
            self.assertEqual(summary["total_statements"], 20)
            self.assertEqual(summary["coverage_pct"], 50.0)
            self.assertEqual(summary["packages"][0]["package"], "internal/b")
            self.assertEqual(summary["packages"][0]["coverage_pct"], 0.0)

    def test_pass_and_fail_thresholds_with_reports(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            targets = self._write_targets(root)
            unit = root / "unit.out"
            integ = root / "int.out"
            comb = root / "comb.out"
            md_out = root / "summary.md"
            json_out = root / "summary.json"

            unit.write_text(
                "mode: atomic\n"
                "github.com/goatkit/goatflow/internal/x/x.go:1.1,5.2 60 1\n"
                "github.com/goatkit/goatflow/internal/x/x.go:6.1,9.2 40 0\n",
                encoding="utf-8",
            )
            integ.write_text(
                "mode: atomic\n"
                "github.com/goatkit/goatflow/internal/x/x.go:6.1,9.2 40 1\n",
                encoding="utf-8",
            )
            comb.write_text(
                "mode: atomic\n"
                "github.com/goatkit/goatflow/internal/x/x.go:1.1,5.2 60 1\n"
                "github.com/goatkit/goatflow/internal/x/x.go:6.1,9.2 40 1\n",
                encoding="utf-8",
            )

            rc_pass = check_coverage.main(
                [
                    "--profile",
                    str(comb),
                    "--unit-profile",
                    str(unit),
                    "--integration-profile",
                    str(integ),
                    "--targets",
                    str(targets),
                    "--markdown-out",
                    str(md_out),
                    "--json-out",
                    str(json_out),
                ]
            )
            self.assertEqual(rc_pass, 0)
            payload = json.loads(json_out.read_text(encoding="utf-8"))
            self.assertTrue(payload["passed"])
            self.assertEqual(payload["combined"]["coverage_pct"], 100.0)
            self.assertEqual(payload["unit"]["coverage_pct"], 60.0)
            self.assertIn("**PASS**", md_out.read_text(encoding="utf-8"))

            # Fail when evaluating unit profile (60%) against 0.13.0 floor overridden to 65%
            rc_fail = check_coverage.main(
                [
                    "--profile",
                    str(unit),
                    "--targets",
                    str(targets),
                    "--min-coverage",
                    "65.0",
                    "--markdown-out",
                    str(md_out),
                    "--json-out",
                    str(json_out),
                ]
            )
            self.assertEqual(rc_fail, 1)
            fail_payload = json.loads(json_out.read_text(encoding="utf-8"))
            self.assertFalse(fail_payload["passed"])
            self.assertIn("**FAIL**", md_out.read_text(encoding="utf-8"))

    def test_real_targets_resolve_active_release_floor(self) -> None:
        # Regression: active_release in the shipped targets file must track the
        # current release (0.20.0, floor 75.0), not a stale earlier release.
        # Makefile test-coverage-check passes no --release override, so
        # resolve_floor() falls back to active_release.
        real_targets = SCRIPT_DIR.parent.parent / "docs" / "testing" / "coverage-targets.json"
        release, floor, _milestones = check_coverage.resolve_floor(real_targets, None, None)
        self.assertEqual(release, "0.20.0")
        self.assertEqual(floor, 75.0)

    def test_release_override_and_missing_input(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            targets = self._write_targets(root)
            prof = root / "prof.out"
            prof.write_text(
                "mode: atomic\n"
                "github.com/goatkit/goatflow/internal/x/x.go:1.1,5.2 58 1\n"
                "github.com/goatkit/goatflow/internal/x/x.go:6.1,9.2 42 0\n",
                encoding="utf-8",
            )
            # 58% passes 0.13.0 (55%) but fails 0.14.0 (60%)
            self.assertEqual(
                check_coverage.main(
                    ["--profile", str(prof), "--targets", str(targets), "--release", "0.14.0"]
                ),
                1,
            )
            self.assertEqual(
                check_coverage.main(
                    ["--profile", str(root / "missing.out"), "--targets", str(targets)]
                ),
                2,
            )


if __name__ == "__main__":
    unittest.main()
