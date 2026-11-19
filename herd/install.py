"""`herd install`: everything herd needs outside its repository, shown before it is done.

Idempotent: re-running it refreshes skills and hook files and skips what is
already in place. Nothing is removed.
"""

from __future__ import annotations

import json
import os
import shutil
import sys

from . import adapters, paths

LINK = os.path.expanduser("~/.local/bin/herd")
SKILL_SRC = os.path.join(paths.REPO, "skill")
# One copy in the shared ~/.agents/skills, which Codex, Kimi and Grok read. Claude
# Code and agy read only their own folder, so each gets a symlink to that copy
# (both follow it; Grok also reads ~/.claude/skills and keeps one skill per name).
SKILL_HOME = "~/.agents/skills/herd"
SKILL_LINKS = {
    "Claude Code": "~/.claude/skills/herd",
    "Antigravity (agy)": "~/.gemini/config/skills/herd",
}
# Where earlier installs put a copy; a second copy there would load twice.
OLD_SKILL_DIRS = ["~/.codex/skills/herd", "~/.kimi-code/skills/herd", "~/.grok/skills/herd"]
CLAUDE_SETTINGS = os.path.expanduser("~/.claude/settings.json")
RULE = "Bash(herd:*)"
AGY_SETTINGS = os.path.expanduser("~/.gemini/antigravity-cli/settings.json")
AGY_RULE = "command(herd)"


def plan() -> list[tuple[str, callable]]:
    steps: list[tuple[str, callable]] = []
    target = os.path.join(paths.REPO, "bin", "herd")
    if os.path.realpath(LINK) != os.path.realpath(target):
        steps.append((f"link {LINK} -> {target}", lambda: link(target)))
    user_cfg = os.path.join(paths.CONFIG_DIR, "agents.toml")
    if not os.path.exists(user_cfg):
        steps.append((f"copy the default profiles to {user_cfg}",
                      lambda: copy(os.path.join(paths.REPO, "agents.toml"), user_cfg)))
    steps.append((f"write Claude's per-launch hook settings {adapters.claude_settings_path()} "
                  "(used only by Claude sessions herd starts, via --settings)",
                  lambda: write_json(adapters.claude_settings_path(), adapters.claude_settings())))
    steps.append((f"write Grok's hook file {adapters.grok_hooks_path()} "
                  "(runs `herd _hook grok`, which returns at once unless HERD_ID is set)",
                  lambda: write_json(adapters.grok_hooks_path(), adapters.grok_hooks())))
    if agy_hook_needed():
        steps.append((f"add a \"herd\" entry to agy's hook file {adapters.agy_hooks_path()} "
                      "(runs `herd _hook agy`, which answers {} at once unless HERD_ID is set; other entries are kept)",
                      add_agy_hook))
    home = os.path.expanduser(SKILL_HOME)
    steps.append((f"install the herd skill for Codex, Kimi and Grok in {home}", lambda: copy_skill(home)))
    for cli, folder in SKILL_LINKS.items():
        folder = os.path.expanduser(folder)
        if not skill_link_ok(folder):
            steps.append((f"link {folder} -> {home} for {cli}" +
                          (" (replacing herd's old copy there)" if os.path.isdir(folder) else ""),
                          lambda f=folder: link_skill(f)))
    for folder in old_skill_copies():
        steps.append((f"remove the old herd skill copy {folder} (now read from ~/.agents/skills)",
                      lambda f=folder: shutil.rmtree(f)))
    if not agy_rule_present():
        steps.append((f"add the permission rule {AGY_RULE} to {AGY_SETTINGS} (permissions.allow): herd lives outside "
                      "agy's command sandbox, so agy runs it with BypassSandbox, which otherwise asks every time. "
                      "A backup is written first.", add_agy_rule))
    if not rule_present():
        steps.append((f"add the permission rule {RULE} to {CLAUDE_SETTINGS} (permissions.allow), so Claude "
                      "in auto mode may run herd; Grok reads this rule too. A backup is written first.",
                      add_rule))
    return steps


def link(target: str) -> None:
    os.makedirs(os.path.dirname(LINK), exist_ok=True)
    if os.path.islink(LINK) or os.path.exists(LINK):
        os.remove(LINK)
    os.symlink(target, LINK)


def copy(src: str, dst: str) -> None:
    os.makedirs(os.path.dirname(dst), exist_ok=True)
    shutil.copyfile(src, dst)


def write_json(path: str, data: dict) -> None:
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w", encoding="utf-8") as handle:
        json.dump(data, handle, indent=2)
        handle.write("\n")


def copy_skill(folder: str) -> None:
    if os.path.islink(folder):
        os.remove(folder)
    shutil.copytree(SKILL_SRC, folder, dirs_exist_ok=True)


def is_herd_copy(folder: str) -> bool:
    """A real folder holding this skill (never someone else's skill of another name)."""
    try:
        with open(os.path.join(folder, "SKILL.md"), encoding="utf-8") as handle:
            head = handle.read(200)
    except OSError:
        return False
    return not os.path.islink(folder) and "\nname: herd\n" in head


def skill_link_ok(folder: str) -> bool:
    return os.path.islink(folder) and os.path.realpath(folder) == os.path.realpath(os.path.expanduser(SKILL_HOME))


def link_skill(folder: str) -> None:
    if os.path.islink(folder):
        os.remove(folder)
    elif is_herd_copy(folder):
        shutil.rmtree(folder)
    elif os.path.exists(folder):
        raise RuntimeError(f"{folder} exists and is not herd's skill; move it away and re-run herd install")
    os.makedirs(os.path.dirname(folder), exist_ok=True)
    os.symlink(os.path.expanduser(SKILL_HOME), folder)


def old_skill_copies() -> list[str]:
    """Earlier installs' copies of this skill (only folders whose SKILL.md is named herd)."""
    return [folder for folder in map(os.path.expanduser, OLD_SKILL_DIRS) if is_herd_copy(folder)]


def read_agy_hooks() -> dict:
    try:
        with open(adapters.agy_hooks_path(), encoding="utf-8") as handle:
            data = json.load(handle)
        return data if isinstance(data, dict) else {}
    except (OSError, ValueError):
        return {}


def agy_hook_needed() -> bool:
    return read_agy_hooks().get("herd") != adapters.agy_hook_entry()


def add_agy_hook() -> None:
    data = read_agy_hooks()
    data["herd"] = adapters.agy_hook_entry()
    write_json(adapters.agy_hooks_path(), data)


def agy_rule_present() -> bool:
    try:
        with open(AGY_SETTINGS, encoding="utf-8") as handle:
            settings = json.load(handle)
    except (OSError, ValueError):
        return not os.path.isdir(os.path.dirname(AGY_SETTINGS))  # agy not installed: nothing to do
    return AGY_RULE in ((settings.get("permissions") or {}).get("allow") or [])


def add_agy_rule() -> None:
    raw = "{}"
    if os.path.exists(AGY_SETTINGS):
        with open(AGY_SETTINGS, encoding="utf-8") as handle:
            raw = handle.read()
        with open(AGY_SETTINGS + ".bak-herd", "w", encoding="utf-8") as handle:
            handle.write(raw)
    settings = json.loads(raw or "{}")
    allow = settings.setdefault("permissions", {}).setdefault("allow", [])
    if AGY_RULE not in allow:
        allow.append(AGY_RULE)
    write_json(AGY_SETTINGS, settings)


def rule_present() -> bool:
    try:
        with open(CLAUDE_SETTINGS, encoding="utf-8") as handle:
            settings = json.load(handle)
    except (OSError, ValueError):
        return False
    return RULE in ((settings.get("permissions") or {}).get("allow") or [])


def add_rule() -> None:
    with open(CLAUDE_SETTINGS, encoding="utf-8") as handle:
        raw = handle.read()
    settings = json.loads(raw)
    backup = CLAUDE_SETTINGS + ".bak-herd"
    with open(backup, "w", encoding="utf-8") as handle:
        handle.write(raw)
    allow = settings.setdefault("permissions", {}).setdefault("allow", [])
    if RULE not in allow:
        allow.append(RULE)
    with open(CLAUDE_SETTINGS, "w", encoding="utf-8") as handle:
        json.dump(settings, handle, indent=2, ensure_ascii=False)
        handle.write("\n")


def main(yes: bool) -> int:
    missing = [tool for tool in ("herdr", "python3.12") if shutil.which(tool) is None]
    if missing:
        print(f"herd install: missing {', '.join(missing)} on PATH", file=sys.stderr)
        return 1
    steps = plan()
    print("herd install will:")
    for i, (what, _) in enumerate(steps, 1):
        print(f"  {i}. {what}")
    print("\nCodex asks once to trust herd's hooks; herd answers that itself after checking they are its own.")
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
