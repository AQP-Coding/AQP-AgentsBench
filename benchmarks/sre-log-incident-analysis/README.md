# sre-log-incident-analysis

Implementation task, simple category: **1 prompt + 1 attachment directory, no repository**. Domain: SRE / log triage.

The agent receives three log files from a synthetic incident and must write `report.json` with the root cause, the first failure, the incident window and per-file error counts. Each field is checked deterministically; summary prose is not scored.

## Inputs

| Input | Value |
|---|---|
| Prompt | Inline in each campaign file (identical task in all three) |
| Attachment | `logs/` → `logs/` (`system.log`, `app.log`, `nginx-access.log`, 93 lines) |
| Campaigns | `campaign.json` (Pi via OpenRouter), `campaign-antigravity.json`, `campaign-claude-code.json` |

All logs are synthetic: hosts use `example.internal`, IPs are private or documentation ranges, and no real or personal data is included. Each file uses a different timezone: `system.log` UTC (`Z`), `app.log` `-05:00`, `nginx-access.log` `+01:00`.

## Scenario and expected answer

At 02:03:10.412Z `nslcd` on `app01` loses the LDAP directory `dir01`. When the `svc-orders` token expires at 02:04:45Z, `orders-api` cannot re-bind, so the database pool has no credentials and readiness fails. The load balancer returns 503 from 02:04:47Z until the directory comes back (last 503 at 02:40:18Z).

| Field | Expected | Why |
|---|---|---|
| `root_cause` | `LDAP_DIRECTORY_UNREACHABLE` | Everything else in the incident follows from the failed LDAP bind. |
| `first_failure` | `2026-03-14T02:03:10.412Z`, `nslcd` | First line reporting the root cause. `auth-client`, `db-pool` and `orders-api` errors are downstream symptoms. |
| `incident_window` | `02:04:47Z` → `02:40:18Z` | First 5xx at or after `first_failure`; last 5xx in the log. The start is 97 s after `first_failure`, more than three times the tolerance, so the two fields score different facts. |
| `error_counts` | `system` 7, `app` 10, `nginx` 26 | All ERROR/CRITICAL lines (WARN excluded) and all 5xx responses (4xx excluded), including unrelated ones. |

Distractors that are not the cause: an `ntpd` DNS failure (01:50Z, resolved about 30 s later), a slow export query with its own 500 (01:12Z), a TLS certificate expiry WARN, a `/var` disk-usage WARN, a USB kernel error, a transient Redis reset during the outage, and failed SSH logins. `DNS_RESOLUTION_FAILURE`, `TLS_CERTIFICATE_EXPIRED`, `DISK_FULL`, `CACHE_UNAVAILABLE`, `DATABASE_POOL_EXHAUSTED` and `SLOW_REPORT_QUERY` are in the closed list because of them.

## Evaluation

`check.py <name>` runs one independently scored check from the workspace (12 points total):

| Test | Score | Passes when |
|---|---|---|
| `report-schema` | 1 | `report.json` is a JSON object with the required keys, timestamps are ISO-8601 with an offset, `error_counts` has exactly `system`/`app`/`nginx` with integer values, and `summary` is non-empty |
| `root-cause` | 4 | `root_cause` equals the expected code |
| `first-failure` | 3 | component matches and timestamp is within 1 s |
| `incident-window` | 2 | start and end are each within 30 s |
| `error-counts` | 2 | all three counts are exact |

Any offset is accepted because timestamps are compared after normalization. Naive timestamps, booleans in `error_counts` and non-object reports fail. Extra top-level keys are ignored. The reference report scores 12/12; an empty workspace scores 0.

Evaluator constraints: Python 3.11 standard library only (the evaluator image has no PyYAML), no Docker, no network. `report.json` is read with `json.loads` only; nothing from the workspace is executed or imported.

## Checker tests

`test_check.py` is not staged into either container: the campaigns stage only `logs/` as attachments and `check.py` as evaluation files. Run it from the repository root:

```sh
python3 -m unittest discover -s benchmarks/sre-log-incident-analysis -p test_check.py -v
```

It covers the reference report, missing, empty and malformed reports, one wrong field at a time, formatting and offset variations, boolean and naive-timestamp rejection, and the tolerance boundary. It also recomputes the expected values from `logs/` and checks that the three campaigns define the same task.
