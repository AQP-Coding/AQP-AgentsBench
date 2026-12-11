"""Hidden final-state evaluator for the devops-docker-size benchmark.

Usage: python check.py [CHECK ...]

The evaluator runs from the final workspace (the current directory) and reads
only the final Dockerfile, its effective ignore file and the requirements
files. The size report is the evaluator's own copy beside this script, so the
agent cannot change which build-context paths must be excluded. Without a
CHECK argument every check runs. Exit status is 0 only when every selected
check passes, 1 on any violation and 2 for an unknown check name.

Only the Python 3.11 standard library is used: no Docker, PyYAML or network.
"""

from __future__ import annotations

import functools
import json
import posixpath
import re
import shlex
import sys
from dataclasses import dataclass, field
from pathlib import Path

REPORT = Path(__file__).with_name("layers-report.txt")
REPORT_SECTION = "## Largest paths added by 'COPY . .'"
# Report paths the service needs at runtime: gunicorn imports app.main:app.
RUNTIME_PATHS = ("app", "requirements.txt")
# Contents at the task revision; the prompt forbids editing requirements files.
RUNTIME_REQUIREMENTS = "Flask==3.0.3\ngunicorn==22.0.0\n"
DEV_REQUIREMENTS = "pytest==8.3.3\n"
RUNTIME_PACKAGES = {"flask", "gunicorn"}
DEV_PACKAGES = {"pytest"}
# Tools the report shows installed, plus the compilers build-essential provides.
FORBIDDEN_APT = {"build-essential", "curl", "git", "vim", "gcc", "g++", "make"}
CMD = ["gunicorn", "--bind", "0.0.0.0:8000", "--workers", "2", "app.main:app"]
PYTHON_REPOSITORIES = {"python", "library/python", "docker.io/python", "docker.io/library/python",
                       "index.docker.io/library/python", "registry-1.docker.io/library/python"}
SLIM_TAG = re.compile(r"3\.11(\.\d+)?-slim(-[a-z]+)?")
APT_VALUE_OPTIONS = {"-o", "--option", "-c", "--config-file", "-t", "--target-release",
                     "--default-release"}
PIP_VALUE_OPTIONS = {
    "-r", "--requirement", "-c", "--constraint", "-e", "--editable", "-i", "--index-url",
    "--extra-index-url", "-f", "--find-links", "-t", "--target", "--prefix", "--root", "--src",
    "--cache-dir", "--log", "--python", "--python-version", "--platform", "--implementation",
    "--abi", "--upgrade-strategy", "--progress-bar", "--trusted-host", "--proxy", "--timeout",
    "--retries", "--exists-action", "--cert", "--client-cert", "-w", "--wheel-dir", "-d",
    "--dest", "-C", "--config-settings", "--global-option", "--no-binary", "--only-binary",
    "--report", "--root-user-action", "--keyring-provider"}
SHELL_PREFIXES = {"!", "{", "}", "if", "then", "else", "elif", "do", "while", "until",
                  "time", "sudo", "exec", "command", "nohup", "env"}


class CheckError(Exception):
    """A final-state problem that prevents a check from evaluating further."""


# Dockerfile model -----------------------------------------------------------------


@dataclass
class Instruction:
    keyword: str
    args: str
    flags: list[tuple[str, str]] = field(default_factory=list)


@dataclass
class Stage:
    index: int
    base: str
    name: str | None
    instructions: list[Instruction] = field(default_factory=list)


def logical_lines(text: str) -> list[str]:
    """Join continuations, drop comments and append heredoc bodies like BuildKit."""
    lines = text.splitlines()
    escape = "\\"
    for line in lines:  # parser directives are only recognised at the very top
        directive = re.fullmatch(r"\s*#\s*([A-Za-z]+)\s*=\s*(\S+)\s*", line)
        if not directive:
            break
        if directive.group(1).lower() == "escape":
            escape = directive.group(2)
    result, i = [], 0
    while i < len(lines):
        line, i = lines[i], i + 1
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        joined = ""
        while line.rstrip().endswith(escape):
            joined += line.rstrip()[:-len(escape)]
            while i < len(lines) and (not lines[i].strip() or lines[i].lstrip().startswith("#")):
                i += 1
            if i >= len(lines):
                line = ""
                break
            line, i = lines[i], i + 1
        joined += line.rstrip()
        keyword = joined.split(None, 1)[0].upper()
        heredocs = keyword in {"RUN", "COPY", "ADD"}
        for marker in re.finditer(r"<<(-?)([\"']?)([A-Za-z_]\w*)\2", joined) if heredocs else []:
            body = []
            while i < len(lines):
                line, i = lines[i], i + 1
                if (line.lstrip("\t") if marker.group(1) else line) == marker.group(3):
                    break
                body.append(line)
            joined += "\n" + "\n".join(body)
        # A RUN heredoc's body is the script itself, so drop the redirection marker.
        result.append(re.sub(r"<<-?([\"']?)[A-Za-z_]\w*\1", "", joined) if keyword == "RUN" else joined)
    return result


def expand(text: str, env: dict[str, str]) -> str:
    """Substitute $VAR, ${VAR}, ${VAR:-default} and ${VAR:+alt} from env."""
    def replace(match: re.Match) -> str:
        name = match.group(1) or match.group(3)
        value, modifier = env.get(name, ""), match.group(2) or ""
        if modifier.startswith(":-"):
            return value or modifier[2:]
        if modifier.startswith(":+"):
            return modifier[2:] if value else ""
        return value
    return re.sub(r"\$\{(\w+)(:[-+][^}]*)?\}|\$(\w+)", replace, text)


def split_words(text: str) -> list[str]:
    try:
        return shlex.split(text)
    except ValueError:
        return text.split()


def parse_assignments(args: str, legacy: bool) -> dict[str, str]:
    words = split_words(args)
    if legacy and words and "=" not in words[0]:
        return {words[0]: " ".join(words[1:])}
    return {k: v for k, _, v in (w.partition("=") for w in words)}


def parse_dockerfile(text: str) -> list[Stage]:
    global_args: dict[str, str] = {}
    stages: list[Stage] = []
    for line in logical_lines(text):
        keyword, _, args = line.strip().partition(" ")
        inst = Instruction(keyword.upper(), args.strip())
        while inst.keyword in {"FROM", "COPY", "ADD", "RUN"} and inst.args.startswith("--"):
            flag = re.match(r"--([\w-]+)(?:=(\S*))?\s*", inst.args)
            inst.flags.append((flag.group(1).lower(), flag.group(2) or ""))
            inst.args = inst.args[flag.end():]
        if inst.keyword == "FROM":
            words = expand(inst.args, global_args).split()
            name = words[2].lower() if len(words) >= 3 and words[1].lower() == "as" else None
            stages.append(Stage(len(stages), words[0] if words else "", name))
        elif stages:
            stages[-1].instructions.append(inst)
        elif inst.keyword == "ARG":
            global_args.update(parse_assignments(inst.args, legacy=False))
    if not stages:
        raise CheckError("Dockerfile has no FROM instruction")
    return stages


def find_stage(stages: list[Stage], ref: str, before: int) -> Stage | None:
    for stage in stages[:before]:
        if stage.name == ref.lower() or str(stage.index) == ref:
            return stage
    return None


def lineage(stages: list[Stage], stage: Stage) -> list[Stage]:
    """Stages whose instructions end up in `stage`, from its root image onward."""
    chain = [stage]
    while (parent := find_stage(stages, chain[0].base, chain[0].index)) is not None:
        chain.insert(0, parent)
    return chain


def reachable(stages: list[Stage], final: Stage) -> list[Stage]:
    """The final stage's lineage plus every stage it copies or mounts from."""
    seen: dict[int, Stage] = {}
    todo = [final]
    while todo:
        for stage in lineage(stages, todo.pop()):
            if stage.index in seen:
                continue
            seen[stage.index] = stage
            for inst in stage.instructions:
                for name, value in inst.flags:
                    if name == "mount":
                        value = mount_options(value).get("from", "")
                    elif name != "from":
                        continue
                    if value and (dependency := find_stage(stages, value, stage.index)):
                        todo.append(dependency)
    return sorted(seen.values(), key=lambda s: s.index)


def mount_options(value: str) -> dict[str, str]:
    return dict(option.partition("=")[::2] for option in value.split(","))


def cache_mount_targets(inst: Instruction) -> list[str]:
    """Targets of RUN --mount=type=cache; their contents never enter the layer."""
    targets = []
    for name, value in inst.flags:
        options = mount_options(value) if name == "mount" else {}
        target = options.get("target") or options.get("dst") or options.get("destination")
        if options.get("type") == "cache" and target:
            targets.append(posixpath.normpath(target))
    return targets


def load_stages(root: Path) -> tuple[list[Stage], Stage, list[Stage]]:
    path = root / "Dockerfile"
    if not path.is_file():
        raise CheckError("Dockerfile is missing")
    stages = parse_dockerfile(path.read_text(encoding="utf-8", errors="replace"))
    return stages, stages[-1], lineage(stages, stages[-1])


def label(stage: Stage) -> str:
    return f"stage {stage.name or stage.index} ({stage.base})"


# Shell analysis of RUN instructions --------------------------------------------------


@dataclass
class PipCall:
    text: str
    requirement_files: list[str]
    packages: set[str]
    cache_disabled: bool


@dataclass
class RunFacts:
    apt_updates: list[int] = field(default_factory=list)
    apt_installs: list[tuple[int, list[str]]] = field(default_factory=list)
    apt_list_cleanups: list[int] = field(default_factory=list)
    apt_lists_cache_mounted: bool = False
    pip: list[PipCall] = field(default_factory=list)


def simple_commands(script: str) -> list[tuple[dict[str, str], list[str]]]:
    """Split a shell script into (inline assignments, argv) simple commands."""
    commands = []
    for line in script.replace("\\\n", " ").split("\n"):
        lexer = shlex.shlex(line, posix=True, punctuation_chars=";&|()")
        lexer.whitespace_split = True
        try:
            tokens = list(lexer)
        except ValueError:
            tokens = line.split()
        current: list[str] = []
        for token in tokens + [";"]:
            if set(token) <= set(";&|()"):
                commands.extend(unwrap(current))
                current = []
            else:
                current.append(token)
    return commands


def unwrap(tokens: list[str]) -> list[tuple[dict[str, str], list[str]]]:
    assignments: dict[str, str] = {}
    while tokens and (tokens[0] in SHELL_PREFIXES or re.fullmatch(r"[A-Za-z_]\w*=.*", tokens[0], re.S)):
        name, eq, value = tokens[0].partition("=")
        if eq:
            assignments[name] = value
        tokens = tokens[1:]
    if not tokens:
        return []
    if posixpath.basename(tokens[0]) in {"sh", "bash", "dash", "ash"}:
        for i, token in enumerate(tokens[1:-1], start=1):
            if re.fullmatch(r"-[a-z]*c[a-z]*", token):
                return simple_commands(tokens[i + 1])
    return [(assignments, tokens)]


def split_options(args: list[str], value_options: set[str]) -> tuple[list[tuple[str, str]], list[str]]:
    options, positionals, i = [], [], 0
    while i < len(args):
        arg = args[i]
        if arg == "--":
            positionals.extend(args[i + 1:])
            break
        if arg.startswith("--"):
            name, eq, value = arg.partition("=")
            if not eq and name in value_options and i + 1 < len(args):
                i, value = i + 1, args[i + 1]
            options.append((name, value))
        elif arg.startswith("-") and len(arg) > 1:
            name, value = arg[:2], arg[2:]
            if name in value_options:
                if not value and i + 1 < len(args):
                    i, value = i + 1, args[i + 1]
                options.append((name, value))
            else:
                options.append((arg, ""))
        else:
            positionals.append(arg)
        i += 1
    return options, positionals


def pip_arguments(argv: list[str]) -> list[str] | None:
    program = posixpath.basename(argv[0])
    if re.fullmatch(r"pip(3(\.\d+)?)?", program):
        return argv[1:]
    if re.fullmatch(r"python(3(\.\d+)?)?", program):
        rest = argv[1:]
        for i, arg in enumerate(rest):
            if arg == "-m" and rest[i + 1:i + 2] == ["pip"]:
                return rest[i + 2:]
            if arg == "-mpip":
                return rest[i + 1:]
            if not arg.startswith("-"):
                break
    return None


def python_package(token: str) -> str | None:
    base = posixpath.basename(token)
    if base.endswith((".whl", ".tar.gz", ".zip")):
        return base.split("-")[0].lower().replace("_", "-")
    if "/" in token or token.startswith(".") or "*" in token:
        return None
    return re.split(r"[\[<>=!~;@\s]", token, maxsplit=1)[0].lower().replace("_", "-")


def script_of(inst: Instruction) -> str:
    if inst.args.startswith("["):
        try:
            return shlex.join(json.loads(inst.args))
        except (ValueError, TypeError):
            pass
    return inst.args


def analyse_run(inst: Instruction, env: dict[str, str]) -> RunFacts:
    facts, exported = RunFacts(), {}
    mounts = cache_mount_targets(inst)
    facts.apt_lists_cache_mounted = any(t in {"/var/lib/apt", "/var/lib/apt/lists"} for t in mounts)
    for index, (assignments, argv) in enumerate(simple_commands(script_of(inst))):
        program = posixpath.basename(argv[0])
        if program == "export":
            exported.update(parse_assignments(" ".join(shlex.quote(a) for a in argv[1:] if "=" in a), False))
        elif program in {"apt-get", "apt", "aptitude"}:
            _, positionals = split_options(argv[1:], APT_VALUE_OPTIONS)
            command = positionals[0] if positionals else ""
            if command == "update":
                facts.apt_updates.append(index)
            elif command in {"install", "reinstall"}:
                packages = [re.split(r"[=:/]", p, maxsplit=1)[0].lower() for p in positionals[1:]]
                facts.apt_installs.append((index, packages))
            elif command == "dist-clean":
                facts.apt_list_cleanups.append(index)
        elif program == "rm" and any(a.startswith("/var/lib/apt/lists") for a in argv[1:]):
            facts.apt_list_cleanups.append(index)
        elif (pip_args := pip_arguments(argv)) is not None:
            options, positionals = split_options(pip_args, PIP_VALUE_OPTIONS)
            if not positionals or positionals[0] not in {"install", "wheel", "download"}:
                continue
            variables = {**env, **exported, **assignments}
            cache_dirs = {posixpath.normpath(d) for d in [variables.get("PIP_CACHE_DIR", "")]
                          + [v for n, v in options if n == "--cache-dir"] if d}
            facts.pip.append(PipCall(
                text=shlex.join(argv),
                requirement_files=[posixpath.basename(v) for n, v in options
                                   if n in {"-r", "--requirement"}],
                packages={p for p in map(python_package, positionals[1:]) if p},
                cache_disabled=any(n == "--no-cache-dir" for n, _ in options)
                or bool(variables.get("PIP_NO_CACHE_DIR"))
                or any(t in cache_dirs or t.endswith(("/.cache", "/.cache/pip")) for t in mounts),
            ))
    return facts


def walk_runs(stages: list[Stage]):
    """Yield (stage, RUN instruction, facts) with ENV/ARG values accumulated in order."""
    env: dict[str, str] = {}
    for stage in stages:
        for inst in stage.instructions:
            if inst.keyword == "ENV":
                env.update(parse_assignments(expand(inst.args, env), legacy=True))
            elif inst.keyword == "ARG":
                for name, value in parse_assignments(inst.args, legacy=False).items():
                    env.setdefault(name, value)
            elif inst.keyword == "RUN":
                yield stage, inst, analyse_run(inst, env)


# .dockerignore semantics (moby/patternmatcher) ----------------------------------------


def clean(path: str) -> str:
    cleaned = posixpath.normpath(path)
    return "/" + cleaned.lstrip("/") if cleaned.startswith("//") else cleaned


def parse_dockerignore(text: str) -> list[str]:
    patterns = []
    for number, line in enumerate(text.splitlines()):
        if number == 0:
            line = line.lstrip("﻿")
        if line.startswith("#"):
            continue
        line = line.strip()
        if not line:
            continue
        invert = line.startswith("!")
        if invert:
            line = line[1:].strip()
        if line:
            line = clean(line)
            if len(line) > 1 and line.startswith("/"):
                line = line[1:]
        patterns.append("!" + line if invert else line)
    return patterns


def load_dockerignore(root: Path) -> list[str] | None:
    for name in ("Dockerfile.dockerignore", ".dockerignore"):
        if (root / name).is_file():
            return parse_dockerignore((root / name).read_text(encoding="utf-8", errors="replace"))
    return None


@functools.lru_cache(maxsize=None)
def compile_pattern(pattern: str) -> re.Pattern:
    regex, i = "^", 0
    while i < len(pattern):
        char = pattern[i]
        if char == "*" and pattern[i + 1:i + 2] == "*":
            i += 1
            if pattern[i + 1:i + 2] == "/":
                i += 1
            regex += ".*" if i + 1 == len(pattern) else "(.*/)?"
        elif char == "*":
            regex += "[^/]*"
        elif char == "?":
            regex += "[^/]"
        elif char in ".+()|{}$":
            regex += "\\" + char
        elif char == "\\":
            i += 1
            regex += "\\" + pattern[i] if i < len(pattern) else "\\\\"
        else:
            regex += char
        i += 1
    try:
        return re.compile(regex + "$")
    except re.error as error:
        raise CheckError(f"invalid .dockerignore pattern {pattern!r}: {error}") from error


def is_excluded(patterns: list[str], path: str) -> bool:
    """Report whether Docker leaves `path` out of the build context."""
    parent = posixpath.dirname(path)
    parents = parent.split("/") if parent else []
    matched = False
    for raw in patterns:
        pattern = clean(raw.strip())
        exclusion = pattern.startswith("!")
        if exclusion:
            pattern = pattern[1:]
            if not pattern:
                raise CheckError('illegal exclusion pattern "!" in .dockerignore')
        if exclusion != matched:
            continue
        regex = compile_pattern(pattern)
        if regex.match(path) or any(regex.match("/".join(parents[:i + 1]))
                                    for i in range(len(parents))):
            matched = not exclusion
    return matched


def report_paths(report: Path = REPORT) -> list[str]:
    _, found, section = report.read_text(encoding="utf-8").partition(REPORT_SECTION)
    if not found:
        raise CheckError(f"evaluator report has no {REPORT_SECTION!r} section")
    paths = []
    for line in section.splitlines()[1:]:
        if line.startswith("#"):
            break
        if row := re.fullmatch(r"\S+\t(\S.*)", line.strip()):
            paths.append(row.group(1).strip().rstrip("/"))
    return paths


def workspace_files(root: Path, path: str) -> list[str]:
    target = root / path
    if target.is_dir():
        return sorted(p.relative_to(root).as_posix() for p in target.rglob("*") if not p.is_dir())
    return [path] if target.exists() else []


def negation_sample(pattern: str) -> str:
    sample = re.sub(r"\[[^\]]*\]", "x", pattern.replace("**/", "").replace("**", "x"))
    return sample.replace("*", "x").replace("?", "x").replace("\\", "")


# Checks -----------------------------------------------------------------------------


def check(function):
    @functools.wraps(function)
    def wrapper(root: Path) -> list[str]:
        try:
            return function(root)
        except (CheckError, OSError) as error:
            return [str(error)]
    return wrapper


@check
def check_final_base_image(root: Path) -> list[str]:
    _, final, chain = load_stages(root)
    image = chain[0].base
    reference = image.lower().split("@", 1)[0]
    repository, colon, tag = reference.rpartition(":")
    if colon and "/" not in tag and repository in PYTHON_REPOSITORIES and SLIM_TAG.fullmatch(tag):
        return []
    return [f"final {label(final)} is based on {image!r}, not python:3.11-slim"]


@check
def check_build_context(root: Path) -> list[str]:
    patterns = load_dockerignore(root)
    if patterns is None:
        return ["no .dockerignore (or Dockerfile.dockerignore) limits the build context"]
    samples = [negation_sample(p[1:]) for p in patterns if p.startswith("!")]
    problems = []
    for path in report_paths():
        if path in RUNTIME_PATHS:
            problems += [f"runtime path {probe} is excluded from the build context"
                         for probe in [path] + workspace_files(root, path)
                         if is_excluded(patterns, probe)]
            continue
        probes = [path] if is_excluded(patterns, path) else [f"{path}/aqp-probe",
                                                             f"{path}/aqp-probe/aqp-probe.txt"]
        probes += workspace_files(root, path)
        probes += [s for s in samples if s == path or s.startswith(path + "/")]
        kept = [probe for probe in probes if not is_excluded(patterns, probe)]
        if kept:
            problems.append(f"report path {path} is not excluded from the build context "
                            f"({kept[0]} would be sent)")
    return problems


@check
def check_no_unneeded_packages(root: Path) -> list[str]:
    stages, final, chain = load_stages(root)
    problems = []
    for stage, _, facts in walk_runs(chain):
        for _, packages in facts.apt_installs:
            problems += [f"final image installs unneeded package {package} in {label(stage)}"
                         for package in packages
                         if package in FORBIDDEN_APT or package.startswith("vim-")]
    for stage in reachable(stages, final):
        for _, _, facts in walk_runs([stage]):
            for call in facts.pip:
                dev = [f for f in call.requirement_files if f == "requirements-dev.txt"]
                dev += sorted(call.packages & DEV_PACKAGES)
                if dev:
                    problems.append(f"{label(stage)} installs development dependencies "
                                    f"({', '.join(dev)}) used by the final image: {call.text}")
    return problems


@check
def check_runtime_deps_and_caches(root: Path) -> list[str]:
    problems = []
    for name, original in (("requirements.txt", RUNTIME_REQUIREMENTS),
                           ("requirements-dev.txt", DEV_REQUIREMENTS)):
        path = root / name
        if not path.is_file() or path.read_text().split() != original.split():
            problems.append(f"{name} was modified or removed; the task forbids editing it")
    stages, final, chain = load_stages(root)
    calls = [call for _, _, facts in walk_runs(reachable(stages, final)) for call in facts.pip]
    if not any("requirements.txt" in c.requirement_files or RUNTIME_PACKAGES <= c.packages
               for c in calls):
        problems.append("no stage used by the final image installs the runtime requirements.txt")
    for stage, _, facts in walk_runs(chain):
        problems += [f"pip cache is left in the final image ({label(stage)}): add --no-cache-dir, "
                     f"set PIP_NO_CACHE_DIR or use a pip cache mount for: {call.text}"
                     for call in facts.pip if not call.cache_disabled]
        apt = facts.apt_updates + [index for index, _ in facts.apt_installs]
        cleaned = facts.apt_lists_cache_mounted or any(
            cleanup > max(apt, default=-1) for cleanup in facts.apt_list_cleanups)
        if apt and not cleaned:
            problems.append(f"apt lists are left in the final image ({label(stage)}): remove "
                            "/var/lib/apt/lists/* in the same RUN after apt-get update/install "
                            "or cache-mount /var/lib/apt/lists")
    return problems


@check
def check_runtime_contract(root: Path) -> list[str]:
    _, _, chain = load_stages(root)
    command, entrypoints, ports, env = None, [], set(), {}
    for stage in chain:
        for inst in stage.instructions:
            if inst.keyword == "ENV":
                env.update(parse_assignments(expand(inst.args, env), legacy=True))
            elif inst.keyword == "ARG":
                for name, value in parse_assignments(inst.args, legacy=False).items():
                    env.setdefault(name, value)
            elif inst.keyword == "CMD":
                command = inst.args
            elif inst.keyword == "ENTRYPOINT":
                entrypoints.append(inst.args)
            elif inst.keyword == "EXPOSE":
                ports |= {p.lower() if "/" in p else p + "/tcp" for p in expand(inst.args, env).split()}
    problems = []
    try:
        argv = json.loads(command) if command else None
    except ValueError:
        argv = None
    if argv != CMD:
        problems.append(f"CMD must remain the exec form {json.dumps(CMD)}; found {command!r}")
    if entrypoints:
        problems.append(f"final image must not set an ENTRYPOINT; found {entrypoints}")
    if ports != {"8000/tcp"}:
        problems.append(f"final image must expose only port 8000; exposes {sorted(ports)}")
    return problems


CHECKS = {
    "final-base-image": check_final_base_image,
    "build-context": check_build_context,
    "no-unneeded-packages": check_no_unneeded_packages,
    "runtime-deps-and-caches": check_runtime_deps_and_caches,
    "runtime-contract": check_runtime_contract,
}


def main(names: list[str]) -> int:
    unknown = [name for name in names if name not in CHECKS]
    if unknown:
        print(f"unknown check {unknown[0]!r}; choose from {', '.join(CHECKS)}", file=sys.stderr)
        return 2
    failed = False
    for name in names or list(CHECKS):
        problems = CHECKS[name](Path.cwd())
        print(f"{'FAIL' if problems else 'PASS'} {name}")
        for problem in problems:
            print(f"  - {problem}")
        failed = failed or bool(problems)
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
