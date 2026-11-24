"""`huddle selftest`: drive every CLI through huddle once, for real.

Runs in its own herdr session (huddle-selftest) with its own runtime and config,
so it never touches the huddle session you work in. For each CLI it spawns a
subagent, runs two tiny turns (the second checks the conversation continues),
and starts a main agent once to check startup and that huddle sees text typed in
its input box. It spends a few cheap turns
per CLI. Run it after a CLI upgrades: huddle answers each CLI's startup dialogs
and reads its transcripts, and those change between versions.
"""

from __future__ import annotations

import json
import os
import re
import shutil
import subprocess
import threading
import time

from . import adapters, config, paths

SESSION = "huddle-selftest"
RUNTIME = "/tmp/huddle-selftest"
CONFIG = "/tmp/huddle-selftest-config"
# A fixed path: each CLI records its folder trust once, not once per run.
PROJECT = "/tmp/huddle-selftest-project"
PREFERRED = {"claude": "claude", "codex": "codex", "kimi": "kimi", "grok": "grok", "agy": "agy"}
EXECUTABLE = {"claude": "claude", "codex": "codex", "kimi": "kimi", "grok": "grok", "agy": "agy"}


def env() -> dict:
    out = dict(os.environ, HUDDLE_SESSION=SESSION, HUDDLE_RUNTIME=RUNTIME, HUDDLE_CONFIG=CONFIG)
    out.pop("HUDDLE_ID", None)
    out.pop("HERDR_PANE_ID", None)
    return out


def huddle(args: list[str], timeout: float, huddle_id: str | None = None, stdin: str | None = None):
    e = env()
    if huddle_id:
        e["HUDDLE_ID"] = huddle_id
    try:
        done = subprocess.run([paths.huddle_bin(), *args], env=e, input=stdin, capture_output=True, text=True,
                              timeout=timeout)
        return done.returncode, done.stdout, done.stderr
    except subprocess.TimeoutExpired:
        return 124, "", f"no result within {timeout:.0f}s"


def herdr_session(*args: str) -> str:
    return subprocess.run(["herdr", "--session", SESSION, *args], capture_output=True, text=True, timeout=30).stdout


def prepare() -> None:
    herdr_session("server", "stop")
    subprocess.run(["herdr", "session", "delete", SESSION], capture_output=True, timeout=30)
    shutil.rmtree(RUNTIME, ignore_errors=True)
    shutil.rmtree(CONFIG, ignore_errors=True)
    os.makedirs(CONFIG)
    text = open(config.config_path(), encoding="utf-8").read()
    # One parent spawns a subagent per CLI at once.
    text = re.sub(r"(?m)^max_children\s*=\s*\d+", "max_children = 10", text)
    text = re.sub(r"(?m)^max_subagents\s*=\s*\d+", "max_subagents = 20", text)
    with open(os.path.join(CONFIG, "agents.toml"), "w", encoding="utf-8") as handle:
        handle.write(text)
    os.makedirs(PROJECT, exist_ok=True)
    if not os.path.isdir(os.path.join(PROJECT, ".git")):
        subprocess.run(["git", "init", "-q", PROJECT], capture_output=True)
    with open(os.path.join(PROJECT, "README.md"), "w", encoding="utf-8") as handle:
        handle.write("# huddle selftest project\n")


def cleanup() -> None:
    herdr_session("server", "stop")
    subprocess.run(["herdr", "session", "delete", SESSION], capture_output=True, timeout=30)
    shutil.rmtree(RUNTIME, ignore_errors=True)
    shutil.rmtree(CONFIG, ignore_errors=True)


def tail(text: str, lines: int = 6) -> str:
    rows = [row for row in text.strip().splitlines() if row.strip()]
    return "\n".join("        " + row[:160] for row in rows[-lines:])


def test_sub(kind: str, profile: str, results: dict) -> None:
    name = f"st-{kind}"
    token1, token2 = f"SELFTEST-{kind.upper()}-ONE", f"SELFTEST-{kind.upper()}-TWO"
    start = time.monotonic()
    code, out, err = huddle(["spawn", profile, "-n", name, "-d", "huddle selftest", "--timeout", "420",
                           f"Reply with exactly one line: {token1}"], 480, huddle_id="selftest")
    first = time.monotonic() - start
    if code != 0 or token1 not in out:
        results[kind] = (False, f"spawn {profile}: exit {code} after {first:.0f}s\n{tail(err + out)}")
        huddle(["close", name], 30, huddle_id="selftest")
        return
    start = time.monotonic()
    code, out, err = huddle(["send", name, "--timeout", "300", f"Reply with exactly one line: {token2}"], 360,
                          huddle_id="selftest")
    second = time.monotonic() - start
    huddle(["close", name], 30, huddle_id="selftest")
    if code != 0 or token2 not in out:
        results[kind] = (False, f"second turn: exit {code} after {second:.0f}s\n{tail(err + out)}")
        return
    results[kind] = (True, f"{profile}: first turn {first:.0f}s (with startup), second {second:.0f}s")


def test_main(kind: str, results: dict) -> None:
    start = time.monotonic()
    code, out, err = huddle([kind, "--name", f"st-{kind}", "-C", PROJECT, "--no-attach"], 240)
    if code != 0:
        results[kind] = (False, f"start: exit {code}\n{tail(err + out)}")
        return
    agent_id = None
    found = re.search(r"\[huddle\] (\S+) started", err)
    if found:
        agent_id = found.group(1)
    deadline = time.monotonic() + 180
    ready = False
    while time.monotonic() < deadline and agent_id:
        code, out, _ = huddle(["peers", "--json"], 30)
        try:
            node = next(n for n in json.loads(out or "[]") if n["id"] == agent_id)
        except (ValueError, StopIteration):
            node = {}
        if node.get("state") in ("idle", "done"):
            ready = True
            break
        time.sleep(2)
    took = time.monotonic() - start
    detail = f"ready in {took:.0f}s" if ready else f"not ready after {took:.0f}s ({agent_id})"
    if ready:
        empty = check_input_box(node["pane"])
        ready = empty == [True, False, True]
        detail += "" if ready else f"; input box read as empty at start/typed/cleared = {empty}, want [True, False, True]"
    if agent_id:
        huddle(["close", agent_id], 30)
    results[kind] = (ready, detail)


def check_input_box(pane: str) -> list[bool]:
    """huddle types into a main agent only when it sees its input box empty: read it at start, typed in, cleared."""
    seen = []
    draft = "huddle selftest draft"
    for keys in ([], ["text", draft], ["keys"] + ["backspace"] * len(draft)):
        if keys[:1] == ["text"]:
            herdr_session("pane", "send-text", pane, keys[1])
        elif keys:
            herdr_session("pane", "send-keys", pane, *keys[1:])
        time.sleep(1.5)
        seen.append(adapters.input_empty(herdr_session("pane", "read", pane, "--source", "visible", "--format", "ansi")))
    return seen


def main(kinds: list[str], keep: bool, mains: bool) -> int:
    cfg = config.load()
    wanted = kinds or [k for k in config.KINDS if shutil.which(EXECUTABLE[k])]
    unknown = [k for k in wanted if k not in config.KINDS]
    if unknown:
        print(f"unknown kind(s): {', '.join(unknown)}; choose from {', '.join(config.KINDS)}")
        return 2
    profiles = {}
    for kind in wanted:
        profile = PREFERRED.get(kind) if PREFERRED.get(kind) in cfg.profiles else \
            next((p.name for p in cfg.profiles.values() if p.kind == kind), None)
        profiles[kind] = profile
    print(f"huddle selftest: session {SESSION}, project {PROJECT}; {', '.join(wanted)}")
    print("Each CLI runs two tiny turns as a subagent and starts once as a main agent.\n")
    prepare()
    try:
        code, out, err = huddle(["up"], 60)
        if code != 0:
            print(f"the selftest herdr session did not start:\n{tail(err + out)}")
            return 1
        subs: dict = {}
        threads = []
        for kind in wanted:
            if profiles[kind] is None:
                subs[kind] = (False, "no profile of this kind in agents.toml")
                continue
            thread = threading.Thread(target=test_sub, args=(kind, profiles[kind], subs))
            thread.start()
            threads.append(thread)
        for thread in threads:
            thread.join()
        print("subagents")
        for kind in wanted:
            ok, detail = subs.get(kind, (False, "did not run"))
            print(f"  {'✓' if ok else '✗'} {kind}: {detail}")
        main_results: dict = {}
        if mains:
            threads = [threading.Thread(target=test_main, args=(kind, main_results)) for kind in wanted]
            for thread in threads:
                thread.start()
            for thread in threads:
                thread.join()
            print("main agents")
            for kind in wanted:
                ok, detail = main_results.get(kind, (False, "did not run"))
                print(f"  {'✓' if ok else '✗'} {kind}: {detail}")
        failed = [k for k, (ok, _) in subs.items() if not ok] + [k for k, (ok, _) in main_results.items() if not ok]
        if failed:
            print(f"\nfailed: {', '.join(sorted(set(failed)))}. End of the background log:")
            try:
                print(tail(open(os.path.join(RUNTIME, "bg.log"), encoding="utf-8").read(), 15))
            except OSError:
                pass
            if not keep:
                print("Rerun with --keep to inspect the session afterwards.")
        else:
            print("\nall passed")
        return 1 if failed else 0
    finally:
        if keep:
            print(f"kept: herdr session attach {SESSION}; runtime {RUNTIME}")
        else:
            cleanup()
