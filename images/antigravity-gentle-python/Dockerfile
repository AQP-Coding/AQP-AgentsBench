FROM debian:bookworm-slim AS fetch

ARG AGY_VERSION=1.5.20
ARG AGY_URL=https://storage.googleapis.com/antigravity-public/antigravity-cli/1.5.20-6722198040346624/linux-x64/cli_linux_x64.tar.gz
ARG AGY_SHA512=18f3e9fde2aa605762b1b0950915fa6675ec19c2fbc207119ef20b1e8ff02ff6a85e5c7b90e3db44004127dc32bd0b5da717284624d339b7c559a143a30f2f4c
ARG GENTLE_AI_VERSION=5.1.0
ARG GENTLE_AI_URL=https://github.com/Gentleman-Programming/gentle-ai/releases/download/v5.1.0/gentle-ai_5.1.0_linux_amd64.tar.gz
ARG GENTLE_AI_SHA256=a34b845ac4df7f3a120b53d7f3f8a783af3108036232c93ef80708cdd4be73f5

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl \
    && rm -rf /var/lib/apt/lists/* \
    && mkdir -p /tmp/fetch /out \
    && curl -fsSL -o /tmp/fetch/agy.tar.gz "${AGY_URL}" \
    && printf '%s  %s\n' "${AGY_SHA512}" /tmp/fetch/agy.tar.gz | sha512sum -c - \
    && tar -xzf /tmp/fetch/agy.tar.gz -C /tmp/fetch antigravity \
    && install -m 0755 /tmp/fetch/antigravity /out/agy \
    && curl -fsSL -o /tmp/fetch/gentle-ai.tar.gz "${GENTLE_AI_URL}" \
    && printf '%s  %s\n' "${GENTLE_AI_SHA256}" /tmp/fetch/gentle-ai.tar.gz | sha256sum -c - \
    && tar -xzf /tmp/fetch/gentle-ai.tar.gz -C /tmp/fetch gentle-ai \
    && install -m 0755 /tmp/fetch/gentle-ai /out/gentle-ai \
    && rm -rf /tmp/fetch

FROM python:3.11-slim-bookworm

COPY images/antigravity-gentle-python/apt-packages.txt /tmp/apt-packages.txt
RUN apt-get update \
    && xargs -r apt-get install -y --no-install-recommends < /tmp/apt-packages.txt \
    && rm -rf /var/lib/apt/lists/* /tmp/apt-packages.txt

ENV GENTLE_AI_NO_SELF_UPDATE=1 \
    PYTHONDONTWRITEBYTECODE=1 \
    PIP_DISABLE_PIP_VERSION_CHECK=1

# Immutable binaries stay outside HOME: the benchmark mounts a fresh agent home.
COPY --from=fetch /out/agy /usr/local/bin/agy
COPY --from=fetch /out/gentle-ai /usr/local/bin/gentle-ai

# Python dependencies belong to retained task verifiers, not the Go host engine.
COPY images/antigravity-gentle-python/requirements.txt /tmp/requirements.txt
RUN pip install --no-cache-dir -r /tmp/requirements.txt \
    && rm /tmp/requirements.txt

RUN groupadd --gid 1000 agent \
    && useradd --uid 1000 --gid agent --create-home --home-dir /home/agent agent
ENV HOME=/home/agent
USER agent

WORKDIR /workspace
CMD ["python", "--version"]
