"""Running huddle for agents whose sandbox cannot reach herdr (Codex workspace-write, Grok's sandbox).

Such an agent's `huddle ...` writes its arguments to the runtime directory, which
every sandbox may write; the relay runs the same command outside the sandbox
and hands back its output and exit code. herdr starts one per session (the
plugin's startup hook); every pane event and every huddle command that reaches
herdr starts it again if it died. It ends a minute after its session's server
stops, and hands over to a new relay within 30 seconds of huddle install
updating its code.
"""

from __future__ import annotations

import fcntl
import os
import select
import subprocess
import sys
import threading
import time

from . import __version__, herdr, paths

BEAT = "relay.json"


def alive() -> bool:
    beat = paths.read_json(paths.rt(BEAT), {}) or {}
    return time.time() - float(beat.get("ts") or 0) < 10


def ensure() -> None:
    """Start the relay in the background unless it runs."""
    if alive():
        return
    paths.ensure_runtime()
    with open(paths.rt("relay.log"), "ab") as log:
        subprocess.Popen([paths.huddle_bin(), "_relay"], stdin=subprocess.DEVNULL, stdout=log, stderr=log,
                         start_new_session=True)
    for _ in range(40):
        time.sleep(0.1)
        if alive():
            return


def call(argv: list[str]) -> int:
    """From inside a sandbox: have the relay run `huddle argv` and replay what it printed."""
    if not alive():
        print("huddle: this sandbox cannot reach herdr and the huddle relay is not running; "
              "ask your user to run: huddle up", file=sys.stderr)
        return 1
    rid = paths.new_id("r")
    stdin = None
    if not sys.stdin.isatty() and select.select([sys.stdin], [], [], 0.2)[0]:
        stdin = sys.stdin.read()  # a heredoc; an idle inherited stdin is not waited for
    paths.atomic_write_json(paths.rt("relay", "req", f"{rid}.json"), {
        "argv": argv, "cwd": os.getcwd(), "stdin": stdin,
        "env": {name: os.environ.get(name, "") for name in ("HUDDLE_ID", "HERDR_PANE_ID")},
    })
    path = paths.rt("relay", "resp", f"{rid}.json")
    while True:
        response = paths.read_json(path)
        if response is not None:
            os.remove(path)
            sys.stdout.write(response.get("stdout", ""))
            sys.stderr.write(response.get("stderr", ""))
            return int(response.get("code", 1))
        if not alive():
            print("huddle: the huddle relay stopped; ask your user to run: huddle up", file=sys.stderr)
            return 1
        time.sleep(0.1)


def serve(path: str, name: str) -> None:
    request = paths.read_json(path) or {}
    os.remove(path)
    env = dict(os.environ, HUDDLE_RUNTIME=paths.RUNTIME, HUDDLE_SESSION=paths.SESSION, HUDDLE_CONFIG=paths.CONFIG_DIR)
    env.update({k: v for k, v in (request.get("env") or {}).items() if v})
    try:
        done = subprocess.run([paths.huddle_bin(), *request.get("argv", [])], cwd=request.get("cwd") or None,
                              env=env, input=request.get("stdin"), capture_output=True, text=True)
        response = {"code": done.returncode, "stdout": done.stdout, "stderr": done.stderr}
    except OSError as exc:
        response = {"code": 1, "stdout": "", "stderr": f"huddle relay: {exc}\n"}
    paths.atomic_write_json(paths.rt("relay", "resp", name), response)


def main() -> int:
    paths.ensure_runtime()
    handle = open(paths.rt("relay.lock"), "w")
    try:
        fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except OSError:
        return 0  # one relay is enough
    last_check = 0.0
    server_gone = 0
    serving: list[threading.Thread] = []
    while True:
        paths.atomic_write_json(paths.rt(BEAT), {"pid": os.getpid(), "ts": time.time()})
        for name in sorted(os.listdir(paths.rt("relay", "req"))):
            if not name.endswith(".json"):
                continue
            claimed = paths.rt("relay", "req", name + ".run")
            try:
                os.rename(paths.rt("relay", "req", name), claimed)  # the next scan does not see it again
            except OSError:
                continue
            thread = threading.Thread(target=serve, args=(claimed, name), daemon=True)
            thread.start()
            serving.append(thread)
        serving = [t for t in serving if t.is_alive()]
        if time.time() - last_check > 30:
            last_check = time.time()
            server_gone = 0 if herdr.server_running() else server_gone + 1
            if server_gone >= 2:
                return 0  # the session is gone; its next server starts a new relay
            if paths.version_of(paths.SKILL_DIR) not in (None, __version__):
                return hand_over(handle, serving)
        time.sleep(0.2)


def hand_over(handle, serving: list[threading.Thread]) -> int:
    """huddle install replaced the code under this relay: start the new one, finish what this one runs, exit."""
    handle.close()  # releases the lock for the new relay
    env = dict(os.environ, HUDDLE_RUNTIME=paths.RUNTIME, HUDDLE_SESSION=paths.SESSION, HUDDLE_CONFIG=paths.CONFIG_DIR)
    with open(paths.rt("relay.log"), "ab") as log:
        subprocess.Popen([paths.huddle_bin(), "_relay"], env=env, stdin=subprocess.DEVNULL, stdout=log, stderr=log,
                         start_new_session=True)
    for thread in serving:
        thread.join()  # a command still running, such as an ask waiting for its reply
    return 0
