"""`herd _hook <kind>`: record a CLI lifecycle event for the broker.

Registered for Claude (per launch, --settings), Codex (per launch, -c hooks.*)
and Grok (~/.grok/hooks/herd.json). It must be fast, print nothing (a Stop
hook's stdout is read as a decision) and always exit 0. Outside herd-started
sessions HERD_ID is unset and it returns at once.
"""

from __future__ import annotations

import json
import os
import sys
import time

from . import paths


def first(payload: dict, *names: str):
    for name in names:
        if name in payload and payload[name] is not None:
            return payload[name]
    return None


def main(kind: str) -> int:
    herd_id = os.environ.get("HERD_ID")
    if not herd_id:
        return 0
    try:
        payload = json.loads(sys.stdin.read() or "{}")
    except ValueError:
        payload = {}
    if not isinstance(payload, dict):
        payload = {}
    background = first(payload, "background_tasks", "backgroundTasks") or []
    record = {
        "ts": time.time(),
        "kind": kind,
        "event": first(payload, "hook_event_name") or first(payload, "hookEventName"),
        "session_id": first(payload, "session_id", "sessionId"),
        "transcript_path": first(payload, "transcript_path", "transcriptPath"),
        "last_message": first(payload, "last_assistant_message", "lastAssistantMessage"),
        "background": len(background) if isinstance(background, list) else 0,
        "reason": first(payload, "reason"),
        "error": first(payload, "error", "errorDetails"),
        "turn_id": first(payload, "turn_id", "promptId", "prompt_id"),
        "subagent": first(payload, "subagentType", "agent_type"),
        "pane": os.environ.get("HERDR_PANE_ID"),
    }
    try:
        paths.append_jsonl(paths.rt("events", f"{paths.key(herd_id)}.jsonl"), record)
    except OSError:
        pass
    return 0
