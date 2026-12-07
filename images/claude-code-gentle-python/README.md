# Python 3.11 with Claude Code (`claude`) and Gentle-ai

Build instructions and the local image tag are in the [image catalog](../README.md). This is a task/agent image, not the Go host engine's test environment. Its default command checks Python availability; campaign evaluation entries explicitly select their Python/pytest commands. The benchmark replaces the default command when it starts an agent container.

## Dependency ownership

| Dependencies | Manifest / Pin |
|---|---|
| Python verifier dependencies, including pytest | Image-local `requirements.txt` |
| Claude Code (`claude`) 2.1.332 | Official `@anthropic-ai/claude-code-linux-x64` npm tarball URL and SHA-512 checksum (the registry `dist.integrity`) in `Dockerfile` |
| Gentle-ai 5.1.0 (optional, included by default) | Pinned `linux_amd64` release tarball URL and SHA-256 checksum in `Dockerfile`; build argument `WITH_GENTLE_AI` (`1` or `0`) |
| OS tools | `apt-packages.txt` |
| Python runtime | `python:3.11-slim-bookworm` base image |

The `claude` binary is Anthropic's unmodified native Linux `x86_64` build, extracted from the platform package that the official `@anthropic-ai/claude-code` npm package installs. It needs no Node.js runtime. Both binaries are verified by digest during build and placed in `/usr/local/bin`, outside `/home/agent`, so a fresh benchmark HOME does not hide them. `DISABLE_AUTOUPDATER=1` keeps the pinned version from updating itself, and `DISABLE_TELEMETRY=1` turns off telemetry. No host credentials, host `.claude` or `.claude.json` state, API keys, OAuth tokens, or provider defaults are baked into the image; the build context excludes them. Base tags, apt repositories, and Python version ranges are not a guarantee of bit-for-bit reproducible future builds; pin digests if a campaign requires that.

Gentle-ai is optional. The default build includes it. To build Claude Code without it, add a build argument; the image then has no `gentle-ai` binary and no Gentle-ai download:

```bash
docker --host unix:///var/run/docker.sock build --platform linux/amd64 \
  --build-arg WITH_GENTLE_AI=0 \
  -f images/claude-code-gentle-python/Dockerfile \
  -t aqp-agentsbench/claude-code-python:0.1.0 .
```

Any other value fails the build. Use the tag you built as the task `image`.

## Manifest selection

```json
{
  "agents": [{"id": "claude-code", "kind": "claude-code"}]
}
```

Set each task's `image` to `aqp-agentsbench/claude-code-gentle-python:0.1.0`. The same image can run Python evaluation commands; stage hidden tests separately through the evaluation manifest.

**Verification status:** the default local Docker build (`linux/amd64`, about 981 MB) and both offline checks below passed. A `WITH_GENTLE_AI=0` build (about 929 MB) has `claude` 2.1.332 and no `gentle-ai`, and `WITH_GENTLE_AI=yes` fails with `WITH_GENTLE_AI must be 1 or 0`. For the default build: `python --version` printed `Python 3.11.18`, `claude --version` printed `2.1.332 (Claude Code)`, `gentle-ai --help` ran, and the container user is UID 1000 (non-root). The pinned tarball's SHA-512 matches the npm registry `dist.integrity`. One live `test1` run (`haiku`, Team seat, `--allow-container-oauth`, `docker_cp` transport) passed 5/5. The effect of `DISABLE_AUTOUPDATER` and `DISABLE_TELEMETRY` inside the container, `gentle-ai` integration, and other tasks remain unverified. Running `claude-code` campaigns also needs the container OAuth support from issue #21.

## Offline smoke checks

```bash
docker --host unix:///var/run/docker.sock run --rm --network none \
  aqp-agentsbench/claude-code-gentle-python:0.1.0
docker --host unix:///var/run/docker.sock run --rm --network none \
  --entrypoint sh aqp-agentsbench/claude-code-gentle-python:0.1.0 \
  -c 'python --version && claude --version && gentle-ai --help >/dev/null'
```

For an image built with `WITH_GENTLE_AI=0`, drop `&& gentle-ai --help >/dev/null` from the second check.

These checks make no model calls and require no credentials.
