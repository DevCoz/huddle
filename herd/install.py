"""`herd install`: everything herd needs outside its repository, shown before it is done.

Idempotent: it refreshes the skill and skips what is already in place.
"""

from __future__ import annotations

import json
import os
import shutil
import subprocess
import sys

from . import paths

LINK = os.path.expanduser("~/.local/bin/herd")
SKILL_SRC = os.path.join(paths.REPO, "skill")
# Codex, Kimi and Grok read ~/.agents/skills. Claude Code reads only its own
# folder but follows a symlink; agy reads only its own and asks for permission
# to read through a symlink, so it gets a copy.
SKILL_HOME = os.path.expanduser("~/.agents/skills/herd")
SKILL_LINK = os.path.expanduser("~/.claude/skills/herd")
SKILL_COPY = os.path.expanduser("~/.gemini/config/skills/herd")
# herdr's integrations report each CLI's session id; its state detection does the rest.
INTEGRATIONS = {"claude": "claude", "codex": "codex", "kimi": "kimi", "grok": "grok", "agy": "antigravity-cli"}
CLAUDE_SETTINGS = os.path.expanduser("~/.claude/settings.json")
RULE = "Bash(herd:*)"
AGY_SETTINGS = os.path.expanduser("~/.gemini/antigravity-cli/settings.json")
AGY_RULE = "command(herd)"
AGY_HOOKS = os.path.expanduser("~/.gemini/config/hooks.json")
CODEX_CONFIG = os.path.expanduser("~/.codex/config.toml")
# What earlier versions of herd left behind.
OLD_FILES = [os.path.expanduser(p) for p in ("~/.grok/hooks/herd.json", "~/.config/herd/claude-hooks.json",
                                             "~/.config/herd/codex-hook-trust.json", "~/.config/herd/skill-sync.json")]


def plan() -> list[tuple[str, callable]]:
    steps: list[tuple[str, callable]] = []
    target = os.path.join(paths.REPO, "bin", "herd")
    if os.path.realpath(LINK) != os.path.realpath(target):
        steps.append((f"link {LINK} -> {target}", lambda: link(target, LINK)))
    user_cfg = os.path.join(paths.CONFIG_DIR, "agents.toml")
    if not os.path.exists(user_cfg):
        steps.append((f"copy the default profiles to {user_cfg}",
                      lambda: shutil.copyfile(os.path.join(paths.REPO, "agents.toml"), user_cfg)))
    if not skill_current():
        steps.append((f"install the herd skill in {SKILL_HOME} (Codex, Kimi and Grok read it there), link it from "
                      f"{SKILL_LINK} for Claude Code and copy it to {SKILL_COPY} for agy", install_skill))
    for kind in missing_integrations():
        name = INTEGRATIONS[kind]
        steps.append((f"install herdr's {name} integration (herdr integration install {name}): it tells herdr "
                      f"the session id of {kind} in a pane",
                      lambda n=name: subprocess.run(["herdr", "integration", "install", n], check=True)))
    if not plugin_linked():
        steps.append((f"link {paths.REPO} as a herdr plugin (herdr plugin link): herdr then marks each agent you "
                      "start as a herd agent, and starts herd's relay for sandboxed agents with each session",
                      lambda: subprocess.run(["herdr", "plugin", "link", paths.REPO], check=True)))
    if codex_daemon_on():
        steps.append((f"set features.daemon_auto_start = false in {CODEX_CONFIG}: Codex then runs each session in "
                      "its own terminal instead of its shared background server, whose commands cannot see the "
                      "herdr pane (so herd and herdr cannot tell which Codex is which). A backup is written first.",
                      codex_daemon_off))
    if codex_daemon_running():
        steps.append(("stop Codex's running background server (codex app-server daemon stop): while it runs, a "
                      "Codex you open attaches to it even with daemon_auto_start off. A Codex window still attached "
                      "to it loses its session; reopen that conversation with codex resume.",
                      lambda: subprocess.run(["codex", "app-server", "daemon", "stop"], check=True,
                                             capture_output=True)))
    old = [p for p in OLD_FILES if os.path.exists(p)] + ([f'{AGY_HOOKS} ("herd" entry)'] if agy_old_hook() else [])
    if old:
        steps.append(("remove what earlier versions of herd installed: " + ", ".join(old), remove_old))
    if not rule_present(AGY_SETTINGS, AGY_RULE, missing_ok=True):
        steps.append((f"add the permission rule {AGY_RULE} to {AGY_SETTINGS}: herd lives outside agy's command "
                      "sandbox, so agy runs it with BypassSandbox, which otherwise asks every time. A backup is "
                      "written first.", lambda: add_rule(AGY_SETTINGS, AGY_RULE)))
    if not rule_present(CLAUDE_SETTINGS, RULE):
        steps.append((f"add the permission rule {RULE} to {CLAUDE_SETTINGS}, so Claude in auto mode may run herd; "
                      "Grok reads this rule too. A backup is written first.", lambda: add_rule(CLAUDE_SETTINGS, RULE)))
    return steps


def link(target: str, at: str) -> None:
    os.makedirs(os.path.dirname(at), exist_ok=True)
    if os.path.islink(at) or os.path.exists(at):
        os.remove(at)
    os.symlink(target, at)


def install_skill() -> None:
    shutil.copytree(SKILL_SRC, SKILL_HOME, dirs_exist_ok=True)
    if not (os.path.islink(SKILL_LINK) and os.path.realpath(SKILL_LINK) == os.path.realpath(SKILL_HOME)):
        if os.path.isdir(SKILL_LINK) and not os.path.islink(SKILL_LINK):
            shutil.rmtree(SKILL_LINK)
        link(SKILL_HOME, SKILL_LINK)
    if os.path.islink(SKILL_COPY):
        os.remove(SKILL_COPY)
    shutil.copytree(SKILL_SRC, SKILL_COPY, dirs_exist_ok=True)


def skill_current() -> bool:
    with open(os.path.join(SKILL_SRC, "SKILL.md"), encoding="utf-8") as handle:
        source = handle.read()
    for folder in (SKILL_HOME, SKILL_LINK, SKILL_COPY):
        try:
            with open(os.path.join(folder, "SKILL.md"), encoding="utf-8") as handle:
                if handle.read() != source:
                    return False
        except OSError:
            return False
    return os.path.islink(SKILL_LINK) and not os.path.islink(SKILL_COPY)


def missing_integrations() -> list[str]:
    try:
        out = subprocess.run(["herdr", "integration", "status"], capture_output=True, text=True, timeout=20).stdout
    except (OSError, subprocess.TimeoutExpired):
        return [k for k in INTEGRATIONS if shutil.which(k)]
    current = {line.split(":", 1)[0].strip() for line in out.splitlines() if ": current" in line}
    return [kind for kind, name in INTEGRATIONS.items() if name not in current and shutil.which(kind)]


def plugin_linked() -> bool:
    try:
        out = subprocess.run(["herdr", "plugin", "list", "--json"], capture_output=True, text=True, timeout=20).stdout
        plugins = json.loads(out)["result"]["plugins"]
    except (OSError, subprocess.TimeoutExpired, ValueError, KeyError):
        return False
    return any(p.get("plugin_id") == "herd" and p.get("enabled", True) for p in plugins)


def codex_daemon_on() -> bool:
    """Whether Codex sessions run in Codex's shared background server (its default)."""
    if shutil.which("codex") is None:
        return False
    import tomllib
    try:
        with open(CODEX_CONFIG, "rb") as handle:
            features = tomllib.load(handle).get("features") or {}
    except OSError:
        return True
    except ValueError:
        return False  # a config herd cannot read is left alone
    return features.get("daemon_auto_start", True) is not False


def codex_daemon_running() -> bool:
    if shutil.which("codex") is None:
        return False
    try:
        out = subprocess.run(["codex", "app-server", "daemon", "version"], capture_output=True, text=True,
                             timeout=20).stdout
        return json.loads(out or "{}").get("status") == "running"
    except (OSError, subprocess.TimeoutExpired, ValueError):
        return False


def codex_daemon_off() -> None:
    import re
    text = ""
    if os.path.exists(CODEX_CONFIG):
        shutil.copyfile(CODEX_CONFIG, CODEX_CONFIG + ".bak-herd")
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


def agy_old_hook() -> bool:
    return "herd" in read_json(AGY_HOOKS)


def remove_old() -> None:
    for path in OLD_FILES:
        if os.path.exists(path):
            os.remove(path)
    if agy_old_hook():
        data = read_json(AGY_HOOKS)
        data.pop("herd", None)
        write_json(AGY_HOOKS, data)


def rule_present(path: str, rule: str, missing_ok: bool = False) -> bool:
    if missing_ok and not os.path.isdir(os.path.dirname(path)):
        return True  # that CLI is not installed: nothing to do
    return rule in ((read_json(path).get("permissions") or {}).get("allow") or [])


def add_rule(path: str, rule: str) -> None:
    if os.path.exists(path):
        shutil.copyfile(path, path + ".bak-herd")
    settings = read_json(path)
    allow = settings.setdefault("permissions", {}).setdefault("allow", [])
    if rule not in allow:
        allow.append(rule)
    write_json(path, settings)


def main(yes: bool) -> int:
    missing = [tool for tool in ("herdr", "python3.12") if shutil.which(tool) is None]
    if missing:
        print(f"herd install: missing {', '.join(missing)} on PATH", file=sys.stderr)
        return 1
    steps = plan()
    if not steps:
        print("herd install: everything is in place")
        return 0
    print("herd install will:")
    for i, (what, _) in enumerate(steps, 1):
        print(f"  {i}. {what}")
    print("\nThe first Codex session afterwards asks once to trust herdr's hook: choose 'Trust all and continue'.")
    if any(action is codex_daemon_off for _, action in steps):
        print("Codex sessions already open keep the background server until you restart them.")
    if not yes:
        if not sys.stdin.isatty():
            print("\nRe-run with --yes to apply.", file=sys.stderr)
            return 2
        if input("\nProceed? [y/N] ").strip().lower() not in ("y", "yes"):
            print("Nothing changed.")
            return 1
    for what, action in steps:
        action()
        print(f"done: {what}")
    return 0
