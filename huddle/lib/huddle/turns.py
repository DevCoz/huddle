"""Typing into an agent when it is free, and following a subagent's turns. No daemon.

A prompt is typed once herdr shows the agent idle and, for a main agent, its
input box shows empty (its user may be writing there, or answering a question
it asked); the turn has started when
herdr's state for it changes, and has ended when herdr shows it idle (or done)
again. Its answer is read from the CLI's transcript. Whoever waits (the
spawning command, huddle wait, or a background helper for --no-wait) ends the
turn; the first to see the end writes the result.
"""

from __future__ import annotations

import contextlib
import fcntl
import os
import time

from . import adapters, herdr, paths

EXIT = {"done": 0, "interrupted": 3, "error": 4, "exited": 6}
TERMINAL = set(EXIT)
BLOCKED, TIMEOUT = 5, 124


class Gone(Exception):
    """The agent's CLI is not running any more."""


# --- typing into an agent ---------------------------------------------------------------


@contextlib.contextmanager
def lock(agent_id: str):
    """One writer per agent at a time, so two messages never land in one input box."""
    path = paths.rt("locks", paths.key(agent_id))
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w") as handle:
        fcntl.flock(handle, fcntl.LOCK_EX)
        try:
            yield
        finally:
            fcntl.flock(handle, fcntl.LOCK_UN)


def wait_free(rec: dict, timeout: float | None = None) -> dict:
    """Block until herdr shows the agent idle; its state then."""
    deadline = time.monotonic() + timeout if timeout else None
    while True:
        try:
            herdr.wait_state(rec["herdr"], ("idle", "done"), 60_000)
        except herdr.HerdrError as exc:
            if exc.code in ("agent_not_found", "not_found"):
                raise Gone(rec["id"]) from None
            raise
        state = herdr.agent_get(rec["herdr"])
        if state is None:
            raise Gone(rec["id"])
        if state.get("agent_status") in ("idle", "done"):
            return state
        if deadline and time.monotonic() > deadline:
            raise TimeoutError(f"{rec['id']} did not become free")


def wait_ready(rec: dict) -> dict:
    """wait_free, and for a main agent also until its input box shows empty.

    herdr reads a question to the user as idle in some layouts (a named Claude
    session with the cursor on its free-text answer), so the screen has the
    last word: no empty input box in view, no typing.
    """
    while True:
        state = wait_free(rec)
        if rec.get("tier") != "main" or adapters.input_empty(herdr.visible(rec["pane"], ansi=True)):
            return state
        time.sleep(2.0)


def started(rec: dict, seq: int, seconds: float) -> bool:
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        state = herdr.agent_get(rec["herdr"])
        if state is None:
            raise Gone(rec["id"])
        if state.get("state_change_seq", 0) > seq:
            return True
        time.sleep(0.3)
    return False


def type_in(rec: dict, text: str, confirm: bool = True) -> int:
    """Type `text` once the agent is free and make sure it started a turn; herdr's state seq before it."""
    with lock(rec["id"]):
        for _attempt in range(2):
            seq = wait_ready(rec).get("state_change_seq", 0)
            herdr.prompt(rec["herdr"], text)
            if not confirm:
                time.sleep(2.0)
                return seq
            if started(rec, seq, 15):
                return seq
            herdr.pane_send_keys(rec["pane"], "enter")  # the text landed but its Enter did not
            if started(rec, seq, 10):
                return seq
        raise RuntimeError("the CLI never started a turn for it")


# --- turns ------------------------------------------------------------------------------------


def turn_path(agent_id: str) -> str:
    return paths.rt("turns", f"{paths.key(agent_id)}.json")


def load(agent_id: str) -> dict:
    return paths.read_json(turn_path(agent_id), {}) or {}


def save(agent_id: str, turn: dict) -> None:
    paths.atomic_write_json(turn_path(agent_id), turn)


def begin(rec: dict, origin: str) -> dict:
    """Reserve the next turn number (status 'sending' until the prompt lands)."""
    turn = load(rec["id"])
    if turn and turn.get("status") not in TERMINAL:
        raise RuntimeError(f"{rec['id']} is still on turn {turn['n']} ({turn['status']})")
    turn = {"n": turn.get("n", 0) + 1, "status": "sending", "started": time.time(), "origin": origin}
    save(rec["id"], turn)
    return turn


def send(rec: dict, turn: dict, prompt: str) -> dict:
    """Deliver the turn's prompt; the turn is then running."""
    adapter = adapters.get(rec["kind"])
    try:
        state = herdr.agent_get(rec["herdr"]) or {}
        turn["mark"] = adapter.mark((state.get("agent_session") or {}).get("value"))
        turn["seq"] = type_in(rec, prompt)
        turn["status"] = "running"
        save(rec["id"], turn)
    except Gone:
        return end(rec, turn["n"], "exited", None, "The CLI exited before the prompt was delivered.")
    except Exception as exc:
        return end(rec, turn["n"], "error", None, f"huddle could not deliver the prompt: {exc}")
    return turn


def end(rec: dict, n: int, status: str, text: str | None, note: str | None = None) -> dict:
    turn = load(rec["id"])
    if turn.get("n") != n or turn.get("status") in TERMINAL:
        return turn
    path = paths.rt("results", paths.key(rec["id"]), f"{n}.md")
    paths.atomic_write_text(path, text or "")
    turn.update(status=status, ended=time.time(), note=note, result=path)
    save(rec["id"], turn)
    return turn


def follow(rec: dict, n: int, timeout: float | None = None, on_blocked=None) -> dict:
    """Watch turn n until it ends. Returns the turn; status 'blocked' or 'timeout' when it has not ended.

    While the CLI works, this blocks in `herdr agent wait` until its state
    changes. on_blocked(screen) decides what a dialog means: return True to stop.
    """
    adapter = adapters.get(rec["kind"])
    deadline = time.monotonic() + timeout if timeout else None
    idle_since = blocked_since = None
    while True:
        turn = load(rec["id"])
        if turn.get("n") != n or turn.get("status") in TERMINAL:
            return turn
        if deadline and time.monotonic() > deadline:
            return {**turn, "status": "timeout"}
        state = herdr.agent_get(rec["herdr"])
        if state is None:
            return end(rec, n, "exited", None, "The CLI exited.")
        status = state.get("agent_status")
        if turn.get("status") == "running" and status in ("idle", "done") \
                and state.get("state_change_seq", 0) > turn.get("seq", 0):
            if adapter.busy(herdr.visible(rec["pane"])):
                idle_since = None  # it starts again when that work reports
                herdr.wait_state(rec["herdr"], ("working", "blocked"), 10_000)
                continue
            idle_since = idle_since or time.monotonic()
            session = (state.get("agent_session") or {}).get("value")
            text = adapter.answer(session, turn.get("mark"))
            # The transcript may lag the screen by a moment; after that, take what is there.
            if text is not None or time.monotonic() - idle_since > 10:
                text = text if text is not None else adapter.last_answer(session)
                if turn.get("stop_requested"):
                    return end(rec, n, "interrupted", text, "Interrupted by huddle stop.")
                return end(rec, n, "done", text, None if text else "It left no final message.")
            time.sleep(1.0)
            continue
        idle_since = None
        if status == "working":
            blocked_since = None
            until = ("idle", "done", "blocked")
        elif status == "blocked":
            if blocked_since and time.monotonic() - blocked_since > 2:
                blocked_since = float("inf")  # reported for this dialog
                if on_blocked and on_blocked(herdr.excerpt(herdr.visible(rec["pane"]), 14)):
                    return {**turn, "status": "blocked"}
            blocked_since = blocked_since or time.monotonic()
            until = ("working", "idle", "done")
        else:  # its prompt is still on the way, or herdr cannot tell yet
            time.sleep(1.0)
            continue
        chunk = 2_000 if status == "blocked" and blocked_since != float("inf") else 30_000
        if deadline:
            chunk = min(chunk, (deadline - time.monotonic()) * 1000)
        try:
            herdr.wait_state(rec["herdr"], until, int(max(1_000, chunk)))
        except herdr.HerdrError as exc:
            if exc.code not in ("agent_not_found", "not_found"):
                raise  # a vanished CLI is reported on the next pass


def took(turn: dict) -> str:
    seconds = int((turn.get("ended") or time.time()) - turn.get("started", time.time()))
    return f"{seconds}s" if seconds < 60 else f"{seconds // 60}m{seconds % 60:02d}s"


def result_text(turn: dict) -> str:
    try:
        with open(turn.get("result") or "", encoding="utf-8") as handle:
            return handle.read()
    except OSError:
        return ""


def notice(rec: dict, turn: dict) -> str:
    """What the parent reads when a turn it did not wait for ends."""
    text = result_text(turn)
    head = (f"[huddle] subagent {rec['id'].split('/', 1)[-1]} ({rec['profile']}) turn {turn['n']}: "
            f"{turn['status']} after {took(turn)}.")
    if turn.get("note"):
        head += f" {turn['note']}"
    return f"{head} Its final message:\n\n{text}" if text else head
