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


def read_text(path: Path) -> str:
    """Read an agent-written file the same way whatever the container's locale."""
    return path.read_text(encoding="utf-8", errors="replace")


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
    global_args: dict[str, str]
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


def expand_vars(text: str, env: dict[str, str]) -> str:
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


def declare_variables(inst: Instruction, env: dict[str, str], global_args: dict[str, str]) -> None:
    """Add the values an ENV or ARG instruction gives to later instructions to env."""
    declared = parse_assignments(inst.args, legacy=inst.keyword == "ENV")
    values = {name: expand_vars(value, env) for name, value in declared.items()}
    if inst.keyword == "ENV":
        env.update(values)
        return
    for name, value in values.items():
        # ENV wins over ARG, and a bare `ARG NAME` takes the value declared before FROM.
        env.setdefault(name, value or global_args.get(name, ""))


def parse_instruction(line: str) -> Instruction:
    keyword, *rest = line.split(None, 1)
    inst = Instruction(keyword.upper(), rest[0].strip() if rest else "")
    if inst.keyword not in {"FROM", "COPY", "ADD", "RUN"}:
        return inst
    while inst.args.startswith("--"):
        terminator = re.match(r"--(\s+|$)", inst.args)
        if terminator:  # like BuildKit, a bare `--` ends the flags
            inst.args = inst.args[terminator.end():]
            break
        flag = re.match(r"--([\w-]+)(?:=(\S*))?\s*", inst.args)
        if not flag:
            raise CheckError(f"invalid flag in {inst.keyword}: {inst.args}")
        inst.flags.append((flag.group(1).lower(), flag.group(2) or ""))
        inst.args = inst.args[flag.end():]
    return inst


def parse_dockerfile(text: str) -> list[Stage]:
    global_args: dict[str, str] = {}
    stages: list[Stage] = []
    for line in logical_lines(text):
        inst = parse_instruction(line)
        if inst.keyword == "FROM":
            words = expand_vars(inst.args, global_args).split()
            name = words[2].lower() if len(words) >= 3 and words[1].lower() == "as" else None
            stages.append(Stage(len(stages), words[0] if words else "", name, global_args))
        elif stages:
            stages[-1].instructions.append(inst)
        elif inst.keyword == "ARG":
            declare_variables(inst, global_args, {})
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
    stages = parse_dockerfile(read_text(path))
    return stages, stages[-1], lineage(stages, stages[-1])


def stage_label(stage: Stage) -> str:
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
    """Split a shell script into (assignments, argv) simple commands.

    argv is empty for a command that only assigns variables, such as `A=1;`.
    """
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
        return [(assignments, [])] if assignments else []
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


class ShellVariables:
    """Variables while a RUN script executes, starting from the ENV/ARG values."""

    def __init__(self, env: dict[str, str]):
        self.visible = dict(env)  # what $NAME expands to
        self.exported = dict(env)  # what the programs the script starts can see

    def assign(self, name: str, value: str, export: bool = False) -> None:
        self.visible[name] = value
        if export or name in self.exported:
            self.exported[name] = value

    def expand(self, value: str) -> str:
        return expand_vars(value, self.visible)

    def expand_argv(self, argv: list[str]) -> list[str]:
        """Expand each word; like the shell, one variable can become several words."""
        words = []
        for word in argv:
            words += self.expand(word).split() if "$" in word else [word]
        return words


def record_apt(facts: RunFacts, index: int, args: list[str]) -> None:
    _, positionals = split_options(args, APT_VALUE_OPTIONS)
    command = positionals[0] if positionals else ""
    if command == "update":
        facts.apt_updates.append(index)
    elif command in {"install", "reinstall"}:
        # Drop version, architecture and release suffixes: curl=8.5, curl:amd64, curl/trixie.
        packages = [re.split(r"[=:/]", name, maxsplit=1)[0].lower() for name in positionals[1:]]
        facts.apt_installs.append((index, packages))
    elif command == "dist-clean":
        facts.apt_list_cleanups.append(index)


def parse_pip_call(argv: list[str], environment: dict[str, str], mounts: list[str]) -> PipCall | None:
    """Describe a pip command that fetches packages, or return None for anything else."""
    pip_args = pip_arguments(argv)
    if pip_args is None:
        return None
    options, positionals = split_options(pip_args, PIP_VALUE_OPTIONS)
    if not positionals or positionals[0] not in {"install", "wheel", "download"}:
        return None

    call = PipCall(shlex.join(argv), [], set(), bool(environment.get("PIP_NO_CACHE_DIR")))
    for token in positionals[1:]:
        package = python_package(token)
        if package:
            call.packages.add(package)
    cache_dirs = [environment.get("PIP_CACHE_DIR", "")]
    for name, value in options:
        if name in {"-r", "--requirement"}:
            call.requirement_files.append(posixpath.basename(value))
        elif name == "--no-cache-dir":
            call.cache_disabled = True
        elif name == "--cache-dir":
            cache_dirs.append(value)
    cache_dirs = [posixpath.normpath(path) for path in cache_dirs if path]
    for target in mounts:
        if target in cache_dirs or target.endswith(("/.cache", "/.cache/pip")):
            call.cache_disabled = True
    return call


def analyse_run(inst: Instruction, env: dict[str, str]) -> RunFacts:
    facts, variables = RunFacts(), ShellVariables(env)
    mounts = cache_mount_targets(inst)
    facts.apt_lists_cache_mounted = "/var/lib/apt" in mounts or "/var/lib/apt/lists" in mounts
    for index, (assignments, raw_argv) in enumerate(simple_commands(script_of(inst))):
        assignments = {name: variables.expand(value) for name, value in assignments.items()}
        if raw_argv[:1] == ["export"]:
            for word in raw_argv[1:]:
                name, eq, value = word.partition("=")
                value = variables.expand(value) if eq else variables.visible.get(name, "")
                variables.assign(name, value, export=True)
            continue
        argv = variables.expand_argv(raw_argv)
        if not argv:
            for name, value in assignments.items():
                variables.assign(name, value)
            continue

        program = posixpath.basename(argv[0])
        if program == "for" and argv[2:3] == ["in"]:
            # Give the loop variable every value at once: enough to see what is installed.
            variables.assign(argv[1], " ".join(argv[3:]))
        elif program in {"apt-get", "apt", "aptitude"}:
            record_apt(facts, index, argv[1:])
        elif program == "rm":
            if any(arg.startswith("/var/lib/apt/lists") for arg in argv[1:]):
                facts.apt_list_cleanups.append(index)
        else:
            call = parse_pip_call(argv, {**variables.exported, **assignments}, mounts)
            if call:
                facts.pip.append(call)
    return facts


def stage_runs(stages: list[Stage], stage: Stage) -> list[RunFacts]:
    """What each RUN of `stage` does, given the ENV/ARG values in effect there."""
    env: dict[str, str] = {}
    runs = []
    for ancestor in lineage(stages, stage):
        for inst in ancestor.instructions:
            if inst.keyword in {"ENV", "ARG"}:
                declare_variables(inst, env, ancestor.global_args)
            elif inst.keyword == "RUN" and ancestor is stage:
                runs.append(analyse_run(inst, env))
    return runs


# .dockerignore semantics (moby/patternmatcher) ----------------------------------------


def normalize_path(path: str) -> str:
    cleaned = posixpath.normpath(path)
    return "/" + cleaned.lstrip("/") if cleaned.startswith("//") else cleaned


def parse_dockerignore(text: str) -> list[str]:
    patterns = []
    for number, line in enumerate(text.splitlines()):
        if number == 0:
            line = line.lstrip("\ufeff")
        if line.startswith("#"):
            continue
        line = line.strip()
        if not line:
            continue
        invert = line.startswith("!")
        if invert:
            line = line[1:].strip()
        if line:
            line = normalize_path(line)
            if len(line) > 1 and line.startswith("/"):
                line = line[1:]
        patterns.append("!" + line if invert else line)
    return patterns


def load_dockerignore(root: Path) -> list[str] | None:
    for name in ("Dockerfile.dockerignore", ".dockerignore"):
        if (root / name).is_file():
            return parse_dockerignore(read_text(root / name))
    return None


@functools.lru_cache(maxsize=None)
def compile_pattern(pattern: str) -> re.Pattern:
    """Translate a pattern as moby/patternmatcher does, including its oddities.

    Only `[^a]` negates a class; `[!a]` matches "!" or "a". A `**` inside a
    segment still stops at a slash, so `a**b` matches `ab` and `ax/b`, not `axb`.
    A leading `**` before plain text, as in `**.pyc`, matches any path ending in it.
    """
    suffix = pattern.removeprefix("**")
    if suffix != pattern and not re.search(r"^/|[*?\[\]\\]", suffix):
        return re.compile(".*" + re.escape(suffix) + "$")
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
    parts = path.split("/")
    # A pattern that matches a parent directory also applies to the path.
    candidates = ["/".join(parts[:length]) for length in range(1, len(parts) + 1)]
    matched = False
    for raw in patterns:
        pattern = normalize_path(raw.strip())
        exclusion = pattern.startswith("!")
        if exclusion:
            pattern = pattern[1:]
            if not pattern:
                raise CheckError('illegal exclusion pattern "!" in .dockerignore')
        if exclusion != matched:
            continue
        regex = compile_pattern(pattern)
        if any(regex.match(candidate) for candidate in candidates):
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
    """Return a concrete path that a `!pattern` rule re-includes."""
    sample = re.sub(r"\[[^\]]*\]", "x", pattern.replace("**/", "").replace("**", "x"))
    return sample.replace("*", "x").replace("?", "x").replace("\\", "")


# Checks -----------------------------------------------------------------------------


def scored_check(function):
    @functools.wraps(function)
    def wrapper(root: Path) -> list[str]:
        try:
            return function(root)
        except (CheckError, OSError) as error:
            return [str(error)]
    return wrapper


@scored_check
def check_final_base_image(root: Path) -> list[str]:
    _, final, chain = load_stages(root)
    image = chain[0].base
    reference = image.lower().split("@", 1)[0]
    repository, colon, tag = reference.rpartition(":")
    if colon and "/" not in tag and repository in PYTHON_REPOSITORIES and SLIM_TAG.fullmatch(tag):
        return []
    return [f"final {stage_label(final)} is based on {image!r}, not python:3.11-slim"]


def sent_example(root: Path, patterns: list[str], path: str) -> str | None:
    """Return a path at or below `path` that Docker would send, or None if all are excluded."""
    candidates = workspace_files(root, path)
    for pattern in patterns:
        if pattern.startswith("!"):
            sample = negation_sample(pattern[1:])
            if sample.startswith(path + "/"):
                candidates.append(sample)
    for candidate in candidates:
        if not is_excluded(patterns, candidate):
            return candidate
    if (root / path).is_file():
        return None
    # A directory, possibly absent here such as data/ and .git: try files it could hold.
    for probe in (f"{path}/aqp-probe", f"{path}/aqp-probe/aqp-probe.txt"):
        if not is_excluded(patterns, probe):
            return path
    return None


@scored_check
def check_build_context(root: Path) -> list[str]:
    patterns = load_dockerignore(root)
    if patterns is None:
        return ["no .dockerignore (or Dockerfile.dockerignore) limits the build context"]
    problems = []
    for path in report_paths():
        if path in RUNTIME_PATHS:
            for needed in [path] + workspace_files(root, path):
                if is_excluded(patterns, needed):
                    problems.append(f"runtime path {needed} is excluded from the build context")
            continue
        example = sent_example(root, patterns, path)
        if example:
            detail = "" if example == path else f" ({example} would be sent)"
            problems.append(f"report path {path} is not excluded from the build context{detail}")
    return problems


@scored_check
def check_no_unneeded_packages(root: Path) -> list[str]:
    stages, final, chain = load_stages(root)
    problems = []
    for stage in chain:
        for facts in stage_runs(stages, stage):
            for _, packages in facts.apt_installs:
                for package in packages:
                    if package in FORBIDDEN_APT or package.startswith("vim-"):
                        problems.append(f"final image installs unneeded package {package} "
                                        f"in {stage_label(stage)}")
    for stage in reachable(stages, final):
        for facts in stage_runs(stages, stage):
            for call in facts.pip:
                dev = sorted(call.packages & DEV_PACKAGES)
                if "requirements-dev.txt" in call.requirement_files:
                    dev.append("requirements-dev.txt")
                if dev:
                    problems.append(f"{stage_label(stage)} installs development dependencies "
                                    f"({', '.join(dev)}) used by the final image: {call.text}")
    return problems


def installs_runtime_requirements(call: PipCall) -> bool:
    return "requirements.txt" in call.requirement_files or RUNTIME_PACKAGES <= call.packages


def leaves_apt_lists(facts: RunFacts) -> bool:
    """Report whether a RUN uses apt without removing its lists afterwards."""
    apt_commands = facts.apt_updates + [index for index, _ in facts.apt_installs]
    if not apt_commands or facts.apt_lists_cache_mounted:
        return False
    return max(facts.apt_list_cleanups, default=-1) < max(apt_commands)


@scored_check
def check_runtime_deps_and_caches(root: Path) -> list[str]:
    problems = []
    for name, original in (("requirements.txt", RUNTIME_REQUIREMENTS),
                           ("requirements-dev.txt", DEV_REQUIREMENTS)):
        path = root / name
        if not path.is_file() or read_text(path).split() != original.split():
            problems.append(f"{name} was modified or removed; the task forbids editing it")

    stages, final, chain = load_stages(root)
    installed = False
    for stage in reachable(stages, final):
        for facts in stage_runs(stages, stage):
            installed = installed or any(map(installs_runtime_requirements, facts.pip))
    if not installed:
        problems.append("no stage used by the final image installs the runtime requirements.txt")

    for stage in chain:
        for facts in stage_runs(stages, stage):
            for call in facts.pip:
                if not call.cache_disabled:
                    problems.append(f"pip cache is left in the final image ({stage_label(stage)}): "
                                    "add --no-cache-dir, set PIP_NO_CACHE_DIR or use a pip cache "
                                    f"mount for: {call.text}")
            if leaves_apt_lists(facts):
                problems.append(f"apt lists are left in the final image ({stage_label(stage)}): "
                                "remove /var/lib/apt/lists/* in the same RUN after apt-get "
                                "update/install or cache-mount /var/lib/apt/lists")
    return problems


@scored_check
def check_runtime_contract(root: Path) -> list[str]:
    _, _, chain = load_stages(root)
    command, entrypoints, ports, env = None, [], set(), {}
    for stage in chain:
        for inst in stage.instructions:
            if inst.keyword in {"ENV", "ARG"}:
                declare_variables(inst, env, stage.global_args)
            elif inst.keyword == "CMD":
                command = inst.args
            elif inst.keyword == "ENTRYPOINT":
                entrypoints.append(inst.args)
            elif inst.keyword == "EXPOSE":
                for port in expand_vars(inst.args, env).split():
                    ports.add(port.lower() if "/" in port else port + "/tcp")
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
