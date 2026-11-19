"""`herd selftest`: drive every CLI through herd once, for real.

Runs in its own herdr session (herd-selftest) with its own runtime and config,
so it never touches the herd session you work in. For each CLI it spawns a
subagent, runs two tiny turns (the second checks the conversation continues),
and starts a main agent once to check startup. Then it stops herdr's server
under a main agent and a subagent of each CLI and checks herd reopens them in
their conversations (--no-restart skips this). It spends a few cheap turns
per CLI. Run it after a CLI upgrades: herd reads each CLI's screens and logs,
and those change between versions.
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

SESSION = "herd-selftest"
RUNTIME = "/tmp/herd-selftest"
CONFIG = "/tmp/herd-selftest-config"
# A fixed path: each CLI records its folder trust once, not once per run.
PROJECT = "/tmp/herd-selftest-project"
PREFERRED = {"claude": "claude", "codex": "codex-xhigh", "kimi": "kimi-author", "grok": "grok-build", "agy": "agy"}
EXECUTABLE = {"claude": "claude", "codex": "codex", "kimi": "kimi", "grok": "grok", "agy": "agy"}


def env() -> dict:
    out = dict(os.environ, HERD_SESSION=SESSION, HERD_RUNTIME=RUNTIME, HERD_CONFIG=CONFIG)
    out.pop("HERD_ID", None)
    out.pop("HERDR_PANE_ID", None)
    return out


def herd(args: list[str], timeout: float, herd_id: str | None = None, stdin: str | None = None):
    e = env()
    if herd_id:
        e["HERD_ID"] = herd_id
    try:
        done = subprocess.run([paths.herd_bin(), *args], env=e, input=stdin, capture_output=True, text=True,
                              timeout=timeout)
        return done.returncode, done.stdout, done.stderr
    except subprocess.TimeoutExpired:
        return 124, "", f"no result within {timeout:.0f}s"


def herdr_session(*args: str) -> None:
    subprocess.run(["herdr", "--session", SESSION, *args], capture_output=True, timeout=30)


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
    with open(os.path.join(CONFIG, "claude-hooks.json"), "w", encoding="utf-8") as handle:
        json.dump(adapters.claude_settings(), handle, indent=2)
    os.makedirs(PROJECT, exist_ok=True)
    if not os.path.isdir(os.path.join(PROJECT, ".git")):
        subprocess.run(["git", "init", "-q", PROJECT], capture_output=True)
    with open(os.path.join(PROJECT, "README.md"), "w", encoding="utf-8") as handle:
        handle.write("# herd selftest project\n")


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
    code, out, err = herd(["spawn", profile, "-n", name, "-d", "herd selftest", "--timeout", "420",
                           f"Reply with exactly one line: {token1}"], 480, herd_id="selftest")
    first = time.monotonic() - start
    if code != 0 or token1 not in out:
        results[kind] = (False, f"spawn {profile}: exit {code} after {first:.0f}s\n{tail(err + out)}")
        herd(["close", name], 30, herd_id="selftest")
        return
    start = time.monotonic()
    code, out, err = herd(["send", name, "--timeout", "300", f"Reply with exactly one line: {token2}"], 360,
                          herd_id="selftest")
    second = time.monotonic() - start
    herd(["close", name], 30, herd_id="selftest")
    if code != 0 or token2 not in out:
        results[kind] = (False, f"second turn: exit {code} after {second:.0f}s\n{tail(err + out)}")
        return
    results[kind] = (True, f"{profile}: first turn {first:.0f}s (with startup), second {second:.0f}s")


def test_main(kind: str, results: dict) -> None:
    start = time.monotonic()
    code, out, err = herd([kind, "--name", f"st-{kind}", "-C", PROJECT, "--no-attach"], 240)
    if code != 0:
        results[kind] = (False, f"start: exit {code}\n{tail(err + out)}")
        return
    agent_id = None
    found = re.search(r"\[herd\] (\S+) started", err)
    if found:
        agent_id = found.group(1)
    deadline = time.monotonic() + 180
    ready = False
    while time.monotonic() < deadline and agent_id:
        code, out, _ = herd(["tree", "--json"], 30)
        try:
            node = next(n for n in json.loads(out or "[]") if n["id"] == agent_id)
        except (ValueError, StopIteration):
            node = {}
        if node.get("status") == "ready" and node.get("state") in ("idle", "done"):
            ready = True
            break
        time.sleep(2)
    took = time.monotonic() - start
    if agent_id:
        herd(["close", agent_id], 30)
    results[kind] = (ready, f"ready in {took:.0f}s" if ready else f"not ready after {took:.0f}s ({agent_id})")


def tree() -> dict:
    code, out, _ = herd(["tree", "--json"], 30)
    try:
        roots = json.loads(out or "[]")
    except ValueError:
        return {}
    flat, todo = {}, list(roots)
    while todo:
        node = todo.pop()
        flat[node["id"]] = node
        todo += node.get("children") or []
    return flat


def test_restart(wanted: list[str], profiles: dict, mains: bool) -> dict:
    """Stop herdr's server under running agents; herd must reopen each in its conversation."""
    results: dict = {}
    tokens = {kind: f"RESTART-{kind.upper()}-{os.urandom(2).hex().upper()}" for kind in wanted}
    subs: dict = {}

    def first_turn(kind):
        code, out, err = herd(["spawn", profiles[kind], "-n", f"rs-{kind}", "-d", "herd selftest (restart)",
                               "--timeout", "420", f"Reply with exactly one line: {tokens[kind]}"], 480,
                              herd_id="selftest")
        subs[kind] = code == 0 and tokens[kind] in out
        if not subs[kind]:
            results[kind] = (False, f"first turn: exit {code}\n{tail(err + out)}")

    threads = [threading.Thread(target=first_turn, args=(k,)) for k in wanted if profiles.get(k)]
    main_ids = {}
    if mains:
        for kind in wanted:
            code, _out, err = herd([kind, "--name", f"rs-{kind}", "-C", PROJECT, "--no-attach"], 240)
            found = re.search(r"\[herd\] (\S+) started", err)
            if code == 0 and found:
                main_ids[kind] = found.group(1)
    for thread in threads:
        thread.start()
    for thread in threads:
        thread.join()
    expected = {f"selftest/rs-{k}" for k, ok in subs.items() if ok} | set(main_ids.values())
    deadline = time.monotonic() + 180
    while time.monotonic() < deadline:  # every main agent up before herdr goes down
        nodes = tree()
        if all(nodes.get(i, {}).get("status") == "ready" for i in main_ids.values()):
            break
        time.sleep(2)

    herdr_session("server", "stop")
    time.sleep(8)  # the broker went down with its pane; its heartbeat goes stale
    start = time.monotonic()
    herd(["ls"], 120, herd_id="selftest")  # any herd command brings herdr and the broker back
    deadline = time.monotonic() + 300
    nodes = {}
    while time.monotonic() < deadline:
        nodes = tree()
        if all(nodes.get(i, {}).get("status") == "ready" and nodes[i].get("state") in ("idle", "done")
               for i in expected):
            break
        time.sleep(3)
    took = time.monotonic() - start
    for kind in wanted:
        if not subs.get(kind):
            continue
        sub_id = f"selftest/rs-{kind}"
        node = nodes.get(sub_id, {})
        if node.get("status") != "ready":
            results[kind] = (False, f"not reopened after {took:.0f}s (status {node.get('status')})")
            continue
        code, out, err = herd(["send", f"rs-{kind}", "--timeout", "300",
                               "Reply with exactly the one line you replied with in your previous turn, nothing else."],
                              360, herd_id="selftest")
        if code == 0 and tokens[kind] in out:
            results[kind] = (True, f"reopened in its conversation ({took:.0f}s for all)")
        else:
            results[kind] = (False, f"reopened, but did not remember its first turn: exit {code}\n{tail(err + out)}")
    for kind, main_id in main_ids.items():
        ok = nodes.get(main_id, {}).get("status") == "ready"
        if ok:  # the user's `herd <cli>` in that project now opens the reopened one
            code, _out, err = herd([kind, "--name", f"rs-{kind}", "-C", PROJECT, "--no-attach"], 240)
            ok = code == 0 and "was reopened" in err
        sub_ok, detail = results.get(kind, (True, ""))
        results[kind] = (sub_ok and ok, (detail + "; " if detail else "") +
                         ("main reopened, herd " + kind + " opened it" if ok else
                          f"main {main_id} not reopened or not handed back ({nodes.get(main_id, {}).get('status')})"))
    leftovers = []
    try:
        panes = json.loads(subprocess.run(["herdr", "--session", SESSION, "pane", "list"], capture_output=True,
                                          text=True, timeout=30).stdout or "{}")["result"]["panes"]
        leftovers = [p["pane_id"] for p in panes if os.path.realpath(p.get("cwd") or "") == os.path.realpath(PROJECT)
                     and p.get("agent_status") == "unknown"]
    except (ValueError, KeyError, subprocess.TimeoutExpired):
        pass
    if len(leftovers) > len(expected):
        results["panes"] = (False, f"restored shells left behind: {', '.join(leftovers)}")
    for kind in wanted:
        herd(["close", f"rs-{kind}"], 30, herd_id="selftest")
    for main_id in main_ids.values():
        herd(["close", main_id], 30)
    return results


def main(kinds: list[str], keep: bool, mains: bool, restart: bool = True) -> int:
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
    print(f"herd selftest: session {SESSION}, project {PROJECT}; {', '.join(wanted)}")
    print("Each CLI runs two tiny turns as a subagent and starts once as a main agent.\n")
    prepare()
    try:
        code, out, err = herd(["up"], 60)
        if code != 0:
            print(f"the selftest broker did not start:\n{tail(err + out)}")
            return 1
        code, out, err = herd(["_selftest_parent", PROJECT], 30)
        if code != 0:
            print(f"could not register the selftest parent:\n{tail(err + out)}")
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
        restart_results: dict = {}
        if restart:
            restart_results = test_restart(wanted, profiles, mains)
            print("restart (herdr's server stopped under running agents)")
            for kind in list(wanted) + (["panes"] if "panes" in restart_results else []):
                ok, detail = restart_results.get(kind, (False, "did not run"))
                print(f"  {'✓' if ok else '✗'} {kind}: {detail}")
        failed = [k for k, (ok, _) in subs.items() if not ok] + [k for k, (ok, _) in main_results.items() if not ok] \
            + [k for k, (ok, _) in restart_results.items() if not ok]
        if failed:
            print(f"\nfailed: {', '.join(sorted(set(failed)))}. End of the broker log:")
            try:
                print(tail(open(os.path.join(RUNTIME, "broker.log"), encoding="utf-8").read(), 15))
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
