"""The `herd` command. Agents and the user both use it; it talks to the broker
through request files, so it works inside any CLI's sandbox."""

from __future__ import annotations

import argparse
import json
import os
import shlex
import subprocess
import sys
import time

from . import config, herdr, paths
from .adapters import USER_HALTS

TERMINAL = {"done", "interrupted", "error", "exited"}
EXIT = {"done": 0, "interrupted": 3, "error": 4, "exited": 6}


class HerdError(RuntimeError):
    pass


# --- broker plumbing ---------------------------------------------------------------


def broker_alive() -> bool:
    beat = paths.read_json(paths.rt("broker.json"), {}) or {}
    return time.time() - float(beat.get("ts") or 0) < 6.0


def ensure_broker(start: bool = True) -> None:
    if broker_alive():
        return
    if not start:
        raise HerdError("the herd broker is not running; ask your user to run: herd up")
    try:
        herdr.ensure_server()
    except (herdr.HerdrError, OSError) as exc:
        raise HerdError(f"cannot reach herdr to start the broker ({exc}); ask your user to run: herd up") from None
    paths.ensure_runtime()
    note = paths.read_json(paths.rt("broker-pane.json"), {}) or {}
    pane = note.get("pane")
    if pane:
        try:
            fg = herdr.foreground(pane)
            if fg and fg[0] not in herdr.SHELLS:
                pane = None  # something else runs there; do not type into it
        except herdr.HerdrError:
            pane = None
    if not pane:
        env = {"HERD_RUNTIME": paths.RUNTIME, "HERD_SESSION": paths.SESSION, "HERD_CONFIG": paths.CONFIG_DIR}
        _, pane = herdr.workspace_create(os.path.expanduser("~"), "herd broker", env, focus=False)
        paths.atomic_write_json(paths.rt("broker-pane.json"), {"pane": pane})
        time.sleep(1.0)
    # Restart on crash; a second broker exits at once on the lock.
    # pane run types its words into the shell unquoted, so pass one quoted line.
    loop = f"while :; do {shlex.quote(paths.herd_bin())} _broker; sleep 2; done"
    herdr.pane_run(pane, [f"sh -c {shlex.quote(loop)}"])
    deadline = time.monotonic() + 20
    while time.monotonic() < deadline:
        time.sleep(0.5)
        if broker_alive():
            return
    raise HerdError(f"the broker did not start; see {paths.rt('broker.log')} and herdr pane {pane}")


def agents_to_reopen() -> list[str]:
    """Agents herd had running, from the copies kept outside /tmp (see Broker.save_agent)."""
    folder = os.path.join(paths.CONFIG_DIR, "agents")
    found = []
    for name in sorted(os.listdir(folder)) if os.path.isdir(folder) else []:
        record = paths.read_json(os.path.join(folder, name), {}) if name.endswith(".json") else {}
        if record.get("status") not in (None, "exited") and not record.get("stub"):
            found.append(record["id"])
    return found


def request(op: str, args: dict | None = None, timeout: float = 30.0, start: bool | None = None) -> dict | list:
    # Anyone who can reach herdr may start the broker; inside a sandbox that
    # cannot, the error tells the agent to ask its user for `herd up`.
    ensure_broker(start=True if start is None else start)
    rid = paths.new_id("r")
    body = {
        "id": rid,
        "op": op,
        "args": args or {},
        "caller": {"herd_id": os.environ.get("HERD_ID"), "pane": os.environ.get("HERDR_PANE_ID"), "pid": os.getpid()},
    }
    paths.atomic_write_json(paths.rt("req", f"{rid}.json"), body)
    resp_path = paths.rt("resp", f"{rid}.json")
    deadline = time.monotonic() + timeout
    checked = time.monotonic()
    while time.monotonic() < deadline:
        response = paths.read_json(resp_path)
        if response is not None:
            try:
                os.remove(resp_path)
            except OSError:
                pass
            if not response.get("ok"):
                raise HerdError(response.get("error") or "request failed")
            return response.get("result")
        if time.monotonic() - checked > 5:
            checked = time.monotonic()
            if not broker_alive():
                raise HerdError("the herd broker stopped; ask your user to run: herd up")
        time.sleep(0.05)
    raise HerdError(f"no answer from the broker within {timeout:.0f}s")


def read_text(args_text: list[str]) -> str:
    if args_text:
        return " ".join(args_text)
    if not sys.stdin.isatty():
        return sys.stdin.read()
    raise HerdError("give the text as an argument or on stdin (heredoc)")


def err(message: str) -> None:
    print(message, file=sys.stderr, flush=True)


# --- waiting -------------------------------------------------------------------------


def wait_turn(agent_id: str, name: str, n: int, timeout: float | None) -> int:
    path = paths.rt("turns", f"{paths.key(agent_id)}.json")
    deadline = time.monotonic() + timeout if timeout else None
    checked = time.monotonic()
    while True:
        turn = paths.read_json(path) or {}
        if turn.get("n") == n:
            status = turn.get("status")
            if status in TERMINAL:
                took = int((turn.get("ended") or time.time()) - turn.get("started", time.time()))
                note = f" {turn['note']}" if turn.get("note") else ""
                err(f"[herd] {name} turn {n}: {status} after {took}s.{note}")
                try:
                    with open(turn.get("message_path") or "", encoding="utf-8") as handle:
                        sys.stdout.write(handle.read())
                except OSError:
                    pass
                sys.stdout.write("\n")
                return EXIT.get(status, 1)
            blocked = turn.get("blocked")
            if blocked:
                err(f"[herd] {name} is blocked ({blocked['kind']}): {blocked['advice']}.")
                err("Screen:\n" + (blocked.get("screen") or ""))
                if blocked["kind"] in USER_HALTS:
                    err(f"\nThis needs your user; tell them. Once it is answered, resume with: herd wait {name}")
                else:
                    err(f"\nAnswer with: herd answer {name} <keys>   then resume waiting with: herd wait {name}")
                return 5
        if deadline and time.monotonic() > deadline:
            err(f"[herd] {name} is still on turn {n}; resume waiting with: herd wait {name}")
            return 124
        if time.monotonic() - checked > 10:
            checked = time.monotonic()
            if not broker_alive():
                err("[herd] the broker stopped; ask your user to run: herd up, then: herd wait " + name)
                return 1
        time.sleep(0.5)


def wait_reply(mid: str, to: str, timeout: float | None) -> int:
    path = paths.rt("mail", f"{mid}.json")
    deadline = time.monotonic() + timeout if timeout else None
    while True:
        message = paths.read_json(path) or {}
        if message.get("reply") is not None:
            err(f"[herd] reply from {to} to {mid}:")
            print(message["reply"])
            return 0
        status = str(message.get("status") or "")
        if status.startswith("undeliverable"):
            err(f"[herd] {mid} to {to}: {status}")
            return 4
        if deadline and time.monotonic() > deadline:
            err(f"[herd] no reply from {to} yet; the reply will be delivered to you when it comes ({mid})")
            return 124
        time.sleep(1.0)


# --- formatting -------------------------------------------------------------------------


def short_path(path: str | None) -> str:
    home = os.path.expanduser("~")
    return ("~" + path[len(home):]) if path and path.startswith(home) else (path or "")


def fmt_main(row: dict) -> str:
    you = " (you)" if row.get("you") else ""
    head = f"{row['id']}{you}  [{row['kind']}, {row['state']}]  {short_path(row.get('project'))}"
    lines = [head]
    if row.get("charter"):
        lines.append(f"    charter: {row['charter']}")
    if row.get("doing"):
        lines.append(f"    doing:   {row['doing']}")
    return "\n".join(lines)


def fmt_sub(row: dict, indent: str = "") -> str:
    turn = f"turn {row['turn']} {row['turn_status']}" if row.get("turn") else "no turn"
    if row.get("turn_elapsed"):
        turn += f" {row['turn_elapsed']}"
    if row.get("blocked"):
        turn += f" BLOCKED({row['blocked']})"
    line = f"{indent}{row['name']}  [{row['profile']}, {row['state']}]  {turn}"
    if row.get("description"):
        line += f"\n{indent}    {row['description']}"
    if row.get("doing"):
        line += f"\n{indent}    doing: {row['doing']}"
    return line


def print_tree(nodes: list[dict], depth: int = 0) -> None:
    for node in nodes:
        indent = "    " * depth
        if node["tier"] == "main":
            print(indent + fmt_main(node).replace("\n", "\n" + indent))
        else:
            print(fmt_sub(node, indent + "└ "))
        print_tree(node.get("children") or [], depth + 1)


def print_top(snap: dict) -> None:
    from .resources import human, short_count
    m = snap.get("machine") or {}
    if m:
        load = "/".join(f"{x:.1f}" for x in m["load"])
        print(f"machine  {m['cores']} cores, load {load} | memory {m['memory_free_pct']}% free "
              f"({m['pressure']}), swap {human(m['swap_used'])}/{human(m['swap_total'])} | "
              f"disk {human(m['disk_free'])} free of {human(m['disk_total'])}")
    extra = snap.get("extra") or {}
    if m:
        notes = [f"memory compressed {human(m.get('compressed', 0))}"]
        if extra.get("time_wait") is not None:
            notes.append(f"TCP TIME_WAIT {extra['time_wait']}" + (" (ephemeral ports running out)"
                                                                  if extra["time_wait"] > 5000 else ""))
        if extra.get("idle") is not None:
            idle = extra["idle"]
            notes.append("you are at the keyboard" if idle < 60 else f"you have been away {idle // 60} min")
        print("         " + " | ".join(notes))
    if snap.get("outside"):
        print("outside  busy outside herd: " + ", ".join(
            f"{o['name']}" + (f"×{o['count']}" if o["count"] > 1 else "") + f" {o['cpu']:.0f}%"
            for o in snap["outside"]))
    if snap.get("gate"):
        print(f"!! new subagents and heavy-work slots are on hold: {snap['gate']}")
    if snap.get("quiet_hold"):
        print("!! a quiet slot (timing-sensitive run) is waiting or running: new build slots wait for it")
    for kind, hold in (snap.get("quota") or {}).items():
        print(f"!! {kind}: account limit hit (seen by {hold['agent']}: {hold['text']}); new {kind} subagents wait")
    for pool, info in (snap.get("slots") or {}).items():
        used = sum(h["weight"] for h in info["holders"]) + len(info["unleased"])
        held = ", ".join(f"{h['agent']} ({h['label'] or 'no label'}, {int((time.time() - h['since']) / 60)}m)"
                         for h in info["holders"]) or "none"
        line = f"slots    {pool}: {used}/{info['capacity']} in use: {held}"
        if info["unleased"]:
            line += f"; heavy without a slot: {', '.join(info['unleased'])}"
        if info["waiting"]:
            line += f"; waiting: {', '.join(w['agent'] for w in info['waiting'])}"
        print(line)
    rows = snap.get("agents") or []
    if rows:
        print(f"\n{'agent':34} {'state':8} {'cpu':>6} {'memory':>8} {'tokens in/out':>15}  work")
        for r in sorted(rows, key=lambda r: (r["id"].split("/")[0], r["tier"] != "main", r["id"])):
            name = ("  " if r["tier"] == "sub" else "") + r["id"] + (f" (+{r['subagents']} subagents)" if r.get("subagents") else "")
            tok = r.get("tokens") or {}
            tokens = f"{short_count(tok.get('in', 0))}/{short_count(tok.get('out', 0))}" if tok else "-"
            work = ", ".join(f"{w['name']}" + (f"×{w['count']}" if w["count"] > 1 else "") + f" {w['cpu']:.0f}%"
                             for w in r.get("work") or [] if w["cpu"] >= 5) or ""
            print(f"{name[:34]:34} {str(r['state'])[:8]:8} {r['cpu']:5.0f}% {human(r['rss']):>8} {tokens:>15}  {work}")
    print_ports(snap, header=True)
    if snap.get("leftovers"):
        print("\nleft behind by agents that are gone")
        for x in snap["leftovers"]:
            print(f"  {x['name']} (pid {x['pid']}, {x['cpu']:.0f}% cpu, {human(x['rss'])}) from {x['agent']}")
    owned = {main: {d: size for d, size in dirs.items() if size} for main, dirs in (snap.get("target_dirs") or {}).items()}
    owned = {main: dirs for main, dirs in owned.items() if dirs}
    if owned:
        print("\ncargo target dirs by workspace")
        for main, dirs in owned.items():
            print(f"  {main}: " + ", ".join(f"{short_path(d)} {human(size)}" for d, size in
                                             sorted(dirs.items(), key=lambda x: -x[1])))
    sizes = snap.get("build_sizes") or {}
    shown = [f"{short_path(p)} " + ", ".join(f"{k} {human(v)}" for k, v in sorted(d.items(), key=lambda x: -x[1]))
             for p, d in sizes.items() if d]
    if shown:
        print("\nbuild output  " + " | ".join(shown))


def print_ports(snap: dict, header: bool = False) -> None:
    leases = snap.get("ports") or []
    listening = [(r["id"], r["ports"]) for r in snap.get("agents") or [] if r.get("ports")]
    if not leases and not listening:
        if not header:
            print("(no leased ports; no agent is listening on a port)")
        return
    if header:
        print("\nports")
    for lease in leases:
        print(f"  {lease['port']:>5}  leased by {lease['agent']}" + (f" ({lease['label']})" if lease["label"] else ""))
    for agent_id, ports in listening:
        print(f"  {', '.join(map(str, ports))}  listening under {agent_id}")


def cmd_slot(ns) -> int:
    if ns.action == "list":
        snap = request("top")
        print_top({"slots": snap.get("slots"), "gate": snap.get("gate")})
        return 0
    if ns.action == "release":
        result = request("slot_release", {"pool": ns.pool})
        err(f"[herd] released {result['released']} slot(s)")
        return 0
    pool = ns.pool or "build"
    view = request("slot_acquire", {"pool": pool, "label": ns.label, "weight": ns.weight, "waiter_pid": os.getpid()})
    deadline = time.monotonic() + ns.timeout if ns.timeout else None
    told = None
    while not view["granted"]:
        holders = ", ".join(f"{h['agent']} ({h['label'] or 'no label'})" for h in view["holders"]) or "nobody"
        status = (f"waiting for a {pool} slot: position {view['position']}, {len(view['holders'])}/{view['capacity']} "
                  f"held by {holders}" + (f"; heavy without a slot: {', '.join(view['unleased'])}" if view["unleased"] else "")
                  + (f"; on hold: {view['gate']}" if view["gate"] else "")
                  + (f"; {view['hold']}" if view.get("hold") else ""))
        if status != told:
            err(f"[herd] {status}")
            told = status
        if deadline and time.monotonic() > deadline:
            request("slot_release", {"pool": pool})
            err(f"[herd] gave up waiting for a {pool} slot")
            return 124
        time.sleep(2.0)
        view = request("slot_acquire", {"pool": pool, "label": ns.label, "weight": ns.weight,
                                        "waiter_pid": os.getpid()})
    jobs = f" Keep it to {view['jobs']} parallel jobs (CARGO_BUILD_JOBS={view['jobs']}, make -j{view['jobs']})." \
        if view.get("jobs") else ""
    err(f"[herd] {pool} slot granted.{jobs} Run the work now, then: herd slot release {pool}")
    return 0


# --- commands -------------------------------------------------------------------------------


def cmd_start(kind: str, ns) -> int:
    ensure_broker(start=True)
    args = {"kind": kind, "name": ns.name, "charter": ns.charter, "cwd": os.path.abspath(ns.C or os.getcwd()),
            "extra": ns.extra, "resume": ns.resume}
    result = request("start_main", args, timeout=180)
    err(f"[herd] {result['id']} started ({kind}) in pane {result['pane']}"
        + (f", resuming conversation {result['resumed']}" if result.get("resumed") else ""))
    if result.get("charter") and not ns.charter:
        err(f"[herd] charter kept from last time: {result['charter']}")
    if ns.no_attach:
        return 0
    socket = os.environ.get("HERDR_SOCKET_PATH", "")
    if os.environ.get("HERDR_ENV") == "1":
        if socket.endswith(f"/sessions/{paths.SESSION}/herdr.sock"):
            return 0  # already inside the herd session; the new tab is focused
        err(f"[herd] attach with: herdr session attach {paths.SESSION}")
        return 0
    os.execvp(herdr.herdr_path(), [herdr.herdr_path(), "session", "attach", paths.SESSION])
    return 0


def main(argv: list[str] | None = None) -> int:
    argv = list(sys.argv[1:] if argv is None else argv)
    if argv[:1] == ["_hook"]:
        from . import hook
        return hook.main(argv[1] if len(argv) > 1 else "unknown")
    if argv[:1] == ["_broker"]:
        from . import broker
        return broker.main()
    if argv[:1] == ["_selftest_parent"]:
        try:
            request("selftest_parent", {"cwd": argv[1] if len(argv) > 1 else os.getcwd()})
        except HerdError as exc:
            err(f"herd: {exc}")
            return 1
        return 0

    parser = argparse.ArgumentParser(prog="herd", description="Coding agents on this machine, in one herdr session.")
    sub = parser.add_subparsers(dest="cmd", required=True)

    for kind in config.KINDS:
        p = sub.add_parser(kind, help=f"start a {kind} main agent here and attach")
        p.add_argument("--name", help="address other agents use (default: the directory name)")
        p.add_argument("--charter", help="what this session is responsible for")
        p.add_argument("-C", help="project directory (default: current)")
        p.add_argument("--no-attach", action="store_true")
        p.add_argument("--resume", action="store_true",
                       help="reopen this agent's previous conversation (its charter is kept either way)")
        p.add_argument("extra", nargs=argparse.REMAINDER, help="-- extra CLI arguments")

    p = sub.add_parser("up", help="start the herdr session and the broker (it reopens agents a restart took down)")
    p.add_argument("--reopen-only", action="store_true",
                   help="only when herd has agents to reopen (a new Ghostty window runs this)")
    sub.add_parser("doctor", help="check the install, CLIs, logins, broker and disk")
    p = sub.add_parser("top", help="what the machine has left and which agent uses what")
    p.add_argument("--json", action="store_true")
    p = sub.add_parser("slot", help="take or give back a machine-wide slot for heavy work (builds, test suites)")
    p.add_argument("action", nargs="?", choices=["acquire", "release", "list"], default="list")
    p.add_argument("pool", nargs="?", default=None, help="slot pool (default: build)")
    p.add_argument("--label", default="", help="what you are about to run, e.g. 'cargo test --workspace'")
    p.add_argument("--weight", type=int, default=1, help="slots it needs (a run that uses every core: 2)")
    p.add_argument("--timeout", type=float, help="give up waiting after this many seconds")
    p = sub.add_parser("port", help="lease a free TCP port (test servers, stores), so agents never collide")
    p.add_argument("action", nargs="?", choices=["lease", "release", "list"], default="list")
    p.add_argument("port", nargs="?", type=int, help="release: this port (default: all yours)")
    p.add_argument("--label", default="", help="what will listen there, e.g. 'redis for gate tests'")
    p.add_argument("--prefer", type=int, help="take this port if it is free")
    p.add_argument("--range", default="20000-29999", help="where to look (default 20000-29999)")
    p = sub.add_parser("selftest", help="run every CLI through herd for real, in a separate session")
    p.add_argument("kinds", nargs="*", help="limit to these CLIs (default: all installed)")
    p.add_argument("--keep", action="store_true", help="keep the selftest session afterwards")
    p.add_argument("--no-mains", action="store_true", help="skip starting main agents")
    p.add_argument("--no-restart", action="store_true", help="skip stopping herdr under running agents")
    sub.add_parser("attach", help="attach to the herd session")
    p = sub.add_parser("tree", help="every agent, as a tree")
    p.add_argument("--json", action="store_true")
    p = sub.add_parser("skills", help="the shared skills in ~/.agents/skills and how each CLI gets them")
    p.add_argument("action", nargs="?", choices=["list", "sync"], default="list",
                   help="sync: link them for Claude Code and copy them for agy")
    p.add_argument("--dry-run", action="store_true", help="with sync: show what would change")
    p = sub.add_parser("install", help="install skills, hooks, config and the permission rule")
    p.add_argument("--yes", action="store_true")
    p = sub.add_parser("profiles", help="subagent profiles and what each suits")
    p.add_argument("--json", action="store_true")

    p = sub.add_parser("me", help="show or set your charter and what you are doing")
    p.add_argument("--charter")
    p.add_argument("--doing")
    p.add_argument("--json", action="store_true")
    p = sub.add_parser("peers", help="main agents, with their charters")
    p.add_argument("query", nargs="*")
    p.add_argument("--json", action="store_true")
    p = sub.add_parser("find", help="main agents whose name, charter or doing match")
    p.add_argument("query", nargs="+")
    p.add_argument("--json", action="store_true")
    p = sub.add_parser("tell", help="one-way message to a main agent")
    p.add_argument("to")
    p.add_argument("text", nargs="*")
    p = sub.add_parser("ask", help="question to a main agent; waits for the reply")
    p.add_argument("to")
    p.add_argument("text", nargs="*")
    p.add_argument("--no-wait", action="store_true")
    p.add_argument("--timeout", type=float)
    p = sub.add_parser("reply", help="answer a question you received")
    p.add_argument("id")
    p.add_argument("text", nargs="*")
    p = sub.add_parser("inbox", help="messages to and from you")
    p.add_argument("id", nargs="?")
    p.add_argument("--json", action="store_true")

    p = sub.add_parser("spawn", help="start a subagent with a first prompt")
    p.add_argument("profile")
    p.add_argument("-n", "--name", required=True)
    p.add_argument("-d", "--description", default="")
    p.add_argument("-C", help="working directory (default: yours)")
    p.add_argument("--no-wait", action="store_true")
    p.add_argument("--timeout", type=float)
    p.add_argument("text", nargs="*")
    p = sub.add_parser("send", help="next prompt to a subagent (it keeps its context)")
    p.add_argument("name")
    p.add_argument("text", nargs="*")
    p.add_argument("--no-wait", action="store_true")
    p.add_argument("--timeout", type=float)
    p = sub.add_parser("wait", help="wait for a subagent's current turn")
    p.add_argument("name")
    p.add_argument("--timeout", type=float)
    p = sub.add_parser("result", help="a finished turn's final message")
    p.add_argument("name")
    p.add_argument("--turn", type=int)
    p = sub.add_parser("steer", help="add a note to a subagent's running turn")
    p.add_argument("name")
    p.add_argument("text", nargs="*")
    p = sub.add_parser("stop", help="interrupt a subagent's turn (keeps its context)")
    p.add_argument("name")
    p = sub.add_parser("close", help="end a subagent")
    p.add_argument("name")
    p = sub.add_parser("ls", help="your subagents")
    p.add_argument("--json", action="store_true")
    p = sub.add_parser("peek", help="the bottom of a subagent's screen")
    p.add_argument("name")
    p.add_argument("--lines", type=int, default=30)
    p = sub.add_parser("answer", help="send keys (and text) to a subagent's dialog")
    p.add_argument("name")
    p.add_argument("keys", nargs="*")
    p.add_argument("--text")

    if argv and argv[0] in config.KINDS and "--" in argv:
        cut = argv.index("--")
        ns = parser.parse_args(argv[:cut])
        ns.extra = argv[cut + 1:]
    else:
        ns = parser.parse_args(argv)
        if getattr(ns, "extra", None) and ns.extra[:1] == ["--"]:
            ns.extra = ns.extra[1:]

    try:
        return dispatch(ns)
    except HerdError as exc:
        err(f"herd: {exc}")
        return 1
    except herdr.HerdrError as exc:
        err(f"herd: herdr: {exc}")
        return 1
    except KeyboardInterrupt:
        return 130


def cmd_skills(ns) -> int:
    from . import skills
    if ns.action == "sync":
        done, notes = skills.sync(dry_run=ns.dry_run)
        for line in done:
            print(("would " if ns.dry_run else "") + line)
        for line in notes:
            print(f"left alone: {line}")
        if not done and not notes:
            print(f"every CLI already has the skills in {skills.SOURCE}")
        return 0
    rows = skills.table()
    if not rows:
        print(f"no skills in {skills.SOURCE}")
        return 0
    clis = list(rows[0][1])
    width = max(len(name) for name, _ in rows) + 2
    print("skill".ljust(width) + "  ".join(c.split(" (")[0].ljust(10) for c in clis))
    for name, cells in rows:
        print(name.ljust(width) + "  ".join(cells[c].ljust(10) for c in clis))
    actions, notes = skills.plan()
    pending = [a for a in actions if a["op"] not in ("adopt", "forget")]
    if pending:
        print(f"\n{len(pending)} change(s) pending; run herd skills sync")
    for line in notes:
        print(f"note: {line}")
    return 0


def dispatch(ns) -> int:
    cmd = ns.cmd
    if cmd in config.KINDS:
        return cmd_start(cmd, ns)
    if cmd == "up":
        if ns.reopen_only and not agents_to_reopen():
            err(f"[herd] {time.strftime('%Y-%m-%d %H:%M')}: no agents to reopen")
            return 0
        ensure_broker(start=True)
        err(f"[herd] broker running; watch with: herdr session attach {paths.SESSION}")
        return 0
    if cmd == "attach":
        ensure_broker(start=True)  # a fresh broker reopens agents a herdr restart took down
        os.execvp(herdr.herdr_path(), [herdr.herdr_path(), "session", "attach", paths.SESSION])
    if cmd == "top":
        snap = request("top")
        if ns.json:
            print(json.dumps(snap, ensure_ascii=False, indent=1))
        else:
            print_top(snap)
        return 0
    if cmd == "slot":
        return cmd_slot(ns)
    if cmd == "port":
        if ns.action == "lease":
            low, high = (int(x) for x in ns.range.split("-", 1))
            lease = request("port_lease", {"label": ns.label, "prefer": ns.prefer, "low": low, "high": high})
            print(lease["port"])
            err(f"[herd] port {lease['port']} leased; give it back with: herd port release {lease['port']}")
            return 0
        if ns.action == "release":
            result = request("port_release", {"port": ns.port})
            err(f"[herd] released {result['released']} port(s)")
            return 0
        snap = request("top")
        print_ports(snap)
        return 0
    if cmd == "doctor":
        from . import doctor
        return doctor.main()
    if cmd == "selftest":
        from . import selftest
        return selftest.main(ns.kinds, ns.keep, not ns.no_mains, not ns.no_restart)
    if cmd == "skills":
        return cmd_skills(ns)
    if cmd == "install":
        from . import install
        return install.main(ns.yes)
    if cmd == "tree":
        nodes = request("tree")
        if ns.json:
            print(json.dumps(nodes, ensure_ascii=False, indent=1))
        elif not nodes:
            print("(no agents)")
        else:
            print_tree(nodes)
        return 0
    if cmd == "profiles":
        rows = request("profiles")
        if ns.json:
            print(json.dumps(rows, ensure_ascii=False, indent=1))
        for row in rows:
            print(f"{row['name']}  ({row['kind']})\n    {row['use']}")
        return 0
    if cmd == "me":
        row = request("me", {"charter": ns.charter, "doing": ns.doing})
        if ns.json:
            print(json.dumps(row, ensure_ascii=False, indent=1))
        else:
            print(fmt_main(row) if row["tier"] == "main" else fmt_sub(row))
        return 0
    if cmd in ("peers", "find"):
        rows = request("peers", {"query": " ".join(ns.query)})
        if ns.json:
            print(json.dumps(rows, ensure_ascii=False, indent=1))
        elif not rows:
            print("(no matching main agents)")
        for row in rows if not ns.json else []:
            print(fmt_main(row))
        return 0
    if cmd in ("tell", "ask"):
        body = read_text(ns.text)
        wait = cmd == "ask" and not ns.no_wait
        result = request(cmd, {"to": ns.to, "body": body, "waiter_pid": os.getpid() if wait else None})
        if not wait:
            err(f"[herd] {cmd} {result['id']} queued for {result['to']}"
                + ("; the reply will be delivered to you" if cmd == "ask" else ""))
            return 0
        return wait_reply(result["id"], result["to"], ns.timeout)
    if cmd == "reply":
        result = request("reply", {"id": ns.id, "body": read_text(ns.text)})
        err(f"[herd] reply to {result['id']} sent to {result['delivered_to']}")
        return 0
    if cmd == "inbox":
        result = request("inbox", {"id": ns.id})
        if ns.json or ns.id:
            if ns.id and not ns.json:
                print(f"{result['id']} from {result['from']} to {result['to']}"
                      f"{' (question)' if result.get('ask') else ''}:\n\n{result['body']}")
                if result.get("reply") is not None:
                    print(f"\n--- reply:\n\n{result['reply']}")
            else:
                print(json.dumps(result, ensure_ascii=False, indent=1))
            return 0
        for row in result:
            kind = "question" if row["ask"] else "message"
            replied = " (replied)" if row["replied"] else ""
            print(f"{row['id']}  {kind} {row['from']} -> {row['to']}  {row['status']}{replied}\n    {row['preview']}")
        return 0
    if cmd == "spawn":
        prompt = read_text(ns.text)
        wait = not ns.no_wait
        result = request("spawn", {"profile": ns.profile, "name": ns.name, "description": ns.description,
                                   "cwd": os.path.abspath(ns.C) if ns.C else None, "prompt": prompt,
                                   "waiter_pid": os.getpid() if wait else None}, timeout=60)
        if not wait:
            err(f"[herd] {result['name']} starting; its answer will be delivered to you")
            return 0
        return wait_turn(result["id"], result["name"], result["turn"], ns.timeout)
    if cmd == "send":
        body = read_text(ns.text)
        wait = not ns.no_wait
        result = request("send", {"name": ns.name, "prompt": body, "waiter_pid": os.getpid() if wait else None})
        if not wait:
            err(f"[herd] sent to {result['name']} (turn {result['turn']}); its answer will be delivered to you")
            return 0
        return wait_turn(result["id"], result["name"], result["turn"], ns.timeout)
    if cmd == "wait":
        result = request("wait", {"name": ns.name, "waiter_pid": os.getpid()})
        return wait_turn(result["id"], result["name"], result["turn"], ns.timeout)
    if cmd == "result":
        result = request("result", {"name": ns.name, "turn": ns.turn})
        print(result["message"])
        return 0
    if cmd == "steer":
        request("steer", {"name": ns.name, "prompt": read_text(ns.text)})
        err(f"[herd] note queued for {ns.name}'s running turn")
        return 0
    if cmd == "stop":
        result = request("stop", {"name": ns.name})
        err(f"[herd] interrupting {result['stopped']}; {result['note']}")
        return 0
    if cmd == "close":
        result = request("close", {"name": ns.name})
        err(f"[herd] closed {result['closed']}")
        return 0
    if cmd == "ls":
        rows = request("ls")
        if ns.json:
            print(json.dumps(rows, ensure_ascii=False, indent=1))
        elif not rows:
            print("(no subagents)")
        for row in rows if not ns.json else []:
            print(fmt_sub(row))
        return 0
    if cmd == "peek":
        result = request("peek", {"name": ns.name, "lines": ns.lines})
        print(fmt_sub(result["agent"]))
        print("---")
        print(result["screen"])
        return 0
    if cmd == "answer":
        result = request("answer", {"name": ns.name, "keys": ns.keys, "text": ns.text}, timeout=20)
        print(result["screen"])
        return 0
    raise HerdError(f"unknown command {cmd}")


if __name__ == "__main__":
    sys.exit(main())
