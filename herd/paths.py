"""Runtime and config locations, and the small file primitives everything shares.

The runtime directory lives under /tmp on purpose: a CLI's hooks and a
sandboxed agent's relay requests can write there from inside its sandbox.
"""

from __future__ import annotations

import json
import os
import secrets
import shutil
import time


def _herdr_session() -> str | None:
    """The herdr session this process runs in, from the socket herdr gives every pane and plugin."""
    socket = os.environ.get("HERDR_SOCKET_PATH", "")
    if socket.endswith("/.config/herdr/herdr.sock"):
        return "default"
    parts = socket.split("/")
    return parts[-2] if len(parts) > 2 and parts[-3] == "sessions" else None


# herd works in whichever herdr session it is called from; outside herdr, in herdr's default session.
SESSION = os.environ.get("HERD_SESSION") or _herdr_session() or "default"
RUNTIME = os.environ.get("HERD_RUNTIME") or (f"/tmp/{SESSION}" if SESSION.startswith("herd") else f"/tmp/herd-{SESSION}")
DEFAULT_CONFIG_DIR = os.path.expanduser("~/.config/herd")
CONFIG_DIR = os.environ.get("HERD_CONFIG", DEFAULT_CONFIG_DIR)
REPO = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))


def rt(*parts: str) -> str:
    return os.path.join(RUNTIME, *parts)


def ensure_runtime() -> None:
    for sub in ("turns", "results", "questions", "outbox", "locks",
                os.path.join("relay", "req"), os.path.join("relay", "resp")):
        os.makedirs(rt(sub), mode=0o700, exist_ok=True)


def key(agent_id: str) -> str:
    """File-safe form of an agent id ("db/auth-fix" -> "db~auth-fix")."""
    return agent_id.replace("/", "~")


def atomic_write_json(path: str, obj) -> None:
    os.makedirs(os.path.dirname(path), mode=0o700, exist_ok=True)
    tmp = f"{path}.{os.getpid()}.{secrets.token_hex(3)}.part"
    with open(tmp, "w", encoding="utf-8") as handle:
        json.dump(obj, handle, ensure_ascii=False, indent=1)
    os.replace(tmp, path)


def atomic_write_text(path: str, text: str) -> None:
    os.makedirs(os.path.dirname(path), mode=0o700, exist_ok=True)
    tmp = f"{path}.{os.getpid()}.{secrets.token_hex(3)}.part"
    with open(tmp, "w", encoding="utf-8") as handle:
        handle.write(text)
    os.replace(tmp, path)


def read_json(path: str, default=None):
    try:
        with open(path, encoding="utf-8") as handle:
            return json.load(handle)
    except (OSError, ValueError):
        return default


def append_jsonl(path: str, obj) -> None:
    """One write per record under O_APPEND, so concurrent hooks never interleave."""
    os.makedirs(os.path.dirname(path), mode=0o700, exist_ok=True)
    line = (json.dumps(obj, ensure_ascii=False) + "\n").encode("utf-8")
    fd = os.open(path, os.O_WRONLY | os.O_APPEND | os.O_CREAT, 0o600)
    try:
        os.write(fd, line)
    finally:
        os.close(fd)


def read_jsonl_from(path: str, offset: int) -> tuple[list[dict], int]:
    """Complete records appended after `offset`, and the offset after them."""
    try:
        with open(path, "rb") as handle:
            handle.seek(offset)
            data = handle.read()
    except OSError:
        return [], offset
    end = data.rfind(b"\n")
    if end < 0:
        return [], offset
    records = []
    for raw in data[: end + 1].splitlines():
        try:
            records.append(json.loads(raw))
        except ValueError:
            continue
    return records, offset + end + 1


def new_id(prefix: str) -> str:
    return f"{prefix}{time.strftime('%m%d%H%M%S')}{secrets.token_hex(2)}"


def herd_bin() -> str:
    """The installed launcher, so hooks and background helpers run the same code.

    Stable on purpose: Codex trusts a hook by the hash of its command string.
    """
    installed = os.path.expanduser("~/.local/bin/herd")
    if os.path.exists(installed):
        return installed
    found = shutil.which("herd")
    if found:
        return found
    return os.path.join(REPO, "bin", "herd")
