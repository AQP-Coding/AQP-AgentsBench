# Benchmark images

Keep each image recipe and its dependency manifests in `images/<name>/`. Build from the **repository root** using the image-local Python requirements and npm/OS manifests. The Go host engine is built separately and is not installed into task images. Add future images as sibling directories; do not combine unrelated agent stacks into one image.

| Image directory | Local tag | Contents |
|---|---|---|
| [pi-gentle-python](pi-gentle-python/README.md) | `aqp-agentsbench/pi-gentle-python:0.1.0` | Python 3.11, Node 24, Pi, Gentle Shell and its pinned Gentle-ai |
| [antigravity-gentle-python](antigravity-gentle-python/README.md) | `aqp-agentsbench/antigravity-gentle-python:0.1.0` | Python 3.11, Antigravity CLI (`agy` 1.5.20), and pinned Gentle-ai 5.1.0 |
| [claude-code-gentle-python](claude-code-gentle-python/README.md) | `aqp-agentsbench/claude-code-gentle-python:0.1.0` | Python 3.11, Claude Code (`claude` 2.1.332), and optional pinned Gentle-ai 5.1.0 (`--build-arg WITH_GENTLE_AI=0` omits it) |

```bash
docker --host unix:///var/run/docker.sock build --platform linux/amd64 \
  -f images/pi-gentle-python/Dockerfile \
  -t aqp-agentsbench/pi-gentle-python:0.1.0 .

docker --host unix:///var/run/docker.sock build --platform linux/amd64 \
  -f images/antigravity-gentle-python/Dockerfile \
  -t aqp-agentsbench/antigravity-gentle-python:0.1.0 .

docker --host unix:///var/run/docker.sock build --platform linux/amd64 \
  -f images/claude-code-gentle-python/Dockerfile \
  -t aqp-agentsbench/claude-code-gentle-python:0.1.0 .
```

Each Dockerfile has its own `Dockerfile.dockerignore` to keep host credentials, agent configuration, Git history, benchmark artifacts and local caches out of the build context. Never pass model keys as build arguments or bake them into layers. Builds download public dependencies but do not make model requests or push images. Use an empty Docker config directory if you do not want to reuse local registry authentication.
