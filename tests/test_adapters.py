"""Screen parsers against screens captured from the real CLIs (2026-11-19 probes)."""

import json
import os
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))

from herd import adapters  # noqa: E402

RULE = "─" * 119

CLAUDE_IDLE = f"""
⏺ PROBE-OK claude

✻ Sautéed for 5s · done 10:55 AM

{RULE}
❯\xa0
{RULE}
  ⏵⏵ auto mode on (shift+tab to cycle) · ← 1 agent
"""
CLAUDE_PLACEHOLDER = f"""
{RULE}
❯ Try "how does <filepath> work?"
{RULE}
  ⏵⏵ auto mode on (shift+tab to cycle) · ← 1 agent
"""
CLAUDE_DRAFT = f"""
{RULE}
❯ draft from user
{RULE}
  ⏵⏵ auto mode on (shift+tab to cycle)
"""
CLAUDE_BUSY = f"""
✳ Discombobulating…

{RULE}
❯
{RULE}
  ⏵⏵ auto mode on (shift+tab to cycle) · esc to interrupt · ← 1 agent
"""
CLAUDE_TRUST = """
 Accessing workspace:

 /private/tmp/herd-probe/ws

 Quick safety check: Is this a project you created or one you trust? (Like your own code, a well-known open source
 project, or work from your team). If not, take a moment to review what's in this folder first.

 ❯ No, exit
   Yes, I trust this folder

 Enter to confirm · Esc to cancel
"""

CODEX_IDLE = """
  >_ OpenAI Codex (v0.169.0)
     /private/tmp/herd-probe/ws
› Ask Codex to do anything
  GPT-6.2-Astra low Ultrafast · /private/tmp/herd-probe/ws
  ← for agents · ? for shortcuts                                                             ⚠ 2 warnings · f2 to view
"""
CODEX_DRAFT = """
› draft from user
  GPT-6.2-Astra low Ultrafast · /private/tmp/herd-probe/ws
  tab to queue message
"""
CODEX_WORKING = """
› Run sh /tmp/herd-probe/who.sh codex and then reply with exactly one line: PROBE-OK codex
• Working (2s • esc to interrupt)
› Ask Codex to do anything
  GPT-6.2-Astra low Ultrafast · /private/tmp/herd-probe/ws
  ← for agents · ? for shortcuts                                                             ⚠ 2 warnings · f2 to view
"""
CODEX_UPDATE = """
  Update available · 0.169.0 → 0.170.0
  Release notes: https://github.com/openai/codex/releases/latest
› 1. Update now (runs `brew upgrade --cask codex`)
  2. Skip
  3. Skip until next version
  enter continue · esc skip
"""
CODEX_HOOKS = """
  Hooks need review
  2 hooks are new or changed.
  Hooks can run outside the sandbox after you trust them.
› 1. Review hooks
  2. Trust all and continue
  3. Continue without trusting (hooks won't run)
  enter confirm · esc skip
"""

KIMI_IDLE = """
 ╭───────────────────────────────────────────────────────────────────────────────────────────────────────────────────╮
 │ >                                                                                                                 │
 ╰───────────────────────────────────────────────────────────────────────────────────────────────────────────────────╯
 Ask When Needed  K3.1 Pro thinking: max  …/tmp/herd-probe/ws  main [±]
                                                                                                    context: 0% (0/1M)
"""
KIMI_DRAFT = KIMI_IDLE.replace("│ >      ", "│ > draft")
KIMI_TRUST = """
  Trust this folder?
  ↑↓ navigate · Enter select · Esc exit
  /private/tmp/herd-probe/ws
   ❯ Trust and continue
     Exit
"""

GROK_IDLE = """
  Help improve Grok                                                                                [Opt out] [Opt in]
  ╭─────────────────────────────────────────────────────────────────────────────────────────────────────────────────╮
  │ ❯                                                                                                               │
  ╰───────────────────────────────────────────────────────────────────────────────────────── Grok 4.7 Fast (xhigh) ─╯
  Shift+Tab:mode  │  Ctrl+.:shortcuts
"""
GROK_DRAFT = GROK_IDLE.replace("│ ❯        ", "│ ❯ draft  ")
GROK_BUSY = GROK_IDLE.replace("Shift+Tab:mode  │  Ctrl+.:shortcuts", "Shift+Tab:mode  │  Ctrl+c:cancel  │  Ctrl+.:shortcuts")
GROK_TRUST = """
                                     Do you trust the contents of this directory?
                                              /private/tmp/herd-probe/ws
                                             Yes, proceed                 y
                                             No, quit                     n
"""


AGY_STATUS = " " * 91 + "auto · Gemini 4 Neon · xhigh"
AGY_IDLE = f"""
 ┃ esc to dismiss
{RULE}
> Auto mode: edits & safe commands auto-approved (shift+tab to cycle)
{RULE}
? for shortcuts{AGY_STATUS[15:]}
"""
AGY_EMPTY = f"""
  PROBE-OK agy
{RULE}
>
{RULE}
? for shortcuts{AGY_STATUS[15:]}
"""
AGY_DRAFT = f"""
{RULE}
> draft from user
{RULE}
{AGY_STATUS}
"""
AGY_BUSY = f"""
⡿  Generating...
{RULE}
>
{RULE}
esc to cancel{AGY_STATUS[13:]}
"""
AGY_TRUST = """
Accessing workspace:
/tmp/herd-probe2/ws
Do you trust the contents of this project?
Antigravity CLI requires permission to read, edit, and execute files here.
> Yes, I trust this folder
  No, exit
  ↑/↓ Navigate · enter Confirm
"""
AGY_FILE = f"""
● Explored 1 file (who.sh) (ctrl+o to expand)
File access
{RULE}
Read: /private/tmp/herd-probe2/who.sh
Reason: outside workspace
Allow access to this file?
> 1. Yes, allow access
  2. Yes, and always allow non-workspace access
  3. No, deny access
  ↑/↓ Navigate
esc to cancel{AGY_STATUS[13:]}
"""
AGY_LOGIN = """
 Copy and paste the URL or click on the link below:
 → Click here to authenticate
 If you aren't automatically redirected, paste the authorization code below:
 authorization code...
"""


class Agy(unittest.TestCase):
    def test_screens(self):
        agy = adapters.get("agy")
        self.assertIs(agy.input_empty(AGY_IDLE), True)
        self.assertIs(agy.input_empty(AGY_EMPTY), True)
        self.assertIs(agy.input_empty(AGY_DRAFT), False)
        self.assertTrue(agy.busy(AGY_BUSY))
        self.assertFalse(agy.busy(AGY_IDLE))
        self.assertIsNone(agy.input_empty(AGY_TRUST))

    def test_dialogs(self):
        agy = adapters.get("agy")
        self.assertEqual(agy.startup_gate(AGY_TRUST, True), ("trust", [["enter"]]))
        self.assertIsNone(agy.startup_gate(AGY_TRUST, False))
        self.assertEqual(adapters.halt(AGY_FILE), "approval")
        self.assertEqual(adapters.halt(AGY_LOGIN), "login")
        self.assertIn("login", adapters.USER_HALTS)
        self.assertFalse(agy.steer_mid_turn)

    def test_transcript_answer(self):
        folder = tempfile.mkdtemp()
        path = os.path.join(folder, "transcript_full.jsonl")
        rows = [
            {"type": "USER_INPUT", "content": "first"},
            {"type": "PLANNER_RESPONSE", "content": "old answer"},
            {"type": "USER_INPUT", "content": "second"},
            {"type": "PLANNER_RESPONSE", "source": "MODEL"},
            {"type": "GENERIC", "content": "tool output"},
            {"type": "PLANNER_RESPONSE", "content": "PROBE-OK agy"},
        ]
        with open(path, "w") as handle:
            handle.writelines(json.dumps(r) + "\n" for r in rows)
        self.assertEqual(adapters.agy_transcript_tail(path), "PROBE-OK agy")
        with open(path, "a") as handle:
            handle.write(json.dumps({"type": "USER_INPUT", "content": "third"}) + "\n")
        self.assertIsNone(adapters.agy_transcript_tail(path))


class AgyMode(unittest.TestCase):
    """agy drops --mode at startup and applies its saved mode after login (agy 1.5.12)."""

    RULE = "─" * 60
    PAD = " " * 70

    def footer(self, right):
        return f"  OK\n{self.RULE}\n>\n{self.RULE}\n? for shortcuts{self.PAD}{right}\n"

    def test_footer_modes(self):
        agy = adapters.get("agy")
        self.assertEqual(agy.current_mode(self.footer("auto · Gemini 4 Neon · xhigh")), "auto")
        self.assertEqual(agy.current_mode(self.footer("plan · Gemini 4 Neon · xhigh")), "plan")
        self.assertEqual(agy.current_mode(self.footer("accept-edits · Gemini 4 Neon · xhigh")), "accept-edits")
        self.assertEqual(agy.current_mode(self.footer("Gemini 4 Neon · xhigh")), "default")
        self.assertIsNone(agy.current_mode(self.footer("")))  # still starting

    def test_steps_toward_the_wanted_mode(self):
        agy = adapters.get("agy")
        self.assertEqual(agy.mode_step(self.footer("plan · Gemini 4 Neon · xhigh"), "auto"), ["shift+tab"])
        self.assertEqual(agy.mode_step(self.footer("auto · Gemini 4 Neon · xhigh"), "auto"), [])
        self.assertIsNone(agy.mode_step(self.footer(""), "auto"))

    def test_wanted_mode_and_log(self):
        agy = adapters.get("agy")
        self.assertEqual(agy.wanted_mode(["--model", "m", "--mode", "auto"]), "auto")
        self.assertEqual(agy.wanted_mode(["--mode=plan"]), "plan")
        self.assertIsNone(agy.wanted_mode(["--model", "m"]))
        self.assertIsNone(adapters.get("claude").wanted_mode(["--mode", "auto"]))
        with tempfile.NamedTemporaryFile("w", suffix=".log", delete=False) as handle:
            handle.write("I1119 manager.go] SetCycleMode called: auto\nauto mode is unavailable\n")
        self.assertFalse(agy.startup_done(handle.name))
        with open(handle.name, "a") as more:
            more.write("I1119 experiment_manager.go:70] Experiments refreshed after login\n")
        self.assertTrue(agy.startup_done(handle.name))
        self.assertFalse(agy.startup_done("/nonexistent/agy.log"))


class InputEmpty(unittest.TestCase):
    def test_claude(self):
        claude = adapters.get("claude")
        self.assertIs(claude.input_empty(CLAUDE_IDLE), True)
        self.assertIs(claude.input_empty(CLAUDE_PLACEHOLDER), True)
        self.assertIs(claude.input_empty(CLAUDE_DRAFT), False)
        self.assertIs(claude.input_empty(CLAUDE_TRUST), None)
        self.assertTrue(claude.busy(CLAUDE_BUSY))
        self.assertFalse(claude.busy(CLAUDE_IDLE))

    def test_codex(self):
        codex = adapters.get("codex")
        self.assertIs(codex.input_empty(CODEX_IDLE), True)
        self.assertIs(codex.input_empty(CODEX_DRAFT), False)
        self.assertIs(codex.input_empty(CODEX_UPDATE), None)
        self.assertTrue(codex.busy(CODEX_WORKING))
        self.assertFalse(codex.busy(CODEX_IDLE))

    def test_kimi(self):
        kimi = adapters.get("kimi")
        self.assertIs(kimi.input_empty(KIMI_IDLE), True)
        self.assertIs(kimi.input_empty(KIMI_DRAFT), False)
        self.assertIs(kimi.input_empty(KIMI_TRUST), None)

    def test_grok(self):
        grok = adapters.get("grok")
        self.assertIs(grok.input_empty(GROK_IDLE), True)
        self.assertIs(grok.input_empty(GROK_DRAFT), False)
        self.assertTrue(grok.busy(GROK_BUSY))
        self.assertFalse(grok.busy(GROK_IDLE))


class ClaudeAnsi(unittest.TestCase):
    def test_dim_suggestion_counts_as_empty(self):
        claude = adapters.get("claude")
        suggestion = f"{RULE}\n❯\xa0\x1b[0m\x1b[2mcheck what c1 pushed\x1b[0m\n{RULE}\n  status"
        typed = f"{RULE}\n❯\xa0typed\n{RULE}\n  status"
        plain = suggestion.replace("\x1b[0m", "").replace("\x1b[2m", "")
        self.assertIs(claude.input_empty(plain, suggestion), True)
        self.assertIs(claude.input_empty(typed, typed), False)
        self.assertEqual(adapters.undim("a\x1b[2;37mb\x1b[22mc\x1b[1md"), "acd")
        dim_rule = "\x1b[0m\x1b[2m\x1b[38;2;136;136;136m" + RULE + "\x1b[0m"
        dimmed = f"{dim_rule}\n❯\xa0\x1b[0m\x1b[2mcheck what c1 pushed\x1b[0m\n{dim_rule}\n  status"
        self.assertIs(claude.input_empty("", dimmed), True)
        self.assertIs(claude.input_empty("", dimmed.replace("\x1b[2mcheck", "\x1b[0mcheck")), False)


class Gates(unittest.TestCase):
    def test_trust_only_when_trusted(self):
        self.assertEqual(adapters.get("claude").startup_gate(CLAUDE_TRUST, True), ("trust", [["down"], ["enter"]]))
        self.assertIsNone(adapters.get("claude").startup_gate(CLAUDE_TRUST, False))
        self.assertEqual(adapters.get("kimi").startup_gate(KIMI_TRUST, True), ("trust", [["enter"]]))
        self.assertEqual(adapters.get("grok").startup_gate(GROK_TRUST, True), ("trust", [["y"]]))
        self.assertIsNone(adapters.get("grok").startup_gate(GROK_TRUST, False))

    def test_codex_upgrade_always_skipped(self):
        self.assertEqual(adapters.get("codex").startup_gate(CODEX_UPDATE, False), ("upgrade", [["2"], ["enter"]]))

    def test_halts(self):
        self.assertEqual(adapters.halt(CODEX_HOOKS), "hooks-review")
        self.assertEqual(adapters.halt(CLAUDE_TRUST), "trust")
        self.assertEqual(adapters.halt(KIMI_TRUST), "trust")
        self.assertEqual(adapters.halt(GROK_TRUST), "trust")
        self.assertIsNone(adapters.halt(CODEX_IDLE))
        self.assertIsNone(adapters.halt(CLAUDE_IDLE))


class CodexHooksReview(unittest.TestCase):
    def gate(self, pending, ours):
        screen = CODEX_HOOKS.replace("2 hooks are new", f"{pending} hooks are new")
        old = adapters.codex_untrusted_herd_hooks
        adapters.codex_untrusted_herd_hooks = lambda: ours
        try:
            return adapters.get("codex").startup_gate(screen, False)
        finally:
            adapters.codex_untrusted_herd_hooks = old

    def test_only_herds_hooks_pending_are_trusted(self):
        self.assertEqual(self.gate(3, 3), ("hooks-trust", [["2"], ["enter"]]))

    def test_foreign_hooks_alone_are_skipped(self):
        self.assertEqual(self.gate(2, 0), ("hooks-skip-foreign", [["3"], ["enter"]]))

    def test_mixed_is_trusted_and_flagged(self):
        self.assertEqual(self.gate(4, 3)[0], "hooks-trust-with-foreign")


class KimiArgv(unittest.TestCase):
    def test_short_command_line_gets_an_explicit_model(self):
        args = adapters.get("kimi").launch_args(["-y"], None)
        self.assertEqual(args[:1], ["-y"])
        self.assertIn("-m", args)
        self.assertEqual(adapters.get("kimi").launch_args(["-m", "x", "-y"], None), ["-m", "x", "-y"])


class KimiWire(unittest.TestCase):
    def test_final_text_of_end_turn_step(self):
        rows = [
            {"type": "turn.prompt", "input": [{"type": "text", "text": "hi"}]},
            {"type": "context.append_loop_event", "event": {"type": "content.part", "turnId": "0", "step": 1,
                                                             "part": {"type": "think", "think": "..."}}},
            {"type": "context.append_loop_event", "event": {"type": "content.part", "turnId": "0", "step": 1,
                                                             "part": {"type": "text", "text": "calling a tool"}}},
            {"type": "context.append_loop_event", "event": {"type": "step.end", "turnId": "0", "step": 1,
                                                             "finishReason": "tool_use"}},
            {"type": "context.append_loop_event", "event": {"type": "content.part", "turnId": "0", "step": 2,
                                                             "part": {"type": "text", "text": "PROBE-"}}},
            {"type": "context.append_loop_event", "event": {"type": "content.part", "turnId": "0", "step": 2,
                                                             "part": {"type": "text", "text": "OK kimi"}}},
            {"type": "context.append_loop_event", "event": {"type": "step.end", "turnId": "0", "step": 2,
                                                             "finishReason": "end_turn"}},
        ]
        with tempfile.NamedTemporaryFile("w", suffix=".jsonl", delete=False) as handle:
            for row in rows[:4]:
                handle.write(json.dumps(row) + "\n")
            path = handle.name
        final, ended, offset = adapters.kimi_turn_end(path, 0)
        self.assertFalse(ended)
        self.assertTrue(adapters.kimi_prompt_seen(path, 0))
        with open(path, "a") as handle:
            for row in rows[4:]:
                handle.write(json.dumps(row) + "\n")
        final, ended, _ = adapters.kimi_turn_end(path, offset)
        self.assertTrue(ended)
        self.assertEqual(final, "PROBE-OK kimi")
        os.remove(path)


class Hook(unittest.TestCase):
    def test_hook_records_claude_and_grok_payloads(self):
        from herd import hook, paths
        runtime = tempfile.mkdtemp()
        old = paths.RUNTIME
        paths.RUNTIME = runtime
        os.environ["HERD_ID"] = "db/auth-fix"
        try:
            for payload in (
                {"hook_event_name": "Stop", "session_id": "s1", "last_assistant_message": "done",
                 "background_tasks": [{"id": 1}], "transcript_path": "/x"},
                {"hookEventName": "stop", "hook_event_name": "Stop", "sessionId": "s2",
                 "lastAssistantMessage": "grok done", "backgroundTasks": [], "reason": "end_turn"},
            ):
                sys.stdin = __import__("io").StringIO(json.dumps(payload))
                self.assertEqual(hook.main("x"), 0)
            records, _ = paths.read_jsonl_from(os.path.join(runtime, "events", "db~auth-fix.jsonl"), 0)
            self.assertEqual([r["last_message"] for r in records], ["done", "grok done"])
            self.assertEqual([r["background"] for r in records], [1, 0])
            self.assertEqual(records[1]["reason"], "end_turn")
        finally:
            paths.RUNTIME = old
            del os.environ["HERD_ID"]
            sys.stdin = sys.__stdin__


class AgyHook(unittest.TestCase):
    def run_hook(self, payload, herd_id):
        from herd import hook
        out = __import__("io").StringIO()
        sys.stdin, sys.stdout = __import__("io").StringIO(json.dumps(payload)), out
        try:
            if herd_id:
                os.environ["HERD_ID"] = herd_id
            else:
                os.environ.pop("HERD_ID", None)
            self.assertEqual(hook.main("agy"), 0)
        finally:
            sys.stdin, sys.stdout = sys.__stdin__, sys.__stdout__
            os.environ.pop("HERD_ID", None)
        return json.loads(out.getvalue())

    def test_session_start_injects_identity_and_stop_maps_fields(self):
        from herd import paths
        runtime = tempfile.mkdtemp()
        old = paths.RUNTIME
        paths.RUNTIME = runtime
        try:
            paths.atomic_write_json(os.path.join(runtime, "agents", "db~a1.json"), {"identity": "You are a1."})
            out = self.run_hook({"hookEventName": "SessionStart", "conversationId": "c1"}, "db/a1")
            self.assertEqual(out, {"injectSteps": [{"systemMessage": {"systemMessage": "You are a1."}}]})
            out = self.run_hook({"hookEventName": "Stop", "conversationId": "c1", "terminationReason": "USER_CANCELED",
                                 "fullyIdle": True, "error": "", "transcriptPath": "/t.jsonl"}, "db/a1")
            self.assertEqual(out, {})
            self.assertEqual(self.run_hook({"hookEventName": "Stop"}, None), {})
            records, _ = paths.read_jsonl_from(os.path.join(runtime, "events", "db~a1.jsonl"), 0)
            stop = records[-1]
            self.assertEqual((stop["event"], stop["reason"], stop["background"], stop["error"], stop["session_id"]),
                             ("Stop", "USER_CANCELED", 0, None, "c1"))
        finally:
            paths.RUNTIME = old


if __name__ == "__main__":
    unittest.main()
