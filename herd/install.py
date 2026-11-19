"""`herd install`: everything herd needs outside its repository, shown before it is done.

Idempotent: re-running it refreshes skills and hook files and skips what is
already in place. Nothing is removed.
"""

from __future__ import annotations

import json
import os
import plistlib
import shutil
import sys

from . import adapters, paths, skills

LINK = os.path.expanduser("~/.local/bin/herd")
SKILL_SRC = os.path.join(paths.REPO, "skill")
# The herd skill goes into the shared ~/.agents/skills; skills.sync gives Claude
# Code a symlink to it and agy a copy (see skills.py), like every shared skill.
SKILL_HOME = os.path.join(skills.SOURCE, "herd")
# Where earlier installs put a copy; a second copy there would load twice.
OLD_SKILL_DIRS = ["~/.codex/skills/herd", "~/.kimi-code/skills/herd", "~/.grok/skills/herd"]
CLAUDE_SETTINGS = os.path.expanduser("~/.claude/settings.json")
RULE = "Bash(herd:*)"
AGY_SETTINGS = os.path.expanduser("~/.gemini/antigravity-cli/settings.json")
AGY_RULE = "command(herd)"
LOGIN_LABEL = "local.herd.up"
LOGIN_ITEM = os.path.expanduser(f"~/Library/LaunchAgents/{LOGIN_LABEL}.plist")
LOGIN_LOG = os.path.expanduser("~/Library/Logs/herd-up.log")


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
    steps.append((f"install the herd skill in {home} (Codex, Kimi and Grok read it there)", lambda: copy_skill(home)))
    for folder in old_skill_copies():
        steps.append((f"remove the old herd skill copy {folder} (now read from ~/.agents/skills)",
                      lambda f=folder: shutil.rmtree(f)))
    steps.append((f"share {skills.SOURCE} with Claude Code (symlinks in {skills.LINKED['Claude Code']}) and agy "
                  f"(copies in {skills.COPIED['Antigravity (agy)']}); folders herd did not create are left alone",
                  run_skill_sync))
    if sys.platform == "darwin" and not login_item_current():
        steps.append((f"add the login item {LOGIN_ITEM}: when you log in it runs `herd up --reopen-only`, "
                      "which brings back the agents herd had before a restart and does nothing when there are none. "
                      "It starts them with this terminal's PATH. Remove it with: launchctl bootout "
                      f"gui/$(id -u)/{LOGIN_LABEL}; rm {LOGIN_ITEM}", write_login_item))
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


def login_item() -> dict:
    # launchd starts jobs with a bare environment. herd starts herdr's server,
    # whose panes run the CLIs, so give it the PATH a terminal has.
    env = {name: os.environ[name] for name in ("PATH", "LANG", "LC_ALL", "SHELL") if os.environ.get(name)}
    return {
        "Label": LOGIN_LABEL,
        "ProgramArguments": [paths.herd_bin(), "up", "--reopen-only"],
        "RunAtLoad": True,
        "AbandonProcessGroup": True,  # herdr's server and the broker outlive this job
        "EnvironmentVariables": env,
        "StandardOutPath": LOGIN_LOG,
        "StandardErrorPath": LOGIN_LOG,
    }


def login_item_current() -> bool:
    try:
        with open(LOGIN_ITEM, "rb") as handle:
            data = plistlib.load(handle)
    except (OSError, plistlib.InvalidFileException, ValueError):
        return False
    return data.get("ProgramArguments") == login_item()["ProgramArguments"] and data.get("Label") == LOGIN_LABEL


def write_login_item() -> None:
    os.makedirs(os.path.dirname(LOGIN_ITEM), exist_ok=True)
    with open(LOGIN_ITEM, "wb") as handle:
        plistlib.dump(login_item(), handle)


def run_skill_sync() -> None:
    done, notes = skills.sync()
    for line in done + notes:
        print(f"     {line}")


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
