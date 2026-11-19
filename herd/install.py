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
SKILL_DIRS = {
    "Claude Code": "~/.claude/skills/herd",
    "Codex": "~/.codex/skills/herd",
    "Kimi": "~/.kimi-code/skills/herd",
    "Grok": "~/.grok/skills/herd",
}
CLAUDE_SETTINGS = os.path.expanduser("~/.claude/settings.json")
RULE = "Bash(herd:*)"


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
    for cli, folder in SKILL_DIRS.items():
        folder = os.path.expanduser(folder)
        steps.append((f"install the herd skill for {cli} in {folder}", lambda f=folder: copy_skill(f)))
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
    print("\nAfterwards, the first Codex session herd starts asks you once to trust herd's hooks "
          "(choose 'Trust all and continue').")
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
