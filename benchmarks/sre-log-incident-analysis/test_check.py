"""Local unit tests for check.py. Not staged into any container.

Run from the repository root:
    python3 -m unittest discover -s benchmarks/sre-log-incident-analysis -p test_check.py -v
"""

import copy
import json
import re
import subprocess
import sys
import tempfile
import unittest
from datetime import datetime
from pathlib import Path

HERE = Path(__file__).resolve().parent
CHECK = HERE / "check.py"
sys.path.insert(0, str(HERE))
import check  # noqa: E402

CHECK_NAMES = list(check.CHECKS)
REFERENCE = {
    "root_cause": "LDAP_DIRECTORY_UNREACHABLE",
    "first_failure": {"timestamp": "2026-03-14T02:03:10.412Z", "component": "nslcd"},
    "incident_window": {"start": "2026-03-14T03:04:47+01:00", "end": "2026-03-14T03:40:18+01:00"},
    "error_counts": {"system": 7, "app": 10, "nginx": 26},
    "summary": "dir01 became unreachable from app01; svc-orders could not bind, so orders-api returned 503 until the directory recovered.",
}


def run_checks(report_text):
    """Return {check name: passed} for a report.json content (None means no file)."""
    with tempfile.TemporaryDirectory() as workspace:
        if report_text is not None:
            Path(workspace, "report.json").write_text(report_text, encoding="utf-8")
        return {
            name: subprocess.run([sys.executable, "-I", str(CHECK), name], cwd=workspace,
                                 capture_output=True).returncode == 0
            for name in CHECK_NAMES
        }


def with_change(path, value):
    report = copy.deepcopy(REFERENCE)
    target = report
    for key in path[:-1]:
        target = target[key]
    target[path[-1]] = value
    return json.dumps(report)


class ReportTests(unittest.TestCase):
    def assertOnlyFails(self, report_text, failing):
        results = run_checks(report_text)
        self.assertEqual({n for n, ok in results.items() if not ok}, set(failing), results)

    def test_reference_report_passes_everything(self):
        self.assertOnlyFails(json.dumps(REFERENCE), [])

    def test_missing_empty_or_malformed_report_fails_everything(self):
        for text in (None, "", "{not json", "[]", '"report"', "null"):
            with self.subTest(text=text):
                self.assertOnlyFails(text, CHECK_NAMES)

    def test_each_wrong_field_fails_only_its_own_check(self):
        cases = {
            "root_cause": [(("root_cause",), "DNS_RESOLUTION_FAILURE")],
            "first_failure": [(("first_failure", "component"), "auth-client"),
                              (("first_failure", "timestamp"), "2026-03-14T02:04:45.318Z")],
            "incident_window": [(("incident_window", "start"), "2026-03-14T02:03:10.412Z"),
                                (("incident_window", "end"), "2026-03-14T02:35:15.374Z")],
            "error_counts": [(("error_counts", "nginx"), 27), (("error_counts", "app"), 9)],
        }
        for failing, changes in cases.items():
            for path, value in changes:
                with self.subTest(path=path, value=value):
                    self.assertOnlyFails(with_change(path, value), [failing])

    def test_end_outside_tolerance_fails_but_inside_passes(self):
        self.assertOnlyFails(with_change(("incident_window", "end"), "2026-03-14T02:40:48Z"), [])
        self.assertOnlyFails(with_change(("incident_window", "end"), "2026-03-14T02:40:49Z"), ["incident_window"])

    def test_formatting_variations_do_not_fail(self):
        reordered = {k: REFERENCE[k] for k in reversed(list(REFERENCE))}
        reordered["error_counts"] = {"nginx": 26, "app": 10, "system": 7}
        self.assertOnlyFails(json.dumps(reordered, indent=4) + "\n\n", [])
        shifted = copy.deepcopy(REFERENCE)
        shifted["first_failure"]["timestamp"] = "2026-03-13T21:03:10.412-05:00"
        shifted["incident_window"] = {"start": "2026-03-14T02:04:47.000+00:00", "end": "2026-03-14T02:40:18Z"}
        shifted["extra_notes"] = "ignored"
        self.assertOnlyFails(json.dumps(shifted, separators=(",", ":")), [])

    def test_booleans_and_strings_are_not_counts(self):
        self.assertOnlyFails(with_change(("error_counts", "system"), True), ["schema", "error_counts"])
        self.assertOnlyFails(with_change(("error_counts", "app"), "10"), ["schema", "error_counts"])

    def test_missing_or_extra_count_keys_fail(self):
        self.assertOnlyFails(with_change(("error_counts",), {"system": 7, "app": 10}), ["schema", "error_counts"])
        extra = {"system": 7, "app": 10, "nginx": 26, "db": 0}
        self.assertOnlyFails(with_change(("error_counts",), extra), ["schema", "error_counts"])

    def test_naive_or_invalid_timestamps_fail(self):
        for value in ("2026-03-14T02:03:10.412", "14/Mar/2026:02:03:10", 1773453790):
            with self.subTest(value=value):
                self.assertOnlyFails(with_change(("first_failure", "timestamp"), value), ["schema", "first_failure"])

    def test_blank_summary_fails_only_schema(self):
        self.assertOnlyFails(with_change(("summary",), "   "), ["schema"])


class FixtureTests(unittest.TestCase):
    """Recompute the expected answer from logs/ so fixtures and check.py cannot drift."""

    def lines(self, name):
        return (HERE / "logs" / name).read_text(encoding="utf-8").splitlines()

    def test_error_counts_match_fixtures(self):
        system = sum(re.match(r"\S+ app01 [^:]+: (ERROR|CRITICAL) ", l) is not None for l in self.lines("system.log"))
        app = sum(l.split()[1] in ("ERROR", "CRITICAL") for l in self.lines("app.log"))
        nginx = sum(re.search(r'" 5\d\d ', l) is not None for l in self.lines("nginx-access.log"))
        self.assertEqual({"system": system, "app": app, "nginx": nginx}, check.EXPECTED_COUNTS)

    def test_first_failure_and_window_match_fixtures(self):
        ldap = [l for l in self.lines("system.log") if "nslcd" in l and " ERROR " in l]
        first = datetime.fromisoformat(ldap[0].split()[0])
        self.assertEqual(first, datetime.fromisoformat(check.EXPECTED_FIRST_FAILURE[0]))
        server_errors = [datetime.strptime(re.search(r"\[(.+?)\]", l).group(1), "%d/%b/%Y:%H:%M:%S %z")
                         for l in self.lines("nginx-access.log") if re.search(r'" 5\d\d ', l)]
        after = [t for t in server_errors if t >= first]
        expected = tuple(datetime.fromisoformat(t) for t in check.EXPECTED_WINDOW)
        self.assertEqual((after[0], server_errors[-1]), expected)
        self.assertGreater(after[0] - first, 2 * check.WINDOW_TOLERANCE, "start must not overlap first_failure")


class CampaignTests(unittest.TestCase):
    def test_campaigns_share_the_task_and_stage_only_logs_and_check(self):
        tasks = []
        for path in sorted(HERE.glob("campaign*.json")):
            task = json.loads(path.read_text(encoding="utf-8"))["tasks"][0]
            self.assertEqual(task["attachments"], [{"source": "logs", "target": "logs"}], path.name)
            self.assertEqual(task["evaluation"]["files"], [{"source": "check.py", "target": "check.py"}], path.name)
            commands = [t["command"][-1] for t in task["evaluation"]["tests"]]
            self.assertEqual(commands, CHECK_NAMES, path.name)
            task.pop("image")
            tasks.append(task)
        self.assertEqual(len(tasks), 3)
        self.assertTrue(all(t == tasks[0] for t in tasks), "campaign tasks differ beyond the agent image")
        self.assertEqual(sum(t["score"] for t in tasks[0]["evaluation"]["tests"]), 12)


if __name__ == "__main__":
    unittest.main()
