#!/usr/bin/env python3
"""Tests of tools/coverage.py (Section 13.3.3 checks 1, 3, 4, 5, 7 and 8).

Run from the repository root:

    python3 -I tools/coverage_test.py

Each test copies docs/specification/ to a temporary root, changes one row
and expects the problem of one check.
"""
import contextlib
import importlib.util
import io
import os
import shutil
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.dirname(HERE)
SPEC = os.path.join(ROOT, "docs", "specification")

# No __pycache__ directory in tools/ from the import below.
sys.dont_write_bytecode = True
_spec = importlib.util.spec_from_file_location("coverage_tool", os.path.join(HERE, "coverage.py"))
coverage = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(coverage)


class CoverageTest(unittest.TestCase):
    def setUp(self):
        self.root = tempfile.mkdtemp()
        shutil.copytree(SPEC, os.path.join(self.root, "docs", "specification"))

    def tearDown(self):
        shutil.rmtree(self.root)

    def edit(self, name, old, new):
        path = os.path.join(self.root, "docs", "specification", name)
        with open(path, encoding="utf-8") as handle:
            text = handle.read()
        self.assertEqual(text.count(old), 1, f"{name}: {old!r} is not in the file exactly once")
        with open(path, "w", encoding="utf-8") as handle:
            handle.write(text.replace(old, new))

    def problems(self):
        problems, _ = coverage.check(self.root)
        return problems

    def assertProblem(self, prefix, part):
        found = [p for p in self.problems() if p.startswith(prefix) and part in p]
        self.assertTrue(found, f"no problem {prefix} ... {part}: {self.problems()}")

    def test_specification_passes(self):
        """Section 13.3.3: the specification of the repository passes each check."""
        self.assertEqual(self.problems(), [])

    def test_check1_requirement_without_test(self):
        """Check 1: each FR and NFR of Section 1.3 and 1.4 is in a catalogue row."""
        row = "| FR-PLAT-004 |"
        path = os.path.join(self.root, "docs", "specification", coverage.REQ_FILE)
        with open(path, encoding="utf-8") as handle:
            line = next(l for l in handle.read().split("\n") if l.startswith(row))
        self.edit(coverage.REQ_FILE, line, line + "\n" + line.replace("FR-PLAT-004", "FR-PLAT-099"))
        self.assertProblem("check 1:", "FR-PLAT-099")
        self.assertProblem("check 4:", "FR-PLAT-099 has no row in the matrix")

    def test_check3_level(self):
        """Check 3: a test at the level of the column Verification (Section 13.1.1)."""
        path = os.path.join(self.root, "docs", "specification", coverage.REQ_FILE)
        with open(path, encoding="utf-8") as handle:
            line = next(l for l in handle.read().split("\n") if l.startswith("| FR-PLAT-004 |"))
        self.assertTrue(line.endswith("(unit) |"), line)
        self.edit(coverage.REQ_FILE, line, line[: -len("(unit) |")] + "(end-to-end) |")
        self.assertProblem("check 3:", "FR-PLAT-004 has no test at the level end-to-end")

    def test_check3_named_test(self):
        """Check 3: a named test must be in the list of the requirement."""
        self.edit(coverage.REQ_FILE, "| ADR-008, ADR-009 | Section 11.3 | T13, T14, V1 |",
                  "| ADR-008, ADR-009 | Section 11.3 | T13, T14, V2 |")
        self.assertProblem("check 3:", "NFR-SEC-003 names the test V2")

    def test_check4_matrix(self):
        """Check 4: matrix test IDs exist, and the matrix equals the catalogue."""
        self.edit(coverage.TEST_FILE, "| FR-PLAT-004 | M1 | pass | UT-01 |", "| FR-PLAT-004 | M1 | pass | UT-01, UT-99 |")
        self.assertProblem("check 4:", "names UT-99, which is not in the catalogue")
        self.assertProblem("check 4:", "FR-PLAT-004: the matrix gives UT-01, UT-99")

    def test_check5_kept_and_unique(self):
        """Check 5: T1 to T14, V1 to V3, D1 to D4, and no test ID two times."""
        self.edit(coverage.TEST_FILE, "| T7 | IPv6 DAD time |", "| T15 | IPv6 DAD time |")
        self.edit(coverage.TEST_FILE, "| V3 | Read-only tier |", "| V2 | Read-only tier |")
        self.assertProblem("check 5:", "the kept test T7")
        self.assertProblem("check 5:", "test V2 has two catalogue rows")

    def test_check7_security_rows(self):
        """Check 7: ST-01 to ST-19 are the "New" rows of Section 11.14 in order."""
        self.edit(coverage.SEC_FILE, "| Webhook replay | The same delivery ID", "| Webhook replays | The same delivery ID")
        self.assertProblem("check 7:", "Webhook replays")

    def test_check8_due(self):
        """Check 8: a listed test is due at the milestone of the requirement or earlier (ADR-031)."""
        self.edit(coverage.TEST_FILE, "| FR-PLAT-004 | M1 | pass | UT-01 |", "| FR-PLAT-004 | M0 | pass | UT-01 |")
        self.assertProblem("check 8:", "FR-PLAT-004 (M0)")

    def test_main_exit_code(self):
        """The exit code is 1 if a check fails, else 0."""
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            self.assertEqual(coverage.main(["coverage.py", self.root]), 0)
            self.edit(coverage.TEST_FILE, "| FR-PLAT-004 | M1 | pass | UT-01 |", "| FR-PLAT-004 | M0 | pass | UT-01 |")
            self.assertEqual(coverage.main(["coverage.py", self.root]), 1)
        self.assertIn("PROBLEM: check 8: FR-PLAT-004 (M0)", out.getvalue())


if __name__ == "__main__":
    unittest.main()
