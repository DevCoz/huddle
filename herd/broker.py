"""The herd broker: one long-lived process inside the herd herdr session.

It owns every change to herdr: it starts agents, delivers messages when the
recipient is idle with an empty input box, watches each subagent turn until it
ends, and returns the answer to the waiting caller or pushes it to the parent.
Callers talk to it through request files in RUNTIME/req, which every sandbox
herd drives may write.
"""

from __future__ import annotations

import fcntl
import json
import os
import re
import sys
import threading
import time
import traceback

from . import adapters, config, herdr, paths, resources, skills

NAME = re.compile(r"^[a-z][a-z0-9-]{0,23}$")        # a subagent's name, local to its parent
MAIN_NAME = re.compile(r"^[a-z][a-z0-9-]{0,39}$")   # a main agent's id: <workspace>-<identity>
TERMINAL = {"done", "interrupted", "error", "exited"}
INLINE_LIMIT = 6000
SETTLE_SECONDS = 15.0
CONFIRM_SECONDS = 8.0
ORPHAN_IDLE_SECONDS = 600.0


class Refused(Exception):
    """A request the caller may not make, or that cannot be served as asked."""


def log(message: str) -> None:
    line = f"{time.strftime('%H:%M:%S')} {message}"
    print(line, flush=True)
    try:
        with open(paths.rt("broker.log"), "a", encoding="utf-8") as handle:
            handle.write(line + "\n")
    except OSError:
        pass


def alive(pid) -> bool:
    try:
        os.kill(int(pid), 0)
    except (OSError, ValueError, TypeError):
        return False
    return True


def slug(text: str) -> str:
    out = re.sub(r"[^a-z0-9-]+", "-", text.lower()).strip("-")
    out = re.sub(r"-{2,}", "-", out)
    return out if out and out[0].isalpha() else f"w-{out}".rstrip("-")


def workspace_slug(cwd: str) -> str:
    """The project's name: its git repository root, else the directory."""
    import subprocess
    root = cwd
    try:
        found = subprocess.run(["git", "-C", cwd, "rev-parse", "--show-toplevel"], capture_output=True, text=True,
                               timeout=5)
        if found.returncode == 0 and found.stdout.strip():
            root = found.stdout.strip()
    except (OSError, subprocess.TimeoutExpired):
        pass
    return slug(os.path.basename(root.rstrip("/")) or "root")[:28].rstrip("-")


def herdr_name(prefix: str, agent_id: str) -> str:
    """A readable herdr agent name (herdr allows [a-z][a-z0-9_-]{0,31})."""
    import hashlib
    base = f"{prefix}-{slug(agent_id.replace('/', '-'))}"
    if len(base) <= 32:
        return base
    return f"{base[:23].rstrip('-')}-{hashlib.sha1(agent_id.encode()).hexdigest()[:8]}"


def dur(seconds: float) -> str:
    seconds = int(max(0, seconds))
    if seconds < 60:
        return f"{seconds}s"
    if seconds < 3600:
        return f"{seconds // 60}m{seconds % 60:02d}s"
    return f"{seconds // 3600}h{(seconds % 3600) // 60:02d}m"


class Broker:
    def __init__(self) -> None:
        self.cfg = config.load()
        self.lock = threading.RLock()
        self.agents: dict[str, dict] = {}
        self.queue: list[dict] = []
        self.messages: dict[str, dict] = {}
        self.events: dict[str, list[dict]] = {}
        self.offsets: dict[str, int] = {}
        self.herdr: dict[str, dict] = {}
        self.screens: dict[str, str] = {}
        self.ansi_screens: dict[str, str] = {}
        self.workspaces: dict[str, str] = {}
        self.rate: dict[tuple, list[float]] = {}
        self.notified: dict[tuple, float] = {}
        self.machine: dict = {}
        self.usage: dict[str, dict] = {}          # agent id -> cpu/rss/work, refreshed every few seconds
        self.cpu_history: dict[str, list[float]] = {}
        self.token_state: dict[str, dict] = {}    # agent id -> incremental log-reading state
        self.build_sizes: dict[str, dict] = {}    # project -> {folder: bytes}
        self.quota: dict[str, dict] = {}          # CLI kind -> {"since", "until", "agent", "text"}
        self.slots: list[dict] = []               # granted and waiting heavy-work slots
        self.outside: list[dict] = []             # busy processes outside herd
        self.listeners: dict[str, list[int]] = {} # agent id -> ports its processes listen on
        self.ports: list[dict] = paths.read_json(paths.rt("ports.json"), []) or []
        self.owned_dirs: dict[str, dict] = {}     # main id -> {target dir: last seen}
        self.dir_sizes: dict[str, int] = {}       # target dir -> bytes
        self.extra: dict = {}                     # idle seconds, TIME_WAIT
        self.warned: dict[tuple, float] = {}
        self.screen_marks: dict[str, tuple] = {}  # agent id -> (digest, since)
        self.herd_pids: dict[int, str] = {}       # pid -> HERD_ID, from process environments
        self.leftovers: list[dict] = []           # processes whose agent is gone
        self.stopping = False
        self.load()

    # --- persistence -------------------------------------------------------------

    def load(self) -> None:
        paths.ensure_runtime()
        for name in os.listdir(paths.rt("agents")):
            if name.endswith(".json"):
                record = paths.read_json(paths.rt("agents", name))
                if record and record.get("status") != "exited":
                    self.agents[record["id"]] = record
        durable = os.path.join(paths.CONFIG_DIR, "agents")
        for name in sorted(os.listdir(durable)) if os.path.isdir(durable) else []:
            record = paths.read_json(os.path.join(durable, name)) if name.endswith(".json") else None
            if record and record.get("status") != "exited" and record["id"] not in self.agents:
                self.agents[record["id"]] = record  # the runtime copy went with /tmp (a machine restart)
        self.queue = paths.read_json(paths.rt("queue.json"), []) or []
        state = paths.read_json(paths.rt("state.json"), {}) or {}
        self.workspaces = state.get("workspaces", {})
        for name in os.listdir(paths.rt("mail")):
            if name.endswith(".json"):
                message = paths.read_json(paths.rt("mail", name))
                if message:
                    self.messages[message["id"]] = message
        for agent_id in self.agents:
            self.events[agent_id] = []
            self.offsets[agent_id] = 0

    def durable_path(self, agent_id: str) -> str:
        return os.path.join(paths.CONFIG_DIR, "agents", f"{paths.key(agent_id)}.json")

    def save_agent(self, record: dict) -> None:
        paths.atomic_write_json(paths.rt("agents", f"{paths.key(record['id'])}.json"), record)
        # A copy outside /tmp, so herd can reopen its agents after the machine restarts.
        if record.get("status") == "exited":
            try:
                os.remove(self.durable_path(record["id"]))
            except OSError:
                pass
        else:
            paths.atomic_write_json(self.durable_path(record["id"]), record)

    def save_queue(self) -> None:
        paths.atomic_write_json(paths.rt("queue.json"), self.queue)

    def save_state(self) -> None:
        paths.atomic_write_json(paths.rt("state.json"), {"workspaces": self.workspaces})

    def save_message(self, message: dict) -> None:
        paths.atomic_write_json(paths.rt("mail", f"{message['id']}.json"), message)

    def publish_turn(self, record: dict) -> None:
        paths.atomic_write_json(paths.rt("turns", f"{paths.key(record['id'])}.json"), record.get("turn") or {})

    # --- main loop -----------------------------------------------------------------

    def resume_startups(self) -> None:
        """Pick up agents a previous broker left mid-startup."""
        for record in list(self.agents.values()):
            if record["status"] != "starting" or not record.get("pane"):
                continue
            if not self.is_live(record):
                record["status"] = "exited"
                self.save_agent(record)
                log(f"{record['id']}: its pane is gone; marked exited")
                continue
            if record["tier"] == "main":
                threading.Thread(target=self.settle_main, args=(record,), daemon=True).start()
            elif record.get("pending_prompt") is not None:
                profile = self.cfg.profiles.get(record.get("profile") or "")
                if profile is None:
                    continue
                log(f"resuming startup of {record['id']}")
                threading.Thread(target=self.start_sub, args=(record, profile, record["pending_prompt"], True),
                                 daemon=True).start()

    # --- after herdr restarts -------------------------------------------------------------

    def recover(self) -> None:
        """herdr's server restarted, or the machine did: reopen the agents herd still had.

        Their panes came back as plain shells (or not at all) and their CLIs are
        gone. Each starts again with the arguments, identity and environment herd
        gave it, in the conversation it had; only a turn that was running is lost.
        An agent whose server epoch is unchanged exited on its own and stays gone.
        """
        epoch = herdr.server_epoch()
        # A different epoch means the CLI herd started is dead, even when herdr
        # shows an agent there: herdr's own Kimi integration resumes Kimi panes,
        # bare, without herd's arguments or HERD_ID. herd replaces those too.
        lost = [r for r in self.agents.values()
                if r["status"] != "exited" and not r.get("stub") and r.get("epoch") and r["epoch"] != epoch]
        if not lost:
            return
        for record in lost:
            record["status"] = "reopening"
            if record["tier"] == "main":
                # The user's next `herd <cli>` here opens it instead of a new one.
                record["unclaimed"], record["reopened_at"] = True, time.time()
            self.save_agent(record)
        log(f"herdr restarted: reopening {len(lost)} agent(s): " + ", ".join(r["id"] for r in lost))
        threading.Thread(target=self.reopen_all, args=(lost,), daemon=True).start()

    def reopen_all(self, records: list[dict]) -> None:
        from concurrent.futures import ThreadPoolExecutor
        done = []
        # Main agents first: a subagent's parent must be there to hear from it.
        for tier in ("main", "sub"):
            group = [r for r in records if r["tier"] == tier]
            with ThreadPoolExecutor(max_workers=3) as pool:
                done += [r for r, ok in zip(group, pool.map(self.reopen_safely, group)) if ok]
        if done:
            names = ", ".join(r["id"] for r in done)
            self.notify_user(done[0], "reopened", title=f"herd reopened {len(done)} agent(s)",
                             body=f"herdr restarted; herd reopened {names} in their conversations.")

    def reopen_safely(self, record: dict) -> bool:
        try:
            return self.reopen(record)
        except Exception:
            log(f"reopen {record['id']} failed:\n" + traceback.format_exc())
            with self.lock:
                record["status"] = "exited"
                record["gone_at"] = time.time()
                self.save_agent(record)
            return False

    def own_panes(self) -> set:
        note = paths.read_json(paths.rt("broker-pane.json"), {}) or {}
        return {os.environ.get("HERDR_PANE_ID"), note.get("pane")} - {None}

    def close_restored_pane(self, record: dict) -> None:
        """herdr restores a pane as a shell in its old place; the reopened CLI gets a fresh one."""
        pane = record.get("pane")
        if not pane or pane in self.own_panes():
            return
        try:
            info = next((p for p in herdr.panes() if p.get("pane_id") == pane), None)
        except herdr.HerdrError:
            return
        if info and os.path.realpath(info.get("cwd") or "") == os.path.realpath(record["cwd"]):
            herdr.pane_close(pane)

    def reopen(self, record: dict) -> bool:
        kind, tier = record["kind"], record["tier"]
        adapter = adapters.get(kind)
        self.cfg = config.load()
        if tier == "sub":
            parent = self.agents.get(record.get("parent") or "")
            if parent is None or parent["status"] == "exited":
                with self.lock:
                    record["status"] = "exited"
                    record["gone_at"] = time.time()
                    self.save_agent(record)
                log(f"{record['id']}: not reopened; its parent is gone")
                return False
            profile = self.cfg.profiles.get(record.get("profile") or "")
            base = list(record.get("launch_args") or (profile.args if profile else []))
            after = profile.after_start if profile else []
            identity, label = self.sub_identity(record), f"↳ {record['name']}"
        else:
            main = self.cfg.mains[kind]
            base = list(record.get("launch_args") or main.args)
            after = main.after_start
            identity, label = self.main_identity(record), record["id"]
        resume_id = record.get("resume_id")
        if tier == "main" and not resume_id:
            saved = self.mains_registry().get(record["id"]) or {}
            resume_id = saved.get("session_id") if saved.get("kind") == kind else None
        turn = record.get("turn") or {}
        running = bool(turn) and turn.get("status") not in TERMINAL
        self.close_restored_pane(record)
        with self.lock:
            # What was typed into the old CLI is gone with it; what was never sent still goes.
            self.queue = [d for d in self.queue if d["to"] != record["id"] or not d.get("sent")]
            self.save_queue()
            record["status"], record["trusted_dir"] = "starting", True
            self.save_agent(record)
        resumed = resume_id
        try:
            self.launch(record, (adapter.resume_args(resume_id) if resume_id else []) + base, identity,
                        label=label, focus=False)
            if resumed and not self.still_running(record):
                log(f"{record['id']}: could not reopen conversation {resumed}; starting it fresh")
                herdr.pane_close(record["pane"])
                resumed = None
                self.launch(record, base, identity, label=label, focus=False)
            self.settle(record, adapter, timeout=600.0 if tier == "main" else 1800.0, report=tier == "sub")
        except Exception as exc:
            log(f"reopen {record['id']} failed: {exc}")
            with self.lock:
                if running:
                    self.end_turn(record, "exited", turn.get("interim"),
                                  f"herdr restarted during this turn and herd could not reopen it: {exc}")
                elif tier == "sub":
                    self.notify_parent(record, f"[herd] herdr restarted and herd could not reopen subagent "
                                               f"{record['name']}: {exc}")
                record["status"], record["gone_at"] = "exited", time.time()
                self.save_agent(record)
            if record.get("pane"):
                herdr.pane_close(record["pane"])
            return False
        where = "in its conversation" if resumed else \
            "fresh: its conversation could not be reopened, so it remembers nothing from before"
        with self.lock:
            record["status"] = "ready"
            self.save_agent(record)
            for command in after:
                self.enqueue(record["id"], command, "command")
            if tier == "sub" and record.get("pending_prompt") is not None and running:
                # It had not got its first prompt yet: send it now, as that same turn.
                self.enqueue(record["id"], adapter.first_message(identity, record.pop("pending_prompt")), "prompt",
                             turn=turn["n"])
                self.save_agent(record)
            elif running and not any(d["to"] == record["id"] and d["type"] == "prompt" for d in self.queue):
                self.end_turn(record, "interrupted", turn.get("interim"),
                              f"herdr restarted during this turn; herd reopened {record['name']} {where}. "
                              f"Continue it with herd send {record['name']}.")
            elif tier == "sub" and not resumed:
                self.notify_parent(record, f"[herd] herdr restarted; herd reopened subagent {record['name']} {where}.")
        log(f"reopened {record['id']} ({kind}) " + (f"in conversation {resumed}" if resumed else "fresh"))
        return True

    def run(self) -> None:
        lock_handle = open(paths.rt("broker.lock"), "w")
        try:
            fcntl.flock(lock_handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except OSError:
            print("another herd broker is running", file=sys.stderr)
            sys.exit(1)
        log(f"broker started pid={os.getpid()} session={paths.SESSION} config={self.cfg.source}")
        self.recover()
        self.resume_startups()
        last_poll = last_gc = last_beat = last_metrics = last_tokens = last_sizes = last_skills = 0.0
        while not self.stopping:
            try:
                now = time.monotonic()
                if now - last_beat >= 1.0:
                    paths.atomic_write_json(paths.rt("broker.json"), {"pid": os.getpid(), "ts": time.time()})
                    last_beat = now
                self.process_requests()
                if now - last_poll >= 1.0:
                    self.poll_herdr()
                    last_poll = now
                with self.lock:
                    self.screens = {}
                    self.ansi_screens = {}
                    self.read_events()
                    self.check_turns()
                    self.process_queue()
                if now - last_gc >= 15.0:
                    with self.lock:
                        self.gc()
                    last_gc = now
                if now - last_metrics >= 5.0:
                    self.collect_metrics(tokens=now - last_tokens >= 30.0)
                    if now - last_tokens >= 30.0:
                        last_tokens = now
                    last_metrics = now
                if now - last_skills >= 120.0:
                    self.sync_skills()
                    last_skills = now
                if now - last_sizes >= 600.0:
                    threading.Thread(target=self.collect_build_sizes, daemon=True).start()
                    last_sizes = now
            except Exception:  # keep serving; one bad tick must not end the broker
                log("tick failed:\n" + traceback.format_exc())
                time.sleep(1.0)
            time.sleep(0.25)

    def screen(self, record: dict) -> str:
        pane = record.get("pane")
        if not pane:
            return ""
        if pane not in self.screens:
            try:
                self.screens[pane] = herdr.visible(pane)
            except herdr.HerdrError:
                self.screens[pane] = ""
        return self.screens[pane]

    def input_empty(self, record: dict) -> bool | None:
        adapter = adapters.get(record["kind"])
        ansi = None
        if adapter.wants_ansi and record.get("pane"):
            pane = record["pane"]
            if pane not in self.ansi_screens:
                try:
                    self.ansi_screens[pane] = herdr.visible(pane, ansi=True)
                except herdr.HerdrError:
                    self.ansi_screens[pane] = ""
            ansi = self.ansi_screens[pane] or None
        return adapter.input_empty(self.screen(record), ansi)

    # --- resources ----------------------------------------------------------------------

    def shell_pid(self, record: dict) -> int | None:
        if record.get("shell_pid") or not record.get("pane"):
            return record.get("shell_pid")
        try:
            info = herdr.call(["pane", "process-info", "--pane", record["pane"]])["process_info"]
            record["shell_pid"] = info.get("shell_pid")
        except (herdr.HerdrError, KeyError):
            return None
        return record["shell_pid"]

    def token_source(self, record: dict) -> str | None:
        session = record.get("session") or {}
        if record["kind"] == "kimi":
            if not record.get("kimi_wire"):
                state = self.hstate(record) or {}
                wire = adapters.kimi_wire_path(((state.get("agent_session") or {}).get("value")))
                if wire:
                    record["kimi_wire"] = wire
            return record.get("kimi_wire")
        return session.get("transcript") or record.get("agy_transcript")

    def collect_metrics(self, tokens: bool) -> None:
        machine = resources.machine()
        snap = resources.snapshot()
        kids = resources.children_map(snap)
        with self.lock:
            self.machine = machine
            live = [r for r in self.agents.values() if r["status"] != "exited" and not r.get("stub")]
        owner_of: dict[int, str] = {}
        if tokens or not self.herd_pids:
            self.herd_pids = resources.herd_processes(paths.SESSION)
        for pid_, agent_id in self.herd_pids.items():
            if pid_ in snap:
                owner_of[pid_] = agent_id  # detached servers keep their agent's HERD_ID
                for child in resources.descendants(snap, kids, pid_):
                    owner_of.setdefault(child, agent_id)
        for record in live:
            root = self.shell_pid(record)
            if root:
                for child in resources.descendants(snap, kids, root):
                    owner_of[child] = record["id"]
        live_ids = {r["id"] for r in live} | {"selftest"}
        self.handle_leftovers(snap, owner_of, live_ids)
        self.track_target_dirs(snap, owner_of)
        roots = [r.get("shell_pid") for r in live]
        outside = resources.outside(snap, kids, roots)
        if tokens:  # every 30 s: the slower probes
            ports_by_pid = resources.listening_ports()
            listeners: dict[str, list[int]] = {}
            for pid_, ports in ports_by_pid.items():
                if pid_ in owner_of:
                    listeners.setdefault(owner_of[pid_], []).extend(ports)
            extra = {"idle": resources.user_idle_seconds(), "time_wait": resources.time_wait()}
            with self.lock:
                self.listeners = {k: sorted(set(v)) for k, v in listeners.items()}
                self.extra = extra
        with self.lock:
            self.outside = outside
        mine: dict[str, list[int]] = {}
        for pid_, agent_id in owner_of.items():
            mine.setdefault(agent_id, []).append(pid_)
        for record in live:
            use = resources.usage_of(snap, mine.get(record["id"], []))
            history = self.cpu_history.setdefault(record["id"], [])
            history.append(use["cpu"])
            del history[:-6]
            if tokens:
                use["tokens"] = resources.tokens(record["kind"], self.token_state.setdefault(record["id"], {}),
                                                 self.token_source(record))
            else:
                use["tokens"] = (self.usage.get(record["id"]) or {}).get("tokens")
            with self.lock:
                self.usage[record["id"]] = use
        with self.lock:
            self.expire_slots()
            self.grant_slots()
            paths.atomic_write_json(paths.rt("top.json"), self.top_snapshot(None))

    def handle_leftovers(self, snap: dict, owner_of: dict[int, str], live_ids: set) -> None:
        """Processes that outlived their agent: a subagent's are ended, a main agent's are reported."""
        leftovers = []
        doomed = []
        with self.lock:
            records = {a["id"]: a for a in self.agents.values()}
        for pid, agent_id in owner_of.items():
            if agent_id in live_ids or pid not in snap:
                continue
            record = records.get(agent_id) or {}
            gone_for = time.time() - (record.get("gone_at") or record.get("created") or 0)
            entry = {"pid": pid, "name": snap[pid][3], "agent": agent_id, "cpu": snap[pid][2], "rss": snap[pid][1]}
            if "/" in agent_id and gone_for > 60:
                doomed.append(entry)
            else:
                leftovers.append(entry)
        if doomed:
            log("ending processes left by closed subagents: " + ", ".join(
                f"{d['name']}({d['pid']}) of {d['agent']}" for d in doomed[:8]))
            threading.Thread(target=resources.kill_pids, args=([d["pid"] for d in doomed],), daemon=True).start()
        with self.lock:
            fresh = [x for x in leftovers if ("leftover", x["agent"]) not in self.warned]
            self.leftovers = leftovers
            for agent_id in {x["agent"] for x in fresh if "/" not in x["agent"]}:
                self.warned[("leftover", agent_id)] = time.time()
                names = ", ".join(f"{x['name']} ({x['pid']})" for x in fresh if x["agent"] == agent_id)
                log(f"processes left by {agent_id}: {names}")
                self.notify_user({"id": agent_id, "pane": None}, "leftover",
                                 body=f"{agent_id} exited but left these running: {names}. herd top lists them.")

    def collect_build_sizes(self) -> None:
        with self.lock:
            projects = {r.get("project") or r["cwd"] for r in self.agents.values()
                        if r["status"] != "exited" and r["tier"] == "main" and not r.get("stub")}
            dirs = {d for owned in self.owned_dirs.values() for d in owned}
        for project in projects:
            sizes = resources.build_dirs(project)
            with self.lock:
                self.build_sizes[project] = sizes
        for folder in dirs:
            if not os.path.isdir(folder):
                with self.lock:
                    self.dir_sizes.pop(folder, None)
                continue
            size = resources.build_dirs(os.path.dirname(folder)).get(os.path.basename(folder)) \
                if os.path.basename(folder) in resources.BUILD_DIRS else self.du(folder)
            with self.lock:
                self.dir_sizes[folder] = size or 0
        with self.lock:
            self.disk_notices()

    @staticmethod
    def du(folder: str) -> int:
        import subprocess
        try:
            out = subprocess.run(["du", "-sk", folder], capture_output=True, text=True, timeout=300).stdout
            return int(out.split()[0]) * 1024
        except (OSError, subprocess.TimeoutExpired, ValueError, IndexError):
            return 0

    def main_of(self, agent_id: str) -> str:
        return agent_id.split("/", 1)[0]

    def track_target_dirs(self, snap: dict, owner_of: dict[int, str]) -> None:
        """Which cargo target dirs each workspace builds into, and two worktrees sharing one."""
        rustc = [pid for pid, row in snap.items() if row[3] == "rustc" and pid in owner_of]
        if not rustc:
            return
        users: dict[str, set] = {}
        for pid, folder in resources.rust_target_dirs(rustc).items():
            agent_id = owner_of[pid]
            with self.lock:
                self.owned_dirs.setdefault(self.main_of(agent_id), {})[folder] = time.time()
            users.setdefault(folder, set()).add(agent_id)
        with self.lock:
            for folder, agents in users.items():
                cwds = {(self.agents.get(a) or {}).get("cwd") for a in agents}
                if len(agents) < 2 or len(cwds) < 2:
                    continue
                key = ("shared-target", folder, tuple(sorted(agents)))
                if time.time() - self.warned.get(key, 0) < 3600:
                    continue
                self.warned[key] = time.time()
                names = ", ".join(sorted(agents))
                for agent_id in agents:
                    record = self.agents.get(agent_id)
                    target = record if record and record["tier"] == "main" else self.agents.get(
                        (record or {}).get("parent") or "")
                    if target and not target.get("stub"):
                        self.enqueue(target["id"], (
                            f"[herd] {names} are compiling into the same cargo target dir {folder} from different "
                            "worktrees at the same time. Their build output can overwrite each other's, so a test may "
                            "run the other tree's code. Give each concurrent worktree its own CARGO_TARGET_DIR, or "
                            "build one after the other."), "notice")
                log(f"shared target dir {folder}: {names}")

    def disk_notices(self) -> None:
        """Disk is getting low: tell each workspace what build output it holds. Only owners clean."""
        m = self.machine or {}
        if not m or m["disk_free"] >= self.cfg.limits["disk_warn_gb"] * 1024 ** 3:
            return
        for main_id in {r["id"] for r in self.mains()}:
            record = self.agents[main_id]
            if record.get("stub"):
                continue
            holdings = {d: self.dir_sizes.get(d, 0) for d in self.owned_dirs.get(main_id, {})}
            project = record.get("project") or record["cwd"]
            for name, size in (self.build_sizes.get(project) or {}).items():
                holdings[os.path.join(project, name)] = size
            total = sum(holdings.values())
            key = ("disk", main_id)
            if total < 5 * 1024 ** 3 or time.time() - self.warned.get(key, 0) < 6 * 3600:
                continue
            self.warned[key] = time.time()
            listing = "\n".join(f"  {resources.human(size):>8}  {folder}"
                                 for folder, size in sorted(holdings.items(), key=lambda x: -x[1]) if size)
            self.enqueue(main_id, (
                f"[herd] disk is getting low: {resources.human(m['disk_free'])} free. Build output that belongs to "
                f"your workspace ({resources.human(total)}):\n{listing}\nRemove what you no longer need, such as "
                "finished worktrees' targets or incremental/ dirs. Only your own: other workspaces get the same "
                "notice for theirs. Deleting an APFS clone frees less than du shows."), "notice")
            log(f"disk notice to {main_id}: {resources.human(total)} of build output")

    def heavy_cpu(self, agent_id: str) -> float:
        """Sustained CPU over the last ~30 s (a short spike is not a build)."""
        history = self.cpu_history.get(agent_id) or []
        return min(history[-3:]) if len(history) >= 3 else 0.0

    def gate(self) -> str | None:
        """Why new heavy work must wait now, or None."""
        m = self.machine or {}
        limits = self.cfg.limits
        if m and m["disk_free"] < limits["min_free_disk_gb"] * 1024 ** 3:
            return (f"only {resources.human(m['disk_free'])} of disk is free "
                    f"(herd keeps {limits['min_free_disk_gb']}GB free)")
        if m and m.get("pressure") == "critical":
            return "memory pressure is critical"
        return None

    def note_quota(self, record: dict, kind: str, screen: str) -> None:
        """One agent hit its CLI's account limit; every agent on that CLI shares it."""
        if kind not in ("usage-limit", "quota", "capacity"):
            return
        hold = self.cfg.limits["capacity_hold_min"] * 60 if kind == "capacity" else 1800
        found = re.search(r"(?:try again|resets?|reset)\s+(?:at|in|on)?\s*([^\n.]{3,40})", screen, re.I)
        self.quota[record["kind"]] = {"since": time.time(), "until": time.time() + hold, "agent": record["id"],
                                      "text": found.group(0).strip() if found else
                                      ("the model is at capacity" if kind == "capacity" else kind)}
        log(f"quota: {record['kind']} limited ({self.quota[record['kind']]['text']}), seen by {record['id']}")

    def quota_block(self, kind: str) -> str | None:
        hold = self.quota.get(kind)
        if not hold:
            return None
        if time.time() > hold["until"]:
            self.quota.pop(kind, None)
            return None
        return (f"{kind} hit its account limit {int((time.time() - hold['since']) / 60)} min ago "
                f"(seen by {hold['agent']}: {hold['text']}); every {kind} agent shares it")

    # --- heavy-work slots ---------------------------------------------------------------------

    def slot_capacity(self) -> dict[str, int]:
        return dict(self.cfg.slots)

    def save_slots(self) -> None:
        paths.atomic_write_json(paths.rt("slots.json"), self.slots)

    def unleased(self, pool: str) -> list[str]:
        """Agents doing sustained heavy work without a slot (counted against "build")."""
        if pool != "build":
            return []
        holders = {s["agent"] for s in self.slots if s.get("granted")}
        threshold = self.cfg.limits["unleased_cpu"]
        return [aid for aid in self.usage if aid not in holders and self.heavy_cpu(aid) >= threshold]

    def quiet_wanted(self) -> bool:
        return any(s["pool"] == "quiet" for s in self.slots)

    def grant_slots(self) -> None:
        if self.gate():
            return
        changed = False
        load = (self.machine or {}).get("load", [0])[0]
        for pool, capacity in self.slot_capacity().items():
            if pool == "build" and self.quiet_wanted():
                continue  # let the machine calm down for the timing-sensitive run
            if pool == "quiet" and load > self.cfg.limits["quiet_load"]:
                continue
            used = sum(s["weight"] for s in self.slots if s["pool"] == pool and s.get("granted"))
            used += len(self.unleased(pool))
            for slot in [s for s in self.slots if s["pool"] == pool and not s.get("granted")]:
                if used and used + slot["weight"] > capacity:
                    break  # first come, first served: later requests wait behind this one
                slot["granted"] = time.time()
                used += slot["weight"]
                changed = True
                log(f"slot {pool} granted to {slot['agent']} ({slot['label']})")
        if changed:
            self.save_slots()

    def release_slots(self, agent_id: str, why: str, pool: str | None = None) -> int:
        before = len(self.slots)
        kept = []
        for slot in self.slots:
            if slot["agent"] == agent_id and (pool is None or slot["pool"] == pool):
                if slot.get("granted"):
                    log(f"slot {slot['pool']} released by {agent_id} ({why})")
                continue
            kept.append(slot)
        self.slots = kept
        if len(kept) != before:
            self.save_slots()
        return before - len(kept)

    def expire_slots(self) -> None:
        now = time.time()
        ttl = self.cfg.limits["slot_ttl_min"] * 60
        for slot in list(self.slots):
            record = self.agents.get(slot["agent"])
            if record is None or record["status"] == "exited":
                self.release_slots(slot["agent"], "the agent is gone")
            elif not slot.get("granted"):
                if slot.get("waiter_pid") and not alive(slot["waiter_pid"]):
                    self.slots.remove(slot)
                    self.save_slots()
            elif now - slot["granted"] > ttl:
                self.release_slots(slot["agent"], f"held longer than {self.cfg.limits['slot_ttl_min']} min",
                                   slot["pool"])
            elif now - slot["granted"] > 120:
                history = self.cpu_history.get(slot["agent"]) or []
                state = (self.hstate(record) or {}).get("agent_status")
                if len(history) >= 6 and max(history) < 25 and state in ("idle", "done"):
                    self.release_slots(slot["agent"], "the agent went idle without releasing it", slot["pool"])

    def op_slot_acquire(self, caller, args):
        if caller["id"] is None:
            raise Refused("slots belong to agents; run herd slot from inside a herd agent")
        pool = args.get("pool") or "build"
        with self.lock:
            capacity = self.slot_capacity()
            if pool not in capacity:
                raise Refused(f"no slot pool {pool!r}; pools: {', '.join(capacity)} (agents.toml [slots])")
            mine = next((s for s in self.slots if s["agent"] == caller["id"] and s["pool"] == pool), None)
            if mine is None:
                weight = max(1, min(int(args.get("weight") or 1), capacity[pool]))
                mine = {"id": paths.new_id("s"), "pool": pool, "agent": caller["id"],
                        "label": (args.get("label") or "").strip()[:80], "weight": weight,
                        "requested": time.time(), "granted": None, "waiter_pid": args.get("waiter_pid")}
                self.slots.append(mine)
                self.grant_slots()
                self.save_slots()
            return self.slot_view(mine)

    def slot_view(self, slot: dict) -> dict:
        pool = slot["pool"]
        waiting = [s for s in self.slots if s["pool"] == pool and not s.get("granted")]
        capacity = self.slot_capacity()
        m = self.machine or {}
        hold = None
        if pool == "build" and self.quiet_wanted():
            hold = "a quiet slot (timing-sensitive run) is waiting or running; new builds wait for it"
        elif pool == "quiet" and m and m["load"][0] > self.cfg.limits["quiet_load"]:
            hold = f"load {m['load'][0]:.1f} is above {self.cfg.limits['quiet_load']}"
        return {
            "id": slot["id"], "pool": pool, "granted": bool(slot.get("granted")), "hold": hold,
            "jobs": max(2, (m.get("cores") or os.cpu_count() or 2) // max(1, capacity.get("build", 1)))
            if pool == "build" else None,
            "position": waiting.index(slot) + 1 if slot in waiting else 0,
            "holders": [{"agent": s["agent"], "label": s["label"], "since": s["granted"]}
                        for s in self.slots if s["pool"] == pool and s.get("granted")],
            "unleased": self.unleased(pool), "capacity": self.slot_capacity()[pool], "gate": self.gate(),
        }

    def op_slot_release(self, caller, args):
        if caller["id"] is None:
            raise Refused("slots belong to agents")
        with self.lock:
            count = self.release_slots(caller["id"], "released", args.get("pool"))
            self.grant_slots()
            return {"released": count}

    # --- port leases ------------------------------------------------------------------------------

    def save_ports(self) -> None:
        paths.atomic_write_json(paths.rt("ports.json"), self.ports)

    def release_ports(self, agent_id: str, port: int | None = None) -> int:
        before = len(self.ports)
        self.ports = [p for p in self.ports if not (p["agent"] == agent_id and (port is None or p["port"] == port))]
        if len(self.ports) != before:
            self.save_ports()
        return before - len(self.ports)

    def op_port_lease(self, caller, args):
        """A TCP port nobody listens on and no other agent leased: for test servers, stores, dev servers."""
        if caller["id"] is None:
            raise Refused("ports are leased by agents; run herd port from inside a herd agent")
        low, high = int(args.get("low") or 20000), int(args.get("high") or 29999)
        with self.lock:
            leased = {p["port"] for p in self.ports}
            candidates = ([int(args["prefer"])] if args.get("prefer") else []) + list(range(low, high + 1))
            for port in candidates:
                if port in leased or resources.port_in_use(port):
                    continue
                lease = {"port": port, "agent": caller["id"], "label": (args.get("label") or "")[:60],
                         "since": time.time()}
                self.ports.append(lease)
                self.save_ports()
                return lease
        raise Refused(f"no free port between {low} and {high}")

    def op_port_release(self, caller, args):
        with self.lock:
            return {"released": self.release_ports(caller["id"], int(args["port"]) if args.get("port") else None)}

    # --- herd top --------------------------------------------------------------------------------

    def top_snapshot(self, caller: dict | None) -> dict:
        """What the machine has and who uses it. Agents see other mains' totals, not their subagents."""
        def row(record):
            use = self.usage.get(record["id"]) or {}
            return {"id": record["id"], "tier": record["tier"], "kind": record["kind"], "parent": record.get("parent"),
                    "project": record.get("project") or record["cwd"], "state": (self.hstate(record) or {}).get(
                        "agent_status", record["status"]), "doing": record.get("doing", ""),
                    "cpu": use.get("cpu", 0.0), "rss": use.get("rss", 0), "work": use.get("work", []),
                    "tokens": use.get("tokens"), "heavy": self.heavy_cpu(record["id"])}

        live = [r for r in self.agents.values() if r["status"] != "exited" and not r.get("stub")]
        rows = [row(r) for r in live]
        viewer = (caller or {}).get("id")
        if viewer is not None:
            visible = []
            for r in rows:
                if r["tier"] == "main" or r.get("parent") == viewer or r["id"] == viewer:
                    visible.append(dict(r))
            for v in visible:  # fold other mains' subagents into their totals
                if v["tier"] == "main" and v["id"] != viewer:
                    for sub in (x for x in rows if x.get("parent") == v["id"]):
                        v["cpu"] += sub["cpu"]
                        v["rss"] += sub["rss"]
                        v.setdefault("subagents", 0)
                        v["subagents"] += 1
            rows = visible
        pools = {}
        for pool, capacity in self.slot_capacity().items():
            pools[pool] = {"capacity": capacity,
                           "holders": [{"agent": s["agent"], "label": s["label"], "weight": s["weight"],
                                        "since": s["granted"]} for s in self.slots if s["pool"] == pool and s.get("granted")],
                           "waiting": [{"agent": s["agent"], "label": s["label"]} for s in self.slots
                                       if s["pool"] == pool and not s.get("granted")],
                           "unleased": self.unleased(pool)}
        for r in rows:
            r["ports"] = self.listeners.get(r["id"], [])
        # Ports and build output are shared resources: everyone sees all of them.
        leases = list(self.ports)
        owned = {main_id: {d: self.dir_sizes.get(d) for d in dirs} for main_id, dirs in self.owned_dirs.items()}
        return {"machine": self.machine, "gate": self.gate(), "slots": pools,
                "outside": self.outside, "extra": self.extra, "ports": leases, "target_dirs": owned,
                "leftovers": self.leftovers,
                "quiet_hold": self.quiet_wanted(),
                "quota": {k: v for k, v in self.quota.items() if time.time() <= v["until"]},
                "agents": rows, "build_sizes": self.build_sizes, "ts": time.time()}

    def op_top(self, caller, args):
        with self.lock:
            return self.top_snapshot(caller)

    def poll_herdr(self) -> None:
        try:
            listing = herdr.agents()
        except herdr.HerdrError as exc:
            log(f"herdr agent list failed: {exc}")
            return
        with self.lock:
            self.herdr = {agent.get("name"): agent for agent in listing if agent.get("name")}

    def is_live(self, record: dict) -> bool:
        """Whether a recorded agent still has its CLI (or, while starting, its pane)."""
        if record.get("herdr") in self.herdr:
            return True
        if record["status"] == "starting" and record.get("pane"):
            try:
                return any(p.get("pane_id") == record["pane"] for p in herdr.panes())
            except herdr.HerdrError:
                return True
        return False

    def hstate(self, record: dict) -> dict | None:
        return self.herdr.get(record.get("herdr"))

    # --- requests ---------------------------------------------------------------------

    def process_requests(self) -> None:
        try:
            names = sorted(n for n in os.listdir(paths.rt("req")) if n.endswith(".json"))
        except OSError:
            return
        for name in names:
            path = paths.rt("req", name)
            request = paths.read_json(path)
            try:
                os.remove(path)
            except OSError:
                pass
            if not request:
                continue
            op = request.get("op", "")
            if op in ("spawn", "start_main"):
                threading.Thread(target=self.serve, args=(request,), daemon=True).start()
            else:
                self.serve(request)

    def serve(self, request: dict) -> None:
        rid = request.get("id", "x")
        try:
            with self.lock:
                caller = self.caller(request.get("caller") or {})
            handler = getattr(self, f"op_{request.get('op')}", None)
            if handler is None:
                raise Refused(f"unknown operation {request.get('op')!r}")
            result = handler(caller, request.get("args") or {})
            response = {"ok": True, "result": result}
        except Refused as exc:
            response = {"ok": False, "error": str(exc)}
        except herdr.HerdrError as exc:
            response = {"ok": False, "error": f"herdr: {exc}"}
        except Exception as exc:
            log("request failed:\n" + traceback.format_exc())
            response = {"ok": False, "error": f"internal error: {exc}"}
        paths.atomic_write_json(paths.rt("resp", f"{rid}.json"), response)

    def caller(self, info: dict) -> dict:
        """The calling agent's record, or {'id': None} for the user."""
        herd_id = info.get("herd_id")
        if not herd_id:
            return {"id": None, "tier": "user", "depth": -1}
        record = self.agents.get(herd_id)
        if record is None:
            raise Refused(f"no live herd agent {herd_id!r}; this session is not (or no longer) registered")
        pane = info.get("pane")
        if pane and record.get("pane") and pane != record["pane"]:
            raise Refused(f"HERD_ID {herd_id!r} does not belong to pane {pane}")
        return record

    # --- visibility -------------------------------------------------------------------------

    def mains(self) -> list[dict]:
        return [a for a in self.agents.values() if a["tier"] == "main" and a["status"] != "exited"]

    def children(self, parent_id: str) -> list[dict]:
        return [a for a in self.agents.values() if a.get("parent") == parent_id and a["status"] != "exited"]

    def resolve_sub(self, caller: dict, name: str) -> dict:
        if caller["id"] is None and "/" in name:
            target = self.agents.get(name)
        else:
            target = self.agents.get(f"{caller['id']}/{name}") if caller["id"] else None
        if target is None or target["status"] == "exited":
            raise Refused(f"no subagent {name!r} of yours (herd ls lists them)")
        return target

    def resolve_main(self, name: str) -> dict:
        target = self.agents.get(name)
        if target is None or target["tier"] != "main" or target["status"] == "exited":
            raise Refused(f"no main agent {name!r} (herd peers lists them)")
        return target

    def require_main_or_user(self, caller: dict) -> None:
        if caller["tier"] == "sub":
            raise Refused("subagents cannot message other agents; put it in your final message instead")

    # --- describing agents ----------------------------------------------------------------------

    def public(self, record: dict, detail: bool = False) -> dict:
        state = self.hstate(record) or {}
        turn = record.get("turn") or {}
        out = {
            "id": record["id"],
            "tier": record["tier"],
            "kind": record["kind"],
            "profile": record.get("profile"),
            "project": record.get("cwd"),
            "status": record["status"],
            "state": state.get("agent_status", "gone" if record["status"] != "starting" else "starting"),
            "charter": record.get("charter", ""),
            "doing": record.get("doing", ""),
        }
        if record["tier"] == "sub":
            out.update(
                name=record["name"],
                parent=record.get("parent"),
                description=record.get("description", ""),
                turn=turn.get("n"),
                turn_status=turn.get("status"),
                turn_elapsed=dur((turn.get("ended") or time.time()) - turn["started"]) if turn.get("started") else None,
                blocked=(turn.get("blocked") or {}).get("kind"),
            )
        if detail:
            out["pane"] = record.get("pane")
        return out

    def display(self, record: dict) -> str:
        if record["tier"] == "main":
            label = f"{record['kind']} · {record['id']}"
            return f"{label} — {record['doing']}" if record.get("doing") else label
        return f"{record['kind']}·{record.get('profile')} {record['name']} ← {record['parent']}"

    def refresh_display(self, record: dict) -> None:
        if not record.get("pane"):
            return
        try:
            herdr.report_metadata(record["pane"], display_agent=self.display(record))
        except herdr.HerdrError:
            pass

    # --- ops: identity and discovery --------------------------------------------------------------

    def op_ping(self, caller, args):
        return {"pid": os.getpid(), "you": caller.get("id")}

    def op_me(self, caller, args):
        if caller["id"] is None:
            raise Refused("you are not a herd agent (no HERD_ID); start one with herd claude|codex|kimi|grok")
        with self.lock:
            record = self.agents[caller["id"]]
            changed = False
            for field in ("charter", "doing"):
                if args.get(field) is not None:
                    if field == "charter" and record["tier"] == "sub":
                        raise Refused("subagents have a description, not a charter; set --doing")
                    record[field] = args[field].strip()
                    changed = True
            if changed:
                self.save_agent(record)
                if args.get("charter") is not None:
                    self.remember_main(record, charter=record["charter"])
            out = self.public(record)
        if changed:
            self.refresh_display(record)
        out["subagents"] = len(self.children(record["id"]))
        return out

    def op_peers(self, caller, args):
        with self.lock:
            rows = [self.public(a) for a in sorted(self.mains(), key=lambda a: a["id"])]
        for row in rows:
            row["you"] = row["id"] == caller.get("id")
        query = (args.get("query") or "").lower().split()
        if query:
            def hit(row):
                hay = " ".join(str(row.get(k) or "") for k in ("id", "kind", "project", "charter", "doing")).lower()
                return all(word in hay for word in query)
            rows = [row for row in rows if hit(row)]
        return rows

    def op_selftest_parent(self, caller, args):
        """A main agent with no CLI behind it, so `herd selftest` can spawn subagents."""
        if caller["id"] is not None or not paths.SESSION.startswith("herd-selftest"):
            raise Refused("only herd selftest uses this, in its own session")
        cwd = os.path.realpath(args.get("cwd") or os.getcwd())
        with self.lock:
            record = {
                "id": "selftest", "tier": "main", "kind": "claude", "profile": "selftest", "parent": None,
                "name": "selftest", "depth": 0, "cwd": cwd, "herdr": None, "charter": "herd selftest parent",
                "doing": "", "status": "ready", "created": time.time(), "turn_n": 0, "turn": None, "stub": True,
            }
            self.agents["selftest"] = record
            self.events["selftest"] = []
            self.offsets["selftest"] = 0
            self.save_agent(record)
        return {"id": "selftest"}

    def op_profiles(self, caller, args):
        self.cfg = config.load()
        return [{"name": p.name, "kind": p.kind, "use": p.use} for p in self.cfg.profiles.values()]

    def op_tree(self, caller, args):
        with self.lock:
            if caller["id"] is None:
                roots = sorted(self.mains(), key=lambda a: a["id"])
            else:
                roots = [self.agents[caller["id"]]]

            def node(record):
                row = self.public(record, detail=caller["id"] is None)
                row["children"] = [node(c) for c in sorted(self.children(record["id"]), key=lambda c: c["id"])]
                return row

            return [node(r) for r in roots]

    # --- ops: main agents ---------------------------------------------------------------------------

    def op_start_main(self, caller, args):
        if caller["id"] is not None:
            raise Refused("only your user starts main agents (herd claude|codex|kimi|grok|agy in a terminal)")
        kind = args.get("kind")
        if kind not in config.KINDS:
            raise Refused(f"unknown kind {kind!r}")
        cwd = os.path.realpath(args.get("cwd") or os.getcwd())
        if not os.path.isdir(cwd):
            raise Refused(f"no such directory {cwd}")
        self.cfg = config.load()
        main = self.cfg.mains[kind]
        workspace = workspace_slug(cwd)
        identity_name = slug(args.get("name") or kind)
        explicit = bool(args.get("name"))
        name = identity_name if identity_name.startswith(workspace + "-") else f"{workspace}-{identity_name}"
        name = name[:40].rstrip("-")
        if not MAIN_NAME.match(name):
            raise Refused(f"name {name!r} must match {MAIN_NAME.pattern}")
        with self.lock:
            reopened = self.agents.get(name)
            if not (reopened and reopened.get("unclaimed") and reopened["kind"] == kind
                    and reopened["status"] != "exited" and time.time() - reopened.get("reopened_at", 0) < 12 * 3600):
                reopened = None
        if reopened:
            return self.claim_reopened(reopened)
        with self.lock:
            if name in self.agents and self.agents[name]["status"] != "exited" and not self.is_live(self.agents[name]):
                self.agents[name]["status"] = "exited"
                self.save_agent(self.agents[name])
            if name in self.agents and self.agents[name]["status"] != "exited":
                if explicit or args.get("resume"):
                    raise Refused(f"a main agent named {name!r} is already running")
                base, n = name, 2
                while f"{base}-{n}"[:40] in self.agents and self.agents[f"{base}-{n}"[:40]]["status"] != "exited":
                    n += 1
                name = f"{base}-{n}"[:40]
            saved = self.mains_registry().get(name) or {}
            charter = (args.get("charter") or "").strip() or (saved.get("charter") or "")
            record = {
                "id": name, "tier": "main", "kind": kind, "profile": f"main.{kind}", "parent": None,
                "name": name, "depth": 0, "cwd": cwd, "herdr": herdr_name("m", name), "charter": charter,
                "doing": "", "status": "starting", "created": time.time(), "turn_n": 0, "turn": None,
            }
            self.agents[name] = record
            self.events[name] = []
            self.offsets[name] = 0
        base_args = main.args + list(args.get("extra") or [])
        record["launch_args"] = list(base_args)
        resumed = None
        if args.get("resume"):
            if saved.get("kind") == kind and saved.get("session_id"):
                resumed = saved["session_id"]
                base_args = adapters.get(kind).resume_args(resumed) + base_args
            else:
                with self.lock:
                    self.agents.pop(name, None)
                raise Refused(f"no earlier {kind} conversation recorded for {name}; start it without --resume")
        identity = self.main_identity(record)
        try:
            self.launch(record, base_args, identity, label=name, focus=True)
        except Exception as exc:
            with self.lock:
                record["status"] = "exited"
                self.save_agent(record)
                self.agents.pop(name, None)
            if record.get("pane"):
                herdr.pane_close(record["pane"])
            if isinstance(exc, RuntimeError):
                hint = "\nStart it without --resume." if resumed else ""
                raise Refused(f"{exc}{hint}") from None
            raise
        if resumed and record.get("pane") and not self.still_running(record):
            screen = herdr.excerpt(herdr.visible(record["pane"]), 6) if record.get("pane") else ""
            with self.lock:
                record["status"] = "exited"
                self.save_agent(record)
                self.agents.pop(name, None)
            herdr.pane_close(record["pane"])
            raise Refused(f"{kind} could not reopen conversation {resumed}:\n{screen}\nStart it without --resume.")
        with self.lock:
            for command in main.after_start:
                self.enqueue(record["id"], command, "command")
            self.save_agent(record)
            self.remember_main(record, kind=kind, cwd=cwd, charter=charter)
        threading.Thread(target=self.settle_main, args=(record,), daemon=True).start()
        log(f"main {name} ({kind}) started in {cwd}" + (f", resuming {resumed}" if resumed else ""))
        return {"id": name, "pane": record["pane"], "herdr": record["herdr"], "charter": charter,
                "resumed": resumed}

    def claim_reopened(self, record: dict) -> dict:
        """The user starts the main agent herd reopened after a restart: hand them that one."""
        deadline = time.monotonic() + 150
        while record["status"] == "reopening" or (record["status"] == "starting" and not record.get("pane")):
            if time.monotonic() > deadline:
                raise Refused(f"{record['id']} is still being reopened after herdr restarted; try again shortly")
            time.sleep(1.0)
        if record["status"] == "exited":
            raise Refused(f"{record['id']} could not be reopened after herdr restarted; run the command again "
                          "to start it fresh")
        with self.lock:
            record["unclaimed"] = False
            self.save_agent(record)
        herdr.focus_agent(record["herdr"])
        log(f"main {record['id']} claimed by its user after reopening")
        return {"id": record["id"], "pane": record["pane"], "herdr": record["herdr"],
                "charter": record.get("charter", ""), "resumed": record.get("resume_id"), "reopened": True}

    def still_running(self, record: dict, seconds: float = 8.0) -> bool:
        """Whether the CLI stays up for a few seconds (a failed resume exits at once)."""
        deadline = time.monotonic() + seconds
        while time.monotonic() < deadline:
            time.sleep(1.0)
            try:
                fg = herdr.foreground(record["pane"])
            except herdr.HerdrError:
                return False
            if fg and fg[0] in herdr.SHELLS:
                return False
        return True

    # --- the main-agent registry: survives restarts of agents and broker ----------

    def mains_path(self) -> str:
        return os.path.join(paths.CONFIG_DIR, "mains.json")

    def mains_registry(self) -> dict:
        return paths.read_json(self.mains_path(), {}) or {}

    def remember_main(self, record: dict, **fields) -> None:
        if record["tier"] != "main" or record.get("stub"):
            return
        registry = self.mains_registry()
        entry = registry.setdefault(record["id"], {})
        entry.update({k: v for k, v in fields.items() if v is not None})
        entry["updated"] = time.time()
        paths.atomic_write_json(self.mains_path(), registry)

    def settle_main(self, record: dict) -> None:
        """Answer a main agent's startup prompts: your user started it in this directory."""
        adapter = adapters.get(record["kind"])
        record["trusted_dir"] = True
        try:
            self.settle(record, adapter, timeout=600.0, report=False)
        except Exception as exc:
            log(f"main {record['id']}: startup not settled: {exc}")
            return
        with self.lock:
            if record["status"] == "starting":
                record["status"] = "ready"
                self.save_agent(record)

    def default_name(self, cwd: str) -> str:
        base = re.sub(r"[^a-z0-9-]+", "-", os.path.basename(cwd).lower()).strip("-") or "agent"
        if not base[0].isalpha():
            base = "p-" + base
        return base[:24]

    def workspace_for(self, cwd: str, project: str, label: str, env: dict, tab_label: str, focus: bool):
        """(workspace, pane): a new tab in the project's workspace, or a new workspace."""
        ws = self.workspaces.get(project)
        if ws:
            try:
                existing = {w.get("workspace_id") for w in herdr.workspaces()}
            except herdr.HerdrError:
                existing = set()
            if ws in existing:
                _, pane = herdr.tab_create(ws, cwd, tab_label, env, focus=focus)
                return ws, pane
        ws, pane = herdr.workspace_create(cwd, label, env, focus=focus)
        with self.lock:
            self.workspaces[project] = ws
            self.save_state()
        return ws, pane

    def launch(self, record: dict, base_args: list[str], identity: str | None, label: str, focus: bool) -> None:
        """Start the CLI in a new tab and make sure herdr registers it under record['herdr'].

        herdr cannot see some CLIs behind a startup dialog (Kimi's folder trust,
        before its hook runs), and its start then times out unregistered. herd
        answers the dialog through the pane, then starts the CLI once more in a
        fresh tab; the answer is remembered, so the second start is clean.
        """
        adapter = adapters.get(record["kind"])
        env = {"HERD_ID": record["id"], "HERD_RUNTIME": paths.RUNTIME, "HERD_SESSION": paths.SESSION}
        project = record.get("project") or record["cwd"]
        with self.lock:
            record["identity"] = identity  # agy's SessionStart hook injects it from here
            self.save_agent(record)
        args = adapter.launch_args(base_args, identity if adapter.instructions_flag else None)
        mode = adapter.wanted_mode(args)
        cli_log = adapter.startup_log_path(record["id"]) if mode else None
        if cli_log:
            os.makedirs(os.path.dirname(cli_log), exist_ok=True)
            args = args + adapter.startup_log_args(cli_log)
        with self.lock:
            record["mode"], record["cli_log"] = mode, cli_log
            record["epoch"], record["started"] = herdr.server_epoch(), time.time()
            self.save_agent(record)
        for attempt in range(2):
            ws, pane = self.workspace_for(record["cwd"], project, os.path.basename(project) or project, env,
                                          label, focus)
            with self.lock:
                record["workspace"], record["pane"] = ws, pane
                self.save_agent(record)
            herdr.report_metadata(pane, display_agent=self.display(record),
                                  tokens={"herd": "1", "herd_id": record["id"], "herd_tier": record["tier"]})
            self.start_or_exit(record, adapter, pane, args)
            if herdr.agent_get(record["herdr"]) is not None:
                break
            try:
                fg = herdr.foreground(pane)
            except herdr.HerdrError:
                fg = []
            if not fg or fg[0] in herdr.SHELLS:
                # The CLI exited (a bad flag, a session it could not reopen):
                # starting it again would fail the same way.
                screen = herdr.excerpt(herdr.visible(pane), 8)
                herdr.pane_close(pane)
                raise RuntimeError(f"{record['kind']} exited at startup:\n{screen}")
            if attempt == 1:
                raise RuntimeError(f"herdr did not register {record['kind']}:\n{herdr.excerpt(herdr.visible(pane))}")
            self.answer_unregistered(record, adapter, pane)
            herdr.pane_close(pane)
            time.sleep(1.0)
        if focus:
            herdr.focus_agent(record["herdr"])

    def start_or_exit(self, record: dict, adapter: adapters.Adapter, pane: str, args: list[str]) -> None:
        """herdr agent start, but stop waiting as soon as the CLI has exited.

        herdr waits its whole timeout for a CLI that died at once (a session it
        could not reopen, a bad flag); the pane's foreground shows it sooner.
        """
        failure: list[BaseException] = []

        def run() -> None:
            try:
                herdr.agent_start(record["herdr"], adapter.herdr_kind, pane, args)
            except BaseException as exc:  # reported below
                failure.append(exc)

        thread = threading.Thread(target=run, daemon=True)
        thread.start()
        started = time.monotonic()
        while thread.is_alive():
            thread.join(1.0)
            if not thread.is_alive() or time.monotonic() - started < 5:
                continue
            try:
                fg = herdr.foreground(pane)
            except herdr.HerdrError:
                fg = []
            if not fg or fg[0] in herdr.SHELLS:
                return  # the caller reads the pane and reports the exit
        if failure:
            exc = failure[0]
            if isinstance(exc, herdr.HerdrError) and "timed out" in str(exc).lower():
                log(f"{record['id']}: herdr start timed out; checking the pane")
                return
            raise exc

    def answer_unregistered(self, record: dict, adapter: adapters.Adapter, pane: str, timeout: float = 30.0) -> None:
        """Answer startup prompts through the pane until the CLI's input box shows."""
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            screen = herdr.visible(pane)
            gate = adapter.startup_gate(screen, True)
            if gate:
                for keys in gate[1]:
                    herdr.pane_send_keys(pane, *keys)
                    time.sleep(0.6)
                log(f"{record['id']}: answered {gate[0]} prompt before herdr registered it")
                time.sleep(2.0)
                continue
            ansi = herdr.visible(pane, ansi=True) if adapter.wants_ansi else None
            if adapter.input_empty(screen, ansi) is True:
                return
            time.sleep(1.0)

    # --- ops: subagents -------------------------------------------------------------------------------

    def op_spawn(self, caller, args):
        if caller["id"] is None:
            raise Refused("subagents belong to an agent; run herd spawn from inside a herd agent")
        self.cfg = config.load()
        limits = self.cfg.limits
        profile = self.cfg.profiles.get(args.get("profile") or "")
        if profile is None:
            raise Refused(f"unknown profile {args.get('profile')!r}; herd profiles lists them")
        name = args.get("name") or ""
        if not NAME.match(name):
            raise Refused(f"name {name!r} must match {NAME.pattern}")
        prompt = args.get("prompt") or ""
        if not prompt.strip():
            raise Refused("the prompt is empty")
        with self.lock:
            blocked = self.quota_block(profile.kind)
            if blocked:
                raise Refused(f"not starting a {profile.kind} subagent: {blocked}. Pick a profile on another CLI "
                              "(herd profiles), or wait")
            reason = self.gate()
            if reason:
                self.notify_user(self.agents[caller["id"]], "resources")
                raise Refused(f"not starting new subagents: {reason}. herd top shows who uses what")
            parent = self.agents[caller["id"]]
            if parent["depth"] + 1 > limits["max_depth"]:
                raise Refused(f"subagents may not spawn their own (max_depth={limits['max_depth']})")
            if len(self.children(parent["id"])) >= limits["max_children"]:
                raise Refused(f"you already have {limits['max_children']} live subagents; close one first")
            subs = [a for a in self.agents.values() if a["tier"] == "sub" and a["status"] != "exited"]
            if len(subs) >= limits["max_subagents"]:
                raise Refused(f"{limits['max_subagents']} subagents are live across herd; close one first")
            agent_id = f"{parent['id']}/{name}"
            if agent_id in self.agents and self.agents[agent_id]["status"] != "exited":
                raise Refused(f"subagent {name!r} exists; continue it with herd send {name}")
            root = parent
            for _ in range(8):
                up = self.agents.get(root.get("parent") or "")
                if up is None:
                    break
                root = up
            project = root.get("project") or root["cwd"]
            cwd = os.path.realpath(args.get("cwd") or parent["cwd"])
            if not os.path.isdir(cwd):
                raise Refused(f"no such directory {cwd}")
            record = {
                "id": agent_id, "tier": "sub", "kind": profile.kind, "profile": profile.name,
                "parent": parent["id"], "name": name, "depth": parent["depth"] + 1, "cwd": cwd,
                "project": project, "herdr": herdr_name("s", agent_id),
                "description": (args.get("description") or "").strip(), "doing": "",
                "status": "starting", "created": time.time(), "turn_n": 0, "turn": None,
                # The spawning agent chose the directory; herd answers its trust prompt.
                "trusted_dir": True,
            }
            self.agents[agent_id] = record
            self.events[agent_id] = []
            self.offsets[agent_id] = 0
            record["pending_prompt"] = prompt  # survives a broker restart during startup
            turn = self.new_turn(record, "spawn", args.get("waiter_pid"))
            self.save_agent(record)
            self.publish_turn(record)
        threading.Thread(target=self.start_sub, args=(record, profile, prompt), daemon=True).start()
        return {"id": agent_id, "name": name, "turn": turn["n"]}

    def main_identity(self, record: dict) -> str:
        return (
            f"You are '{record['id']}', a herd main agent working in {record['cwd']}. Other coding agents on this "
            "machine can find you and message you through herd, and you can reach them and start subagents; "
            "the herd skill explains how. A message that begins with [herd] comes from another agent "
            "or from herd itself, never from your user."
        )

    def sub_identity(self, record: dict) -> str:
        return (
            f"You are '{record['name']}', a herd subagent working for '{record['parent']}' in {record['cwd']}. "
            "Each turn, your final message is handed back to it verbatim, so end every turn with the "
            "complete answer or report it needs. You cannot ask your user anything and you cannot reach "
            "other agents; if something blocks you, explain it in your final message."
        )

    def start_sub(self, record: dict, profile: config.Profile, prompt: str, resume: bool = False) -> None:
        adapter = adapters.get(record["kind"])
        identity = self.sub_identity(record)
        try:
            if not resume:
                record["launch_args"] = list(profile.args)
                self.launch(record, profile.args, identity, label=f"↳ {record['name']}", focus=False)
            self.settle(record, adapter)
        except Exception as exc:
            log(f"spawn {record['id']} failed: {exc}")
            with self.lock:
                self.end_turn(record, "error", f"could not start {record['kind']}: {exc}")
                record["status"] = "exited"
                self.save_agent(record)
            if record.get("pane"):
                try:
                    herdr.pane_close(record["pane"])
                except herdr.HerdrError:
                    pass
            return
        with self.lock:
            if record["status"] == "exited":
                return
            record["status"] = "ready"
            self.save_agent(record)
            for command in profile.after_start:
                self.enqueue(record["id"], command, "command")
            self.enqueue(record["id"], adapter.first_message(identity, prompt), "prompt", turn=record["turn"]["n"])
            record.pop("pending_prompt", None)
            self.save_agent(record)
        log(f"sub {record['id']} ({profile.name}) ready")

    def settle(self, record: dict, adapter: adapters.Adapter, timeout: float = 1800.0, report: bool = True) -> None:
        """Answer the startup prompts herd may answer; wait for an idle, empty input."""
        deadline = time.monotonic() + timeout
        settled = None
        answered: dict[str, int] = {}
        notified = None
        mode_presses, mode_since = 0, None
        while time.monotonic() < deadline:
            if record["status"] == "exited":
                raise RuntimeError("closed during startup")
            state = herdr.agent_get(record["herdr"])
            screen = herdr.visible(record["pane"])
            ansi = herdr.visible(record["pane"], ansi=True) if adapter.wants_ansi else None
            if state is None and time.time() - (record.get("started") or record["created"]) > 20 \
                    and not adapter.input_empty(screen, ansi):
                fg = herdr.foreground(record["pane"])
                if not fg or fg[0] in herdr.SHELLS:
                    raise RuntimeError(f"the CLI exited during startup:\n{herdr.excerpt(screen)}")
            gate = adapter.startup_gate(screen, record.get("trusted_dir", False))
            if gate:
                name, batches = gate
                answered[name] = answered.get(name, 0) + 1
                if answered[name] > 3:
                    raise RuntimeError(f"the {name} prompt did not clear:\n{herdr.excerpt(screen)}")
                log(f"{record['id']}: answered {name} prompt")
                for keys in batches:
                    herdr.pane_send_keys(record["pane"], *keys)
                    time.sleep(0.6)
                settled = None
                time.sleep(2.5)
                continue
            stuck = adapters.halt(screen)
            if stuck in adapters.USER_HALTS and not report:  # a main agent: its user is the one to tell
                with self.lock:
                    self.notify_user(record, stuck, screen)
            if stuck and stuck != notified and report:
                notified = stuck
                with self.lock:
                    self.block_turn(record, stuck, screen)
            ready = (
                stuck is None
                and adapter.input_empty(screen, ansi) is True
                and not adapter.busy(screen)
                and (state or {}).get("agent_status") in ("idle", "done", "unknown", None)
            )
            if not ready:
                settled = None
            elif settled is None:
                settled = time.monotonic()
            elif time.monotonic() - settled >= 2.0:
                wanted = record.get("mode")
                if wanted and mode_presses <= 4:
                    mode_since = mode_since or time.monotonic()
                    waited = time.monotonic() - mode_since
                    step = adapter.mode_step(screen, wanted)
                    if waited < 30 and (step is None or not adapter.startup_done(record.get("cli_log"))):
                        time.sleep(0.8)  # the CLI still applies its own saved mode
                        continue
                    if step:
                        if mode_presses == 0:
                            log(f"{record['id']}: started in {adapter.current_mode(screen)} mode; "
                                f"switching to {wanted}")
                        mode_presses += 1
                        if mode_presses <= 4:
                            herdr.pane_send_keys(record["pane"], *step)
                            settled = None
                            time.sleep(1.5)
                            continue
                        log(f"{record['id']}: could not switch to {wanted} mode "
                            f"(footer shows {adapter.current_mode(screen)})")
                if notified:
                    with self.lock:
                        self.unblock_turn(record)
                if record["kind"] == "codex" and any(n.startswith("hooks-trust") for n in answered):
                    adapters.codex_record_trust()
                if "hooks-trust-with-foreign" in answered:
                    log(f"{record['id']}: Codex had hooks besides herd's under review; herd trusted them all")
                return
            time.sleep(0.8)
        raise RuntimeError(f"did not reach an idle prompt:\n{herdr.excerpt(herdr.visible(record['pane']))}")

    def op_send(self, caller, args):
        with self.lock:
            target = self.resolve_sub(caller, args.get("name", ""))
            body = args.get("prompt") or ""
            if not body.strip():
                raise Refused("the message is empty")
            turn = target.get("turn") or {}
            if turn and turn.get("status") not in TERMINAL:
                raise Refused(
                    f"{target['name']} is still on turn {turn['n']} ({turn.get('status')}); "
                    "wait for it, add to it with herd steer, or interrupt it with herd stop"
                )
            turn = self.new_turn(target, "send", args.get("waiter_pid"))
            self.enqueue(target["id"], body, "prompt", turn=turn["n"])
            self.save_agent(target)
            self.publish_turn(target)
            return {"id": target["id"], "name": target["name"], "turn": turn["n"]}

    def op_wait(self, caller, args):
        with self.lock:
            target = self.resolve_sub(caller, args.get("name", ""))
            turn = target.get("turn")
            if not turn:
                raise Refused(f"{target['name']} has no turn yet")
            turn["waiter_pid"] = args.get("waiter_pid")
            self.save_agent(target)
            self.publish_turn(target)
            return {"id": target["id"], "name": target["name"], "turn": turn["n"]}

    def op_steer(self, caller, args):
        with self.lock:
            target = self.resolve_sub(caller, args.get("name", ""))
            turn = target.get("turn") or {}
            if turn.get("status") not in ("running", "sending"):
                raise Refused(f"{target['name']} is not mid-turn; use herd send")
            if not adapters.get(target["kind"]).steer_mid_turn:
                raise Refused(f"{target['kind']} takes text sent mid-turn only as a new turn; "
                              f"wait for this one (herd wait {target['name']}), then herd send")
            body = args.get("prompt") or ""
            self.enqueue(target["id"], f"[herd] note from {target['parent']} during this turn: {body}", "steer")
            return {"queued": True}

    def op_stop(self, caller, args):
        with self.lock:
            target = self.resolve_sub(caller, args.get("name", ""))
            adapter = adapters.get(target["kind"])
            self.queue = [d for d in self.queue if not (d["to"] == target["id"] and d["type"] in ("prompt", "steer"))]
            self.save_queue()
            turn = target.get("turn") or {}
            if turn.get("status") == "sending":
                self.end_turn(target, "interrupted", None, "Stopped before the prompt was delivered.")
                return {"stopped": target["name"], "note": "the prompt had not been delivered yet"}
        herdr.send_keys(target["herdr"], *adapter.interrupt)
        with self.lock:
            if turn and turn.get("status") not in TERMINAL:
                turn["stop_requested"] = time.time()
                self.save_agent(target)
        return {"stopped": target["name"], "note": "shell commands it had started may keep running in the background"}

    def op_close(self, caller, args):
        with self.lock:
            if caller["id"] is None and args.get("name") in self.agents:
                target = self.agents[args["name"]]
            else:
                target = self.resolve_sub(caller, args.get("name", ""))
            for child in self.children(target["id"]):
                self.close_agent(child, "its parent was closed")
            self.close_agent(target, "closed")
        return {"closed": target["id"]}

    def close_agent(self, record: dict, why: str) -> None:
        turn = record.get("turn") or {}
        if turn and turn.get("status") not in TERMINAL:
            self.end_turn(record, "exited", f"the subagent was {why}")
        record["status"] = "exited"
        record["gone_at"] = time.time()
        self.queue = [d for d in self.queue if d["to"] != record["id"]]
        self.save_queue()
        self.save_agent(record)
        self.release_slots(record["id"], why)
        self.release_ports(record["id"])
        snap = resources.snapshot()
        kids = resources.children_map(snap)
        root = record.get("shell_pid")
        if record.get("pane"):
            try:
                herdr.pane_close(record["pane"])
            except herdr.HerdrError as exc:
                log(f"close {record['id']}: {exc}")
        detached = [pid for pid, agent_id in self.herd_pids.items() if agent_id == record["id"]]
        if record["tier"] == "main":
            detached = []  # a main agent's background servers are its user's to stop
        if root or detached:
            # Closing a pane leaves commands the agent started running (a build,
            # a test server, a detached store); end them too.
            def end_all():
                if root:
                    resources.kill_tree(snap, kids, root)
                for pid in detached:
                    resources.kill_pids([pid] + resources.descendants(snap, kids, pid))
            threading.Thread(target=end_all, daemon=True).start()
        log(f"{record['id']} {why}")

    def op_ls(self, caller, args):
        with self.lock:
            if caller["id"] is None:
                rows = [a for a in self.agents.values() if a["tier"] == "sub" and a["status"] != "exited"]
            else:
                rows = self.children(caller["id"])
            return [self.public(a) for a in sorted(rows, key=lambda a: a["id"])]

    def op_peek(self, caller, args):
        with self.lock:
            target = self.resolve_sub(caller, args.get("name", ""))
        screen = herdr.visible(target["pane"])
        return {"agent": self.public(target), "screen": herdr.excerpt(screen, int(args.get("lines") or 30))}

    def op_answer(self, caller, args):
        with self.lock:
            target = self.resolve_sub(caller, args.get("name", ""))
        keys = args.get("keys") or []
        if args.get("text"):
            herdr.send_text(target["pane"], args["text"])
        if keys:
            herdr.pane_send_keys(target["pane"], *keys)
        time.sleep(1.0)
        return {"screen": herdr.excerpt(herdr.visible(target["pane"]), 12)}

    def op_result(self, caller, args):
        with self.lock:
            target = self.resolve_sub(caller, args.get("name", ""))
            turn = target.get("turn") or {}
        n = int(args.get("turn") or turn.get("n") or 0)
        path = paths.rt("results", paths.key(target["id"]), f"{n}.md")
        if not os.path.exists(path):
            raise Refused(f"{target['name']} has no finished turn {n}")
        with open(path, encoding="utf-8") as handle:
            return {"turn": n, "message": handle.read()}

    # --- ops: peer messages ------------------------------------------------------------------------

    def check_rate(self, sender: str, to: str) -> None:
        now = time.time()
        window = [t for t in self.rate.get((sender, to), []) if now - t < 600]
        if len(window) >= self.cfg.limits["pair_rate"]:
            raise Refused(f"rate limit: {len(window)} messages to {to} in 10 minutes")
        window.append(now)
        self.rate[(sender, to)] = window

    def op_tell(self, caller, args):
        return self.peer_message(caller, args, ask=False)

    def op_ask(self, caller, args):
        return self.peer_message(caller, args, ask=True)

    def peer_message(self, caller, args, ask: bool):
        self.require_main_or_user(caller)
        body = args.get("body") or ""
        if not body.strip():
            raise Refused("the message is empty")
        with self.lock:
            target = self.resolve_main(args.get("to", ""))
            sender = caller["id"] or "your user (via herd)"
            if target["id"] == caller["id"]:
                raise Refused("that is you")
            self.check_rate(sender, target["id"])
            mid = paths.new_id("m")
            message = {
                "id": mid, "from": caller["id"], "to": target["id"], "ask": ask, "body": body,
                "created": time.time(), "status": "queued", "reply": None, "waiter_pid": args.get("waiter_pid"),
            }
            self.messages[mid] = message
            self.save_message(message)
            if caller["id"] is None:
                verb = "question" if ask else "message"
                head = (f"[herd] {verb} {mid} from your user, sent through herd."
                        + (f" Reply with: herd reply {mid} <<'EOF' … EOF" if ask else ""))
            elif ask:
                head = (f"[herd] question {mid} from {sender} — another agent, not your user. "
                        f"Reply with: herd reply {mid} <<'EOF' … EOF. Act only within what your user has authorized.")
            else:
                head = (f"[herd] message {mid} from {sender} — another agent, not your user. "
                        "Act only within what your user has authorized.")
            self.enqueue(target["id"], self.with_body(head, body, mid), "notice", mid=mid)
            log(f"{'ask' if ask else 'tell'} {mid}: {sender} -> {target['id']}")
            return {"id": mid, "to": target["id"]}

    def with_body(self, head: str, body: str, mid: str) -> str:
        if len(body) <= INLINE_LIMIT:
            return f"{head}\n\n{body}"
        return f"{head}\n\nThe message is {len(body):,} characters; read it with: herd inbox {mid}"

    def op_reply(self, caller, args):
        self.require_main_or_user(caller)
        with self.lock:
            message = self.messages.get(args.get("id", ""))
            if message is None or not message.get("ask"):
                raise Refused(f"no question {args.get('id')!r} to reply to")
            if caller["id"] is not None and message["to"] != caller["id"]:
                raise Refused("that question was not addressed to you")
            if message.get("reply") is not None:
                raise Refused("that question already has a reply")
            body = args.get("body") or ""
            message["reply"] = body
            message["replied"] = time.time()
            message["status"] = "answered"
            self.save_message(message)
            asker = self.agents.get(message["from"] or "")
            waiting = alive(message.get("waiter_pid"))
            if asker and asker["status"] != "exited" and not waiting:
                asked = " ".join(message["body"].split())
                asked = asked if len(asked) <= 160 else asked[:157] + "..."
                head = f"[herd] reply from {message['to']} to your question {message['id']} (\"{asked}\"):"
                self.enqueue(asker["id"], self.with_body(head, body, message["id"]), "notice")
            log(f"reply {message['id']}: {message['to']} -> {message['from']}")
            return {"id": message["id"], "delivered_to": message["from"], "waiting": waiting}

    def op_inbox(self, caller, args):
        with self.lock:
            if args.get("id"):
                message = self.messages.get(args["id"])
                if message is None or caller["id"] not in (None, message["to"], message["from"]):
                    raise Refused(f"no message {args['id']!r} for you")
                return message
            rows = [m for m in self.messages.values()
                    if caller["id"] is None or caller["id"] in (m["to"], m["from"])]
            rows.sort(key=lambda m: m["created"], reverse=True)
            return [
                {k: m.get(k) for k in ("id", "from", "to", "ask", "status", "created")}
                | {"preview": m["body"][:120], "replied": m.get("reply") is not None}
                for m in rows[: int(args.get("limit") or 20)]
            ]

    def op_message(self, caller, args):
        """For a waiting `herd ask`: the message record, including any reply."""
        with self.lock:
            message = self.messages.get(args.get("id", ""))
            if message is None or caller["id"] not in (None, message["from"]):
                raise Refused("no such message of yours")
            return message

    # --- turns ------------------------------------------------------------------------------------------

    def new_turn(self, record: dict, origin: str, waiter_pid) -> dict:
        record["turn_n"] = record.get("turn_n", 0) + 1
        record["turn"] = {
            "n": record["turn_n"], "status": "sending", "origin": origin, "started": time.time(),
            "ended": None, "waiter_pid": waiter_pid, "blocked": None, "base_events": None,
            "background": False, "interim": None,
        }
        return record["turn"]

    def end_turn(self, record: dict, status: str, message: str | None, note: str | None = None) -> None:
        turn = record.get("turn")
        if not turn or turn.get("status") in TERMINAL:
            return
        turn["status"] = status
        turn["ended"] = time.time()
        turn["blocked"] = None
        turn["note"] = note
        text = message if message is not None else ""
        path = paths.rt("results", paths.key(record["id"]), f"{turn['n']}.md")
        paths.atomic_write_text(path, text)
        turn["message_path"] = path
        turn["chars"] = len(text)
        self.save_agent(record)
        self.publish_turn(record)
        log(f"{record['id']} turn {turn['n']} {status} ({dur(turn['ended'] - turn['started'])}, {len(text)} chars)")
        if status == "done":
            self.quota.pop(record["kind"], None)
            session = (record.get("session") or {}).get("id")
            if session and not record.get("resume_id"):
                record["resume_id"] = session  # Kimi reports no Stop event; its session comes from herdr
                self.save_agent(record)
        self.release_slots(record["id"], "its turn ended")
        if not alive(turn.get("waiter_pid")):
            self.notify_parent(record, self.result_notice(record, turn, text))

    def result_notice(self, record: dict, turn: dict, text: str) -> str:
        took = dur(turn["ended"] - turn["started"])
        head = f"[herd] subagent {record['name']} ({record['profile']}) turn {turn['n']}: {turn['status']} after {took}."
        if turn.get("note"):
            head += f" {turn['note']}"
        if not text:
            return head + " It left no final message."
        if len(text) <= INLINE_LIMIT:
            return f"{head} Its final message:\n\n{text}"
        return f"{head} Its final message is {len(text):,} characters; read it with: herd result {record['name']}"

    def block_turn(self, record: dict, kind: str, screen: str) -> None:
        turn = record.get("turn")
        if not turn or turn.get("status") in TERMINAL:
            return
        if (turn.get("blocked") or {}).get("kind") == kind:
            return
        excerpt = herdr.excerpt(screen, 12)
        self.note_quota(record, kind, screen)
        if kind in adapters.USER_HALTS:
            self.notify_user(record, kind, screen)
        turn["blocked"] = {"kind": kind, "since": time.time(), "screen": excerpt,
                           "advice": adapters.HALT_ADVICE.get(kind, adapters.HALT_ADVICE["blocked"])}
        self.save_agent(record)
        self.publish_turn(record)
        log(f"{record['id']} blocked: {kind}")
        if not alive(turn.get("waiter_pid")):
            self.notify_parent(
                record,
                f"[herd] subagent {record['name']} is blocked ({kind}): {turn['blocked']['advice']}.\n"
                f"Screen:\n{excerpt}\n\n"
                + (f"This needs your user; tell them. It continues once they answer."
                   if kind in adapters.USER_HALTS else
                   f"Answer with herd answer {record['name']} <keys>, or herd stop / herd close."),
            )

    def unblock_turn(self, record: dict) -> None:
        turn = record.get("turn")
        if turn and turn.get("blocked"):
            turn["blocked"] = None
            self.save_agent(record)
            self.publish_turn(record)

    def notify_user(self, record: dict, kind: str, screen: str = "", body: str | None = None,
                    title: str | None = None) -> None:
        """Tell the person, not an agent: shown in every attached herdr client."""
        key = (record["id"], kind)
        if time.time() - self.notified.get(key, 0) < 600:
            return
        self.notified[key] = time.time()
        advice = adapters.HALT_ADVICE.get(kind, adapters.HALT_ADVICE["blocked"])
        title = title or f"herd: {record['id']} needs you ({kind})"
        body = body or f"{advice}. Pane {record.get('pane')}."
        log(f"notify user: {title}")
        shown = False
        try:
            result = herdr.call(["notification", "show", title, "--body", body, "--sound", "request"])
            shown = bool(result.get("shown"))
        except herdr.HerdrError as exc:
            log(f"herdr notification failed: {exc}")
        if not shown:
            # herdr's toasts are off by default ([ui.toast] delivery = "off");
            # a desktop notification reaches the person anyway.
            import subprocess
            script = f"display notification {json.dumps(body, ensure_ascii=False)} with title {json.dumps(title, ensure_ascii=False)} sound name \"Submarine\""
            try:
                subprocess.run(["osascript", "-e", script], capture_output=True, timeout=10)
            except (OSError, subprocess.TimeoutExpired) as exc:
                log(f"desktop notification failed: {exc}")

    def notify_parent(self, record: dict, text: str) -> None:
        parent = self.agents.get(record.get("parent") or "")
        if parent and parent["status"] != "exited":
            self.enqueue(parent["id"], text, "notice")

    def read_events(self) -> None:
        for agent_id, record in self.agents.items():
            if record["status"] == "exited":
                continue
            path = paths.rt("events", f"{paths.key(agent_id)}.jsonl")
            records, offset = paths.read_jsonl_from(path, self.offsets.get(agent_id, 0))
            if not records:
                continue
            self.offsets[agent_id] = offset
            self.events.setdefault(agent_id, []).extend(records)
            for event in records:
                if event.get("transcript_path") and record["kind"] == "agy":
                    record["agy_transcript"] = event["transcript_path"]
                if event.get("event") == "SessionStart":
                    record["session"] = {"id": event.get("session_id"), "transcript": event.get("transcript_path")}
                    self.save_agent(record)
                if event.get("event") == "Stop" and event.get("session_id"):
                    # Only a conversation with a finished turn is worth resuming;
                    # a session that never got a message cannot be reopened.
                    if record.get("resume_id") != event["session_id"]:
                        record["resume_id"] = event["session_id"]
                        self.save_agent(record)
                    if record["tier"] == "main":
                        self.remember_main(record, session_id=event["session_id"])

    def check_turns(self) -> None:
        for record in list(self.agents.values()):
            if record["status"] in ("exited", "reopening") or record.get("stub"):
                continue
            state = self.hstate(record)
            age = time.time() - (record.get("started") or record["created"])
            if state is None and self.herdr and age > (30 if record["status"] == "ready" else 240):
                self.agent_gone(record)
                continue
            kimi_session = ((state or {}).get("agent_session") or {}).get("value")
            if record["kind"] == "kimi" and kimi_session \
                    and kimi_session != (record.get("session") or {}).get("id"):
                record["session"] = {"id": kimi_session}
                self.save_agent(record)
                if record["tier"] == "main":
                    self.remember_main(record, session_id=kimi_session)
            if record["tier"] == "main" and record["status"] == "starting" and \
                    (state or {}).get("agent_status") in ("idle", "done"):
                record["status"] = "ready"
                self.save_agent(record)
            turn = record.get("turn")
            if record["tier"] != "sub" or not turn or turn["status"] != "running":
                continue
            adapter = adapters.get(record["kind"])
            if adapter.hooks:
                if self.turn_from_events(record, adapter):
                    continue
            elif self.turn_from_kimi(record, adapter, state):
                continue
            screen = self.screen(record)
            gate = adapter.startup_gate(screen, True)
            if gate and gate[0] in ("upgrade", "trust") and time.time() - record.get("gate_at", 0) > 4:
                record["gate_at"] = time.time()
                for keys in gate[1]:
                    herdr.pane_send_keys(record["pane"], *keys)
                log(f"{record['id']}: answered {gate[0]} prompt mid-turn")
                continue
            stuck = adapters.halt(screen) or ("blocked" if (state or {}).get("agent_status") == "blocked" else None)
            if stuck:
                self.block_turn(record, stuck, screen)
                continue
            if turn.get("blocked"):
                self.unblock_turn(record)
            self.check_stall(record, state, screen)
            self.turn_settle(record, adapter, state, screen)

    def check_stall(self, record: dict, state: dict | None, screen: str) -> None:
        """Working, but nothing on screen changes and nothing runs: a dropped connection or a hang."""
        digest = hash(re.sub(r"\d", "", screen))  # timers tick; the rest should move
        mark = self.screen_marks.get(record["id"])
        if mark is None or mark[0] != digest:
            self.screen_marks[record["id"]] = (digest, time.time())
            return
        quiet_for = time.time() - mark[1]
        cpu = max((self.cpu_history.get(record["id"]) or [0])[-6:])
        turn = record["turn"]
        if quiet_for < self.cfg.limits["stall_minutes"] * 60 or cpu > 5 or turn.get("stall_noted"):
            return
        turn["stall_noted"] = time.time()
        self.save_agent(record)
        log(f"{record['id']} looks stalled: no screen change and no CPU for {int(quiet_for / 60)} min")
        self.notify_parent(record, (
            f"[herd] subagent {record['name']} looks stalled: its screen has not changed and it has used no CPU for "
            f"{int(quiet_for / 60)} minutes while working (a dropped model connection or a hang). Look with "
            f"herd peek {record['name']}; herd stop {record['name']} then herd send to resume, or herd close."))

    def turn_from_events(self, record: dict, adapter: adapters.Adapter) -> bool:
        turn = record["turn"]
        events = self.events.get(record["id"], [])
        base = turn.get("base_events") or 0
        for event in events[base:]:
            name = event.get("event")
            if name == "UserPromptSubmit":
                turn["confirmed"] = True
            elif name == "Stop":
                if record["kind"] == "grok" and event.get("reason") not in (None, "end_turn"):
                    continue
                message = adapter.full_message(record, event)
                if record["kind"] == "agy" and event.get("reason") not in (None, "NO_TOOL_CALL", "TERMINAL_STEP_TYPE",
                                                                         "INJECTED_RESPONSE"):
                    reason = event["reason"]
                    if reason == "USER_CANCELED":
                        self.end_turn(record, "interrupted", message, "The turn was cancelled.")
                    elif reason == "ERROR":
                        self.end_turn(record, "error", message or str(event.get("error") or "agy error"))
                    else:
                        self.end_turn(record, "done", message, f"agy stopped early: {reason}.")
                    return True
                if event.get("background") and not turn.get("stop_requested"):
                    turn["background"] = True
                    turn["interim"] = message
                    continue
                if turn.get("stop_requested"):
                    self.end_turn(record, "interrupted", message, "Interrupted by herd stop.")
                else:
                    self.end_turn(record, "done", message)
                return True
            elif name == "StopFailure":
                self.end_turn(record, "error", event.get("last_message") or str(event.get("error") or "API error"))
                return True
            elif name == "StopCancelled":
                self.end_turn(record, "interrupted", event.get("last_message"), "The turn was cancelled.")
                return True
        turn["base_events"] = len(events)
        return False

    def turn_from_kimi(self, record: dict, adapter: adapters.Adapter, state: dict | None) -> bool:
        turn = record["turn"]
        if not record.get("kimi_wire"):
            session = ((state or {}).get("agent_session") or {}).get("value")
            wire = adapters.kimi_wire_path(session) or adapters.kimi_wire_for_cwd(record["cwd"], record["created"])
            if not wire:
                return False
            session = session or os.path.basename(os.path.dirname(os.path.dirname(os.path.dirname(wire))))
            record["kimi_wire"] = wire
            if turn.get("base_wire") is None or session != record.get("kimi_session"):
                turn["base_wire"] = 0
            record["kimi_session"] = session
        final, ended, offset = adapters.kimi_turn_end(record["kimi_wire"], turn.get("scan_wire") or turn.get("base_wire") or 0)
        if final is not None:
            turn["kimi_final"] = final
        turn["scan_wire"] = offset
        if ended:
            turn["kimi_ended"] = True
        if turn.get("kimi_ended") and (state or {}).get("agent_status") in ("idle", "done") \
                and not adapter.busy(self.screen(record)):
            self.end_turn(record, "done", turn.get("kimi_final"))
            return True
        return False

    def turn_settle(self, record: dict, adapter: adapters.Adapter, state: dict | None, screen: str) -> None:
        """No end signal, but the CLI sits idle: an interrupt, or a missed hook."""
        turn = record["turn"]
        status = (state or {}).get("agent_status")
        idle = status in ("idle", "done") and not adapter.busy(screen)
        if not idle:
            turn.pop("idle_since", None)
            return
        if turn.get("background"):
            # The CLI ended its turn with background work still running and
            # normally comes back on its own when it finishes. Do not wait forever.
            since = turn.setdefault("idle_since", time.time())
            if time.time() - since > 600:
                self.end_turn(record, "done", turn.get("interim"),
                              "Background work it started may still be running.")
            return
        if not turn.get("confirmed") and not turn.get("stop_requested"):
            return
        since = turn.setdefault("idle_since", time.time())
        if time.time() - since < (3.0 if turn.get("stop_requested") else SETTLE_SECONDS):
            return
        if turn.get("stop_requested"):
            self.end_turn(record, "interrupted", turn.get("interim"), "Interrupted by herd stop.")
        else:
            self.end_turn(record, "interrupted", turn.get("interim"),
                          "The CLI went idle without reporting a final answer (interrupted?).")

    def agent_gone(self, record: dict) -> None:
        turn = record.get("turn") or {}
        if turn and turn.get("status") not in TERMINAL:
            self.end_turn(record, "exited", turn.get("interim"), "The CLI exited.")
        record["status"] = "exited"
        record["gone_at"] = time.time()
        self.queue = [d for d in self.queue if d["to"] != record["id"]]
        self.save_queue()
        self.save_agent(record)
        log(f"{record['id']} exited")
        self.release_slots(record["id"], "it exited")
        self.release_ports(record["id"])
        if record["tier"] == "sub" and record.get("pane"):
            snap = resources.snapshot()
            kids = resources.children_map(snap)
            try:
                herdr.pane_close(record["pane"])
            except herdr.HerdrError:
                pass
            if record.get("shell_pid"):
                threading.Thread(target=resources.kill_tree, args=(snap, kids, record["shell_pid"]),
                                 daemon=True).start()

    # --- delivery ------------------------------------------------------------------------------------------

    def enqueue(self, to: str, text: str, kind: str, turn: int | None = None, mid: str | None = None) -> None:
        self.queue.append({"id": paths.new_id("d"), "to": to, "text": text, "type": kind, "turn": turn,
                           "mid": mid, "created": time.time(), "sent": None, "attempts": 0})
        self.save_queue()

    def process_queue(self) -> None:
        heads: dict[str, dict] = {}
        for delivery in self.queue:
            if delivery["type"] == "steer":
                record = self.agents.get(delivery["to"])
                if record:
                    self.deliver_steer(record, delivery)
                continue
            heads.setdefault(delivery["to"], delivery)
        for to, delivery in heads.items():
            record = self.agents.get(to)
            if record is None or record["status"] == "exited":
                self.drop(delivery, "recipient is gone")
                continue
            if record.get("stub"):
                delivery["done"] = True  # the selftest parent has no CLI to deliver to
                continue
            if record["status"] != "ready" and record["tier"] == "sub":
                continue
            if delivery["sent"] is None:
                if delivery["type"] == "prompt" and record["tier"] == "sub" and self.at_running_cap(record):
                    continue
                self.try_send(record, delivery)
            else:
                self.confirm(record, delivery)
        self.queue = [d for d in self.queue if not d.get("done")]
        self.save_queue()

    def at_running_cap(self, record: dict) -> bool:
        """Account rate limits: at most N turns of one CLI run at once (agents.toml [running])."""
        cap = self.cfg.running.get(record["kind"], 0)
        if cap <= 0:
            return False
        running = sum(1 for r in self.agents.values() if r is not record and r["kind"] == record["kind"]
                      and r["tier"] == "sub" and (r.get("turn") or {}).get("status") == "running")
        if running >= cap:
            key = ("running-cap", record["id"], (record.get("turn") or {}).get("n"))
            if key not in self.warned:
                self.warned[key] = time.time()
                log(f"{record['id']} waits: {running} {record['kind']} turns already running (cap {cap})")
            return True
        return False

    def ready_for_input(self, record: dict) -> bool:
        state = self.hstate(record)
        if state is None:
            return False
        if state.get("agent_status") not in ("idle", "done", "unknown"):
            return False
        adapter = adapters.get(record["kind"])
        screen = self.screen(record)
        stuck = adapters.halt(screen)
        if stuck in adapters.USER_HALTS:
            self.note_quota(record, stuck, screen)
            self.notify_user(record, stuck, screen)
        if adapter.busy(screen) or stuck:
            return False
        empty = self.input_empty(record)
        if empty is None:
            # A subagent has no human typing into it; a main agent might.
            return record["tier"] == "sub"
        if empty and record["tier"] == "main" and record["status"] == "starting":
            record["status"] = "ready"
            self.save_agent(record)
        return empty

    def try_send(self, record: dict, delivery: dict) -> None:
        if not self.ready_for_input(record):
            return
        state = self.hstate(record) or {}
        delivery["base_seq"] = state.get("state_change_seq", 0)
        delivery["base_events"] = len(self.events.get(record["id"], []))
        if record.get("kimi_wire"):
            try:
                delivery["base_wire"] = os.path.getsize(record["kimi_wire"])
            except OSError:
                delivery["base_wire"] = 0
        try:
            herdr.prompt(record["herdr"], delivery["text"])
        except herdr.HerdrError as exc:
            log(f"deliver to {record['id']} failed: {exc}")
            delivery["attempts"] += 1
            if delivery["attempts"] > 3:
                self.drop(delivery, str(exc))
            return
        delivery["sent"] = time.time()
        delivery["attempts"] += 1
        if delivery["type"] == "prompt" and record.get("turn") and record["turn"]["n"] == delivery.get("turn"):
            turn = record["turn"]
            turn["base_events"] = delivery["base_events"]
            turn["base_wire"] = delivery.get("base_wire")
            turn["scan_wire"] = delivery.get("base_wire")
        log(f"delivered {delivery['type']} to {record['id']} ({len(delivery['text'])} chars)")

    def started(self, record: dict, delivery: dict) -> bool:
        state = self.hstate(record) or {}
        if state.get("state_change_seq", 0) > delivery.get("base_seq", 0) and \
                state.get("agent_status") in ("working", "blocked"):
            return True
        for event in self.events.get(record["id"], [])[delivery.get("base_events", 0):]:
            if event.get("event") in ("UserPromptSubmit", "Stop", "StopFailure"):
                return True
        if record.get("kimi_wire") and adapters.kimi_prompt_seen(record["kimi_wire"], delivery.get("base_wire") or 0):
            return True
        return adapters.get(record["kind"]).busy(self.screen(record))

    def confirm(self, record: dict, delivery: dict) -> None:
        if delivery["type"] == "command":
            # Slash commands start no turn; done once the input box is empty again.
            if time.time() - delivery["sent"] >= 2.0 and self.input_empty(record):
                delivery["done"] = True
            elif time.time() - delivery["sent"] > 20:
                delivery["done"] = True
                log(f"command {delivery['text']!r} to {record['id']}: no confirmation")
            return
        if self.started(record, delivery):
            delivery["done"] = True
            if delivery["type"] == "prompt" and record.get("turn") and record["turn"]["n"] == delivery.get("turn"):
                record["turn"]["status"] = "running"
                record["turn"]["confirmed"] = True
                self.save_agent(record)
                self.publish_turn(record)
            if delivery.get("mid") and delivery["mid"] in self.messages:
                self.messages[delivery["mid"]]["status"] = "delivered"
                self.save_message(self.messages[delivery["mid"]])
            return
        if time.time() - delivery["sent"] < CONFIRM_SECONDS:
            return
        adapter = adapters.get(record["kind"])
        screen = self.screen(record)
        if self.input_empty(record) is False and not delivery.get("enter_sent"):
            # The paste landed but its Enter did not.
            herdr.pane_send_keys(record["pane"], "enter")
            delivery["enter_sent"] = True
            delivery["sent"] = time.time()
            return
        if delivery["attempts"] >= 3:
            self.drop(delivery, "the CLI never started a turn for it")
            return
        log(f"resending to {record['id']}: no turn started")
        delivery["sent"] = None
        delivery.pop("enter_sent", None)

    def deliver_steer(self, record: dict, delivery: dict) -> None:
        state = self.hstate(record) or {}
        if state.get("agent_status") == "blocked":
            return
        try:
            herdr.prompt(record["herdr"], delivery["text"])
            delivery["done"] = True
        except herdr.HerdrError as exc:
            delivery["attempts"] += 1
            if delivery["attempts"] > 3:
                self.drop(delivery, str(exc))

    def drop(self, delivery: dict, why: str) -> None:
        delivery["done"] = True
        log(f"dropped {delivery['type']} to {delivery['to']}: {why}")
        record = self.agents.get(delivery["to"])
        if delivery["type"] == "prompt" and record and record.get("turn") and record["turn"]["n"] == delivery.get("turn"):
            self.end_turn(record, "error", None, f"herd could not deliver the prompt: {why}.")
        if delivery.get("mid") and delivery["mid"] in self.messages:
            message = self.messages[delivery["mid"]]
            message["status"] = f"undeliverable: {why}"
            self.save_message(message)
            sender = self.agents.get(message.get("from") or "")
            if sender and sender["status"] != "exited":
                self.enqueue(sender["id"], f"[herd] your message {message['id']} to {message['to']} "
                                           f"could not be delivered: {why}.", "notice")

    # --- housekeeping ----------------------------------------------------------------------------------------

    def sync_skills(self) -> None:
        """Keep Claude Code's links and agy's copies of ~/.agents/skills current (the user's own config only)."""
        if paths.CONFIG_DIR != paths.DEFAULT_CONFIG_DIR:
            return  # selftest and other scratch configs keep their hands off the real skill folders
        try:
            done, notes = skills.sync()
        except OSError as exc:
            log(f"skill sync failed: {exc}")
            return
        for line in done:
            log(f"skills: {line}")
        if notes != getattr(self, "skill_notes", None):
            for line in notes:
                log(f"skills: left alone: {line}")
            self.skill_notes = notes

    def touch_runtime(self) -> None:
        """macOS's daily cleanup removes /tmp files untouched for three days."""
        for root, _dirs, files in os.walk(paths.RUNTIME):
            for name in files:
                try:
                    os.utime(os.path.join(root, name))
                except OSError:
                    pass

    def gc(self) -> None:
        now = time.time()
        if now - getattr(self, "touched", 0) > 12 * 3600:
            self.touched = now
            threading.Thread(target=self.touch_runtime, daemon=True).start()
        for record in list(self.agents.values()):
            if record["status"] == "exited":
                self.agents.pop(record["id"], None)
                continue
            if record["tier"] != "sub":
                continue
            parent = self.agents.get(record.get("parent") or "")
            if parent is None or parent["status"] == "exited":
                turn = record.get("turn") or {}
                idle_since = turn.get("ended") or record["created"]
                if turn.get("status") in TERMINAL or not turn:
                    if now - idle_since > ORPHAN_IDLE_SECONDS:
                        self.close_agent(record, "closed: its parent is gone")


def main() -> int:
    paths.ensure_runtime()
    Broker().run()
    return 0
