"""Per-CLI knowledge: launch arguments, startup dialogs, and where each CLI writes its answers.

herdr's integrations report each pane's session id and herdr tracks whether the
CLI is working, idle or blocked; huddle reads a finished turn's answer from the
session's own transcript.

Everything here was measured against the installed CLIs on 2026-11-19
(claude-code with Opus 5.5, codex-cli 0.170.0, kimi-code 2.x with K3.1 Pro,
grok 1.0.89, agy 1.5.12); huddle selftest re-checks them. A profile is only arguments; what a CLI
looks like and where it records its answers is code, written once per kind.
"""

from __future__ import annotations

import glob
import json
import os
import re
import time

from . import paths


class Adapter:
    kind = ""
    herdr_kind = ""
    interrupt = ("esc",)
    instructions_flag = True  # identity can be injected at launch; otherwise it leads the first prompt
    steer_mid_turn = True     # text sent during a turn joins that turn

    # --- launch ---------------------------------------------------------------

    def launch_args(self, base: list[str], identity: str | None) -> list[str]:
        return list(base)

    def first_message(self, identity: str | None, body: str) -> str:
        """Kinds without a launch-time instruction flag get the identity here."""
        if identity and not self.instructions_flag:
            return f"{identity}\n\n---\n\n{body}"
        return body

    def startup_gate(self, screen: str, trusted: bool) -> tuple[str, list[list[str]]] | None:
        """(gate, key batches) for a startup prompt huddle may answer, else None."""
        return None

    def blocker(self, screen: str) -> str | None:
        """A startup prompt only the user may answer, which herdr may still show as idle."""
        return None

    # --- startup mode (for CLIs that may not apply their --mode flag) -------------

    def wanted_mode(self, args: list[str]) -> str | None:
        """The mode the launch arguments ask for, when huddle has to make sure of it."""
        return None

    def startup_log_path(self, agent_id: str) -> str | None:
        """Where the CLI should write its log, so huddle can tell when its startup is over."""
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

    # --- answers -------------------------------------------------------------------

    def last_answer(self, session: str | None) -> str | None:
        """The last final answer in the session's transcript."""
        return None

    def mark(self, session: str | None):
        """Where the transcript stands before a prompt, to tell the next answer from the last."""
        return self.last_answer(session)

    # Slash commands that run on a task rather than switch the session; an
    # after_start command among them leads the first prompt instead.
    task_commands: tuple[str, ...] = ()

    def busy(self, screen: str) -> bool:
        """Whether work the turn started still runs while the CLI itself sits idle."""
        return False

    def answer(self, session: str | None, mark) -> str | None:
        """The answer given since `mark`, or None while it is not written yet."""
        text = self.last_answer(session)
        return text if text and text != mark else None


# --- Claude Code -------------------------------------------------------------------


class Claude(Adapter):
    kind = herdr_kind = "claude"

    def launch_args(self, base, identity):
        args = list(base)
        if identity:
            args += ["--append-system-prompt", identity]
        return args

    def startup_gate(self, screen, trusted):
        if "Yes, I trust this folder" in screen and trusted:
            # "No, exit" is preselected; the second row trusts.
            return "trust", [["down"], ["enter"]]
        return None

    def last_answer(self, session):
        found = glob.glob(os.path.expanduser(f"~/.claude/projects/*/{session}.jsonl")) if session else []
        return claude_transcript_tail(found[0]) if found else None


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


class Codex(Adapter):
    kind = herdr_kind = "codex"

    def launch_args(self, base, identity):
        # Codex's shared background server runs commands in its own environment, which has
        # no herdr pane (HERDR_PANE_ID, HUDDLE_ID); --no-daemon keeps the session in the pane.
        args = ["--no-daemon", *base]
        if identity:
            args += ["-c", f"developer_instructions={json.dumps(identity)}"]
        return args

    def blocker(self, screen):
        if re.search(r"Hooks need review|hooks? needs? review before it can run", screen):
            return ("Codex asks to trust a hook (herdr's integration reports its session through it). "
                    "Your user opens codex once in a terminal and chooses to trust it")
        return None

    def startup_gate(self, screen, trusted):
        if "Update now" in screen and "Skip" in screen:
            return "upgrade", [["2"], ["enter"]]
        if trusted and ("Trust this folder?" in screen or "Do you trust the contents" in screen) \
                and "Trust and continue" in screen:
            return "trust", [["1"], ["enter"]]
        return None

    def last_answer(self, session):
        found = glob.glob(os.path.expanduser(f"~/.codex/sessions/*/*/*/rollout-*{session}.jsonl")) if session else []
        return codex_rollout_tail(found[0]) if found else None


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
    instructions_flag = False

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

    def mark(self, session):
        path = kimi_wire_path(session)
        return os.path.getsize(path) if path else 0

    def answer(self, session, mark):
        path = kimi_wire_path(session)
        if not path:
            return None
        final, ended, _ = kimi_turn_end(path, mark or 0)
        return final if ended else None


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


# --- Grok -----------------------------------------------------------------------------------


class Grok(Adapter):
    kind = herdr_kind = "grok"
    interrupt = ("ctrl+c",)  # Esc does not interrupt a Grok turn

    def launch_args(self, base, identity):
        args = list(base)
        if identity:
            args += ["--rules", identity]
        return args

    def startup_gate(self, screen, trusted):
        if trusted and "Do you trust the contents of this directory?" in screen:
            return "trust", [["y"]]
        return None

    def last_answer(self, session):
        found = glob.glob(os.path.expanduser(f"~/.grok/sessions/*/{session}")) if session else []
        return grok_history_tail(found[0]) if found else None


def grok_history_tail(path: str | None) -> str | None:
    """Last assistant text in a Grok session folder."""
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

    It has no flag for extra instructions, so a subagent's identity leads its
    first prompt. Text sent mid-turn is queued as the next turn.
    """

    kind = herdr_kind = "agy"
    instructions_flag = False
    steer_mid_turn = False
    task_commands = ("/boost", "/swarm")

    def startup_gate(self, screen, trusted):
        if trusted and "Do you trust the contents of this project?" in screen and "Yes, I trust this folder" in screen:
            return "trust", [["enter"]]  # "Yes" is preselected
        return None

    # agy 1.5.12 checks --mode before it has logged in. auto sits behind a rollout
    # flag it only learns afterwards, so it prints "--mode auto is not available
    # for this account" and drops the flag; once it logs "Experiments refreshed
    # after login" it applies its configured default mode. huddle waits for that
    # line in the session's own log, then cycles shift+tab (auto, plan, default,
    # accept-edits) until the footer shows the mode asked for. shift+tab changes
    # only that session; later sessions start in the default again.
    MODE_LABELS = {"plan", "accept-edits", "auto"}  # the footer shows no label in the default mode

    # agy goes idle while its background subagents (a /swarm's workers, a /boost's
    # delegates) still run, and starts again when they report (agy 1.5.16). The
    # footer then counts them ("· 2 subagent(s)"), and a swarm's row reads Done
    # only once the swarm has finished.
    SUBAGENTS = re.compile(r"·\s*[1-9]\d*\s+subagent\(s\)")
    SWARM_ROW = re.compile(r"\bSwarm\(.*?\)\s{2,}(\S.*?) · \d+ posts?\b")

    def busy(self, screen):
        for row in screen.splitlines():
            if self.SUBAGENTS.search(row):
                return True
            found = self.SWARM_ROW.search(row)
            if found and not found.group(1).startswith("Done"):
                return True
        return False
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
        return os.path.expanduser(f"~/.gemini/antigravity-cli/log/cli-huddle-{paths.key(agent_id)}-{stamp}.log")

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

    def last_answer(self, session):
        if not session:
            return None
        return agy_transcript_tail(os.path.expanduser(
            f"~/.gemini/antigravity-cli/brain/{session}/.system_generated/logs/transcript.jsonl"))


def agy_transcript_tail(path: str | None) -> str | None:
    """The model's last answer after the last user input in an agy transcript.

    agy writes each session twice: transcript.jsonl cuts the middle out of long
    content ("<truncated N bytes>"), transcript_full.jsonl keeps it whole. Read
    the full one first.
    """
    if not path:
        return None
    folder = os.path.dirname(path)
    candidates = [os.path.join(folder, "transcript_full.jsonl"), path]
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


# --- the input box -------------------------------------------------------------------

PROMPT_LINE = re.compile(r"^[\s│┃]*[❯›>](?:[\s\xa0]|$)")
SGR = re.compile(r"\x1b\[([0-9;:]*)m")
DIALOG_FOOTER = re.compile(r"(?i)esc to cancel|enter to select|enter to confirm|to navigate")


def input_empty(screen_ansi: str) -> bool:
    """Whether the input box is in view, empty, and not under a dialog (a herdr pane read with --format ansi).

    Every CLI draws its input box near the bottom, as a line that starts with
    ❯, › or >; placeholder text in it is dim or grey, typed text is not. A
    dialog such as a question to the user draws its options the same way, with
    a footer like "Esc to cancel" below them. No such line in view means its
    user may be writing a long answer: that counts as not empty.
    """
    rows = [row for row in screen_ansi.splitlines() if SGR.sub("", row).strip()][-20:]
    for i in range(len(rows) - 1, -1, -1):
        if PROMPT_LINE.match(SGR.sub("", rows[i])):
            below = " ".join(SGR.sub("", row) for row in rows[i + 1:])
            return not typed_text(rows[i]).strip(" \xa0│┃❯›>") and not DIALOG_FOOTER.search(below)
    return False


def typed_text(row: str) -> str:
    """The row without its dim or grey parts."""
    out, dim, grey, pos = [], False, False, 0
    for found in SGR.finditer(row):
        if not (dim or grey):
            out.append(row[pos:found.start()])
        codes = (found.group(1) or "0").replace(":", ";").split(";")
        i = 0
        while i < len(codes):
            code = codes[i]
            if code in ("0", ""):
                dim = grey = False
            elif code in ("2", "22"):
                dim = code == "2"
            elif code == "38":  # extended foreground: 38;5;n or 38;2;r;g;b
                grey = codes[i + 1:i + 3] == ["5", "8"]
                i += 2 if codes[i + 1:i + 2] == ["5"] else 4
            elif code == "48":
                i += 2 if codes[i + 1:i + 2] == ["5"] else 4
            elif code.isdigit() and (30 <= int(code) <= 39 or 90 <= int(code) <= 97):
                grey = code == "90"
            i += 1
        pos = found.end()
    if not (dim or grey):
        out.append(row[pos:])
    return "".join(out)


ADAPTERS = {cls.kind: cls() for cls in (Claude, Codex, Kimi, Grok, Agy)}


def get(kind: str) -> Adapter:
    return ADAPTERS[kind]
