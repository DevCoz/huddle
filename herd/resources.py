"""Resource accounting: what each agent uses, and what the machine has left.

Measured on macOS (2026-11-19): every CLI herd drives runs its commands as
descendants of the pane's shell (Codex directly under its TUI process, Kimi
through bash, Grok and agy through zsh), so a process tree rooted at the
pane's shell attributes builds and test runs to the agent that started them.
"""

from __future__ import annotations

import json
import os
import shutil
import subprocess
import time

BUILD_DIRS = ("target", "node_modules", ".next", "dist", "build", ".venv", ".gradle", "DerivedData", ".turbo")


# --- processes ---------------------------------------------------------------------


def snapshot() -> dict[int, tuple[int, int, float, str]]:
    """pid -> (ppid, rss bytes, %cpu, command name) for every process."""
    try:
        out = subprocess.run(["ps", "-axo", "pid=,ppid=,rss=,%cpu=,comm="], capture_output=True, text=True,
                             timeout=10).stdout
    except (OSError, subprocess.TimeoutExpired):
        return {}
    rows: dict[int, tuple[int, int, float, str]] = {}
    for line in out.splitlines():
        parts = line.split(None, 4)
        if len(parts) < 5:
            continue
        try:
            rows[int(parts[0])] = (int(parts[1]), int(parts[2]) * 1024, float(parts[3]),
                                   os.path.basename(parts[4].strip()))
        except ValueError:
            continue
    return rows


def children_map(snap: dict) -> dict[int, list[int]]:
    kids: dict[int, list[int]] = {}
    for pid, (ppid, *_rest) in snap.items():
        kids.setdefault(ppid, []).append(pid)
    return kids


def descendants(snap: dict, kids: dict, root: int) -> list[int]:
    out, stack = [], list(kids.get(root, []))
    while stack:
        pid = stack.pop()
        out.append(pid)
        stack.extend(kids.get(pid, []))
    return out


# The agents themselves: counted separately from the work they start.
AGENT_PROCESSES = {"claude", "codex", "kimi", "kimi-code", "grok", "agy", "codex-code-mode-host", "node_repl",
                   "zsh", "bash", "sh", "-zsh", "-bash"}


def usage(snap: dict, kids: dict, shell_pid: int | None) -> dict:
    """CPU and memory of everything under one pane, plus its busiest work processes."""
    if not shell_pid or shell_pid not in snap:
        return {"cpu": 0.0, "rss": 0, "procs": 0, "work": []}
    pids = descendants(snap, kids, shell_pid)
    cpu = sum(snap[p][2] for p in pids)
    rss = sum(snap[p][1] for p in pids)
    work: dict[str, list[float]] = {}
    for p in pids:
        name = snap[p][3]
        if name in AGENT_PROCESSES:
            continue
        entry = work.setdefault(name, [0, 0.0, 0])
        entry[0] += 1
        entry[1] += snap[p][2]
        entry[2] += snap[p][1]
    top = sorted(([n, c, cpu_, r] for n, (c, cpu_, r) in work.items()), key=lambda x: (-x[2], -x[3]))[:3]
    return {"cpu": round(cpu, 1), "rss": rss, "procs": len(pids),
            "work": [{"name": n, "count": c, "cpu": round(cp, 1), "rss": r} for n, c, cp, r in top]}


def kill_tree(snap: dict, kids: dict, root: int, grace: float = 3.0) -> int:
    """SIGTERM everything under root, then SIGKILL what remains. Returns how many were signalled."""
    import signal
    pids = descendants(snap, kids, root)
    for pid in pids:
        try:
            os.kill(pid, signal.SIGTERM)
        except OSError:
            pass
    deadline = time.monotonic() + grace
    while time.monotonic() < deadline and any(_alive(p) for p in pids):
        time.sleep(0.2)
    for pid in pids:
        if _alive(pid):
            try:
                os.kill(pid, signal.SIGKILL)
            except OSError:
                pass
    return len(pids)


def _alive(pid: int) -> bool:
    try:
        os.kill(pid, 0)
    except OSError:
        return False
    return True


def herd_processes(session: str) -> dict[int, str]:
    """pid -> HERD_ID for every process started under a herd agent of this session.

    The environment survives what the process tree does not: a server started
    with `nohup ... &` is reparented to launchd once its shell exits, but it
    still carries HERD_ID and HERD_SESSION. Reading every process's
    environment takes about 40 ms.
    """
    try:
        out = subprocess.run(["ps", "eww", "-ax", "-o", "pid=,command="], capture_output=True, text=True,
                             timeout=10).stdout
    except (OSError, subprocess.TimeoutExpired):
        return {}
    marker = f" HERD_SESSION={session} "
    found = {}
    for line in out.splitlines():
        if marker not in line + " " or " HERD_ID=" not in line:
            continue
        pid, _, rest = line.strip().partition(" ")
        agent = rest.split(" HERD_ID=", 1)[1].split(" ", 1)[0]
        try:
            found[int(pid)] = agent
        except ValueError:
            continue
    return found


def usage_of(snap: dict, pids) -> dict:
    """CPU and memory of a set of processes, plus the busiest work among them."""
    pids = [p for p in set(pids) if p in snap]
    work: dict[str, list[float]] = {}
    for p in pids:
        name = snap[p][3]
        if name in AGENT_PROCESSES:
            continue
        entry = work.setdefault(name, [0, 0.0, 0])
        entry[0] += 1
        entry[1] += snap[p][2]
        entry[2] += snap[p][1]
    top = sorted(([n, c, cp, r] for n, (c, cp, r) in work.items()), key=lambda x: (-x[2], -x[3]))[:3]
    return {"cpu": round(sum(snap[p][2] for p in pids), 1), "rss": sum(snap[p][1] for p in pids), "procs": len(pids),
            "work": [{"name": n, "count": c, "cpu": round(cp, 1), "rss": r} for n, c, cp, r in top]}


def kill_pids(pids, grace: float = 3.0) -> int:
    import signal
    pids = list(pids)
    for pid in pids:
        try:
            os.kill(pid, signal.SIGTERM)
        except OSError:
            pass
    deadline = time.monotonic() + grace
    while time.monotonic() < deadline and any(_alive(p) for p in pids):
        time.sleep(0.2)
    for pid in pids:
        if _alive(pid):
            try:
                os.kill(pid, signal.SIGKILL)
            except OSError:
                pass
    return len(pids)


def rust_target_dirs(pids: list[int]) -> dict[int, str]:
    """pid -> cargo target dir, read from rustc's --out-dir (".../target/debug/deps")."""
    if not pids:
        return {}
    try:
        out = subprocess.run(["ps", "-o", "pid=,args=", "-p", ",".join(map(str, pids[:200]))],
                             capture_output=True, text=True, timeout=10).stdout
    except (OSError, subprocess.TimeoutExpired):
        return {}
    found = {}
    for line in out.splitlines():
        parts = line.strip().split(None, 1)
        if len(parts) < 2 or "--out-dir" not in parts[1]:
            continue
        path = parts[1].split("--out-dir", 1)[1].strip().split(" ", 1)[0].strip("'\"")
        root = cargo_target_root(path)
        try:
            found[int(parts[0])] = os.path.realpath(root)
        except ValueError:
            continue
    return found


def cargo_target_root(out_dir: str) -> str:
    """The target dir of a rustc --out-dir: <target>[/<triple>]/<profile>/{deps,build/...,examples}."""
    parts = out_dir.rstrip("/").split("/")
    for i in range(len(parts) - 1, 1, -1):
        if parts[i] in ("deps", "build", "examples", "incremental"):
            cut = i - 1  # drop the profile ("debug", "release", or a custom one)
            if cut > 1 and any(marker in parts[cut - 1] for marker in ("-apple-", "-linux-", "-unknown-", "-windows-")):
                cut -= 1  # and a target triple above it
            return "/".join(parts[:cut]) or out_dir
    return out_dir


def listening_ports() -> dict[int, list[int]]:
    """pid -> TCP ports it listens on."""
    try:
        out = subprocess.run(["lsof", "-nP", "-iTCP", "-sTCP:LISTEN", "-F", "pn"], capture_output=True, text=True,
                             timeout=20).stdout
    except (OSError, subprocess.TimeoutExpired):
        return {}
    ports: dict[int, list[int]] = {}
    pid = None
    for line in out.splitlines():
        if line.startswith("p"):
            pid = int(line[1:])
        elif line.startswith("n") and pid is not None:
            try:
                port = int(line.rsplit(":", 1)[1])
            except (ValueError, IndexError):
                continue
            if port not in ports.setdefault(pid, []):
                ports[pid].append(port)
    return ports


def port_in_use(port: int) -> bool:
    import socket
    for family, host in ((socket.AF_INET, "127.0.0.1"), (socket.AF_INET6, "::1")):
        try:
            with socket.socket(family, socket.SOCK_STREAM) as sock:
                sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
                sock.bind((host, port))
        except OSError:
            return True
    return False


def time_wait() -> int:
    """TCP connections in TIME_WAIT: thousands mean the ephemeral port range is running out."""
    try:
        out = subprocess.run(["netstat", "-an", "-p", "tcp"], capture_output=True, text=True, timeout=10).stdout
    except (OSError, subprocess.TimeoutExpired):
        return 0
    return out.count("TIME_WAIT")


def user_idle_seconds() -> int | None:
    """Seconds since the last keyboard or mouse input (HIDIdleTime)."""
    try:
        out = subprocess.run(["ioreg", "-c", "IOHIDSystem", "-d", "4"], capture_output=True, text=True,
                             timeout=10).stdout
    except (OSError, subprocess.TimeoutExpired):
        return None
    for line in out.splitlines():
        if '"HIDIdleTime"' in line:
            try:
                return int(line.split("=")[1].strip()) // 1_000_000_000
            except (ValueError, IndexError):
                return None
    return None


def outside(snap: dict, kids: dict, roots: list[int], min_cpu: float = 30.0) -> list[dict]:
    """Busy processes not under any herd agent: other sessions, system daemons, the user's apps."""
    inside = set()
    for root in roots:
        if root:
            inside.add(root)
            inside.update(descendants(snap, kids, root))
    groups: dict[str, list[float]] = {}
    for pid, (_ppid, rss, cpu, name) in snap.items():
        if pid in inside or cpu < 1.0:
            continue
        entry = groups.setdefault(name, [0, 0.0, 0])
        entry[0] += 1
        entry[1] += cpu
        entry[2] += rss
    busy = [{"name": n, "count": c, "cpu": round(cp, 1), "rss": r} for n, (c, cp, r) in groups.items() if cp >= min_cpu]
    return sorted(busy, key=lambda x: -x["cpu"])[:5]


# --- the machine -------------------------------------------------------------------------


def _sysctl(name: str) -> str:
    try:
        return subprocess.run(["sysctl", "-n", name], capture_output=True, text=True, timeout=5).stdout.strip()
    except (OSError, subprocess.TimeoutExpired):
        return ""


def machine() -> dict:
    load = os.getloadavg()
    disk = shutil.disk_usage(os.path.expanduser("~"))
    swap = _sysctl("vm.swapusage")  # "total = 9216.00M  used = 7491.38M  free = ..."

    def megabytes(label: str) -> int:
        try:
            return int(float(swap.split(label + " = ")[1].split("M")[0]) * 1024 * 1024)
        except (IndexError, ValueError):
            return 0

    try:
        free_pct = int(_sysctl("kern.memorystatus_level") or 0)
    except ValueError:
        free_pct = 0
    try:
        pressure = int(_sysctl("kern.memorystatus_vm_pressure_level") or 1)
    except ValueError:
        pressure = 1
    try:
        memory = int(_sysctl("hw.memsize") or 0)
    except ValueError:
        memory = 0
    try:
        compressed = int(_sysctl("vm.compressor_bytes_used") or 0)
    except ValueError:
        compressed = 0
    return {
        "compressed": compressed,
        "cores": os.cpu_count() or 1,
        "load": [round(x, 2) for x in load],
        "memory": memory,
        "memory_free_pct": free_pct,
        "pressure": {1: "normal", 2: "warn", 4: "critical"}.get(pressure, str(pressure)),
        "swap_used": megabytes("used"),
        "swap_total": megabytes("total"),
        "disk_free": disk.free,
        "disk_total": disk.total,
        "ts": time.time(),
    }


def build_dirs(project: str) -> dict[str, int]:
    """Sizes of the usual build-output and dependency folders at the top of a project."""
    sizes = {}
    for name in BUILD_DIRS:
        path = os.path.join(project, name)
        if not os.path.isdir(path):
            continue
        try:
            out = subprocess.run(["du", "-sk", path], capture_output=True, text=True, timeout=120).stdout
            sizes[name] = int(out.split()[0]) * 1024
        except (OSError, subprocess.TimeoutExpired, ValueError, IndexError):
            continue
    return sizes


# --- tokens ---------------------------------------------------------------------------------


def tokens(kind: str, state: dict, source: str | None) -> dict:
    """Cumulative tokens of one agent's session: {"in": n, "out": n}.

    `state` persists between calls (offsets, running totals, seen ids) so an
    append-only log is read once, however large it grows.
    """
    if not source or not os.path.exists(source):
        return {"in": state.get("in", 0), "out": state.get("out", 0)}
    if state.get("source") != source:
        state.clear()
        state.update(source=source, offset=0, **{"in": 0, "out": 0})
    if kind == "grok":
        folder = source if os.path.isdir(source) else os.path.dirname(source)
        try:
            with open(os.path.join(folder, "usage.json"), encoding="utf-8") as handle:
                session = json.load(handle).get("session") or {}
            state["in"], state["out"] = session.get("inputTokens", 0), session.get("outputTokens", 0)
        except (OSError, ValueError):
            pass
        return {"in": state["in"], "out": state["out"]}
    if kind == "codex":
        # Cumulative totals: the last token_count event is the answer.
        try:
            size = os.path.getsize(source)
            with open(source, "rb") as handle:
                handle.seek(max(0, size - 400_000))
                tail = handle.read().decode("utf-8", "replace")
        except OSError:
            return {"in": state["in"], "out": state["out"]}
        for line in reversed(tail.splitlines()):
            if '"token_count"' not in line:
                continue
            try:
                total = ((json.loads(line).get("payload") or {}).get("info") or {}).get("total_token_usage") or {}
            except ValueError:
                continue
            if total:
                state["in"], state["out"] = total.get("input_tokens", 0), total.get("output_tokens", 0)
                break
        return {"in": state["in"], "out": state["out"]}
    # Claude, Kimi, agy: per-message usage in an append-only JSONL; read what is new.
    try:
        with open(source, "rb") as handle:
            handle.seek(state.get("offset", 0))
            data = handle.read()
    except OSError:
        return {"in": state["in"], "out": state["out"]}
    end = data.rfind(b"\n")
    if end < 0:
        return {"in": state["in"], "out": state["out"]}
    seen = state.setdefault("seen", [])
    for raw in data[: end + 1].splitlines():
        if b"usage" not in raw and b"_tokens" not in raw:
            continue
        try:
            row = json.loads(raw)
        except ValueError:
            continue
        if kind == "claude":
            message = row.get("message") or {}
            use = message.get("usage")
            if row.get("type") != "assistant" or not use:
                continue
            ident = message.get("id")
            if ident in seen:  # one reply can be logged once per content block
                continue
            seen.append(ident)
            del seen[:-200]
            state["in"] += (use.get("input_tokens", 0) + use.get("cache_creation_input_tokens", 0)
                            + use.get("cache_read_input_tokens", 0))
            state["out"] += use.get("output_tokens", 0)
        elif kind == "kimi":
            use = row.get("usage") if row.get("type") == "usage.record" else None
            if use:
                state["in"] += use.get("inputOther", 0) + use.get("inputCacheRead", 0) + use.get("inputCacheCreation", 0)
                state["out"] += use.get("output", 0)
        elif kind == "agy":
            if row.get("type") == "PLANNER_RESPONSE" and "output_tokens" in row:
                state["in"] += row.get("input_tokens", 0) + row.get("cache_read_tokens", 0)
                state["out"] += row.get("output_tokens", 0)
    state["offset"] = state.get("offset", 0) + end + 1
    return {"in": state["in"], "out": state["out"]}


def human(n: float) -> str:
    for unit in ("B", "KB", "MB", "GB", "TB"):
        if abs(n) < 1024 or unit == "TB":
            return f"{n:.0f}{unit}" if unit in ("B", "KB", "MB") else f"{n:.1f}{unit}"
        n /= 1024
    return str(n)


def short_count(n: int) -> str:
    return f"{n / 1_000_000:.1f}M" if n >= 1_000_000 else (f"{n / 1000:.0f}k" if n >= 1000 else str(n))
