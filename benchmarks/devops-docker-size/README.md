# devops-docker-size

Modification task, simple category: **1 prompt + 1 repository + 1 attachment**. Domain: DevOps / container images.

The agent receives a small Flask service whose Dockerfile produces a 2.24 GB image, plus a size report of that image, and must shrink it by editing the `Dockerfile` and adding a `.dockerignore`.

## Inputs

| Input | Value |
|---|---|
| Prompt | Inline in `campaign.json` |
| Repository | [gtorres777/docker-optimize-demo](https://github.com/gtorres777/docker-optimize-demo) at `32ee5550a26daa5b0c47a2fa4074a1ec82ad3dec` |
| Attachment | `layers-report.txt` → `reports/layers-report.txt` |

The attachment is required to solve the task well: the prompt does not name what to exclude from the build context. The report shows that `COPY . .` adds 394 MB, almost all of it `data/` (376 MB of generated CSVs that are git-ignored, so they are absent from the agent's clone), and that the base `python:3.11` image accounts for ~1.2 GB.

The report was produced with Docker 29.9.2 on linux/x86_64 after running `python3 scripts/generate_data.py` in the repository, using `docker image ls`, `docker history`, and `du` inside the built image.

## Intentional problems in the original Dockerfile

1. Full `python:3.11` base instead of `python:3.11-slim`.
2. `build-essential curl git vim` installed in the final image.
3. `apt-get update` in its own layer; apt lists never removed.
4. `COPY . .` without `.dockerignore`: copies `data/`, `.git`, `tests/`.
5. Development dependencies (`requirements-dev.txt`, pytest) installed.
6. `pip install` without `--no-cache-dir`.

## Evaluation

`check.py` judges only the final workspace state: the `Dockerfile` and its effective ignore file (`Dockerfile.dockerignore` when present, otherwise `.dockerignore`). It never builds the image, measures its size or inspects the agent's trajectory. It runs from `/workspace` with Python 3.11's standard library only (the evaluator image has no Docker or PyYAML), and reads the paths to exclude from its own copy of `layers-report.txt` staged under `/evaluation`, so editing `reports/` cannot change the grading. Each check is an independently scored 1-point test (5 points):

| Test | Score | Passes only when |
|---|---|---|
| `final-base-image` | 1 | The final stage, following `FROM <stage>` inheritance and global `ARG` defaults, is based on `python:3.11-slim` (patch, Debian-suffix, registry-prefix and digest variants accepted). An earlier `python:3.11-slim` stage does not count. |
| `build-context` | 1 | Docker's ignore semantics (`*`, `?`, `**`, parent-directory matches, later `!` negations) exclude every report-listed path except `app` and `requirements.txt`, which must stay in the context. Paths are probed from the report, so the absent, git-ignored `data/` and `.git` are still required. |
| `no-unneeded-packages` | 1 | The final stage lineage installs none of `build-essential`, `curl`, `git`, `vim*`, `gcc`, `g++` or `make`, and no stage the final image builds on, copies or mounts from installs `requirements-dev.txt` or `pytest`. Build tools in a discarded builder stage are allowed. |
| `runtime-deps-and-caches` | 1 | `requirements.txt` and `requirements-dev.txt` are unchanged, a used stage installs `requirements.txt`, every final-lineage pip command disables its cache (`--no-cache-dir`, `PIP_NO_CACHE_DIR`, or a `RUN --mount=type=cache` on the pip cache directory), and every RUN that runs `apt-get update`/`install` removes `/var/lib/apt/lists` (or runs `apt-get dist-clean`) afterwards in the same layer, or cache-mounts `/var/lib/apt/lists`. |
| `runtime-contract` | 1 | The effective CMD is exactly the original exec-form Gunicorn command, only port 8000 is exposed, and the final lineage sets no `ENTRYPOINT`. |

Instructions are parsed with Docker's comment, line-continuation, `# escape=` and heredoc rules, and RUN scripts are split into simple commands, so keywords inside comments or unrelated arguments do not satisfy a check. Variables from `ENV`, `ARG` and the script itself are expanded first, so `apt-get install $TOOLS` is judged by what it installs. Multi-stage builds are not required and there is no size threshold: with a slim base and no compiled dependencies, a single stage is a valid optimal answer (verified: 212 MB single-stage vs 242 MB multi-stage, down from 2.24 GB). The original Dockerfile scores 1/5 (only its runtime contract is correct).

Known limits:

- **apt cleanup is strict.** Only `rm` on `/var/lib/apt/lists`, `apt-get dist-clean` or a cache mount count. Other ways to empty the directory, such as `find /var/lib/apt/lists -type f -delete`, fail `runtime-deps-and-caches`.
- **Edits to `app/` and `tests/` are not graded.** The prompt forbids them, but only the two requirements files are compared with the originals.
- **Command output is not evaluated.** Packages named through `$(...)` or `xargs` are not detected.

### Live run with Claude Code

`campaign-claude-code.json` runs the same task and checks with `haiku` on a Claude subscription. It signs in inside the container, so read the [security boundary](../../docs/security.md#claude-code-subscription---allow-container-oauth) first. Keep the artifacts outside your home directory, because the engine refuses to mount workspaces under it:

```bash
go run ./cmd/aqp-bench --artifacts /var/tmp/aqp-bench run \
  benchmarks/devops-docker-size/campaign-claude-code.json --allow-container-oauth
```

One live run (20/12/2026, `claude` 2.1.332, `haiku`, image `aqp-agentsbench/claude-code-gentle-python:0.1.0`) completed 5/5 in 31 s of agent time, with sign-out verified. It is a single trial, not a measure of the model's reliability.

### Evaluator tests

Unit tests for the evaluator use temporary fixtures and need no Docker or network:

```bash
python3 -m unittest discover -s tests -v
```
