"""Screen parsers against screens captured from the real CLIs (2026-11-19 probes)."""

import json
import os
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))), "huddle", "lib"))

from huddle import adapters  # noqa: E402

CLAUDE_TRUST = """
 Accessing workspace:

 /private/tmp/huddle-probe/ws

 Quick safety check: Is this a project you created or one you trust? (Like your own code, a well-known open source
 project, or work from your team). If not, take a moment to review what's in this folder first.

 ❯ No, exit
   Yes, I trust this folder

 Enter to confirm · Esc to cancel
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

KIMI_TRUST = """
  Trust this folder?
  ↑↓ navigate · Enter select · Esc exit
  /private/tmp/huddle-probe/ws
   ❯ Trust and continue
     Exit
"""

GROK_TRUST = """
                                     Do you trust the contents of this directory?
                                              /private/tmp/huddle-probe/ws
                                             Yes, proceed                 y
                                             No, quit                     n
"""


AGY_TRUST = """
Accessing workspace:
/tmp/huddle-probe2/ws
Do you trust the contents of this project?
Antigravity CLI requires permission to read, edit, and execute files here.
> Yes, I trust this folder
  No, exit
  ↑/↓ Navigate · enter Confirm
"""

class Agy(unittest.TestCase):
    def test_dialogs(self):
        agy = adapters.get("agy")
        self.assertEqual(agy.startup_gate(AGY_TRUST, True), ("trust", [["enter"]]))
        self.assertIsNotNone(adapters.get("codex").blocker(CODEX_HOOKS))  # only the user trusts hooks
        self.assertIsNone(agy.startup_gate(AGY_TRUST, False))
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


class Gates(unittest.TestCase):
    def test_trust_only_when_trusted(self):
        self.assertEqual(adapters.get("claude").startup_gate(CLAUDE_TRUST, True), ("trust", [["down"], ["enter"]]))
        self.assertIsNone(adapters.get("claude").startup_gate(CLAUDE_TRUST, False))
        self.assertEqual(adapters.get("kimi").startup_gate(KIMI_TRUST, True), ("trust", [["enter"]]))
        self.assertEqual(adapters.get("grok").startup_gate(GROK_TRUST, True), ("trust", [["y"]]))
        self.assertIsNone(adapters.get("grok").startup_gate(GROK_TRUST, False))

    def test_codex_upgrade_always_skipped(self):
        self.assertEqual(adapters.get("codex").startup_gate(CODEX_UPDATE, False), ("upgrade", [["2"], ["enter"]]))

class AgyBusy(unittest.TestCase):
    # Rows from agy 1.5.16 while a /swarm ran and after it finished.
    RUNNING = ("  ● Swarm(Count README.md lines and words)  Waiting for posts... · 0 posts · alt+s board\n"
               "? for shortcuts                                    auto · Gemini 4 Neon · xhigh")
    WORKERS = ("  ● Swarm(Count README.md lines)  coordinator: @words You are respon… · 2 posts · alt+s board\n"
               "? for shortcuts                       auto · Gemini 4 Neon · xhigh · 2 subagent(s)")
    DONE = ("  ● Swarm(Count README.md lines and words)  Done · 6 posts · alt+s board · alt+x dismiss\n"
            "? for shortcuts                                    auto · Gemini 4 Neon · xhigh")

    def test_swarm_or_subagents_keep_the_turn_open(self):
        agy = adapters.get("agy")
        self.assertTrue(agy.busy(self.RUNNING))
        self.assertTrue(agy.busy(self.WORKERS))
        self.assertFalse(agy.busy(self.DONE))
        self.assertFalse(agy.busy("? for shortcuts      auto · Gemini 4 Neon · xhigh"))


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
        with open(path, "a") as handle:
            for row in rows[4:]:
                handle.write(json.dumps(row) + "\n")
        final, ended, _ = adapters.kimi_turn_end(path, offset)
        self.assertTrue(ended)
        self.assertEqual(final, "PROBE-OK kimi")
        os.remove(path)


if __name__ == "__main__":
    unittest.main()
