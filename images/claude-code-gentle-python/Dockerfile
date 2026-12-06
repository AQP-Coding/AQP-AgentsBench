FROM debian:bookworm-slim AS fetch

# Official, unmodified Claude Code native binary from Anthropic's npm package.
ARG CLAUDE_CODE_VERSION=2.1.332
ARG CLAUDE_CODE_URL=https://registry.npmjs.org/@anthropic-ai/claude-code-linux-x64/-/claude-code-linux-x64-2.1.332.tgz
ARG CLAUDE_CODE_SHA512=7f8256873c18bad2481d2702eff75838f5fab36f2db7b6400e1b0e8bccf0387ab97c53c4b94782861d8d31f8a74a0d06ad472463169e79b0b88740ea88accb73
# Gentle-ai is optional: build with --build-arg WITH_GENTLE_AI=0 to leave it out.
ARG WITH_GENTLE_AI=1
ARG GENTLE_AI_VERSION=5.1.0
ARG GENTLE_AI_URL=https://github.com/Gentleman-Programming/gentle-ai/releases/download/v5.1.0/gentle-ai_5.1.0_linux_amd64.tar.gz
ARG GENTLE_AI_SHA256=a34b845ac4df7f3a120b53d7f3f8a783af3108036232c93ef80708cdd4be73f5

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl \
    && rm -rf /var/lib/apt/lists/* \
    && mkdir -p /tmp/fetch /out \
    && curl -fsSL -o /tmp/fetch/claude.tgz "${CLAUDE_CODE_URL}" \
    && printf '%s  %s\n' "${CLAUDE_CODE_SHA512}" /tmp/fetch/claude.tgz | sha512sum -c - \
    && tar -xzf /tmp/fetch/claude.tgz -C /tmp/fetch package/claude \
    && install -m 0755 /tmp/fetch/package/claude /out/claude \
    && if [ "${WITH_GENTLE_AI}" = "1" ]; then \
        curl -fsSL -o /tmp/fetch/gentle-ai.tar.gz "${GENTLE_AI_URL}" \
        && printf '%s  %s\n' "${GENTLE_AI_SHA256}" /tmp/fetch/gentle-ai.tar.gz | sha256sum -c - \
        && tar -xzf /tmp/fetch/gentle-ai.tar.gz -C /tmp/fetch gentle-ai \
        && install -m 0755 /tmp/fetch/gentle-ai /out/gentle-ai; \
    elif [ "${WITH_GENTLE_AI}" != "0" ]; then \
        echo "WITH_GENTLE_AI must be 1 or 0" >&2; exit 1; \
    fi \
    && rm -rf /tmp/fetch

FROM python:3.11-slim-bookworm

COPY images/claude-code-gentle-python/apt-packages.txt /tmp/apt-packages.txt
RUN apt-get update \
    && xargs -r apt-get install -y --no-install-recommends < /tmp/apt-packages.txt \
    && rm -rf /var/lib/apt/lists/* /tmp/apt-packages.txt

# The pinned binary must not replace itself; telemetry stays off for benchmarks.
ENV DISABLE_AUTOUPDATER=1 \
    DISABLE_TELEMETRY=1 \
    GENTLE_AI_NO_SELF_UPDATE=1 \
    PYTHONDONTWRITEBYTECODE=1 \
    PIP_DISABLE_PIP_VERSION_CHECK=1

# Immutable binaries stay outside HOME: the benchmark mounts a fresh agent home.
# /out holds claude and, when selected, gentle-ai (/usr/local/bin/claude, /usr/local/bin/gentle-ai).
COPY --from=fetch /out/ /usr/local/bin/

# Python dependencies belong to retained task verifiers, not the Go host engine.
COPY images/claude-code-gentle-python/requirements.txt /tmp/requirements.txt
RUN pip install --no-cache-dir -r /tmp/requirements.txt \
    && rm /tmp/requirements.txt

RUN groupadd --gid 1000 agent \
    && useradd --uid 1000 --gid agent --create-home --home-dir /home/agent agent
ENV HOME=/home/agent
USER agent

WORKDIR /workspace
CMD ["python", "--version"]
