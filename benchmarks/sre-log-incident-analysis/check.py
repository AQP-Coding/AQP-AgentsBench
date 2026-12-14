"""Hidden checks for sre-log-incident-analysis: one scored unit per invocation.

Usage: python check.py <schema|root_cause|first_failure|incident_window|error_counts>
Runs from the evaluated workspace and reads report.json strictly as JSON data.
Exit 0 means passed; an AssertionError or any other exception means failed.
"""

import json
import sys
from datetime import datetime, timedelta
from pathlib import Path

EXPECTED_ROOT_CAUSE = "LDAP_DIRECTORY_UNREACHABLE"
EXPECTED_FIRST_FAILURE = ("2026-03-14T02:03:10.412+00:00", "nslcd")
EXPECTED_WINDOW = ("2026-03-14T02:04:47+00:00", "2026-03-14T02:40:18+00:00")
EXPECTED_COUNTS = {"system": 7, "app": 10, "nginx": 26}
FIRST_FAILURE_TOLERANCE = timedelta(seconds=1)
WINDOW_TOLERANCE = timedelta(seconds=30)
REQUIRED_KEYS = {"root_cause", "first_failure", "incident_window", "error_counts", "summary"}


def load_report():
    data = json.loads(Path("report.json").read_text(encoding="utf-8"))
    assert isinstance(data, dict), "report.json must contain a JSON object"
    return data


def parse_timestamp(value):
    assert isinstance(value, str), "timestamps must be strings"
    parsed = datetime.fromisoformat(value)
    assert parsed.utcoffset() is not None, f"timestamp without timezone offset: {value!r}"
    return parsed


def is_int(value):
    return isinstance(value, int) and not isinstance(value, bool)


def close(actual, expected, tolerance):
    return abs(parse_timestamp(actual) - datetime.fromisoformat(expected)) <= tolerance


def check_schema(report):
    assert REQUIRED_KEYS <= report.keys(), f"missing keys: {sorted(REQUIRED_KEYS - report.keys())}"
    assert isinstance(report["root_cause"], str)
    first = report["first_failure"]
    assert isinstance(first, dict) and isinstance(first.get("component"), str)
    parse_timestamp(first.get("timestamp"))
    window = report["incident_window"]
    assert isinstance(window, dict)
    parse_timestamp(window.get("start"))
    parse_timestamp(window.get("end"))
    counts = report["error_counts"]
    assert isinstance(counts, dict) and set(counts) == set(EXPECTED_COUNTS)
    assert all(is_int(v) for v in counts.values()), "error counts must be integers"
    assert isinstance(report["summary"], str) and report["summary"].strip(), "summary must be non-empty"


def check_root_cause(report):
    assert report["root_cause"] == EXPECTED_ROOT_CAUSE


def check_first_failure(report):
    first = report["first_failure"]
    expected_time, expected_component = EXPECTED_FIRST_FAILURE
    assert first["component"] == expected_component
    assert close(first["timestamp"], expected_time, FIRST_FAILURE_TOLERANCE)


def check_incident_window(report):
    window = report["incident_window"]
    assert close(window["start"], EXPECTED_WINDOW[0], WINDOW_TOLERANCE)
    assert close(window["end"], EXPECTED_WINDOW[1], WINDOW_TOLERANCE)


def check_error_counts(report):
    counts = report["error_counts"]
    assert isinstance(counts, dict) and set(counts) == set(EXPECTED_COUNTS)
    for key, expected in EXPECTED_COUNTS.items():
        assert is_int(counts[key]) and counts[key] == expected, f"{key}: {counts[key]!r} != {expected}"


CHECKS = {
    "schema": check_schema,
    "root_cause": check_root_cause,
    "first_failure": check_first_failure,
    "incident_window": check_incident_window,
    "error_counts": check_error_counts,
}

if __name__ == "__main__":
    if len(sys.argv) != 2 or sys.argv[1] not in CHECKS:
        raise SystemExit(f"usage: check.py <{'|'.join(CHECKS)}>")
    CHECKS[sys.argv[1]](load_report())
    print(f"{sys.argv[1]}: passed")
