"""huddle's agents, as herdr sees them, and starting one.

herdr is the registry. Every huddle agent's pane carries tokens (who the agent
is, its parent, its charter and what it is doing), the sidebar shows them, and
herdr's own state says whether the CLI is working, idle, done or blocked. An
agent the user starts in herdr by hand becomes a main agent once herdr detects
it (adopt).
"""

from __future__ import annotations

import hashlib
import os
import re
import subprocess
import threading
import time

from . import adapters, config, herdr, paths

MAIN_NAME = re.compile(r"^[a-z][a-z0-9-]{0,39}$")  # <workspace>-<identity>
SUB_NAME = re.compile(r"^[a-z][a-z0-9-]{0,23}$")   # local to its parent
# Recorded on the pane as tokens named huddle_<field>: herdr shares a pane's tokens
# between plugins, so every name carries huddle's prefix.
FIELDS = ("tier", "parent", "parent_pane", "kind", "profile", "project", "charter", "doing", "description")


class Refused(Exception):
    """A request huddle turns down, with the reason for the agent or user."""


def slug(text: str) -> str:
    out = re.sub(r"-{2,}", "-", re.sub(r"[^a-z0-9-]+", "-", text.lower())).strip("-")
    return out if out and out[0].isalpha() else f"w-{out}".rstrip("-")


def project_root(cwd: str) -> str:
    """The git repository root, else the directory itself."""
    try:
        found = subprocess.run(["git", "-C", cwd, "rev-parse", "--show-toplevel"], capture_output=True, text=True,
                               timeout=5)
        if found.returncode == 0 and found.stdout.strip():
            return found.stdout.strip()
    except (OSError, subprocess.TimeoutExpired):
        pass
    return cwd


def herdr_name(agent_id: str, tier: str) -> str:
    """herdr allows [a-z][a-z0-9_-]{0,31}."""
    base = f"{'m' if tier == 'main' else 's'}-{slug(agent_id.replace('/', '-'))}"
    if len(base) <= 32:
        return base
    return f"{base[:23].rstrip('-')}-{hashlib.sha1(agent_id.encode()).hexdigest()[:8]}"


def main_id(project: str, identity: str) -> str:
    """<workspace>-<identity>, the workspace being the project's folder name."""
    workspace = slug(os.path.basename(project.rstrip("/")) or "root")
    identity = slug(identity)
    if identity.startswith(workspace + "-"):
        return identity[:40].rstrip("-")
    room = max(40 - len(identity) - 1, 12)  # shorten the folder name only as far as the 40-character limit needs
    return f"{workspace[:room].rstrip('-')}-{identity}"[:40].rstrip("-")


def short_name(agent_id: str) -> str:
    return agent_id.split("/", 1)[-1]


# --- the registry --------------------------------------------------------------------


def registry() -> list[dict]:
    """Every pane huddle started, with its tokens and herdr's state for its CLI."""
    live = {a.get("pane_id"): a for a in herdr.agents()}
    out = []
    for pane in herdr.panes():
        tokens = pane.get("tokens") or {}
        if tokens.get("huddle") != "1" or not tokens.get("huddle_id"):
            continue
        agent = live.get(pane["pane_id"])
        rec = {name: tokens.get(f"huddle_{name}", "") for name in FIELDS}
        rec.update(
            id=tokens["huddle_id"], herdr=tokens.get("huddle_agent"), pane=pane["pane_id"],
            workspace=pane.get("workspace_id"), cwd=pane.get("cwd") or "",
            state=agent.get("agent_status") if agent else "exited",
            session=((agent or {}).get("agent_session") or {}).get("value"),
        )
        out.append(rec)
    return out


def find(agent_id: str, records: list[dict] | None = None) -> dict | None:
    return next((r for r in (records if records is not None else registry()) if r["id"] == agent_id), None)


def at_pane(pane: str, records: list[dict] | None = None) -> dict | None:
    return next((r for r in (records if records is not None else registry()) if r["pane"] == pane), None)


def adopt(pane: str) -> dict | None:
    """Make the CLI the user started in this pane a main agent: name it and mark its pane.

    Runs when herdr detects an agent (the plugin's event hook) and when an
    agent nobody registered yet runs huddle. A pane huddle already marked for the
    same CLI is left as it is.
    """
    agent = herdr.agent_get(pane)
    kind = (agent or {}).get("agent")
    if kind not in config.KINDS:
        return None
    records = registry()
    known = at_pane(pane, records)
    if known and known["kind"] == kind:
        return known
    info = herdr.call(["pane", "get", pane]).get("pane") or {}
    cwd = info.get("foreground_cwd") or info.get("cwd") or os.path.expanduser("~")
    project = project_root(cwd)
    taken = {r["id"] for r in records if r["pane"] != pane and r["state"] != "exited"}
    base = agent_id = main_id(project, kind)
    n = 2
    while agent_id in taken:
        agent_id, n = f"{base}-{n}", n + 1
    rec = {"id": agent_id, "tier": "main", "kind": kind, "profile": f"main.{kind}", "parent": "", "project": project,
           "cwd": cwd, "charter": remembered(agent_id).get("charter", ""), "doing": "", "description": "",
           "herdr": pane, "pane": pane, "state": agent.get("agent_status"), "session": None}
    publish(rec)
    return rec


def adopt_all() -> None:
    """Every agent herdr shows that huddle has not marked yet (started before the plugin, or restored by herdr)."""
    marked = {r["pane"] for r in registry()}
    for agent in herdr.agents():
        if agent.get("pane_id") and agent["pane_id"] not in marked and agent.get("agent") in config.KINDS:
            adopt(agent["pane_id"])


def close_orphans() -> None:
    """Close subagents whose parent's pane is gone (herdr's pane.closed event).

    Nobody can give them work or receive their answers any more. A parent that
    had no pane of its own (huddle selftest) leaves its subagents alone.
    """
    records = registry()
    parents = {r["id"] for r in records if r["tier"] == "main"}
    for rec in children(None, records):
        if rec["parent_pane"] and rec["parent"] not in parents:
            try:
                herdr.pane_close(rec["pane"])
            except herdr.HerdrError:
                pass  # closed already


def mains(records: list[dict] | None = None) -> list[dict]:
    return [r for r in (records if records is not None else registry()) if r["tier"] == "main"]


def children(parent: str | None, records: list[dict] | None = None) -> list[dict]:
    rows = records if records is not None else registry()
    return [r for r in rows if r["tier"] == "sub" and (parent is None or r["parent"] == parent)]


def publish(rec: dict) -> None:
    """Show the agent in herdr: its name, its charter (or task) as title, what it is doing while it works."""
    if rec["tier"] == "main":
        display, title = rec["id"], rec.get("charter", "")
    else:
        display, title = f"{short_name(rec['id'])} ← {rec['parent']}", rec.get("description", "")
    tokens = {"huddle": "1", "huddle_id": rec["id"], "huddle_agent": rec["herdr"],
              **{f"huddle_{name}": rec.get(name) or "" for name in FIELDS}}
    herdr.publish(rec["pane"], display, title, tokens, rec.get("doing", ""))


# --- identity --------------------------------------------------------------------------


def main_identity(agent_id: str, cwd: str) -> str:
    return (
        f"You are '{agent_id}', a huddle main agent working in {cwd}. Other coding agents on this machine can find "
        "you and message you through huddle, and you can reach them and start subagents; the huddle skill explains "
        "how. A message that begins with [huddle] comes from another agent or from huddle itself, never from your user."
    )


def sub_identity(agent_id: str, parent: str, cwd: str) -> str:
    return (
        f"You are '{short_name(agent_id)}', a huddle subagent working for '{parent}' in {cwd}. Each turn, your final "
        "message is handed back to it verbatim, so end every turn with the complete answer or report it needs. "
        "You cannot ask your user anything and you cannot reach other agents; if something blocks you, explain it "
        "in your final message."
    )


# --- charters remembered across sessions --------------------------------------------------


def mains_path() -> str:
    return os.path.join(paths.CONFIG_DIR, "mains.json")


def remembered(agent_id: str) -> dict:
    return (paths.read_json(mains_path(), {}) or {}).get(agent_id) or {}


def remember(agent_id: str, **fields) -> None:
    data = paths.read_json(mains_path(), {}) or {}
    entry = data.setdefault(agent_id, {})
    if all(entry.get(k) == v for k, v in fields.items() if v is not None):
        return
    entry.update({k: v for k, v in fields.items() if v is not None}, updated=time.time())
    paths.atomic_write_json(mains_path(), data)



# --- starting a CLI ------------------------------------------------------------------------


def open_pane(rec: dict, env: dict, focus: bool) -> str:
    """A tab in the project's workspace, or a new workspace named after the project."""
    label = rec["id"] if rec["tier"] == "main" else f"↳ {short_name(rec['id'])}"
    same = next((r for r in registry() if r["project"] == rec["project"] and r["workspace"]), None)
    if same:
        try:
            return herdr.tab_create(same["workspace"], rec["cwd"], label, env, focus=focus)[1]
        except herdr.HerdrError:
            pass
    return herdr.workspace_create(rec["cwd"], os.path.basename(rec["project"]) or rec["project"], env, focus=focus)[1]


def launch(rec: dict, base_args: list[str], identity: str | None, focus: bool = False) -> None:
    """Start the CLI in a new pane and make sure herdr registers it as rec['herdr'].

    herdr cannot see some CLIs behind a startup dialog (Kimi's folder trust), and
    its start then times out unregistered: huddle answers the dialog in the pane and
    starts the CLI once more in a fresh one; the answer is remembered.
    """
    adapter = adapters.get(rec["kind"])
    env = {"HUDDLE_ID": rec["id"], "HUDDLE_RUNTIME": paths.RUNTIME, "HUDDLE_SESSION": paths.SESSION}
    args = adapter.launch_args(base_args, identity if adapter.instructions_flag else None)
    rec["mode"] = adapter.wanted_mode(args)
    rec["cli_log"] = adapter.startup_log_path(rec["id"]) if rec["mode"] else None
    if rec["cli_log"]:
        os.makedirs(os.path.dirname(rec["cli_log"]), exist_ok=True)
        args = args + adapter.startup_log_args(rec["cli_log"])
    for attempt in range(2):
        rec["pane"] = open_pane(rec, env, focus)
        rec["started"] = time.time()
        publish(rec)
        start_or_exit(rec, adapter, args)
        if herdr.agent_get(rec["herdr"]) is not None:
            break
        if shell_in_front(rec["pane"]):
            screen = herdr.excerpt(herdr.visible(rec["pane"]), 8)
            herdr.pane_close(rec["pane"])
            raise RuntimeError(f"{rec['kind']} exited at startup:\n{screen}")
        if attempt == 1:
            raise RuntimeError(f"herdr did not register {rec['kind']}:\n{herdr.excerpt(herdr.visible(rec['pane']))}")
        answer_gates(rec, adapter)
        herdr.pane_close(rec["pane"])
        time.sleep(1.0)
    if focus:
        herdr.focus_agent(rec["herdr"])


def shell_in_front(pane: str) -> bool:
    try:
        fg = herdr.foreground(pane)
    except herdr.HerdrError:
        return True
    return not fg or fg[0] in herdr.SHELLS


def start_or_exit(rec: dict, adapter: adapters.Adapter, args: list[str]) -> None:
    """herdr agent start, but stop waiting as soon as the CLI has exited.

    herdr waits its whole timeout for a CLI that died at once (a session it could
    not reopen, a bad flag); the pane's foreground shows it sooner.
    """
    failure: list[BaseException] = []

    def run() -> None:
        try:
            herdr.agent_start(rec["herdr"], adapter.herdr_kind, rec["pane"], args)
        except BaseException as exc:  # reported below
            failure.append(exc)

    thread = threading.Thread(target=run, daemon=True)
    thread.start()
    begun = time.monotonic()
    while thread.is_alive():
        thread.join(1.0)
        if thread.is_alive() and time.monotonic() - begun > 5 and shell_in_front(rec["pane"]):
            return
    if failure and not (isinstance(failure[0], herdr.HerdrError) and "timed out" in str(failure[0]).lower()):
        raise failure[0]


def answer_gates(rec: dict, adapter: adapters.Adapter, quiet: float = 3.0, timeout: float = 30.0) -> None:
    """Answer startup dialogs through the pane until none has shown for `quiet` seconds."""
    deadline = time.monotonic() + timeout
    calm = time.monotonic()
    while time.monotonic() < deadline and time.monotonic() - calm < quiet:
        gate = adapter.startup_gate(herdr.visible(rec["pane"]), True)
        if gate:
            for keys in gate[1]:
                herdr.pane_send_keys(rec["pane"], *keys)
                time.sleep(0.6)
            calm = time.monotonic()
        time.sleep(1.0)


def settle(rec: dict, trusted: bool, timeout: float) -> None:
    """Answer the startup dialogs huddle may answer and wait until the CLI sits idle.

    A dialog only the user may answer (a sign-in, Codex asking to trust hooks)
    keeps herdr's state at blocked; that is reported instead of waited out.
    """
    adapter = adapters.get(rec["kind"])
    deadline = time.monotonic() + timeout
    idle_since = blocked_since = mode_since = None
    answered: dict[str, int] = {}
    presses = 0
    while time.monotonic() < deadline:
        state = herdr.agent_get(rec["herdr"])
        screen = herdr.visible(rec["pane"])
        if state is None and time.time() - rec["started"] > 20 and shell_in_front(rec["pane"]):
            raise RuntimeError(f"the CLI exited during startup:\n{herdr.excerpt(screen)}")
        stop = adapter.blocker(screen)
        if stop:
            raise RuntimeError(f"{stop}:\n{herdr.excerpt(screen)}")
        gate = adapter.startup_gate(screen, trusted)
        if gate:
            answered[gate[0]] = answered.get(gate[0], 0) + 1
            if answered[gate[0]] > 3:
                raise RuntimeError(f"the {gate[0]} dialog did not clear:\n{herdr.excerpt(screen)}")
            for keys in gate[1]:
                herdr.pane_send_keys(rec["pane"], *keys)
                time.sleep(0.6)
            idle_since = None
            time.sleep(2.5)
            continue
        status = (state or {}).get("agent_status")
        blocked_since = (blocked_since or time.monotonic()) if status == "blocked" else None
        if blocked_since and time.monotonic() - blocked_since > 10:
            raise RuntimeError(f"it waits at a dialog only your user can answer:\n{herdr.excerpt(screen)}")
        if status not in ("idle", "done"):
            idle_since = None
            time.sleep(0.8)
            continue
        idle_since = idle_since or time.monotonic()
        if time.monotonic() - idle_since < 2.0:
            time.sleep(0.8)
            continue
        if rec.get("mode") and presses <= 4:
            # agy may drop its --mode flag at startup (see adapters.Agy); switch it here.
            mode_since = mode_since or time.monotonic()
            step = adapter.mode_step(screen, rec["mode"])
            if time.monotonic() - mode_since < 30 and (step is None or not adapter.startup_done(rec.get("cli_log"))):
                time.sleep(0.8)
                continue
            if step:
                presses += 1
                if presses <= 4:
                    herdr.pane_send_keys(rec["pane"], *step)
                    idle_since = None
                    time.sleep(1.5)
                    continue
        return
    raise RuntimeError(f"did not reach an idle prompt:\n{herdr.excerpt(herdr.visible(rec['pane']))}")
