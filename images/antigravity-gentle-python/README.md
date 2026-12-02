# Python 3.11 with Antigravity (`agy`) and Gentle-ai

Build instructions and the local image tag are in the [image catalog](../README.md). This is a task/agent image, not the Go host engine's test environment. Its default command checks Python availability; campaign evaluation entries explicitly select their Python/pytest commands. The benchmark replaces the default command when it starts an agent container.

## Dependency ownership

| Dependencies | Manifest / Pin |
|---|---|
| Python verifier dependencies, including pytest | Image-local `requirements.txt` |
| Antigravity CLI (`agy`) 1.5.20 | Pinned `linux-x64` tarball URL and SHA-512 checksum in `Dockerfile` |
| Gentle-ai 5.1.0 | Pinned `linux_amd64` release tarball URL and SHA-256 checksum in `Dockerfile` |
| OS tools | `apt-packages.txt` |
| Python runtime | `python:3.11-slim-bookworm` base image |

Both `agy` and `gentle-ai` are standalone Linux `x86_64` binaries verified by digest during build and placed in `/usr/local/bin`, outside `/home/agent`, so a fresh benchmark HOME does not hide them. No Node.js runtime, host credentials, host `.gemini` state, or provider defaults are baked into the image. Base tags, apt repositories, and Python version ranges are not a guarantee of bit-for-bit reproducible future builds; pin digests if a campaign requires that.

## Manifest selection

```json
{
  "agents": [{"id": "antigravity", "kind": "antigravity"}]
}
```

Set each task's `image` to `aqp-agentsbench/antigravity-gentle-python:0.1.0`. The same image can run Python evaluation commands; stage hidden tests separately through the evaluation manifest.

**Verification status:** the local Docker build and two `test1` live runs (`gemini-4-hydrogen-low`, `--allow-container-oauth`, both interactive approval and `--dangerously-skip-permissions`) passed 5/5 (`docker_cp` transport). The standalone `--network none` offline checks below and `gentle-ai` integration in Antigravity containers remain unverified. Running `antigravity` requires explicit `--allow-container-oauth` (ephemeral per-run container login after `task.setup`, bypassing the OpenRouter gateway with `cost_usd: null`); see [security boundaries](../../docs/security.md#antigravity-google-ai-pro---allow-container-oauth).

## Offline smoke checks

```bash
docker --host unix:///var/run/docker.sock run --rm --network none \
  aqp-agentsbench/antigravity-gentle-python:0.1.0
docker --host unix:///var/run/docker.sock run --rm --network none \
  --entrypoint sh aqp-agentsbench/antigravity-gentle-python:0.1.0 \
  -c 'python --version && agy --version && gentle-ai --help >/dev/null'
```

These checks make no model calls and require no credentials. Real Google AI Pro runs remain separately authorized.
