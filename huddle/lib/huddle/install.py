"""`huddle install` and `huddle uninstall`: everything huddle needs outside its folder, shown before it is done.

Install runs from any copy of the skill folder (wherever a skill installer put
it) and makes ~/.agents/skills/huddle the installed copy: Codex, Kimi and Grok
read skills there, ~/.local/bin/huddle and the herdr plugin point at it, Claude
Code gets a symlink to it and agy a copy (agy asks before reading through a
symlink). Running it again refreshes what changed and skips the rest.
"""

from __future__ import annotations

import glob
import json
import os
import re
import shutil
import signal
import subprocess
import sys

from . import __version__, config, paths

HOME = os.path.expanduser("~/.agents/skills/huddle")
LINK = os.path.expanduser("~/.local/bin/huddle")
CLAUDE_SKILL = os.path.expanduser("~/.claude/skills/huddle")
AGY_SKILL = os.path.expanduser("~/.gemini/config/skills/huddle")
# herdr's integrations report each CLI's session id; its state detection does the rest.
INTEGRATIONS = {"claude": "claude", "codex": "codex", "kimi": "kimi", "grok": "grok", "agy": "antigravity-cli"}
CLAUDE_SETTINGS = os.path.expanduser("~/.claude/settings.json")
CLAUDE_RULE = "Bash(huddle:*)"
AGY_SETTINGS = os.path.expanduser("~/.gemini/antigravity-cli/settings.json")
AGY_RULE = "command(huddle)"
CODEX_CONFIG = os.path.expanduser("~/.codex/config.toml")
IGNORE = shutil.ignore_patterns("__pycache__", "*.pyc", ".DS_Store", ".git")


def installed(kind: str) -> bool:
    return shutil.which(kind) is not None


# --- the skill folder --------------------------------------------------------------------


version_of = paths.version_of


def newer(a: str | None, b: str | None) -> bool:
    """Whether version a is newer than b."""
    def parts(v):
        return tuple(int(x) for x in re.findall(r"\d+", v or "0"))
    return parts(a) > parts(b)


def same_tree(a: str, b: str) -> bool:
    """Same files with the same contents (caches ignored)."""
    def files(root: str) -> dict[str, bytes]:
        out = {}
        for path in glob.glob(os.path.join(root, "**", "*"), recursive=True):
            if os.path.isfile(path) and "__pycache__" not in path and not path.endswith((".pyc", ".DS_Store")):
                with open(path, "rb") as handle:
                    out[os.path.relpath(path, root)] = handle.read()
        return out
    try:
        return files(a) == files(b)
    except OSError:
        return False


def same_place(a: str, b: str) -> bool:
    return os.path.realpath(a) == os.path.realpath(b)


def copy_tree(source: str, target: str) -> None:
    """Replace target with a copy of source."""
    staging = target + ".installing"
    shutil.rmtree(staging, ignore_errors=True)
    shutil.copytree(source, staging, ignore=IGNORE)
    old = target + ".replaced"
    shutil.rmtree(old, ignore_errors=True)
    if os.path.islink(target) or os.path.isfile(target):
        os.remove(target)
    elif os.path.isdir(target):
        os.rename(target, old)  # two renames: agents running huddle meanwhile miss it for a moment at most
    os.makedirs(os.path.dirname(target), exist_ok=True)
    os.replace(staging, target)
    shutil.rmtree(old, ignore_errors=True)


def link(target: str, at: str) -> None:
    os.makedirs(os.path.dirname(at), exist_ok=True)
    if os.path.islink(at) or os.path.isfile(at):
        os.remove(at)
    os.symlink(target, at)


def skill_copies() -> list[tuple[str, str]]:
    """Where each CLI reads the skill: (path, "link" or "copy")."""
    out = []
    if installed("claude") or os.path.isdir(os.path.dirname(CLAUDE_SKILL)):
        out.append((CLAUDE_SKILL, "link"))
    if installed("agy") or os.path.isdir(os.path.dirname(AGY_SKILL)):
        out.append((AGY_SKILL, "copy"))
    return out


def claude_copy_owned_elsewhere() -> bool:
    """A real folder in Claude's skills (a skill installer put it there): leave it to that installer."""
    return os.path.isdir(CLAUDE_SKILL) and not os.path.islink(CLAUDE_SKILL)


def skill_steps(source: str) -> list[tuple[str, callable]]:
    steps = []
    if not same_place(source, HOME) and not same_tree(source, HOME):
        steps.append((f"copy this skill folder ({source}) to {HOME}, the installed copy: Codex, Kimi and Grok read "
                      "skills there", lambda: copy_tree(source, HOME)))
    for path, how in skill_copies():
        if same_place(path, HOME) or same_place(path, source):
            continue
        if how == "link":
            if claude_copy_owned_elsewhere():
                continue
            if not (os.path.islink(path) and same_place(path, HOME)):
                steps.append((f"link {path} -> {HOME}, so Claude Code reads the skill",
                              lambda p=path: link(HOME, p)))
        elif not same_tree(source, path):
            steps.append((f"copy the skill to {path} for agy", lambda p=path: copy_tree(HOME, p)))
    target = os.path.join(HOME, "bin", "huddle")
    if not (os.path.islink(LINK) and same_place(LINK, target)):
        steps.append((f"link {LINK} -> {target}, so every agent can run huddle", lambda: link(target, LINK)))
    return steps


def other_newer_copy(source: str) -> str | None:
    """A copy of the skill newer than the one install runs from, which it would otherwise overwrite."""
    mine = version_of(source)
    for path in [HOME] + [p for p, _ in skill_copies()]:
        if os.path.isdir(path) and not same_place(path, source) and newer(version_of(path), mine):
            return path
    return None


# --- herdr -------------------------------------------------------------------------------


def missing_integrations() -> list[str]:
    try:
        out = subprocess.run(["herdr", "integration", "status"], capture_output=True, text=True, timeout=20).stdout
    except (OSError, subprocess.TimeoutExpired):
        return [k for k in INTEGRATIONS if installed(k)]
    current = {line.split(":", 1)[0].strip() for line in out.splitlines() if ": current" in line}
    return [kind for kind, name in INTEGRATIONS.items() if name not in current and installed(kind)]


def install_integration(kind: str) -> str | None:
    """Install herdr's integration for kind; a note instead when herdr cannot (the CLI never ran, say)."""
    done = subprocess.run(["herdr", "integration", "install", INTEGRATIONS[kind]], capture_output=True, text=True)
    if done.returncode == 0:
        return None
    reason = (done.stderr or done.stdout).strip().splitlines()
    return (f"herdr could not: {reason[-1] if reason else 'exit ' + str(done.returncode)}. "
            f"Start {kind} once, then run huddle install again.")


def plugin_path() -> str | None:
    """Where the linked huddle plugin points, or None when it is not linked and enabled."""
    try:
        out = subprocess.run(["herdr", "plugin", "list", "--json"], capture_output=True, text=True, timeout=20).stdout
        plugins = json.loads(out)["result"]["plugins"]
    except (OSError, subprocess.TimeoutExpired, ValueError, KeyError):
        return None
    for plugin in plugins:
        if plugin.get("plugin_id") == "huddle" and plugin.get("enabled", True):
            return plugin.get("plugin_root") or ""
    return None


def plugin_linked() -> bool:
    found = plugin_path()
    return found is not None and (found == "" or same_place(found, HOME))


def relink_plugin() -> None:
    if plugin_path() is not None:
        subprocess.run(["herdr", "plugin", "unlink", "huddle"], capture_output=True)
    subprocess.run(["herdr", "plugin", "link", HOME], check=True, capture_output=True)


# --- Codex's background server -------------------------------------------------------------


def codex_daemon_on() -> bool:
    """Whether Codex sessions run in Codex's shared background server (its default)."""
    if not installed("codex"):
        return False
    import tomllib
    try:
        with open(CODEX_CONFIG, "rb") as handle:
            features = tomllib.load(handle).get("features") or {}
    except OSError:
        return True
    except ValueError:
        return False  # a config huddle cannot read is left alone
    return features.get("daemon_auto_start", True) is not False


def codex_daemon_running() -> bool:
    if not installed("codex"):
        return False
    try:
        out = subprocess.run(["codex", "app-server", "daemon", "version"], capture_output=True, text=True,
                             timeout=20).stdout
        return json.loads(out or "{}").get("status") == "running"
    except (OSError, subprocess.TimeoutExpired, ValueError):
        return False


def codex_daemon_off() -> None:
    text = ""
    if os.path.exists(CODEX_CONFIG):
        shutil.copyfile(CODEX_CONFIG, CODEX_CONFIG + ".bak-huddle")
        with open(CODEX_CONFIG, encoding="utf-8") as handle:
            text = handle.read()
    header = re.search(r"(?m)^\[features\][ \t]*$", text)
    if header is None:
        text = text.rstrip("\n") + ("\n\n" if text else "") + "[features]\ndaemon_auto_start = false\n"
    else:
        rest = re.search(r"(?m)^\[", text[header.end():])
        end = header.end() + (rest.start() if rest else len(text) - header.end())
        table = text[header.end():end]
        if re.search(r"(?m)^daemon_auto_start\s*=", table):
            table = re.sub(r"(?m)^daemon_auto_start\s*=.*$", "daemon_auto_start = false", table)
        else:
            table = "\ndaemon_auto_start = false" + table
        text = text[:header.end()] + table + text[end:]
    os.makedirs(os.path.dirname(CODEX_CONFIG), exist_ok=True)
    with open(CODEX_CONFIG, "w", encoding="utf-8") as handle:
        handle.write(text)
    if codex_daemon_on():
        raise RuntimeError(f"could not set features.daemon_auto_start in {CODEX_CONFIG}; set it to false by hand")


# --- permission rules -------------------------------------------------------------------------


def read_json(path: str) -> dict:
    try:
        with open(path, encoding="utf-8") as handle:
            data = json.load(handle)
        return data if isinstance(data, dict) else {}
    except (OSError, ValueError):
        return {}


def write_json(path: str, data: dict) -> None:
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w", encoding="utf-8") as handle:
        json.dump(data, handle, indent=2, ensure_ascii=False)
        handle.write("\n")


def rule_present(path: str, rule: str) -> bool:
    return rule in ((read_json(path).get("permissions") or {}).get("allow") or [])


def add_rule(path: str, rule: str) -> None:
    if os.path.exists(path):
        shutil.copyfile(path, path + ".bak-huddle")
    settings = read_json(path)
    allow = settings.setdefault("permissions", {}).setdefault("allow", [])
    if rule not in allow:
        allow.append(rule)
    write_json(path, settings)


def remove_rule(path: str, rule: str) -> None:
    settings = read_json(path)
    allow = (settings.get("permissions") or {}).get("allow") or []
    if rule in allow:
        shutil.copyfile(path, path + ".bak-huddle")
        allow.remove(rule)
        write_json(path, settings)


# --- install --------------------------------------------------------------------------------


def plan(source: str) -> list[tuple[str, callable]]:
    steps = skill_steps(source)
    user_cfg = os.path.join(paths.CONFIG_DIR, "agents.toml")
    if not os.path.exists(user_cfg):
        steps.append((f"write the default subagent profiles to {user_cfg} (edit them there)",
                      lambda: (os.makedirs(paths.CONFIG_DIR, exist_ok=True),
                               shutil.copyfile(os.path.join(source, "agents.toml"), user_cfg))))
    for kind in missing_integrations():
        name = INTEGRATIONS[kind]
        steps.append((f"install herdr's {name} integration (herdr integration install {name}): it tells herdr "
                      f"which conversation {kind} runs in each pane", lambda k=kind: install_integration(k)))
    if not plugin_linked():
        steps.append((f"link {HOME} as a herdr plugin (herdr plugin link): herdr then makes each coding agent you "
                      "start a huddle agent, starts huddle's relay with each session, and closes a main agent's "
                      "subagents with its pane", relink_plugin))
    if codex_daemon_on():
        steps.append((f"set features.daemon_auto_start = false in {CODEX_CONFIG} (a backup is written first): "
                      "by default Codex runs sessions in a shared background server, whose commands cannot see "
                      "the herdr pane, so huddle and herdr could not tell one Codex from another", codex_daemon_off))
    if codex_daemon_running():
        steps.append(("stop Codex's running background server (codex app-server daemon stop): while it runs, a "
                      "Codex you open attaches to it even with daemon_auto_start off. A Codex window still "
                      "attached to it loses its session; reopen that conversation with codex resume",
                      lambda: subprocess.run(["codex", "app-server", "daemon", "stop"], check=True,
                                             capture_output=True)))
    if installed("claude") and not rule_present(CLAUDE_SETTINGS, CLAUDE_RULE):
        steps.append((f"allow {CLAUDE_RULE} in {CLAUDE_SETTINGS} (a backup is written first), so Claude Code in "
                      "auto mode may run huddle; Grok reads this rule too",
                      lambda: add_rule(CLAUDE_SETTINGS, CLAUDE_RULE)))
    if installed("agy") and not rule_present(AGY_SETTINGS, AGY_RULE):
        steps.append((f"allow {AGY_RULE} in {AGY_SETTINGS} (a backup is written first): huddle runs outside agy's "
                      "command sandbox, which would otherwise ask every time", lambda: add_rule(AGY_SETTINGS, AGY_RULE)))
    return steps


def confirm(yes: bool) -> bool:
    if yes:
        return True
    if not sys.stdin.isatty():
        print("\nRe-run with --yes to apply.", file=sys.stderr)
        return False
    if input("\nProceed? [y/N] ").strip().lower() not in ("y", "yes"):
        print("Nothing changed.")
        return False
    return True


def run_steps(steps: list[tuple[str, callable]]) -> int:
    """Run each step; a step that returns a string was skipped for that reason."""
    for what, action in steps:
        try:
            note = action()
        except (OSError, subprocess.CalledProcessError, RuntimeError) as exc:
            detail = getattr(exc, "stderr", None) or exc
            print(f"failed: {what}\n  {str(detail).strip()}", file=sys.stderr)
            return 1
        if isinstance(note, str):
            print(f"skipped: {what}\n  {note}")
        else:
            print(f"done: {what}")
    return 0


def main(yes: bool) -> int:
    source = paths.SKILL_DIR
    if shutil.which("herdr") is None:
        print("huddle install: herdr is not installed. Install it first:\n"
              "  curl -fsSL https://herdr.dev/install.sh | sh     (or: brew install herdr)", file=sys.stderr)
        return 1
    if not any(installed(kind) for kind in config.KINDS):
        print("huddle install: none of claude, codex, kimi, grok or agy is on PATH; install a coding agent first.",
              file=sys.stderr)
        return 1
    newer_copy = other_newer_copy(source)
    if newer_copy:
        print(f"huddle install: {newer_copy} holds a newer huddle ({version_of(newer_copy)}) than this one "
              f"({__version__}); run {os.path.join(newer_copy, 'bin', 'huddle')} install instead.", file=sys.stderr)
        return 1
    before = version_of(HOME)
    steps = plan(source)
    on_path = os.path.dirname(LINK) in os.environ.get("PATH", "").split(os.pathsep)
    if not steps:
        print(f"huddle {__version__} is installed; nothing to do.")
    else:
        task = f"update huddle {before} to {__version__}" if before and before != __version__ else \
            f"install huddle {__version__}"
        print(f"huddle install will {task}:")
        for i, (what, _) in enumerate(steps, 1):
            print(f"  {i}. {what}")
        if not confirm(yes):
            return 2
        if run_steps(steps):
            return 1
    if before and on_path:
        if before != __version__:
            print(f"\nhuddle is updated to {__version__}. Agents already running use it from their next huddle "
                  "command\nand the relay switches over within a minute: nothing needs a restart. Your profiles and "
                  "charters\nare kept. Check with: huddle doctor")
        return 0
    print("\nNext:")
    if not on_path:
        print(f"  - {os.path.dirname(LINK)} is not on your PATH. Add it in your shell profile, e.g.\n"
              f"      echo 'export PATH=\"$HOME/.local/bin:$PATH\"' >> ~/.zshrc\n"
              "    then open a new terminal.")
    print("  - Start herdr (run: herdr) and open your coding agents inside it; restart any agent that was already\n"
          "    running so it sees the skill.")
    if installed("codex"):
        print("  - The first Codex session asks once to trust herdr's hook: choose 'Trust all and continue'.")
    print("  - Check everything with: huddle doctor")
    return 0


# --- uninstall ------------------------------------------------------------------------------


def runtimes() -> list[str]:
    """huddle's runtime folders, one per herdr session it ran in."""
    return [d for d in glob.glob("/tmp/huddle-*") if os.path.isdir(os.path.join(d, "turns"))]


def stop_relays() -> None:
    for beat in [os.path.join(d, "relay.json") for d in runtimes()]:
        pid = (read_json(beat) or {}).get("pid")
        try:
            os.kill(int(pid), signal.SIGTERM)
        except (OSError, TypeError, ValueError):
            pass


def unlink_plugin() -> str | None:
    done = subprocess.run(["herdr", "plugin", "unlink", "huddle"], capture_output=True, text=True)
    if done.returncode == 0:
        return None
    if "server_not_running" in done.stdout + done.stderr:
        return "herdr is not running. Start herdr, then run: herdr plugin unlink huddle"
    return f"herdr could not: {(done.stderr or done.stdout).strip()}"


def uninstall(yes: bool, purge: bool) -> int:
    steps: list[tuple[str, callable]] = []
    if plugin_path() is not None:
        steps.append(("unlink the herdr plugin huddle", unlink_plugin))
    if any(os.path.exists(os.path.join(d, "relay.json")) for d in runtimes()):
        steps.append(("stop huddle's relay processes", stop_relays))
    if os.path.islink(LINK):
        steps.append((f"remove {LINK}", lambda: os.remove(LINK)))
    if os.path.islink(CLAUDE_SKILL):
        steps.append((f"remove the link {CLAUDE_SKILL}", lambda: os.remove(CLAUDE_SKILL)))
    if os.path.isdir(AGY_SKILL) and not os.path.islink(AGY_SKILL):
        steps.append((f"remove agy's copy {AGY_SKILL}", lambda: shutil.rmtree(AGY_SKILL)))
    if rule_present(CLAUDE_SETTINGS, CLAUDE_RULE):
        steps.append((f"remove {CLAUDE_RULE} from {CLAUDE_SETTINGS}", lambda: remove_rule(CLAUDE_SETTINGS, CLAUDE_RULE)))
    if rule_present(AGY_SETTINGS, AGY_RULE):
        steps.append((f"remove {AGY_RULE} from {AGY_SETTINGS}", lambda: remove_rule(AGY_SETTINGS, AGY_RULE)))
    folders = runtimes()
    if folders:
        steps.append((f"remove huddle's runtime folders ({', '.join(folders)})",
                      lambda: [shutil.rmtree(p, ignore_errors=True) for p in folders]))
    if purge and os.path.isdir(paths.DEFAULT_CONFIG_DIR):
        steps.append((f"remove your profiles and charters in {paths.DEFAULT_CONFIG_DIR}",
                      lambda: shutil.rmtree(paths.DEFAULT_CONFIG_DIR)))
    if os.path.isdir(HOME) and not os.path.islink(HOME):
        steps.append((f"remove the installed copy {HOME}", lambda: shutil.rmtree(HOME)))
    if not steps:
        print("huddle is not installed; nothing to do.")
        return 0
    print("huddle uninstall will:")
    for i, (what, _) in enumerate(steps, 1):
        print(f"  {i}. {what}")
    if not confirm(yes):
        return 2
    code = run_steps(steps)
    print("\nLeft in place:")
    if claude_copy_owned_elsewhere():
        print(f"  - {CLAUDE_SKILL}: your skill installer put it there; remove it the same way.")
    if not purge and os.path.isdir(paths.DEFAULT_CONFIG_DIR):
        print(f"  - {paths.DEFAULT_CONFIG_DIR} (your profiles and charters); --purge removes it.")
    print("  - herdr's integrations for your CLIs (herdr integration uninstall <cli> removes one).")
    if installed("codex") and not codex_daemon_on():
        print(f"  - features.daemon_auto_start = false in {CODEX_CONFIG}; delete that line to restore Codex's default.")
    return code
