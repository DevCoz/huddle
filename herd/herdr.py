"""Thin wrapper over the herdr CLI for the `herd` session.

herdr prints a JSON response on stdout and a server error as JSON on stderr
(exit 1); a usage error exits 2 with plain text. Pane reads return text.
"""

from __future__ import annotations

import json
import os
import re
import shutil
import subprocess
import time

from . import paths

CHROME = re.compile(r"^[\s─-╿▀-▟●○•·◆◈❙❘✨✹]*$")
SHELLS = {"zsh", "bash", "fish", "sh", "dash", "ksh", "-zsh", "-bash"}


class HerdrError(RuntimeError):
    def __init__(self, message: str, code: str | None = None):
        super().__init__(message)
        self.code = code


def herdr_path() -> str:
    found = shutil.which("herdr")
    if found is None:
        raise HerdrError("herdr executable not found")
    return found


def run(args: list[str], timeout: float = 120) -> subprocess.CompletedProcess:
    return subprocess.run(
        [herdr_path(), "--session", paths.SESSION, *args],
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        stdin=subprocess.DEVNULL,
        timeout=timeout,
    )


def call(args: list[str], timeout: float = 120) -> dict:
    result = run(args, timeout)
    out = result.stdout.decode("utf-8", "replace").strip()
    err = result.stderr.decode("utf-8", "replace").strip()
    for stream in (out, err):
        if not stream.startswith("{"):
            continue
        try:
            data = json.loads(stream.splitlines()[0])
        except ValueError:
            continue
        if "error" in data:
            error = data["error"]
            raise HerdrError(
                f"herdr {' '.join(args[:2])}: {error.get('message', error)}",
                error.get("code"),
            )
        if "result" in data:
            return data["result"]
    if result.returncode != 0:
        raise HerdrError(f"herdr {' '.join(args[:2])} failed: {err or out}")
    return {}


def text(args: list[str]) -> str:
    result = run(args)
    if result.returncode != 0:
        err = result.stderr.decode("utf-8", "replace").strip()
        try:
            error = json.loads(err)["error"]
            raise HerdrError(f"herdr {' '.join(args[:2])}: {error.get('message')}", error.get("code"))
        except (ValueError, KeyError, TypeError):
            raise HerdrError(f"herdr {' '.join(args[:2])} failed: {err}") from None
    return result.stdout.decode("utf-8", "replace").replace("\r\n", "\n")


# --- server ------------------------------------------------------------------


def server_log() -> str:
    return os.path.join(os.path.expanduser("~/.config/herdr/sessions"), paths.SESSION, "herd-server.log")


def socket_path() -> str:
    if paths.SESSION == "default":
        return os.path.expanduser("~/.config/herdr/herdr.sock")
    return os.path.join(os.path.expanduser("~/.config/herdr/sessions"), paths.SESSION, "herdr.sock")


def reachable() -> bool:
    """Whether this process may talk to herdr at all (a Codex sandbox may not)."""
    import socket
    path = socket_path()
    if not os.path.exists(path):
        return True  # no server yet: starting one is allowed or fails on its own
    probe = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    try:
        probe.connect(path)
        return True
    except PermissionError:
        return False
    except OSError:
        return True
    finally:
        probe.close()


def server_running() -> bool:
    try:
        call(["workspace", "list"], timeout=10)
    except HerdrError as exc:
        if exc.code == "server_not_running" or "not running" in str(exc).lower():
            return False
        raise
    except subprocess.TimeoutExpired:
        return False
    return True


def ensure_server(timeout: float = 20.0) -> None:
    """Start the session's headless server, detached so it outlives the caller."""
    if server_running():
        return
    log_path = server_log()
    os.makedirs(os.path.dirname(log_path), exist_ok=True)
    with open(log_path, "ab") as log:
        subprocess.Popen(
            [herdr_path(), "--session", paths.SESSION, "server"],
            stdin=subprocess.DEVNULL,
            stdout=log,
            stderr=subprocess.STDOUT,
            start_new_session=True,
        )
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        time.sleep(0.5)
        if server_running():
            return
    raise HerdrError(f"herdr server for session {paths.SESSION!r} did not start; see {log_path}")


# --- queries -----------------------------------------------------------------


def agents() -> list[dict]:
    return call(["agent", "list"]).get("agents", [])


def agent_get(name: str) -> dict | None:
    try:
        return call(["agent", "get", name])["agent"]
    except HerdrError as exc:
        if exc.code in ("agent_not_found", "not_found"):
            return None
        raise


def panes() -> list[dict]:
    return call(["pane", "list"]).get("panes", [])


def workspaces() -> list[dict]:
    return call(["workspace", "list"]).get("workspaces", [])


def foreground(pane_id: str) -> list[str]:
    info = call(["pane", "process-info", "--pane", pane_id])["process_info"]
    return [proc.get("name", "") for proc in info.get("foreground_processes", [])]


def visible(pane_id: str, ansi: bool = False) -> str:
    args = ["pane", "read", pane_id, "--source", "visible"]
    if ansi:
        args += ["--format", "ansi"]
    return text(args)


def history(pane_id: str, lines: int = 400) -> str:
    return text(["pane", "read", pane_id, "--source", "recent-unwrapped", "--lines", str(lines)])


# --- layout --------------------------------------------------------------------


def _env_args(env: dict[str, str]) -> list[str]:
    out: list[str] = []
    for name, value in env.items():
        out += ["--env", f"{name}={value}"]
    return out


def workspace_create(cwd: str, label: str, env: dict[str, str], focus: bool = False) -> tuple[str, str]:
    result = call(
        ["workspace", "create", "--cwd", cwd, "--label", label, "--focus" if focus else "--no-focus", *_env_args(env)]
    )
    return result["workspace"]["workspace_id"], result["root_pane"]["pane_id"]


def tab_create(workspace_id: str, cwd: str, label: str, env: dict[str, str], focus: bool = False) -> tuple[str, str]:
    result = call(
        [
            "tab",
            "create",
            "--workspace",
            workspace_id,
            "--cwd",
            cwd,
            "--label",
            label,
            "--focus" if focus else "--no-focus",
            *_env_args(env),
        ]
    )
    pane = result.get("root_pane", {}).get("pane_id")
    tab = result.get("tab", {}).get("tab_id") or (pane.rsplit(":", 1)[0] + ":t?" if pane else None)
    return tab, pane


def pane_close(pane_id: str) -> None:
    try:
        call(["pane", "close", pane_id])
    except HerdrError as exc:
        if exc.code not in ("pane_not_found", "not_found"):
            raise


def pane_run(pane_id: str, command: list[str]) -> None:
    call(["pane", "run", pane_id, *command])


def publish(pane_id: str, display: str, title: str, tokens: dict[str, str], working: str = "") -> None:
    """Everything herd shows for a pane, in one report: herdr clears a field a report leaves out."""
    args = ["pane", "report-metadata", pane_id, "--source", "herd", "--display-agent", display]
    args += ["--title", title] if title else ["--clear-title"]
    for name, value in tokens.items():
        args += ["--token", f"{name}={value}"] if value else ["--clear-token", name]
    args += ["--state-label", f"working={working}"] if working else ["--clear-state-labels"]
    call(args)


def focus_agent(name: str) -> None:
    try:
        call(["agent", "focus", name])
    except HerdrError:
        pass


# --- agents ----------------------------------------------------------------------


def agent_start(name: str, kind: str, pane_id: str, args: list[str], timeout_ms: int = 45000) -> dict | None:
    """Start a CLI in a pane. Returns the agent, or None when a startup dialog shows."""
    try:
        result = call(
            ["agent", "start", name, "--kind", kind, "--pane", pane_id, "--timeout", str(timeout_ms), "--", *args],
            timeout=timeout_ms / 1000 + 30,
        )
        return result.get("agent")
    except HerdrError as exc:
        if exc.code == "agent_not_ready":
            return None
        raise


def wait_state(name: str, states: tuple[str, ...], timeout_ms: int) -> str | None:
    """Block until the agent is in one of `states`; its status, or None on timeout.

    Raises HerdrError(code="agent_not_found") once the CLI is gone.
    """
    args = ["agent", "wait", name, "--timeout", str(timeout_ms)]
    for state in states:
        args += ["--until", state]
    try:
        result = call(args, timeout=timeout_ms / 1000 + 30)
    except HerdrError as exc:
        if exc.code in ("agent_not_found", "not_found"):
            raise
        if "timed out" in str(exc).lower() or exc.code in ("timeout", "wait_timeout"):
            return None
        raise
    return (result.get("agent") or {}).get("agent_status")


def prompt(target: str, body: str) -> None:
    call(["agent", "prompt", target, body])


def send_keys(target: str, *keys: str) -> None:
    call(["agent", "send-keys", target, *keys])


def pane_send_keys(pane_id: str, *keys: str) -> None:
    call(["pane", "send-keys", pane_id, *keys])


def send_text(pane_id: str, body: str) -> None:
    call(["pane", "send-text", pane_id, body])


# --- text helpers ------------------------------------------------------------------


def signal_lines(screen: str, limit: int) -> list[str]:
    kept = [line.rstrip() for line in screen.splitlines() if not CHROME.match(line)]
    return kept[-limit:]


def excerpt(screen: str, limit: int = 15) -> str:
    return "\n".join(signal_lines(screen, limit))
