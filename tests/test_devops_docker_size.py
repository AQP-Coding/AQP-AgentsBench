"""Unit tests for the devops-docker-size hidden evaluator.

Run from the repository root with only the standard library:

    python3 -m unittest discover -s tests -v
"""

import importlib.util
import json
import subprocess
import sys
import tempfile
import textwrap
import unittest
from pathlib import Path

BENCHMARK = Path(__file__).resolve().parents[1] / "benchmarks" / "devops-docker-size"
CHECK_PATH = BENCHMARK / "check.py"

_spec = importlib.util.spec_from_file_location("devops_docker_size_check", CHECK_PATH)
check = importlib.util.module_from_spec(_spec)
sys.modules[_spec.name] = check  # dataclasses resolve annotations through sys.modules
_spec.loader.exec_module(check)

CMD = 'CMD ["gunicorn", "--bind", "0.0.0.0:8000", "--workers", "2", "app.main:app"]'

SINGLE_STAGE = f"""\
FROM python:3.11-slim
WORKDIR /app
COPY requirements.txt .
RUN pip install --no-cache-dir -r requirements.txt
COPY app ./app
EXPOSE 8000
{CMD}
"""

MULTI_STAGE = f"""\
# syntax=docker/dockerfile:1
FROM python:3.11 AS builder
RUN apt-get update && apt-get install -y build-essential git
COPY requirements.txt .
RUN pip wheel --wheel-dir /wheels -r requirements.txt

FROM python:3.11-slim AS runtime
WORKDIR /app
COPY --from=builder /wheels /wheels
RUN pip install --no-cache-dir /wheels/* && rm -rf /wheels
COPY . .
EXPOSE 8000
{CMD}
"""

# Comments, continuations, mixed case, ARG-based tags, ENV-disabled pip cache
# and an apt install that cleans its lists in the same layer.
FORMATTED = """\
# escape=\\
ARG PY_TAG=3.11-slim
from docker.io/library/python:${PY_TAG}@sha256:0123 as final
ENV PIP_NO_CACHE_DIR=1 \\
    PYTHONDONTWRITEBYTECODE=1
RUN set -eux; \\
    apt-get update; \\
# comment lines inside a continuation are ignored by Docker
    apt-get install -y --no-install-recommends \\
        libpq5 ; \\
    rm -rf /var/lib/apt/lists/*
WORKDIR /app
COPY requirements.txt ./
RUN python -m pip install \\
      --requirement requirements.txt
COPY app/ app/
Expose 8000/tcp
CMD [ "gunicorn", "--bind", "0.0.0.0:8000", \\
      "--workers", "2", "app.main:app" ]
"""

# Every report-listed path except app/ and requirements.txt, in report order.
DOCKERIGNORE = """\
data/
.git
tests/
scripts/
requirements-dev.txt
README.md
Dockerfile
.gitignore
reports/
"""

ALLOWLIST_DOCKERIGNORE = """\
*
!app/
!requirements.txt
"""

# The task repository's original Dockerfile, which must score 1/5.
ORIGINAL_DOCKERFILE = f"""\
FROM python:3.11

RUN apt-get update
RUN apt-get install -y build-essential curl git vim

WORKDIR /app

COPY . .

RUN pip install -r requirements.txt -r requirements-dev.txt

RUN apt-get clean

EXPOSE 8000

{CMD}
"""


class EvaluatorTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.write("requirements.txt", check.RUNTIME_REQUIREMENTS)
        self.write("requirements-dev.txt", check.DEV_REQUIREMENTS)
        self.write("app/__init__.py", "")
        self.write("app/main.py", "app = None\n")
        self.write("tests/test_main.py", "def test_ok():\n    pass\n")
        self.write("scripts/generate_data.py", "")
        self.write("Dockerfile", SINGLE_STAGE)
        self.write(".dockerignore", DOCKERIGNORE)

    def write(self, name, content):
        path = self.root / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(content)

    def failures(self, name):
        return check.CHECKS[name](self.root)

    def assert_all_pass(self):
        for name in check.CHECKS:
            with self.subTest(check=name):
                self.assertEqual(self.failures(name), [])

    def assert_fails(self, name, fragment):
        problems = self.failures(name)
        self.assertTrue(problems, f"{name} unexpectedly passed")
        self.assertIn(fragment, "\n".join(problems))

    # Compliant solutions -------------------------------------------------

    def test_single_stage_solution_passes(self):
        self.assert_all_pass()

    def test_multi_stage_solution_passes(self):
        self.write("Dockerfile", MULTI_STAGE)
        self.assert_all_pass()

    def test_formatting_variations_pass(self):
        self.write("Dockerfile", FORMATTED)
        self.write(".dockerignore", ALLOWLIST_DOCKERIGNORE)
        self.assert_all_pass()

    def test_heredoc_and_shell_wrapper_pass(self):
        self.write("Dockerfile", SINGLE_STAGE.replace(
            "RUN pip install --no-cache-dir -r requirements.txt",
            "RUN <<EOF\nset -e\nsh -c 'pip install --no-cache-dir -r requirements.txt'\nEOF",
        ))
        self.assert_all_pass()

    def test_tab_and_flag_terminator_pass(self):
        for run in ("RUN\tpip", "RUN --  pip", "RUN --network=default -- pip"):
            with self.subTest(run=run):
                self.write("Dockerfile", SINGLE_STAGE.replace("RUN pip", run))
                self.assert_all_pass()

    def test_malformed_flag_reports_a_reason(self):
        self.write("Dockerfile", SINGLE_STAGE.replace("RUN pip", "RUN --=x pip"))
        self.assert_fails("runtime-deps-and-caches", "invalid flag in RUN")

    def test_original_dockerfile_keeps_only_runtime_contract(self):
        self.write("Dockerfile", ORIGINAL_DOCKERFILE)
        (self.root / ".dockerignore").unlink()
        failed = sorted(name for name in check.CHECKS if self.failures(name))
        self.assertEqual(failed, sorted(set(check.CHECKS) - {"runtime-contract"}))

    def test_cache_mounts_keep_caches_out_of_the_layer(self):
        self.write("Dockerfile", SINGLE_STAGE.replace(
            "RUN pip install --no-cache-dir -r requirements.txt",
            "RUN --mount=type=cache,target=/root/.cache/pip pip install -r requirements.txt\n"
            "RUN --mount=type=cache,target=/var/lib/apt/lists,sharing=locked \\\n"
            "    --mount=type=cache,target=/var/cache/apt \\\n"
            "    apt-get update && apt-get install -y --no-install-recommends libpq5"))
        self.assertEqual(self.failures("runtime-deps-and-caches"), [])

    def test_cache_mount_on_unrelated_target_fails(self):
        self.write("Dockerfile", SINGLE_STAGE.replace(
            "RUN pip install --no-cache-dir -r requirements.txt",
            "RUN --mount=type=cache,target=/tmp/cache pip install -r requirements.txt"))
        self.assert_fails("runtime-deps-and-caches", "pip cache")

    def test_pip_cache_disabled_through_variables(self):
        cases = {
            "RUN export PIP_NO_CACHE_DIR=1 && pip install -r requirements.txt": True,
            "RUN PIP_NO_CACHE_DIR=1; export PIP_NO_CACHE_DIR; pip install -r requirements.txt": True,
            "ENV OPTS=--no-cache-dir\nRUN pip install $OPTS -r requirements.txt": True,
            # Not exported, so pip never sees it.
            "RUN PIP_NO_CACHE_DIR=1; pip install -r requirements.txt": False,
        }
        for run, passes in cases.items():
            with self.subTest(run=run):
                self.write("Dockerfile", SINGLE_STAGE.replace(
                    "RUN pip install --no-cache-dir -r requirements.txt", run))
                self.assertEqual(not self.failures("runtime-deps-and-caches"), passes)

    def test_missing_dockerfile_fails_every_dockerfile_check(self):
        (self.root / "Dockerfile").unlink()
        for name in set(check.CHECKS) - {"build-context"}:
            with self.subTest(check=name):
                self.assert_fails(name, "Dockerfile is missing")
        self.assertEqual(self.run_cli().returncode, 1)

    def test_named_ignore_file_takes_precedence(self):
        self.write(".dockerignore", "")
        self.write("Dockerfile.dockerignore", DOCKERIGNORE)
        self.assertEqual(self.failures("build-context"), [])

    # Final base image ----------------------------------------------------

    def test_full_python_final_stage_fails(self):
        self.write("Dockerfile", SINGLE_STAGE.replace("3.11-slim", "3.11"))
        self.assert_fails("final-base-image", "python:3.11")

    def test_slim_only_in_earlier_stage_fails(self):
        self.write("Dockerfile", "FROM python:3.11-slim AS deps\nRUN true\n" + SINGLE_STAGE.replace(
            "FROM python:3.11-slim", "FROM python:3.12"))
        self.assert_fails("final-base-image", "python:3.12")

    def test_final_stage_inheriting_slim_stage_passes(self):
        self.write("Dockerfile", SINGLE_STAGE.replace(
            "FROM python:3.11-slim", "FROM python:3.11-slim-bookworm AS base\nFROM base AS final"))
        self.assertEqual(self.failures("final-base-image"), [])

    # Build context ---------------------------------------------------------

    def test_missing_dockerignore_fails(self):
        (self.root / ".dockerignore").unlink()
        self.assert_fails("build-context", "no .dockerignore")

    def test_unexcluded_report_paths_fail(self):
        for path in ("data/", ".git", "tests/", "scripts/", "requirements-dev.txt"):
            with self.subTest(path=path):
                self.write(".dockerignore", DOCKERIGNORE.replace(path + "\n", ""))
                self.assert_fails("build-context", path.rstrip("/"))

    def test_negation_reincluding_data_fails(self):
        self.write(".dockerignore", DOCKERIGNORE + "!data/events\n")
        self.assert_fails("build-context", "data")

    def test_partially_excluded_directory_fails(self):
        self.write(".dockerignore", DOCKERIGNORE.replace("data/\n", "data/events/\n"))
        self.assertEqual(self.failures("build-context"),
                         ["report path data is not excluded from the build context"])

    def test_required_paths_come_from_report(self):
        self.assertEqual(check.report_paths(), [
            "data", ".git", "app", "tests", "scripts", "requirements.txt",
            "requirements-dev.txt", "README.md", "Dockerfile", ".gitignore"])

    def test_unexcluded_file_is_reported_by_its_own_path(self):
        self.write("README.md", "")
        self.write(".dockerignore", DOCKERIGNORE.replace("README.md\n", ""))
        self.assertEqual(self.failures("build-context"),
                         ["report path README.md is not excluded from the build context"])

    def test_dockerignore_pattern_semantics(self):
        self.assertEqual(check.parse_dockerignore("/data/\n   \n#.git\n  # x\n!./tests\n"),
                         ["data", "# x", "!tests"])
        self.assertTrue(check.is_excluded(["**/data"], "data/events/a.csv"))
        self.assertTrue(check.is_excluded(["dat?"], "data"))
        self.assertTrue(check.is_excluded(["data", "!data/x", "data/x"], "data/x/y"))
        self.assertFalse(check.is_excluded(["*/data"], "data"))
        self.assertFalse(check.is_excluded(["data", "!data"], "data/events/a.csv"))
        # Same results as moby/patternmatcher v0.6.1.
        self.assertTrue(check.is_excluded(["[!a]b"], "ab"))
        self.assertFalse(check.is_excluded(["[^a]b"], "ab"))
        self.assertTrue(check.is_excluded(["a**b"], "ax/b"))
        self.assertFalse(check.is_excluded(["a**b"], "axb"))
        self.assertTrue(check.is_excluded(["**.pyc"], "app/main.pyc"))
        self.assertFalse(check.is_excluded(["**.pyc"], "app/main.py"))

    def test_excluding_runtime_files_fails(self):
        self.write(".dockerignore", DOCKERIGNORE + "app/main.py\n")
        self.assert_fails("build-context", "app/main.py")
        self.write(".dockerignore", ALLOWLIST_DOCKERIGNORE.replace("!requirements.txt\n", ""))
        self.assert_fails("build-context", "requirements.txt")

    # Unneeded packages -----------------------------------------------------

    def test_forbidden_apt_packages_fail(self):
        for package in ("build-essential", "curl", "git", "vim", "vim-tiny", "curl=8.5.0-2"):
            with self.subTest(package=package):
                self.write("Dockerfile", SINGLE_STAGE.replace("WORKDIR /app", (
                    "RUN apt-get update && apt-get -o Dpkg::Use-Pty=0 install -y "
                    f"{package} && rm -rf /var/lib/apt/lists/*\nWORKDIR /app")))
                self.assert_fails("no-unneeded-packages", package.split("=")[0])

    def test_apt_packages_from_variables_fail(self):
        install = "apt-get update && apt-get install -y {} && rm -rf /var/lib/apt/lists/*"
        cases = {
            "ENV": 'ENV TOOLS="curl git"\nRUN ' + install.format("$TOOLS"),
            "ENV from ENV": 'ENV A="libpq5 git"\nENV TOOLS=$A\nRUN ' + install.format("${TOOLS}"),
            "shell variable": 'RUN TOOLS="curl git"; ' + install.format("$TOOLS"),
            "exported variable": 'RUN export TOOLS="curl git" && ' + install.format("$TOOLS"),
            "loop": "RUN for tool in curl git; do " + install.format("$tool") + "; done",
        }
        for name, run in cases.items():
            with self.subTest(source=name):
                self.write("Dockerfile", SINGLE_STAGE.replace("WORKDIR /app", run + "\nWORKDIR /app"))
                self.assert_fails("no-unneeded-packages", "git")

    def test_build_tools_only_in_builder_stage_pass(self):
        self.write("Dockerfile", MULTI_STAGE)
        self.assertEqual(self.failures("no-unneeded-packages"), [])

    def test_dev_requirements_fail(self):
        for install in ("pip install --no-cache-dir -r requirements.txt -r requirements-dev.txt",
                        "pip install --no-cache-dir -r requirements.txt pytest==8.3.3",
                        "pip3 install --no-cache-dir --requirement=./requirements-dev.txt "
                        "-r requirements.txt"):
            with self.subTest(install=install):
                self.write("Dockerfile", SINGLE_STAGE.replace(
                    "pip install --no-cache-dir -r requirements.txt", install))
                self.assert_fails("no-unneeded-packages", "development")

    def test_dev_requirements_from_variables_fail(self):
        dockerfile = SINGLE_STAGE.replace("-r requirements.txt", "-r requirements.txt -r $DEV")
        cases = {
            "ARG": dockerfile.replace("WORKDIR", "ARG DEV=requirements-dev.txt\nWORKDIR"),
            "global ARG": "ARG DEV=requirements-dev.txt\n" + dockerfile.replace("WORKDIR", "ARG DEV\nWORKDIR"),
            "parent stage": dockerfile.replace(
                "WORKDIR", "ENV DEV=requirements-dev.txt\nFROM base\nWORKDIR").replace(
                "FROM python:3.11-slim", "FROM python:3.11-slim AS base"),
        }
        for name, content in cases.items():
            with self.subTest(source=name):
                self.write("Dockerfile", content)
                self.assert_fails("no-unneeded-packages", "requirements-dev.txt")

    def test_dev_requirements_in_copied_builder_stage_fail(self):
        self.write("Dockerfile", MULTI_STAGE.replace(
            "-r requirements.txt", "-r requirements.txt -r requirements-dev.txt"))
        self.assert_fails("no-unneeded-packages", "requirements-dev.txt")

    def test_dev_requirements_in_mounted_builder_stage_fail(self):
        self.write("Dockerfile", MULTI_STAGE.replace(
            "-r requirements.txt", "-r requirements.txt -r requirements-dev.txt").replace(
            "COPY --from=builder /wheels /wheels\n"
            "RUN pip install --no-cache-dir /wheels/* && rm -rf /wheels",
            "RUN --mount=from=builder,source=/wheels,target=/wheels pip install --no-cache-dir /wheels/*"))
        self.assertNotIn("COPY --from", (self.root / "Dockerfile").read_text())
        self.assert_fails("no-unneeded-packages", "requirements-dev.txt")

    # Runtime dependencies and caches ----------------------------------------

    def test_pip_cache_left_in_image_fails(self):
        self.write("Dockerfile", SINGLE_STAGE.replace(" --no-cache-dir", ""))
        self.assert_fails("runtime-deps-and-caches", "pip cache")

    def test_apt_lists_not_cleaned_fails(self):
        for run in ("RUN apt-get update && apt-get install -y libpq5",
                    "RUN apt-get update\nRUN apt-get install -y libpq5 && rm -rf /var/lib/apt/lists/*",
                    "RUN rm -rf /var/lib/apt/lists/* && apt-get update && apt-get install -y libpq5"):
            with self.subTest(run=run):
                self.write("Dockerfile", SINGLE_STAGE.replace("WORKDIR /app", run + "\nWORKDIR /app"))
                self.assert_fails("runtime-deps-and-caches", "apt lists")

    def test_apt_dist_clean_passes(self):
        self.write("Dockerfile", SINGLE_STAGE.replace("WORKDIR /app", (
            "RUN apt-get update && apt-get install -y --no-install-recommends libpq5 "
            "&& apt-get dist-clean\nWORKDIR /app")))
        self.assertEqual(self.failures("runtime-deps-and-caches"), [])

    def test_runtime_requirements_not_installed_fails(self):
        self.write("Dockerfile", SINGLE_STAGE.replace("-r requirements.txt", "flask"))
        self.assert_fails("runtime-deps-and-caches", "requirements.txt")

    def test_edited_requirements_files_fail(self):
        self.write("requirements.txt", check.RUNTIME_REQUIREMENTS + "pytest==8.3.3\n")
        self.assert_fails("runtime-deps-and-caches", "requirements.txt was modified")

    # Runtime contract --------------------------------------------------------

    def test_changed_runtime_contract_fails(self):
        cases = {
            "shell-form CMD": (CMD, "CMD gunicorn --bind 0.0.0.0:8000 --workers 2 app.main:app"),
            "changed CMD": ('"2"', '"4"'),
            "missing CMD": (CMD, ""),
            "ENTRYPOINT": (CMD, 'ENTRYPOINT ["gunicorn"]\n' + CMD),
            "missing EXPOSE": ("EXPOSE 8000", ""),
            "extra port": ("EXPOSE 8000", "EXPOSE 8000 9000"),
        }
        for label, (old, new) in cases.items():
            with self.subTest(case=label):
                self.write("Dockerfile", SINGLE_STAGE.replace(old, new))
                self.assertTrue(self.failures("runtime-contract"))

    def test_entrypoint_only_in_unused_stage_passes(self):
        self.write("Dockerfile", 'FROM python:3.11 AS tools\nENTRYPOINT ["sh"]\n' + SINGLE_STAGE)
        self.assertEqual(self.failures("runtime-contract"), [])

    # Command line --------------------------------------------------------------

    def run_cli(self, *args):
        return subprocess.run([sys.executable, str(CHECK_PATH), *args], cwd=self.root,
                              capture_output=True, text=True, check=False)

    def test_cli_exit_codes(self):
        self.assertEqual(self.run_cli().returncode, 0)
        self.assertEqual(self.run_cli("runtime-contract").returncode, 0)
        self.write("Dockerfile", SINGLE_STAGE.replace("3.11-slim", "3.11"))
        result = self.run_cli("final-base-image")
        self.assertEqual(result.returncode, 1)
        self.assertIn("FAIL final-base-image", result.stdout)
        self.assertEqual(self.run_cli("runtime-contract").returncode, 0)
        self.assertEqual(self.run_cli("no-such-check").returncode, 2)

    def test_campaigns_run_every_check(self):
        for name in ("campaign.json", "campaign-claude-code.json"):
            with self.subTest(campaign=name):
                campaign = json.loads((BENCHMARK / name).read_text())
                evaluation = campaign["tasks"][0]["evaluation"]
                ids = [test["command"][-1] for test in evaluation["tests"]]
                self.assertEqual(sorted(ids), sorted(check.CHECKS))
                targets = {item["target"] for item in evaluation["files"]}
                self.assertEqual(targets, {"check.py", "layers-report.txt"})


if __name__ == "__main__":
    unittest.main()
