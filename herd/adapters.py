"""Per-CLI knowledge: launch arguments, hooks, screens, dialogs, final answers.

Everything here was measured against the installed CLIs on 2026-11-19
(claude-code with Opus 5.5, codex-cli 0.170.0, kimi-code 2.x with K3.1 Pro,
grok 1.0.89, agy 1.5.12); herd selftest re-checks them. A profile is only arguments; what a CLI
looks like and where it records its answers is code, written once per kind.
"""

from __future__ import annotations

import glob
import json
import os
import re
import time

from . import paths

# Turn-ending dialogs and banners, matched against the bottom of the screen
# only, where every TUI draws them, so report text cannot trip them.
HALTS = (
    ("capacity", re.compile(r"Selected model is at capacity", re.I)),
    ("usage-limit", re.compile(r"usage limit reset available|hit your usage limit|usage limit reached|"
                               r"You've hit your limit|Claude usage limit", re.I)),
    ("quota", re.compile(r"quota will reset|subscription\?tab=quota|quota (?:has been )?exhausted", re.I)),
    ("compaction", re.compile(r"Compact and continue", re.I)),
    ("hooks-review", re.compile(r"Hooks need review", re.I)),
    ("trust", re.compile(r"Trust this folder\?|Do you trust the contents of this directory|"
                         r"Is this a project you created or one you trust", re.I)),
    ("login", re.compile(r"Click here to authenticate|paste the authorization code", re.I)),
    ("approval", re.compile(r"Approve once|Approve for this session|Do you want to proceed\?|"
                            r"Allow this|requires approval|Allow access to this file\?|"
                            r"Yes, and always allow|No, and always deny|No, deny access", re.I)),
    ("swarm-approvals", re.compile(r"Start a swarm task with approvals on\?", re.I)),
    ("upgrade", re.compile(r"Update now", re.I)),
)

HALT_ADVICE = {
    "capacity": "the model is at capacity and the turn was dropped; wait, then send a short follow-up describing what is on disk",
    "usage-limit": "the account hit its usage limit; nothing resumes until it resets. Tell your user",
    "quota": "the account's quota is exhausted; nothing resumes until it resets. Tell your user",
    "compaction": "the CLI asks whether to compact an idle session; close this subagent and spawn a fresh one",
    "hooks-review": "Codex asks to trust herd's hooks (first time only). Your user must answer it in the herd session (option 2, 'Trust all and continue')",
    "trust": "the CLI asks whether to trust this directory. Only your user can decide that",
    "resources": "herd stopped starting new subagents and granting heavy-work slots: disk or memory is low (herd top, herd doctor)",
    "login": "the CLI's sign-in expired and it asks your user to authenticate in a browser",
    "approval": "the CLI wants a permission answer; read the screen and answer within your task's authority (herd answer), or stop it",
    "swarm-approvals": "Kimi is not in Ask When Needed; close this subagent and spawn it again",
    "upgrade": "an upgrade dialog; answer 'herd answer <name> 2 enter' to skip it",
    "blocked": "a dialog waits for an answer; read it with herd peek and answer within your task's authority (herd answer)",
}

# Dialogs only the user may answer: the agent reports them and waits.
USER_HALTS = {"hooks-review", "trust", "usage-limit", "quota", "login"}

CLIP = re.compile(r"… \[\+\d+ chars\]\s*$")
SGR = re.compile(r"\x1b\[([0-9;]*)m")
ESCAPE = re.compile(r"\x1b\[[0-9;?]*[A-Za-z]")


def undim(line: str) -> str:
    """The characters of an ANSI line that are not drawn dim (SGR 2).

    Claude Code draws its placeholder and its suggested next prompt dim in the
    input box; text a person typed is drawn normally.
    """
    out: list[str] = []
    dim = False
    pos = 0
    for match in SGR.finditer(line):
        if not dim:
            out.append(line[pos:match.start()])
        params = [p for p in match.group(1).split(";") if p] or ["0"]
        for param in params:
            if param == "2":
                dim = True
            elif param in ("0", "22"):
                dim = False
        pos = match.end()
    if not dim:
        out.append(line[pos:])
    return ESCAPE.sub("", "".join(out))


def bottom(screen: str, lines: int = 14) -> str:
    rows = [row for row in screen.splitlines() if row.strip()]
    return "\n".join(rows[-lines:])


def halt(screen: str) -> str | None:
    tail = bottom(screen)
    for name, pattern in HALTS:
        if pattern.search(tail):
            return name
    return None


class Adapter:
    kind = ""
    herdr_kind = ""
    interrupt = ("esc",)
    hooks = True            # herd's hook reports turn ends
    instructions_flag = True  # identity can be injected at launch (flag or hook)
    steer_mid_turn = True     # text sent during a turn joins that turn
    busy_pattern: re.Pattern | None = None

    # --- launch ---------------------------------------------------------------

    def launch_args(self, base: list[str], identity: str | None) -> list[str]:
        return list(base)

    def resume_args(self, session_id: str) -> list[str]:
        """Arguments that reopen a previous conversation (prepended to the rest)."""
        return []

    def first_message(self, identity: str | None, body: str) -> str:
        """Kinds without a launch-time instruction flag get the identity here."""
        if identity and not self.instructions_flag:
            return f"{identity}\n\n---\n\n{body}"
        return body

    def startup_gate(self, screen: str, trusted: bool) -> tuple[str, list[list[str]]] | None:
        """(gate, key batches) for a startup prompt herd may answer, else None."""
        return None

    # --- startup mode (for CLIs that may not apply their --mode flag) -------------

    def wanted_mode(self, args: list[str]) -> str | None:
        """The mode the launch arguments ask for, when herd has to make sure of it."""
        return None

    def startup_log_path(self, agent_id: str) -> str | None:
        """Where the CLI should write its log, so herd can tell when its startup is over."""
        return None

    def startup_log_args(self, path: str) -> list[str]:
        return []

    def startup_done(self, log_path: str | None) -> bool:
        """Whether the CLI has finished applying its own settings (account, saved mode)."""
        return True

    def current_mode(self, screen: str) -> str | None:
        return None

    def mode_step(self, screen: str, wanted: str) -> list[str] | None:
        """Keys that move one step toward the wanted mode; [] when there; None when it cannot tell."""
        return []

    # --- screen ------------------------------------------------------------------

    def busy(self, screen: str) -> bool:
        return bool(self.busy_pattern and self.busy_pattern.search(bottom(screen, 8)))

    wants_ansi = False  # input_empty needs the ANSI screen (styles), not plain text

    def input_empty(self, screen: str, ansi: str | None = None) -> bool | None:
        """True: nothing typed. False: something typed. None: cannot tell."""
        return None

    # --- answers -------------------------------------------------------------------

    def full_message(self, record: dict, event: dict) -> str | None:
        """The turn's final answer given its Stop event, unclipped where possible."""
        message = event.get("last_message")
        return message if isinstance(message, str) else None


# --- Claude Code -------------------------------------------------------------------


class Claude(Adapter):
    kind = herdr_kind = "claude"
    busy_pattern = re.compile(r"esc to interrupt", re.I)
    wants_ansi = True

    def resume_args(self, session_id):
        return ["--resume", session_id]

    def launch_args(self, base, identity):
        args = list(base) + ["--settings", claude_settings_path()]
        if identity:
            args += ["--append-system-prompt", identity]
        return args

    def startup_gate(self, screen, trusted):
        if "Yes, I trust this folder" in screen and trusted:
            # "No, exit" is preselected; the second row trusts.
            return "trust", [["down"], ["enter"]]
        return None

    def input_empty(self, screen, ansi=None):
        if ansi:
            # The rules may be drawn dim too, so find them in the plain text and
            # drop dim characters only from the input rows between them.
            raw = ansi.splitlines()
            plain = [ESCAPE.sub("", row) for row in raw]
            rows = [undim(row) for row in raw]
        else:
            plain = rows = screen.splitlines()
        rules = [i for i, row in enumerate(plain) if row.strip() and set(row.strip()) <= {"─"}]
        if len(rules) < 2:
            return None
        top, end = rules[-2], rules[-1]
        shown = [row.replace("\xa0", " ").strip() for row in plain[top + 1 : end]]
        body = [row.replace("\xa0", " ").strip() for row in rows[top + 1 : end]]
        if not shown or not shown[0].startswith("❯"):
            return None
        first = body[0].lstrip("❯").strip()
        rest = [row for row in body[1:] if row]
        if rest:
            return False
        return first == "" or first.startswith('Try "')

    def full_message(self, record, event):
        message = event.get("last_message")
        if isinstance(message, str) and message:
            return message
        return claude_transcript_tail(event.get("transcript_path"))


def claude_transcript_tail(path: str | None) -> str | None:
    if not path or not os.path.exists(path):
        return None
    last = None
    with open(path, encoding="utf-8", errors="replace") as handle:
        for line in handle:
            try:
                row = json.loads(line)
            except ValueError:
                continue
            if row.get("type") != "assistant":
                continue
            content = (row.get("message") or {}).get("content") or []
            texts = [part.get("text", "") for part in content if isinstance(part, dict) and part.get("type") == "text"]
            if texts:
                last = "".join(texts)
    return last


# --- Codex ------------------------------------------------------------------------------


CODEX_HOOK_EVENTS = ("SessionStart", "UserPromptSubmit", "Stop")


class Codex(Adapter):
    kind = herdr_kind = "codex"
    busy_pattern = re.compile(r"esc to interrupt|systems are thinking a bit more|Waiting for agents", re.I)

    def resume_args(self, session_id):
        return ["resume", session_id]  # a subcommand: must come first

    def launch_args(self, base, identity):
        args = list(base)
        # The hook command must never vary: Codex trusts a hook by the hash of
        # its definition, so a fixed string is reviewed once.
        command = f"{paths.herd_bin()} _hook codex"
        for event in CODEX_HOOK_EVENTS:
            args += ["-c", f'hooks.{event}=[{{hooks=[{{type="command",command={json.dumps(command)}}}]}}]']
        if identity:
            args += ["-c", f"developer_instructions={json.dumps(identity)}"]
        return args

    def startup_gate(self, screen, trusted):
        if "Update now" in screen and "Skip" in screen:
            return "upgrade", [["2"], ["enter"]]
        if "Hooks need review" in screen and "Trust all and continue" in screen:
            found = re.search(r"(\d+) hooks? (?:is|are) new or changed", screen)
            pending = int(found.group(1)) if found else None
            ours = codex_untrusted_herd_hooks()
            if ours == 0 and pending:
                # herd's hooks are trusted; the rest come from elsewhere. Run
                # without them rather than trust hooks herd did not write.
                return "hooks-skip-foreign", [["3"], ["enter"]]
            if pending is not None and pending > ours:
                return "hooks-trust-with-foreign", [["2"], ["enter"]]
            return "hooks-trust", [["2"], ["enter"]]
        if trusted and ("Trust this folder?" in screen or "Do you trust the contents" in screen) \
                and "Trust and continue" in screen:
            return "trust", [["1"], ["enter"]]
        return None

    def input_empty(self, screen, ansi=None):
        tail = bottom(screen, 6)
        if "tab to queue message" in tail:
            return False
        if "? for shortcuts" in tail:
            return True
        return None

    def full_message(self, record, event):
        message = event.get("last_message")
        if isinstance(message, str) and message:
            return message
        return codex_rollout_tail(event.get("transcript_path"))


CODEX_SNAKE = {"SessionStart": "session_start", "UserPromptSubmit": "user_prompt_submit", "Stop": "stop"}


def codex_hook_keys() -> list[str]:
    return [f"/<session-flags>/config.toml:{CODEX_SNAKE[event]}:0:0" for event in CODEX_HOOK_EVENTS]


def codex_trust_state() -> dict[str, str]:
    """Codex's recorded trust hashes for the hook slots herd's hooks occupy."""
    import tomllib
    try:
        with open(os.path.expanduser("~/.codex/config.toml"), "rb") as handle:
            state = (tomllib.load(handle).get("hooks") or {}).get("state") or {}
    except (OSError, ValueError):
        return {}
    return {key: (state.get(key) or {}).get("trusted_hash", "") for key in codex_hook_keys()}


def codex_trust_record_path() -> str:
    # About ~/.codex/config.toml, which every herd session shares: one place.
    return os.path.expanduser("~/.config/herd/codex-hook-trust.json")


def codex_untrusted_herd_hooks() -> int:
    """How many of herd's Codex hooks Codex will ask about.

    Codex keys trust by slot and stores a hash of the definition, which herd
    cannot compute. herd records the hashes Codex wrote after it trusted
    herd's own hooks, for the command string in use; a slot whose hash
    differs (or a command that changed) counts as untrusted.
    """
    record = paths.read_json(codex_trust_record_path(), {}) or {}
    current = codex_trust_state()
    if record.get("command") != f"{paths.herd_bin()} _hook codex":
        return len(current)
    known = record.get("hashes") or {}
    return sum(1 for key, value in current.items() if not value or value != known.get(key))


def codex_record_trust() -> None:
    paths.atomic_write_json(codex_trust_record_path(),
                            {"command": f"{paths.herd_bin()} _hook codex", "hashes": codex_trust_state()})


def codex_rollout_tail(path: str | None) -> str | None:
    if not path or not os.path.exists(path):
        return None
    last = None
    with open(path, encoding="utf-8", errors="replace") as handle:
        for line in handle:
            if '"task_complete"' not in line:
                continue
            try:
                payload = json.loads(line).get("payload") or {}
            except ValueError:
                continue
            if payload.get("type") == "task_complete" and payload.get("last_agent_message"):
                last = payload["last_agent_message"]
    return last


# --- Kimi ---------------------------------------------------------------------------------


class Kimi(Adapter):
    kind = herdr_kind = "kimi"
    hooks = False
    instructions_flag = False
    busy_pattern = re.compile(r"[⠀-⣿]\s*(?:Working|thinking)…|Agent Swarm", re.I)
    INPUT = re.compile(r"^\s*│\s*>(.*?)│\s*$")

    def resume_args(self, session_id):
        return ["-S", session_id]

    def launch_args(self, base, identity):
        args = list(base)
        if "-m" not in args and "--model" not in args:
            # Kimi rewrites its process title to "kimi-code" inside the memory
            # of its original argv. With a short command line ("kimi -y") the
            # title is cut to "kimi-co" and herdr no longer recognizes the
            # process (measured on kimi 2.6.3). Naming the model explicitly
            # keeps the argv long enough and changes nothing else.
            args += ["-m", kimi_default_model()]
        return args

    def startup_gate(self, screen, trusted):
        if trusted and "Trust this folder?" in screen and "Trust and continue" in screen:
            return "trust", [["enter"]]
        return None

    def input_empty(self, screen, ansi=None):
        for row in reversed(screen.splitlines()):
            found = self.INPUT.match(row)
            if found:
                return found.group(1).strip() == ""
        return None


def kimi_default_model() -> str:
    import tomllib
    try:
        with open(os.path.expanduser("~/.kimi-code/config.toml"), "rb") as handle:
            return tomllib.load(handle).get("default_model") or "kimi-code/k3.1-pro"
    except (OSError, ValueError):
        return "kimi-code/k3.1-pro"


def kimi_wire_path(session_value: str | None) -> str | None:
    """agents/main/wire.jsonl for herdr's reported Kimi session ("session_<uuid>")."""
    if not session_value:
        return None
    hits = glob.glob(os.path.expanduser(f"~/.kimi-code/sessions/*/{session_value}/agents/main/wire.jsonl"))
    return hits[0] if hits else None


def kimi_wire_for_cwd(cwd: str, since: float) -> str | None:
    """Fallback when herdr has no session id: the newest session for this cwd."""
    best = None
    for state_path in glob.glob(os.path.expanduser("~/.kimi-code/sessions/*/session_*/state.json")):
        try:
            if os.path.getmtime(state_path) < since - 5:
                continue
            with open(state_path, encoding="utf-8") as handle:
                state = json.load(handle)
        except (OSError, ValueError):
            continue
        if os.path.realpath(state.get("cwd") or "") != os.path.realpath(cwd):
            continue
        wire = os.path.join(os.path.dirname(state_path), "agents", "main", "wire.jsonl")
        if os.path.exists(wire) and (best is None or os.path.getmtime(wire) > os.path.getmtime(best)):
            best = wire
    return best


def kimi_turn_end(path: str, offset: int) -> tuple[str | None, bool, int]:
    """(final text, ended, new offset): scan the main agent's wire log after offset.

    A turn's answer is the text of the step whose finishReason is end_turn.
    """
    try:
        with open(path, "rb") as handle:
            handle.seek(offset)
            data = handle.read()
    except OSError:
        return None, False, offset
    end = data.rfind(b"\n")
    if end < 0:
        return None, False, offset
    texts: dict[tuple, list[str]] = {}
    final = None
    ended = False
    for raw in data[: end + 1].splitlines():
        try:
            row = json.loads(raw)
        except ValueError:
            continue
        if row.get("type") != "context.append_loop_event":
            continue
        event = row.get("event") or {}
        ident = (event.get("turnId"), event.get("step"))
        if event.get("type") == "content.part" and (event.get("part") or {}).get("type") == "text":
            texts.setdefault(ident, []).append(event["part"].get("text", ""))
        elif event.get("type") == "step.end" and event.get("finishReason") == "end_turn":
            final = "".join(texts.get(ident, []))
            ended = True
    return final, ended, offset + end + 1


def kimi_prompt_seen(path: str, offset: int) -> bool:
    try:
        with open(path, "rb") as handle:
            handle.seek(offset)
            return b'"turn.prompt"' in handle.read()
    except OSError:
        return False


# --- Grok -----------------------------------------------------------------------------------


class Grok(Adapter):
    kind = herdr_kind = "grok"
    interrupt = ("ctrl+c",)  # Esc does not interrupt a Grok turn
    busy_pattern = re.compile(r"Ctrl\+c:cancel", re.I)
    INPUT = re.compile(r"^\s*│\s*❯(.*?)│\s*$")

    def resume_args(self, session_id):
        return ["-r", session_id]

    def launch_args(self, base, identity):
        args = list(base)
        if identity:
            args += ["--rules", identity]
        return args

    def startup_gate(self, screen, trusted):
        if trusted and "Do you trust the contents of this directory?" in screen:
            return "trust", [["y"]]
        return None

    def input_empty(self, screen, ansi=None):
        for row in reversed(screen.splitlines()):
            found = self.INPUT.match(row)
            if found:
                return found.group(1).strip() == ""
        return None

    def full_message(self, record, event):
        message = event.get("last_message")
        if isinstance(message, str) and message and not CLIP.search(message):
            return message
        return grok_history_tail(event.get("transcript_path")) or message


def grok_history_tail(path: str | None) -> str | None:
    """Last assistant text in a Grok session (the hook clips at 32K)."""
    if not path:
        return None
    folder = path if os.path.isdir(path) else os.path.dirname(path)
    history = os.path.join(folder, "chat_history.jsonl")
    if not os.path.exists(history):
        return None
    last = None
    with open(history, encoding="utf-8", errors="replace") as handle:
        for line in handle:
            try:
                row = json.loads(line)
            except ValueError:
                continue
            if row.get("type") != "assistant":
                continue
            content = row.get("content")
            if isinstance(content, str) and content.strip():
                last = content
            elif isinstance(content, list):
                texts = [p.get("text", "") for p in content if isinstance(p, dict) and p.get("type") == "text"]
                if any(texts):
                    last = "".join(texts)
    return last


# --- Antigravity CLI (agy) -------------------------------------------------------------------


class Agy(Adapter):
    """Antigravity CLI. Measured on agy 1.5.12 (2026-11-19).

    Its hooks come from ~/.gemini/config/hooks.json (herd install merges a
    "herd" entry). SessionStart fires with the first prompt of a conversation
    and may inject steps, which is how herd gives a subagent its identity; Stop
    fires per turn with terminationReason but no answer text, so the answer is
    read from the transcript. Text sent mid-turn is queued as the next turn.
    """

    kind = herdr_kind = "agy"
    busy_pattern = re.compile(r"esc to cancel|[\u2800-\u28ff]\s+\w+(?:ing)?\.\.\.", re.I)
    steer_mid_turn = False

    def resume_args(self, session_id):
        return ["--conversation", session_id]

    def startup_gate(self, screen, trusted):
        if trusted and "Do you trust the contents of this project?" in screen and "Yes, I trust this folder" in screen:
            return "trust", [["enter"]]  # "Yes" is preselected
        return None

    # agy 1.5.12 checks --mode before it has logged in. auto sits behind a rollout
    # flag it only learns afterwards, so it prints "--mode auto is not available
    # for this account" and drops the flag; once it logs "Experiments refreshed
    # after login" it applies its configured default mode. herd waits for that
    # line in the session's own log, then cycles shift+tab (auto, plan, default,
    # accept-edits) until the footer shows the mode asked for. shift+tab changes
    # only that session; later sessions start in the default again.
    MODE_LABELS = {"plan", "accept-edits", "auto"}  # the footer shows no label in the default mode
    LOGIN_DONE = "Experiments refreshed after login"

    def wanted_mode(self, args):
        for i, arg in enumerate(args):
            if arg == "--mode" and i + 1 < len(args):
                return args[i + 1]
            if arg.startswith("--mode="):
                return arg.split("=", 1)[1]
        return None

    def startup_log_path(self, agent_id):
        stamp = time.strftime("%Y%m%d_%H%M%S")
        return os.path.expanduser(f"~/.gemini/antigravity-cli/log/cli-herd-{paths.key(agent_id)}-{stamp}.log")

    def startup_log_args(self, path):
        return ["--log-file", path]

    def startup_done(self, log_path):
        if not log_path:
            return True
        try:
            with open(log_path, encoding="utf-8", errors="replace") as handle:
                return self.LOGIN_DONE in handle.read()
        except OSError:
            return False

    def current_mode(self, screen):
        rows = [row for row in screen.splitlines() if row.strip()]
        for row in reversed(rows[-3:]):
            if "for shortcuts" in row:
                right = row.split("for shortcuts", 1)[1].strip()
                if not right:
                    return None  # still starting: no model shown yet
                first = right.split(" · ", 1)[0].strip()
                return first if first in self.MODE_LABELS else "default"
        return None

    def mode_step(self, screen, wanted):
        current = self.current_mode(screen)
        if current is None:
            return None
        return [] if current == wanted else ["shift+tab"]

    def input_empty(self, screen, ansi=None):
        rows = screen.splitlines()
        rules = [i for i, row in enumerate(rows) if row.strip() and set(row.strip()) <= {"─"}]
        if len(rules) < 2:
            return None
        top, end = rules[-2], rules[-1]
        body = [row.strip() for row in rows[top + 1 : end]]
        if not body or not body[0].startswith(">"):
            return None
        typed = body[0][1:].strip() or any(row for row in body[1:])
        if not typed:
            return True
        # The placeholder ("Auto mode: ...") shows with the "? for shortcuts"
        # hint; a typed draft replaces the hint.
        footer = "\n".join(rows[end + 1 : end + 3])
        return "? for shortcuts" in footer

    def full_message(self, record, event):
        return agy_transcript_tail(event.get("transcript_path"))


def agy_transcript_tail(path: str | None) -> str | None:
    """The model's last answer after the last user input in an agy transcript."""
    if not path:
        return None
    candidates = [path]
    folder = os.path.dirname(path)
    candidates += [os.path.join(folder, name) for name in ("transcript_full.jsonl", "transcript.jsonl")]
    for candidate in candidates:
        if not os.path.exists(candidate):
            continue
        last = None
        with open(candidate, encoding="utf-8", errors="replace") as handle:
            for line in handle:
                try:
                    row = json.loads(line)
                except ValueError:
                    continue
                if row.get("type") == "USER_INPUT":
                    last = None
                elif row.get("type") == "PLANNER_RESPONSE" and isinstance(row.get("content"), str) and row["content"].strip():
                    last = row["content"]
        if last is not None:
            return last
    return None


def agy_hooks_path() -> str:
    return os.path.expanduser("~/.gemini/config/hooks.json")


def agy_hook_entry() -> dict:
    # agy runs hooks for every session from this file; `herd _hook agy`
    # answers "{}" at once when HERD_ID is unset.
    command = f"{paths.herd_bin()} _hook agy"
    handler = [{"type": "command", "command": command, "timeout": 10}]
    return {"SessionStart": handler, "Stop": handler}


ADAPTERS = {cls.kind: cls() for cls in (Claude, Codex, Kimi, Grok, Agy)}


def get(kind: str) -> Adapter:
    return ADAPTERS[kind]


# --- hook configuration files ------------------------------------------------------------------


def claude_settings_path() -> str:
    return os.path.join(paths.CONFIG_DIR, "claude-hooks.json")


def claude_settings() -> dict:
    command = f"{paths.herd_bin()} _hook claude"
    entry = [{"hooks": [{"type": "command", "command": command}]}]
    return {"hooks": {event: entry for event in ("SessionStart", "UserPromptSubmit", "Stop", "StopFailure")}}


def grok_hooks_path() -> str:
    return os.path.expanduser("~/.grok/hooks/herd.json")


def grok_hooks() -> dict:
    # Grok loads ~/.grok/hooks for every session; the command exits at once
    # when HERD_ID is unset, so sessions herd did not start are untouched.
    command = f"{paths.herd_bin()} _hook grok"
    entry = [{"hooks": [{"type": "command", "command": command, "timeout": 10}]}]
    events = ("SessionStart", "UserPromptSubmit", "Stop", "StopFailure", "StopCancelled")
    return {"hooks": {event: entry for event in events}}
