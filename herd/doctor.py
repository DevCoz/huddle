"""`herd doctor`: is everything herd relies on still in place?

Checks the install (link, skill, herdr's integrations, permission rules), each
CLI's version against the one herd was verified with, the logins that can be
checked without spending tokens, and whether herdr and the relay run. Nothing
is changed; each problem comes with the command that fixes it.
"""

from __future__ import annotations

import os
import re
import shutil
import subprocess

from . import config, herdr, install, paths, relay

# Versions herd selftest passed with. A different version may draw different
# screens or keep its transcripts elsewhere; `herd selftest` tells.
VERIFIED = {
    "herdr": "0.9.5",
    "claude": "2.1.328",
    "codex": "0.170.0",
    "kimi": "2.6.3",
    "grok": "1.0.89",
    "agy": "1.5.12",
}
VERSION = re.compile(r"\d+\.\d+\.\d+")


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
    good = install.skill_current()
    r.line("ok" if good else "fail", "herd skill installed and current", "" if good else "herd install --yes")
    missing = install.missing_integrations()
    r.line("ok" if not missing else "fail", "herdr integrations for every CLI" if not missing else
           f"herdr integrations missing for: {', '.join(missing)}", "" if not missing else "herd install --yes")
    daemon = install.codex_daemon_on() or install.codex_daemon_running()
    r.line("ok" if not daemon else "fail", "Codex runs sessions in their own terminal (features.daemon_auto_start "
           "= false, no background server running)" if not daemon else "Codex runs sessions in its shared "
           "background server, outside the herdr pane", "" if not daemon else "herd install --yes")
    linked = install.plugin_linked()
    r.line("ok" if linked else "fail", "herdr plugin herd (marks the agents you start, starts the relay)",
           "" if linked else "herd install --yes")
    old = [p for p in install.OLD_FILES if os.path.exists(p)] + (["agy hook \"herd\""] if install.agy_old_hook() else [])
    if old:
        r.line("fail", "left over from an earlier herd: " + ", ".join(old), "herd install --yes")
    for path, rule, missing_ok in ((install.CLAUDE_SETTINGS, install.RULE, False),
                                   (install.AGY_SETTINGS, install.AGY_RULE, True)):
        ok = install.rule_present(path, rule, missing_ok)
        r.line("ok" if ok else "fail", f"permission rule {rule}", "" if ok else "herd install --yes")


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
    r.line("info", "Claude, Kimi and agy logins cannot be checked without starting a session; herd selftest does")


def check_runtime(r: Report) -> None:
    print("runtime")
    try:
        running = herdr.server_running()
    except Exception:
        running = False
    r.line("ok" if running else "info", f"herdr session {paths.SESSION!r} " + ("running" if running else "not running"),
           "" if running else "starts with the first herd claude|codex|kimi|grok|agy, or herd up")
    r.line("ok" if relay.alive() else "info", "relay for sandboxed agents " + ("running" if relay.alive() else
           "not running"), "" if relay.alive() else "starts with herd up or herd <cli>")


def main() -> int:
    r = Report()
    check_install(r)
    check_clis(r)
    check_runtime(r)
    print("\nall checks passed" if not r.failed else f"\n{r.failed} problem(s) found")
    return 1 if r.failed else 0
