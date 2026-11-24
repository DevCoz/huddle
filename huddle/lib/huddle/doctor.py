"""`huddle doctor`: is everything huddle relies on still in place?

Checks the install (link, skill, herdr's integrations, permission rules), each
CLI's version against the one huddle was verified with, the logins that can be
checked without spending tokens, and whether herdr and the relay run. Nothing
is changed; each problem comes with the command that fixes it.
"""

from __future__ import annotations

import os
import re
import shutil
import subprocess

from . import __version__, config, herdr, install, paths, relay

# Versions huddle selftest passed with. A different version may draw different
# screens or keep its transcripts elsewhere; `huddle selftest` tells.
VERIFIED = {
    "herdr": "0.9.5",
    "claude": "2.1.331",
    "codex": "0.170.0",
    "kimi": "2.7.0",
    "grok": "1.0.92",
    "agy": "1.5.15",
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
    print(f"install (huddle {__version__}, {paths.SKILL_DIR})")
    fix = "huddle install"
    home = install.HOME
    if not os.path.isdir(home):
        r.line("fail", f"not installed ({home} is missing)", f"{os.path.join(paths.SKILL_DIR, 'bin', 'huddle')} install")
        return
    current = install.same_place(paths.SKILL_DIR, home) or install.same_tree(paths.SKILL_DIR, home)
    newer = install.other_newer_copy(home)
    if newer:
        r.line("fail", f"{newer} holds a newer huddle ({install.version_of(newer)}) than the installed one "
               f"({install.version_of(home)})", f"{os.path.join(newer, 'bin', 'huddle')} install")
    else:
        r.line("ok" if current else "warn", f"installed copy {home}" + ("" if current else
               f" differs from this folder ({paths.SKILL_DIR})"), "" if current else
               f"{os.path.join(paths.SKILL_DIR, 'bin', 'huddle')} install, if this folder is the newer one")
    target = os.path.join(home, "bin", "huddle")
    linked = os.path.islink(install.LINK) and install.same_place(install.LINK, target)
    r.line("ok" if linked else "fail", f"{install.LINK} -> {target}", "" if linked else fix)
    on_path = os.path.dirname(install.LINK) in os.environ.get("PATH", "").split(os.pathsep)
    r.line("ok" if on_path else "fail", f"{os.path.dirname(install.LINK)} on PATH",
           "" if on_path else "add it in your shell profile: export PATH=\"$HOME/.local/bin:$PATH\"")
    for path, how in install.skill_copies():
        if how == "link":
            ok = (os.path.islink(path) and install.same_place(path, home)) or install.claude_copy_owned_elsewhere()
            r.line("ok" if ok else "fail", f"Claude Code reads the skill ({path})", "" if ok else fix)
        else:
            ok = install.same_tree(home, path)
            r.line("ok" if ok else "fail", f"agy reads a current copy of the skill ({path})", "" if ok else fix)
    try:
        cfg = config.load()
        r.line("ok", f"profiles: {', '.join(p for p in cfg.profiles if shutil.which(cfg.profiles[p].kind))} "
               f"({cfg.source})")
    except Exception as exc:  # a broken agents.toml stops every spawn
        r.line("fail", f"agents.toml does not load: {exc}", f"fix {config.config_path()}")
    missing = install.missing_integrations()
    r.line("ok" if not missing else "fail", "herdr integrations for your CLIs" if not missing else
           f"herdr integrations missing for: {', '.join(missing)}", "" if not missing else fix)
    linked = install.plugin_linked()
    r.line("ok" if linked else "fail", "herdr plugin huddle (makes your agents huddle agents, starts the relay)",
           "" if linked else fix)
    if shutil.which("codex"):
        daemon = install.codex_daemon_on() or install.codex_daemon_running()
        r.line("ok" if not daemon else "fail", "Codex runs each session in its own terminal" if not daemon else
               "Codex runs sessions in its shared background server, outside the herdr pane",
               "" if not daemon else fix)
    for kind, path, rule in (("claude", install.CLAUDE_SETTINGS, install.CLAUDE_RULE),
                             ("agy", install.AGY_SETTINGS, install.AGY_RULE)):
        if shutil.which(kind):
            ok = install.rule_present(path, rule)
            r.line("ok" if ok else "fail", f"permission rule {rule}", "" if ok else fix)


def check_clis(r: Report) -> None:
    print("CLIs")
    commands = {"herdr": ["herdr", "--version"], "claude": ["claude", "--version"], "codex": ["codex", "--version"],
                "kimi": ["kimi", "--version"], "grok": ["grok", "--version"], "agy": ["agy", "--version"]}
    for name, cmd in commands.items():
        if shutil.which(cmd[0]) is None:
            if name == "herdr":
                r.line("fail", "herdr: not installed", "curl -fsSL https://herdr.dev/install.sh | sh")
            else:
                r.line("info", f"{name}: not installed")
            continue
        code, out = run(cmd)
        found = VERSION.search(out)
        version = found.group(0) if found else "?"
        if version == VERIFIED[name]:
            r.line("ok", f"{name} {version}")
        else:
            r.line("warn", f"{name} {version} (huddle was tested with {VERIFIED[name]})",
                   f"huddle selftest {name}" if name != "herdr" else "huddle selftest")
    code, out = run(["codex", "login", "status"]) if shutil.which("codex") else (1, "")
    if shutil.which("codex"):
        r.line("ok" if code == 0 and "logged in" in out.lower() else "fail", f"Codex login: {out.splitlines()[0] if out else '?'}",
               "" if code == 0 else "codex login")
    if shutil.which("grok"):
        code, out = run(["grok", "models"], timeout=30)
        good = "logged in" in out.lower()
        r.line("ok" if good else "fail", "Grok login" + (": " + out.splitlines()[0] if out else ""),
               "" if good else "grok login")
    r.line("info", "Claude, Kimi and agy logins cannot be checked without starting a session; huddle selftest does")


def check_runtime(r: Report) -> None:
    print("runtime")
    try:
        running = herdr.server_running()
    except Exception:
        running = False
    r.line("ok" if running else "info", f"herdr session {paths.SESSION!r} " + ("running" if running else "not running"),
           "" if running else "starts with the first huddle claude|codex|kimi|grok|agy, or huddle up")
    up = relay.alive()
    # With the session running, a missing relay leaves Codex and Grok unable to run huddle.
    r.line("ok" if up else "fail" if running else "info", "relay for sandboxed agents " + ("running" if up else
           "not running"), "" if up else "huddle up" if running else "starts with huddle up or huddle <cli>")


def main() -> int:
    r = Report()
    check_install(r)
    check_clis(r)
    check_runtime(r)
    print("\nall checks passed" if not r.failed else f"\n{r.failed} problem(s) found")
    return 1 if r.failed else 0
