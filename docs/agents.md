# Agent and container integration

The adapters implement Pi JSONL RPC, OpenCode v1.2 HTTP, Antigravity ACP
(`agy acp`), and Claude Code print-mode stream-json (`claude -p`) APIs. Deterministic fixtures prove local protocol behavior. Real
Pi/OpenCode Docker/agent/model runs remain unverified; Antigravity (`agy 1.5.20`,
`gemini-4-hydrogen-low` via `--allow-container-oauth`) has a verified `test1`
live container run (5/5), while `gentle-ai` inside Antigravity containers and
broader scenarios remain unverified. The offline demo is not agent-compatibility
evidence.

## Prepare an image

Provide an already-built Linux x86_64 image with `sh`, `sleep`, the chosen agent,
and the task's tools installed. Images must work under the invoking host UID/GID,
without root-only caches or installation steps. The runtime never installs tools
or pulls an image. Images and selected executable harness extensions are trusted
inputs, not a security boundary against hostile programs.

Only local Unix-socket Docker daemons are supported. `DOCKER_HOST=unix:///...`
can explicitly select a local/rootless socket; SSH/TCP Docker hosts are rejected
without probing them. The runtime ignores ambient Docker context selection and
pins the selected local socket for every operation. It does not inspect or reuse
SSH sessions, registry logins, or remote daemon credentials.

| Runtime boundary | Behavior |
|---|---|
| Workspace | Dedicated host directory bind-mounted at `/workspace` when visible to the daemon; otherwise copied through the Docker Engine archive API and exported before container removal |
| Configuration | Selected isolated home at `/home/agent`; files are copied into container tmpfs, never bind-mounted from host temp paths |
| User | Host UID/GID, dropped capabilities, no new privileges |
| Networking | Normal bridge egress and `host.docker.internal` host-gateway alias |
| Server | OpenCode listens inside its bridge container, authenticated with an ephemeral password; no published host port |
| Evaluation | Separate container with a fresh snapshot under the run artifact directory, optional read-only `/workspace`, and trusted read-only `/evaluation` inputs; hardened unconditionally with no network stack, a 512 MiB memory cap and a 256-PID cap; copy fallback removes write permission and runs tests as a UID distinct from the file owner |
| Cleanup | Agent container is stopped before exporting its workspace, then removed; evaluation remains a separate container |

`DockerRuntime.Start(ctx, image, workspace, StartOptions)` returns a container identity.
Generated home staging is copied through the Docker Engine SDK into container tmpfs,
avoiding a bind mount from host temporary directories. Marker probes verify each
requested host bind. If a probe fails, the runtime retries once without host binds
and stages full directory trees into the container root filesystem with
the Docker Engine archive-copy API; this fallback stages into the container root filesystem rather than tmpfs. The
fallback container starts as the agent UID with `/tmp` as its initial workdir, so
copied workspace files and directories retain the expected ownership and modes.
Read-only evaluator inputs are copied from a private host staging tree with write
bits removed, and evaluator commands run as a distinct unprivileged UID. Copy
failures are fatal and include both the probe and transfer errors. With
`StartOptions.CopyBack` enabled, the caller must invoke `Stop(ctx, container)` and
then `ExportWorkspace(ctx, container, workspace)` before removal; export copies the complete rootfs workspace into a fresh host
staging directory and replaces the prior tree, preserving deletions and root
directory metadata.
The normal bind path remains unchanged. Snapshots are placed under the selected
artifact directory. `Exec(ctx, container, argv, timeout)` returns an `ExecResult` so
the caller checks its exit code and error. `Spawn(ctx, container, argv, captureStderr)` returns a `Process` with binary stdin/stdout
pipes; Pi and Antigravity opt into a bounded stderr pipe, which is drained concurrently and
retained up to 64 KiB in startup/EOF diagnostics.
Before each evaluator test, required files are checked inside the container; missing
or unreadable mounts are reported as evaluator infrastructure errors, not test failures.
`Address(container)` returns its bridge IPv4 address. `Stop`/`Remove` tolerate
missing containers, but do not suppress daemon failures. Host-to-container bridge
HTTP (used by OpenCode) requires native Linux Docker networking; the opposite
container-to-host gateway probe does not verify that route.

Workspace visibility is a separate boundary. The tested Docker Desktop/WSL daemon
could not read WSL bind-mounted files; a temporary marker detects this and selects
archive-copy fallback, preserving final workspace changes through export. The
[gateway probe](gateway.md#protocol-evidence-and-verification) separately verifies
container-to-host HTTP using an explicit IPv4 listener. Local copy and mocked
gateway checks do not prove real agent/provider/model compatibility.

## Select a harness without inheriting secrets

Both explicit and inherit modes stage the manifest's selected `files` only.
`StageHarness(files, home)` preserves bytes and directory trees; it rejects
traversal, symlinks, overlapping targets, credential filenames, recognized private
keys, and literal credential fields in JSON. It does not infer or copy host
configuration automatically. Review arbitrary selected text/code yourself:
secret-pattern checks are not a universal secret detector.

`ConfigureHarness(home, kind, model, gatewayURL, token)` preserves unrelated
settings, instructions, hooks, skills, and plugins. It adds the `aqp` provider and
returns the **only** explicit environment the caller should pass to the container.
The local gateway token is an environment reference, never literal configuration;
the upstream OpenRouter key must never enter the container. Conflicting providers,
model defaults, credential stores, and ambiguous JSONC are rejected instead of
silently discarded. Pi gets gateway model defaults; OpenCode also gets runtime
inline overrides. [Pi model configuration](https://raw.githubusercontent.com/badlogic/pi-mono/main/packages/coding-agent/docs/models.md)
and [OpenCode provider configuration](https://opencode.ai/docs/providers/) describe
these custom-provider APIs. [OpenCode precedence](https://opencode.ai/docs/config/)
puts runtime inline configuration after project configuration.

For `claude-code`, `ConfigureHarness` returns only `HOME=/home/agent`: no gateway
token and no API key, because the operator signs in inside the container. It rejects
a staged `.claude/.credentials.json`, a `.claude.json` carrying login state
(`oauthAccount`) or a Console key (`primaryApiKey`), and a `.claude/settings.json`
that sets `apiKeyHelper`, `awsAuthRefresh`, or `awsCredentialExport`, routes
through `env` (any `ANTHROPIC_*`, `CLAUDE_CODE_USE_*`, `AWS_*`, `GOOGLE_*`,
`CLOUD_ML_*`, or `VERTEX_*` name, `CLAUDE_CODE_OAUTH_TOKEN`, `CLAUDE_CONFIG_DIR`, or a
proxy variable), or selects a different `model`. Other Claude Code settings,
`CLAUDE.md`, skills, and MCP configuration stay as selected. `StageHarness` rejects a
`.credentials.json` file for every agent kind and treats `accessToken`,
`refreshToken`, and `primaryApiKey` like the other literal credential fields.

Call `ValidateWorkspace(workspace, kind, model)` before execution to
reject known repository-level provider/model overrides. For `claude-code` it
checks `.claude/settings.json`, `.claude/settings.local.json`, and every JSON file
under `.claude/` with the same settings rules, and project subagents under `.claude/`
may set `model:` only to `inherit` or the selected model. Executable plugins may
spawn their own clients, acquire credentials, or alter networking; normal outbound
egress is NOT a forced-routing firewall. Such harness behavior is unsupported and
must be audited before comparing runs. Do not claim complete accounting for an
arbitrary harness whose requests bypass the gateway.

## Completion and human replies

Pi starts with `--mode rpc --no-session --provider aqp --model MODEL`. It consumes
UTF-8 LF-delimited JSON continuously. Prompt acceptance is not completion:
`agent_end` may precede retries/compaction, so the adapter requires `agent_settled`.
A handled prompt is the documented no-run exception. Earlier Pi versions lacking
that event fail closed when the process exits; configure an agent-time limit to
bound an older long-lived process. See [Pi RPC](https://raw.githubusercontent.com/badlogic/pi-mono/main/packages/coding-agent/docs/rpc.md).

Pi dialog `ask` metadata contains the complete request. Replies are booleans for
`confirm`, strings for `select`/`input`/`editor`, or JSON `null` to cancel. Notification
methods do not count as interventions. Unsupported terminal-only extension widgets
cannot be preserved through RPC; see [Pi extension UI](https://raw.githubusercontent.com/badlogic/pi-mono/main/packages/coding-agent/docs/rpc-extension-ui.md).

OpenCode targets the v1.2 server surface, with v1.2.27 source as the contract
reference, not a live-tested version pin. Other API families are rejected by the
health version check. It creates a session, subscribes to SSE before dispatch,
and uses the blocking `/session/:id/message` response, not asynchronous prompt
acceptance. A daemon HTTP reader remains active during human input.
[Server API](https://opencode.ai/docs/server/) documents this lifecycle.
Permission replies must be `once`, `always`, or `reject`; see the
[v1.2.27 permission route](https://raw.githubusercontent.com/anomalyco/opencode/v1.2.27/packages/opencode/src/server/routes/permission.ts).
Question replies are `string[][]`, one string-list per question, or `None` to
reject; see the [question route](https://raw.githubusercontent.com/anomalyco/opencode/v1.2.27/packages/opencode/src/server/routes/question.ts)
and [generated types](https://raw.githubusercontent.com/anomalyco/opencode/v1.2.27/packages/sdk/js/src/v2/gen/types.gen.ts).

Antigravity starts with `agy acp --disable-telemetry --dangerously-skip-permissions`
and speaks newline-delimited JSON-RPC 2.0 over stdio (`protocolVersion: 1`, declaring
no client filesystem or terminal capabilities). It runs `initialize`, `session/new` (`cwd: "/workspace"`),
`session/set_config_option` (`configId: "model"`, plus `configId: "thought_level"`
when given a suffixed `agy models` ID like `gemini-4-carbon-low`, both confirmed in
returned `configOptions`; selection errors list the account's available models from
`session/new`), `session/prompt` (requiring `stopReason: "end_turn"` and emitting
any `usage` block as an `agent_usage` event). It does not log out itself: the
runner's cleanup must revoke the token before any logout deletes it. If a permission request (`session/request_permission`) is still sent,
it passes complete metadata to the human callback; replies must match an offered
`optionId` (validated by both `CoerceAnswer` and the adapter), or JSON `null` to
cancel. Other agent-to-client requests are rejected with JSON-RPC `-32601`. Handshake,
model selection, prompt completion, permission requests, `logout`, and turn usage
shapes were observed on local `agy 1.5.20`, and two live `test1` container runs with
`gemini-4-hydrogen-low` (`--allow-container-oauth`) completed 5/5 (one interactive
`allow` run and one unattended `--dangerously-skip-permissions` run);
`agent_message_chunk` streaming, `gentle-ai` in Antigravity containers, and
cancellation/subagent behavior remain unverified. Container runs
require explicit `--allow-container-oauth` opt-in, run `task.setup` before per-run
ephemeral `agy acp --login --disable-telemetry`, then revoke the run's refresh
token at Google from inside the container (`python3` and HTTPS egress required),
sign out through a fresh `agy acp` (`logout` reply checked, then `session/new` must fail with `-32000
"Authentication required"`), wipe and check `/home/agent/.config/antigravity` and
`/home/agent/.gemini` before container teardown (recorded in `credential_cleanup`;
a failure fails the run), and bypass the OpenRouter
gateway (`cost_usd: null`, `usage_source: "agent_reported"`). See
[security boundaries](security.md#antigravity-google-ai-pro---allow-container-oauth).

Claude Code runs `claude -p --output-format stream-json --verbose
--dangerously-skip-permissions --no-session-persistence`, plus `--model <model>`
when a model is given (passed verbatim; aliases such as `haiku` resolve inside the
CLI). Extra argv in a manifest `command`, such as `["claude", "--effort", "low"]`,
precede these flags. The prompt is written to stdin and stdin is closed, so a prompt
that starts with `-` is never read as a flag. The adapter reads newline-delimited
events until the final `result` event; a stream that closes without it fails with the
exit code and stderr. Success is decided by `is_error`, not `subtype`: a run that is
not logged in reports `subtype: "success"` with `is_error: true` ("Not logged in ·
Please run /login"). Assistant text becomes `message` events, `thinking` blocks become
`thinking` events, `tool_use` blocks become `tool_call` events (tool ID, name,
compact JSON input), and `tool_result` blocks become `tool_result` events
(`status` `ok` or `error`, text output). Records with a `parent_tool_use_id`
belong to a subagent and are attributed to that ID, nested under `main`. Each text
field is capped at 4,000 bytes and marked `truncated` when shortened. The result's `usage`
becomes an `agent_usage` event with `input_tokens`, `output_tokens`,
`cached_read_tokens`, `cached_write_tokens`, and `thought_tokens`; `cost_usd` stays
`null` because `total_cost_usd` is a list-price estimate, not a subscription charge,
and no token total is invented. Permissions are bypassed, so no dialog reaches the
human; the container must run as a non-root user. These event shapes were observed
from local `claude 2.1.332` (one isolated, authorized Team-seat prompt), and one live `test1` container run (`benchmarks/test1/campaign-claude-code.json`, image `aqp-agentsbench/claude-code-gentle-python:0.1.0`, `claude` 2.1.332, model `haiku`, Team seat, `--allow-container-oauth`) completed 5/5 (`agent_seconds` 7.46,
agent-reported tokens 6 input / 340 output / 60 thinking, `docker_cp` transport).
Subagent attribution, cancellation in a container, `gentle-ai` in Claude Code
containers, and other tasks remain unverified. Container runs require explicit
`--allow-container-oauth`, run `task.setup` before a per-run `claude auth login
--claudeai` (the operator opens the printed URL and pastes the code), then run
`claude auth logout`, check `claude auth status --json`, and wipe and check
`/home/agent/.claude` and `/home/agent/.claude.json` before container teardown. A
failed step is recorded in `credential_cleanup` and fails the run. See
[security boundaries](security.md#claude-code-subscription---allow-container-oauth).

Human callbacks run separately from readers; stop remains observable while a
callback waits. The CLI owns counting submitted replies. Cancellation stops the
container, not just the local `docker exec` client. A blocked host callback cannot
be forcibly killed and must respect the enclosing CLI's cancellation lifecycle.

## Activity events

Besides the lifecycle events (`agent_start`, `agent_end`, `agent_usage`), adapters
record the agent's visible activity for the live agent view: `message` (`text`),
`thinking` (`text`), `tool_call` (`tool_id`, `name`, `input`), and `tool_result`
(`tool_id`, `status` `ok` or `error`, `output`). Each event carries `agent_id` and
`parent_id`, and text fields are capped at 4,000 bytes (`truncated: true` when
shortened). Text that arrives in fragments is marked `partial: true`; consecutive
partial events of one agent form one message. An adapter records only what its agent
actually reports; an agent that exposes no reasoning has no `thinking` events.
Claude Code emits complete `message`, `thinking`, `tool_call`, and `tool_result`
blocks. Antigravity maps ACP `session/update`: `agent_message_chunk` and
`agent_thought_chunk` become partial `message` and `thinking`, `tool_call` becomes
`tool_call` (its `name`, or `title` when there is none, and `rawInput`), and the
first `completed` or `failed` `tool_call_update` becomes `tool_result` (`rawOutput`
or its text content); plans and other updates are not recorded. The `tool_call`
and `tool_call_update` shapes were observed on `agy` 1.5.20; the chunk shapes
follow the ACP specification. Pi maps its JSONL RPC records: `message_update` with `text_delta` and
`thinking_delta` become partial `message` and `thinking`, `tool_execution_start`
becomes `tool_call` (`toolName`, `args`), and `tool_execution_end` becomes
`tool_result` (`isError` selects `error`; text from `result.content`). OpenCode maps
its SSE `message.part.updated` and `message.part.delta` events: streamed `text` and
`reasoning` deltas become partial `message` and `thinking`, and a `tool` part becomes
`tool_call` when it starts running and `tool_result` when it ends `completed` (`ok`,
`state.output`) or `error` (`state.error`). OpenCode events carry the session that
produced them, so child sessions are attributed to their own agent ID with the
parent already tracked. Both agents also keep their final `message`. The Pi and
OpenCode record shapes follow their documented protocols and are not yet verified
against a live agent.

## Attribution and measurement limits

Pi RPC provides no standardized child-agent identity in these records; only its
observed main lifecycle is normalized. OpenCode child sessions are attributed by
actual `session.created` parent IDs and observed child idle statuses. Opaque
external subprocesses are not invented as measured children. Child restarts or
missed events need separate capability proof before claiming exact child timing.
Neither provider configuration invents an `X-AQP-Agent-ID`: a provider shared by
main and child sessions cannot honestly label every call `main`. Gateway requests
remain `unattributed` unless an audited harness supplies real request identities.
Run-level gateway totals still include every observed provider attempt.

Non-success provider responses retain a UTF-8 diagnostic body capped at 4 KiB.
The gateway redacts the configured API key and its local capability token before
forwarding the response to the agent or storing it in `requests.json`; truncated
responses are marked and wrapped as JSON. Run results expose these diagnostics
under `provider_errors` so CLI output and the dashboard can show provider-side
causes (for example, OpenRouter guardrails) instead of only the agent's generic
HTTP error. Treat provider error text as untrusted diagnostic data.

No adapter automatically retries a whole run, classifies every protocol error as
infrastructure failure, or uses agent-supplied token/cost estimates as billing
truth. Configuring one provider is not proof of live compatibility or exhaustive
subagent accounting.

## Local checks

```bash
go test ./internal/bench -run '^(TestPi|TestOpenCode|TestAntigravity|TestClaudeCode|TestDefaultAdapterFactory|TestDocker|TestHarness|TestPrepareWorkspace|TestCopyFiles)'
go test -race ./internal/bench
AQP_DOCKER_INTEGRATION=1 go test ./internal/bench -run '^TestDockerIntegration' -count=1
```

Default checks use fake Docker API calls, local process streams, and loopback HTTP
fixtures. The explicitly enabled Docker integration checks use the prepared image
and short-lived owned containers. Neither suite launches a real agent, contacts a
model provider, spends model tokens, or reuses ambient credentials. A user-authorized live smoke test remains required for each selected image,
agent version, and executable harness combination.
