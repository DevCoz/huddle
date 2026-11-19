"""`herd doctor`: is everything herd relies on still in place?

Checks the install (link, hooks, skills, permission rules), each CLI's version
against the one herd was verified with, the logins that can be checked without
spending tokens, the broker, and disk use. Nothing is changed; each problem
comes with the command that fixes it.
"""

from __future__ import annotations

import json
import os
import re
import shutil
import subprocess
import sys

from . import adapters, config, herdr, install, paths, skills

# Versions the adapters were measured against (herd selftest passed). A different
# version may have changed its screens; `herd selftest` tells.
VERIFIED = {
    "herdr": "0.9.5",
    "claude": "2.1.328",
    "codex": "0.170.0",
    "kimi": "2.6.3",
    "grok": "1.0.89",
    "agy": "1.5.12",
}
VERSION = re.compile(r"\d+\.\d+\.\d+")
SESSION_STORES = {
    "Claude Code": "~/.claude/projects",
    "Codex": "~/.codex/sessions",
    "Kimi": "~/.kimi-code/sessions",
    "Grok": "~/.grok/sessions",
    "agy": "~/.gemini/antigravity-cli/brain",
}


class Report:
    def __init__(self) -> None:
        self.failed = 0

    def line(self, status: str, what: str, hint: str = "") -> None:
        mark = {"ok": "✓", "warn": "!", "fail": "✗", "info": "·"}[status]
        if status == "fail":
            self.failed += 1
        print(f"  {mark} {what}" + (f"\n      → {hint}" if hint else ""))


def run(cmd: list[str], timeout: float = 20) -> tuple[int, str]:
    try:
        done = subprocess.run(cmd, capture_output=True, text=True, timeout=timeout, cwd="/tmp")
        return done.returncode, (done.stdout + done.stderr).strip()
    except (OSError, subprocess.TimeoutExpired) as exc:
        return 127, str(exc)


def check_install(r: Report) -> None:
    print("install")
    target = os.path.join(paths.REPO, "bin", "herd")
    if os.path.realpath(install.LINK) == os.path.realpath(target):
        r.line("ok", f"{install.LINK} -> {target}")
    else:
        r.line("fail", f"{install.LINK} does not point at this checkout", "herd install --yes")
    try:
        cfg = config.load()
        r.line("ok", f"profiles: {', '.join(cfg.profiles)} ({cfg.source})")
    except Exception as exc:  # a broken agents.toml stops every spawn
        r.line("fail", f"agents.toml does not load: {exc}", f"fix {config.config_path()}")
    want = f"{paths.herd_bin()} _hook"
    hooks = [
        ("Claude hook settings", adapters.claude_settings_path()),
        ("Grok hook file", adapters.grok_hooks_path()),
        ("agy hook file", adapters.agy_hooks_path()),
    ]
    for name, path in hooks:
        try:
            text = open(path, encoding="utf-8").read()
        except OSError:
            r.line("fail", f"{name} missing: {path}", "herd install --yes")
            continue
        r.line("ok" if want in text else "fail", f"{name}: {path}", "" if want in text else "herd install --yes")
    if install.agy_hook_needed():
        r.line("fail", "agy hook entry is missing or out of date", "herd install --yes")
    source = os.path.join(paths.REPO, "skill", "SKILL.md")
    home = os.path.expanduser(install.SKILL_HOME)
    try:
        current = open(os.path.join(home, "SKILL.md"), encoding="utf-8").read() == \
            open(source, encoding="utf-8").read()
    except OSError:
        current = False
    r.line("ok" if current else "fail", f"herd skill current in {install.SKILL_HOME}",
           "" if current else "herd install --yes")
    pending, notes = skills.plan()
    pending = [a for a in pending if a["op"] not in ("adopt", "forget")]
    r.line("ok" if not pending else "fail",
           f"shared skills ({len(skills.source_skills())} in {skills.SOURCE}) given to Claude Code and agy"
           if not pending else f"{len(pending)} skill change(s) pending: " +
           "; ".join(skills.describe(a) for a in pending[:3]) + (" …" if len(pending) > 3 else ""),
           "" if not pending else "herd skills sync")
    for note in notes:
        r.line("warn", note)
    old = install.old_skill_copies()
    if old:
        r.line("fail", f"old herd skill copies would load twice: {', '.join(old)}", "herd install --yes")
    if sys.platform == "darwin":
        r.line("ok" if install.login_item_current() else "warn",
               f"login item {install.LOGIN_LABEL} (herd up --reopen-only when you log in)",
               "" if install.login_item_current() else "herd install --yes")
    r.line("ok" if install.rule_present() else "fail", f"Claude permission rule {install.RULE}",
           "" if install.rule_present() else "herd install --yes")
    r.line("ok" if install.agy_rule_present() else "fail", f"agy permission rule {install.AGY_RULE}",
           "" if install.agy_rule_present() else
           "herd install --yes (an agy session started before the rule existed can overwrite it on exit)")
    pending = adapters.codex_untrusted_herd_hooks()
    r.line("ok" if pending == 0 else "info", "Codex trusts herd's hooks" if pending == 0 else
           f"Codex has not trusted herd's hooks yet ({pending}); herd trusts them on the first Codex start")


def check_clis(r: Report) -> None:
    print("CLIs")
    commands = {"herdr": ["herdr", "--version"], "claude": ["claude", "--version"], "codex": ["codex", "--version"],
                "kimi": ["kimi", "--version"], "grok": ["grok", "--version"], "agy": ["agy", "--version"]}
    for name, cmd in commands.items():
        if shutil.which(cmd[0]) is None:
            r.line("warn" if name != "herdr" else "fail", f"{name}: not installed")
            continue
        code, out = run(cmd)
        found = VERSION.search(out)
        version = found.group(0) if found else "?"
        if version == VERIFIED[name]:
            r.line("ok", f"{name} {version}")
        else:
            r.line("warn", f"{name} {version} (herd was verified with {VERIFIED[name]})",
                   f"herd selftest {name}" if name != "herdr" else "herd selftest")
    code, out = run(["codex", "login", "status"]) if shutil.which("codex") else (1, "")
    if shutil.which("codex"):
        r.line("ok" if code == 0 and "logged in" in out.lower() else "fail", f"Codex login: {out.splitlines()[0] if out else '?'}",
               "" if code == 0 else "codex login")
    if shutil.which("grok"):
        code, out = run(["grok", "models"], timeout=30)
        good = "logged in" in out.lower()
        r.line("ok" if good else "fail", "Grok login" + (": " + out.splitlines()[0] if out else ""),
               "" if good else "grok login")
    r.line("info", "Claude, Kimi and agy logins cannot be checked without starting a session; "
                   "herd selftest does, and herd notifies you when a session asks to sign in")


def check_runtime(r: Report) -> None:
    print("runtime")
    try:
        running = herdr.server_running()
    except Exception:
        running = False
    r.line("ok" if running else "info", f"herdr session {paths.SESSION!r} " + ("running" if running else "not running"),
           "" if running else "starts with the first herd claude|codex|kimi|grok|agy, or herd up")
    beat = paths.read_json(paths.rt("broker.json"), {}) or {}
    import time
    alive = time.time() - float(beat.get("ts") or 0) < 6
    r.line("ok" if alive else ("fail" if running else "info"), "broker " + ("running" if alive else "not running"),
           "" if alive or not running else "herd up")
    if alive:
        agents = [a for a in (paths.read_json(paths.rt("agents", n), {}) or {} for n in os.listdir(paths.rt("agents")))
                  if a.get("status") not in (None, "exited")]
        mains = sum(1 for a in agents if a.get("tier") == "main")
        r.line("info", f"{mains} main agents, {len(agents) - mains} subagents")


def du(path: str) -> int:
    code, out = run(["du", "-sk", path], timeout=60)
    try:
        return int(out.split()[0]) * 1024 if code == 0 else 0
    except (ValueError, IndexError):
        return 0


def human(n: float) -> str:
    for unit in ("B", "KB", "MB", "GB", "TB"):
        if n < 1024 or unit == "TB":
            return f"{n:.0f}{unit}" if unit in ("B", "KB") else f"{n:.1f}{unit}"
        n /= 1024
    return str(n)


def check_disk(r: Report) -> None:
    print("disk")
    usage = shutil.disk_usage(os.path.expanduser("~"))
    free = usage.free / usage.total
    r.line("ok" if free > 0.1 else ("warn" if free > 0.05 else "fail"),
           f"free: {human(usage.free)} of {human(usage.total)} ({free:.0%})",
           "" if free > 0.1 else "parallel agents add session logs and build output; free some space")
    stores = []
    for name, folder in SESSION_STORES.items():
        folder = os.path.expanduser(folder)
        if os.path.isdir(folder):
            stores.append(f"{name} {human(du(folder))}")
    r.line("info", "CLI session logs (each agent keeps its own): " + ", ".join(stores))
    if os.path.isdir(paths.RUNTIME):
        r.line("info", f"herd runtime {paths.RUNTIME}: {human(du(paths.RUNTIME))}")


def main() -> int:
    r = Report()
    check_install(r)
    check_clis(r)
    check_runtime(r)
    check_disk(r)
    print("\nall checks passed" if not r.failed else f"\n{r.failed} problem(s) found")
    return 1 if r.failed else 0
