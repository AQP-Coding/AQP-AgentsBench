# AQP-AgentsBench

Local, outcome-based coding-agent benchmarks for **Linux x86_64**. Run task matrices across Pi, OpenCode, models, harness configurations, and repeated trials. Keep results and workspaces on your machine.

**Status:** Go engine migration. Deterministic Go tests and an offline simulation exercise the platform; local Docker integration tests are opt-in. Real agent/OpenRouter and Gentle-ai compatibility still need a separately authorized smoke test. The existing web dashboard is retained; a TUI is a separate phase. Subagent measurements are limited to identities exposed by the agent/harness—missing attribution is never fabricated.

## Quick start: no model key, Docker, or paid calls

Requires Go 1.26 or later. The retained offline Python verifier also requires host Python 3.11 or later. From the repository root:

```bash
go run ./cmd/aqp-bench --artifacts /tmp/aqp-demo demo
go run ./cmd/aqp-bench --artifacts /tmp/aqp-demo list
go run ./cmd/aqp-bench --artifacts /tmp/aqp-demo dashboard
go run ./cmd/aqp-bench --artifacts /tmp/aqp-demo tui
```

Open `http://127.0.0.1:8765` for the dashboard, or use `tui` in an interactive terminal ([docs/tui.md](docs/tui.md)). The demo reads an original CSV attachment, simulates an agent writing a report, forwards one request to a local mock provider, runs two hidden weighted checks separately, and retains results. It is explicitly marked `simulation: true`; it is **not** evidence that a real coding agent works.

### Verification levels

| Check | What it proves | Boundary |
|---|---|---|
| `demo` | Orchestration, local gateway, verifiers and persistence; the CSV example earns 5/5 points | Simulated agent and provider; no Docker |
| Docker gateway probe | Actual container-to-Go-gateway reachability, capability checks and accounting against a local mock | No real agent or provider |
| Live `run` | One configured agent/model/task path, including its final-state checks | Billable; does not exhaust failure, dialog or subagent cases |

Run the [Docker gateway probe](docs/gateway.md#protocol-evidence-and-verification) before a paid smoke test, especially on WSL/Docker Desktop. The bundled manifest's placeholder image/model must be replaced for a live run.

For an installed CLI, use `go install ./cmd/aqp-bench`, add your Go binary directory to `PATH`, then replace `go run ./cmd/aqp-bench` with `aqp-bench`. The host engine uses Go, the supported Moby Docker SDK and a pure-Go SQLite driver. Python remains for selected benchmark verifiers/task fixtures, not host engine modules or host engine unit tests. Existing manifests and retained SQLite/JSON/JSONL data keep their formats.

## Run a real campaign

1. Prepare local Linux x86_64 Docker images containing the required tools and supported agent version. Start with the [Python/Pi/Gentle image](images/README.md). Images must run as your UID/GID; the platform never pulls images or installs agents implicitly.
2. Write a [version 1 JSON manifest](docs/manifests.md). The bundled [demo manifest](aqp_bench/example/campaign.json) illustrates the shape but its placeholder image/model are **not** live settings.
3. Validate without model calls or Docker:

   ```bash
   go run ./cmd/aqp-bench validate campaign.json
   ```

4. Supply your OpenRouter key in an explicitly selected environment variable, then launch:

   ```bash
   go run ./cmd/aqp-bench --artifacts .aqp-bench run campaign.json --api-key-env OPENROUTER_API_KEY
   ```

   For Antigravity Google AI Pro campaigns (`kind: "antigravity"`), pass `--allow-container-oauth` instead (no OpenRouter key is required for Antigravity-only campaigns). Each run prints a security warning and prompts for an ephemeral per-run Google OAuth login inside the container tmpfs after `task.setup`, bypassing the OpenRouter gateway (`cost_usd: null`). Review the weaker trust boundary in [security boundaries](docs/security.md#antigravity-google-ai-pro---allow-container-oauth) and use a dedicated benchmark-only Google account; `test1` passed 5/5 live with `gemini-4-hydrogen-low`, while broader tasks and `gentle-ai` inside Antigravity containers remain unverified.

   Claude Code campaigns (`kind: "claude-code"`, Claude Pro/Max or Team subscription) use the same `--allow-container-oauth` flag and need no OpenRouter key when every agent is `claude-code`. Each run prints a warning, then asks you to open a `claude.ai` login URL and paste the code for an ephemeral per-run `claude auth login` inside the container after `task.setup`; the runner logs out and wipes the login before teardown. Read the [Claude Code security boundary](docs/security.md#claude-code-subscription---allow-container-oauth), including the terms-of-service notes, and use a dedicated account or an isolated Team seat. `test1` passed 5/5 live with `haiku` on a Team seat; broader tasks and `gentle-ai` inside Claude Code containers remain unverified.

   This command makes real, potentially billable model requests. All Pi/OpenCode main/child model configuration must use the benchmark gateway. The actual OpenRouter key stays on the host; containers get an ephemeral gateway capability. Only local Docker Unix sockets are supported, not remote Docker contexts.

5. Monitor with a second terminal running `dashboard` against the same artifact directory. The dashboard polls live state and, by default, still cannot start, stop, or answer runs. Execution is opt-in via `aqp-bench dashboard --enable-launch`, which adds a CSRF-protected `POST /api/launch` and bounded server-owned background jobs; without the flag the dashboard remains read-only. With launch enabled, `GET /` embeds the per-process token as `<meta name="csrf-token">` (there is no token endpoint), and `/api/catalog` reports `launch_enabled`. Reusing an `idempotency_key` with the same request replays the job; reusing it for a different `benchmark_id` or `model` returns `409 Conflict`. Finished jobs are kept in memory only up to a bounded count. With launch enabled, the browser shows benchmark/model selectors, a preview with planned runs and reported limits, and a launch button that uses the embedded CSRF token; live execution is billable and cost limits are best-effort. Run IDs are shown as seven-character prefixes while full IDs remain the option values and are shown in run details. A read-only `/api/catalog` endpoint lists discovered campaigns, available models, and non-sensitive preview metadata without exposing server paths.

## Terminal UI

`aqp-bench tui` opens a full-screen terminal UI over the same artifact directory: a live runs list with filtering, readable run reports, a live agent view, questions and stop, and launching benchmark campaigns (`l`; `--api-key-env` and `--allow-container-oauth` work as for `run`, and container login codes are entered in the TUI). It reads the local store directly and needs an interactive terminal; see [docs/tui.md](docs/tui.md) for keys, supported sizes and `NO_COLOR`.

## Human input and stopping

Keep the campaign terminal running. In another terminal using the same `--artifacts` directory:

`RUN_ID` and `REQUEST_ID` below are placeholders, not literal identifiers. `list` and `questions` print the run ID (the full ID appears in `show`, and the first eight characters in tables) and each request ID next to a ready-to-run `answer` command. Set `ARTIFACTS` to the exact directory selected for the run.

Commands print human-readable text: local `DD/MM/YYYY hh:mm:ss` timestamps, readable durations and token counts, status words, and the score first, with color only on a color-capable terminal (never with `NO_COLOR` or when piped). Add `--json` to `validate`, `run`, `demo`, `list`, `show`, `stop`, `questions`, `answer`, or `rerun` to print the stored JSON record instead, for scripts (for example `list --json` gives `[].id`, `questions --json` gives `[].run_id` and `[].id`). The SQLite store remains the only stored form of results; text is rendered from it each time.

```bash
ARTIFACTS=.aqp-bench
go run ./cmd/aqp-bench --artifacts "$ARTIFACTS" list
go run ./cmd/aqp-bench --artifacts "$ARTIFACTS" questions
go run ./cmd/aqp-bench --artifacts "$ARTIFACTS" answer RUN_ID REQUEST_ID yes
go run ./cmd/aqp-bench --artifacts "$ARTIFACTS" stop RUN_ID
go run ./cmd/aqp-bench --artifacts "$ARTIFACTS" show RUN_ID
go run ./cmd/aqp-bench --artifacts "$ARTIFACTS" rerun RUN_ID --api-key-env OPENROUTER_API_KEY
```

`list`, `show` and `questions` make no model calls. `rerun` starts a new live run and can incur charges.

Pending requests contain their full question/choice metadata. Pi confirmations accept `yes/no`; Pi text/select dialogs accept text. OpenCode permissions require `once`, `always`, or `reject`; question groups require JSON, for example `'[["First option"], ["Second option"]]'`. Use `null` to cancel a supported dialog. Each accepted human reply counts once, including approvals.

Time excludes intervals when **all observed agents** are awaiting human input. Other active agents still count. Run elapsed agent time is a union of active intervals; cumulative duration sums individual agents and can exceed elapsed time. Setup and evaluation are measured separately.

Ctrl+C requests a campaign stop; stopped workspaces are still evaluated. Per-run CLI stop and configurable agent-time/cost limits also preserve evaluation, marked incomplete. Setup has its own bounded command timeout. Cost caps are best-effort: parallel in-flight requests may overshoot, and unknown billing is not a zero-dollar bill. Infrastructure-interrupted runs are excluded from aggregate scores, but their diagnostics, requests, usage, and cost remain available. There are no automatic whole-run retries; `rerun` makes a new linked record using the retained definition and selected input snapshots.

## Scoring and artifacts

Each unit test has its own assigned score. Passed units earn their full points; failed/skipped/timed-out/not-run units earn none. Reports show earned/max score, weighted score percentage, and raw passed-test percentage. A broken evaluator is an evaluation failure, not an invented zero agent score. For pytest, select exactly one collected test per entry; the evaluator inspects JUnit results and disables project conftest/autoload plugins. For npm/other commands, authors must ensure zero exit means a real pass, not a skipped or empty suite.

A `completed` lifecycle status or zero `run` exit code does not imply passing verifiers. Check each test status and the evaluation score; the CSV example requires both checks passed, 5/5 points, and `report.txt` containing exactly `10` followed by a newline.

Hidden test files are staged outside the agent workspace and mounted read-only only into separate evaluator containers after the agent container has stopped. Evaluators receive a fresh read-only workspace snapshot. Scoring math runs in the host platform; task authors must write meaningful outcome checks. See [security boundaries](docs/security.md): read-only mounts are not a universal defense against hostile generated code executing inside a test process.

The artifact directory contains SQLite metadata, immutable selected campaign inputs, and per-run `definition.json`, `result.json`, `requests.json`, `transcript.jsonl`, initial file hashes, a baseline, final workspace, and `changes.diff`. Diff capture never executes agent-modified Git configuration. Existing repository inputs use only their selected commit and record its hash; local dirty files trigger a warning and are excluded without modifying the source repository. Attachments keep their original bytes and formats. Artifacts remain until you explicitly remove them; no automatic retention purge or cloud synchronization runs.

## Architecture and contributing

```text
cmd/aqp-bench/                    installed Go CLI entrypoint
internal/bench/
  manifest.go, workspace.go       validated inputs and committed snapshots
  metrics.go, scoring.go          timing, accounting, weighted evaluation
  store.go, artifacts.go          compatible persistence and safe change capture
  docker.go, harness.go           SDK runtime and selected configuration
  adapters.go                     Pi RPC and OpenCode HTTP/SSE
  gateway.go                      authenticated OpenRouter forwarding
  evaluation.go, runner.go        separate checks and bounded campaigns
  cli.go, dashboard.go            controls and live read-only monitoring
  demo.go, *_test.go              offline simulation and native engine tests
aqp_bench/example/                embedded original CSV/Python task fixtures
benchmarks/                      campaign inputs and Python verifiers
docs/                            manifest, agent, gateway, security contracts
docs/specs/go-engine-migration.md  migration scope, commits, and evidence
```

Run `go test ./...`, `go test -race ./...`, and `go vet ./...` for native checks. Opt into local Docker checks with `AQP_DOCKER_INTEGRATION=1 go test ./internal/bench -run '^TestDockerIntegration' -count=1`; prepare the documented image first, since tests do not pull it. These tests create and clean up only their own containers. Tests use temporary directories and local fixtures; they must not call paid providers, reuse ambient credentials, or launch remote workloads. When changing behavior, add a failing public-boundary test first, then implement and verify. Keep scenario evaluators hidden from agents, validate final observable behavior rather than attempted actions, and keep tests/docs with each behavior change.

Follow [Go Doc Comments](https://go.dev/doc/comment) for exported production symbols: start with the exact identifier and use “reports whether” for boolean results. Document ownership, defaults, invariants and failure cases rather than narrating obvious statements. Add internal comments where a contract or rationale is not apparent; avoid boilerplate on self-explanatory helpers and tests.

New here? Start with the [Codebase Guide](docs/CODEBASE-GUIDE.md), then read [CONTRIBUTING](CONTRIBUTING.md), the [AI-assisted contribution policy](AI_POLICY.md) and the [contributors list](CONTRIBUTORS.md). Licensed under the [MIT License](LICENSE).

The [migration specification](docs/specs/go-engine-migration.md) records the Go/Python boundary and verification; the [original specification](docs/specs/initial-release.md) remains historical context. [Agent integration](docs/agents.md) documents supported protocol surfaces and attribution gaps; [gateway accounting](docs/gateway.md) documents streaming, failures, and limits. Publishing, pushes, releases, and license selection remain owner decisions; this implementation does not perform them.
