# Account for every forwarded model attempt

`internal/bench.Gateway` forwards Chat Completions to one fixed OpenRouter
upstream and records observed token counts and billed cost. It uses Go net/http;
unit tests use loopback providers, and the opt-in Docker probe reaches the actual
Go gateway from a container while keeping the upstream local and mocked.
Antigravity and Claude Code OAuth runs (`--allow-container-oauth`) bypass this gateway, record
`gateway_bypassed: true` with `usage_source: "agent_reported"`, keep
`cost_usd: null` and `accounting_complete: false`, and do not enforce
`limits.cost_usd`; see security boundaries for [Antigravity](security.md#antigravity-google-ai-pro---allow-container-oauth)
and [Claude Code](security.md#claude-code-subscription---allow-container-oauth).

## Quick path

```go
// Inside this module: internal/bench is not a published external Go API.
limit := 1.0
gateway, err := bench.NewGateway(explicitKey, bench.GatewayOptions{CostLimit: &limit})
if err != nil {
    return err
}
defer gateway.Close()
baseURL := gateway.BaseURL() // ends in /v1
localCapability := gateway.Token
// Configure every agent/subagent with this URL and local capability.
// Stop the agent before closing the gateway.
records := gateway.Attempts()
```

Use `Authorization: Bearer <local capability>` on every request, including model
discovery. `POST /v1/chat/completions` and `GET /v1/models` are the only routes.
Queries, absolute request URLs, arbitrary paths, redirects, inherited proxy
settings, and client authorization forwarding are not supported. The actual key
is sent only to the configured upstream. No access logs or request prompts are
stored. Provider error diagnostics are bounded and sanitized; secrets are redacted from forwarded content
and recorded identifiers. Aggregate numeric usage, short identifiers and bounded
provider error diagnostics are retained, not request prompts. Do not use secrets as agent IDs, parent IDs, or model names.

For Docker connectivity only, the runner can bind `host="0.0.0.0"` and replace the
URL host with `host.docker.internal` in container configuration. Explicit IPv4
binds use IPv4 sockets: Go's default dual-stack wildcard was not forwarded to
containers on the tested WSL/Docker Desktop setup. IPv6 literals, mapped IPv6
addresses and hostnames retain normal TCP resolution. Workspace bind visibility
is separate; archive-copy fallback does not repair a gateway connection failure.
The capability is still mandatory. Restrict network access using host firewall rules; this local
benchmark proxy is not an Internet-facing service. The dashboard stays loopback.
Upstream HTTPS is required except literal loopback HTTP addresses used by tests.

## Accounting and failures

Each submitted provider completion attempt gets a unique `attempt_id`, HTTP
`status`, duration, requested/observed model, and any provider request ID. Optional
`X-AQP-Agent-ID` and `X-AQP-Parent-ID` headers preserve known attribution; absent
agent attribution is `unattributed`. Do not assume a missing child ID belongs to
its parent. Model discovery and locally rejected requests are not provider model
attempts and are not billed attempts.

Nonstream JSON and live SSE responses are supported. SSE lines are flushed
immediately, including keepalive comments. A final usage object replaces previous
usage values instead of being added repeatedly. `usage.cost` supplies
`cost_usd`; `prompt_tokens` and `completion_tokens` supply input/output counts.
Cache and reasoning token details are retained when reported. Parent/child
rollups are not added. Missing, negative, nonfinite, or malformed values remain
`null`, never zero. `usage_complete` requires both token counts and billed cost.
There is no follow-up generation lookup or automatic request retry.

In-flight provider attempts are visible immediately with `pending: true` and
unknown billing. Completion replaces that pending record under the same attempt
ID instead of adding a second request. If execution stops before final usage
arrives, retain the pending record and incomplete-accounting status rather than
silently dropping an already-submitted attempt.

A socket/protocol failure or incomplete stream sets `infrastructure_failed`;
provider HTTP 429/5xx or equivalent SSE errors also set it. Ordinary provider 4xx
is not classified as an infrastructure fault. Provider errors retain any supplied
billing even when generation fails. Detected client write failures are labeled
`client_disconnect`; a disconnected stream may have unknown final billing.

When known accumulated billing reaches `cost_limit`, `limit_reached` is set and
new completion requests receive HTTP 402 without contacting the provider.
In-flight concurrent requests can overshoot the limit. Unknown billing prevents
any claim of a hard spend cap. Zero limit blocks all completion requests.

## Resource and lifecycle boundaries

Requests are limited to 8 MiB, nonstream responses to 16 MiB, SSE frames to 1 MiB,
and active client connections to 32. Network I/O has a 30-second idle timeout.
Streams have no fixed total output limit, so long active generations remain
responsive. Chunked client request bodies are rejected; clients must send a
valid Content-Length. Over-capacity connections close without upstream work.

`Attempts()` returns independent lock-protected JSON-safe snapshots. `OnAttempt`
notifications run on one observer goroutine with a bounded queue (128); exceptions
are isolated and notifications may be dropped if the observer cannot keep up.
Snapshots, not notifications, are the authoritative accounting source. Stop
agents before calling `Close()`. Closing the gateway closes its HTTP server and idle
upstream connections; a stalled observer callback cannot hold up request servicing
or gateway closure.

## Protocol evidence and verification

OpenRouter documents `usage.cost` as the total charge and detailed token counts
in its [usage accounting reference](https://github.com/OpenRouterTeam/docs/blob/main/cookbook/administration/usage-accounting.mdx).
Its [streaming reference](https://github.com/OpenRouterTeam/docs/blob/main/api_reference/streaming.mdx)
describes the final usage frame before `[DONE]` and errors within SSE events.
Current usage parameters are automatic; the gateway does not add deprecated
usage flags or rewrite agent messages.

Run `go test ./internal/bench -run '^TestGateway'` and the same command with `-race`.
With the prepared local image and Docker running, verify the container boundary:

```bash
AQP_DOCKER_INTEGRATION=1 go test ./internal/bench \
  -run '^TestDockerIntegrationGateway$' -count=1 -timeout=90s -v
```

The probe runs Node's HTTP client, not an agent: it expects unauthorized access
to return 401, discovery/completion to return 200, and exactly one accounted mock
completion. It cleans up only its own containers and never pulls an image.
An empty completion-attempt list does not exclude discovery traffic or rejection
before forwarding. No paid calls or real OpenRouter integration were used for these checks. Normal
agent network egress means gateway configuration is not a security boundary
against an actively malicious agent bypassing it; use trusted adapters and
explicit benchmark configuration.
