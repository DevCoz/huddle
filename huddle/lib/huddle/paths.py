"""Runtime and config locations, and the small file primitives everything shares.

The runtime directory lives under /tmp on purpose: a sandboxed agent's relay
requests can write there from inside its sandbox.
"""

from __future__ import annotations

import json
import os
import re
import secrets
import time


def _herdr_session() -> str | None:
    """The herdr session this process runs in, from the socket herdr gives every pane and plugin."""
    socket = os.environ.get("HERDR_SOCKET_PATH", "")
    if socket.endswith("/.config/herdr/herdr.sock"):
        return "default"
    parts = socket.split("/")
    return parts[-2] if len(parts) > 2 and parts[-3] == "sessions" else None


# huddle works in whichever herdr session it is called from; outside herdr, in herdr's default session.
SESSION = os.environ.get("HUDDLE_SESSION") or _herdr_session() or "default"
RUNTIME = os.environ.get("HUDDLE_RUNTIME") or (f"/tmp/{SESSION}" if SESSION.startswith("huddle") else f"/tmp/huddle-{SESSION}")
DEFAULT_CONFIG_DIR = os.path.expanduser("~/.config/huddle")
CONFIG_DIR = os.environ.get("HUDDLE_CONFIG", DEFAULT_CONFIG_DIR)
# The skill folder: SKILL.md, bin/huddle, lib/huddle (this package), agents.toml.
SKILL_DIR = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))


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


def new_id(prefix: str) -> str:
    return f"{prefix}{time.strftime('%m%d%H%M%S')}{secrets.token_hex(2)}"


def huddle_bin() -> str:
    """This skill folder's launcher, so background helpers and the relay run the same code."""
    return os.path.join(SKILL_DIR, "bin", "huddle")


def version_of(folder: str) -> str | None:
    """The huddle version in a skill folder, read from disk (it may be newer than the code running)."""
    try:
        with open(os.path.join(folder, "lib", "huddle", "__init__.py"), encoding="utf-8") as handle:
            found = re.search(r'__version__ = "([^"]+)"', handle.read())
        return found.group(1) if found else None
    except OSError:
        return None
