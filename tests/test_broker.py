"""Broker logic that needs no herdr: slots, quota holds, what herd top shows to whom."""

import os
import sys
import tempfile
import time
import unittest

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))

from herd import broker, config, paths  # noqa: E402


def make_broker(slots=None, **limits) -> broker.Broker:
    paths.RUNTIME = tempfile.mkdtemp()
    paths.CONFIG_DIR = tempfile.mkdtemp()  # never the real ~/.config/herd
    paths.ensure_runtime()
    b = broker.Broker.__new__(broker.Broker)
    import threading
    b.lock = threading.RLock()
    b.cfg = config.Config(profiles={}, mains={}, limits=dict(config.DEFAULT_LIMITS, **limits), source="test",
                          slots=dict(slots or {"build": 2}))
    b.agents, b.slots, b.usage, b.cpu_history, b.quota, b.herdr = {}, [], {}, {}, {}, {}
    b.machine, b.build_sizes = {}, {}
    b.outside, b.listeners, b.ports, b.owned_dirs, b.dir_sizes = [], {}, [], {}, {}
    b.extra, b.warned, b.screen_marks, b.queue, b.messages = {}, {}, {}, [], {}
    b.herd_pids, b.leftovers, b.notified = {}, [], {}
    b.notify_user = lambda *args, **kwargs: None  # no desktop notifications from tests
    b.cfg.running = dict(config.DEFAULT_RUNNING)
    return b


def agent(b, agent_id, tier="main", parent=None):
    b.agents[agent_id] = {"id": agent_id, "tier": tier, "kind": "claude", "parent": parent, "cwd": "/tmp",
                          "status": "ready", "herdr": None, "doing": ""}


def ask(b, agent_id, weight=1, pool="build"):
    return b.op_slot_acquire({"id": agent_id}, {"pool": pool, "weight": weight, "label": agent_id})


class Slots(unittest.TestCase):
    def test_first_come_first_served_within_capacity(self):
        b = make_broker()
        for name in ("a", "b", "c"):
            agent(b, name)
        self.assertTrue(ask(b, "a")["granted"])
        self.assertTrue(ask(b, "b")["granted"])
        waiting = ask(b, "c")
        self.assertFalse(waiting["granted"])
        self.assertEqual(waiting["position"], 1)
        b.op_slot_release({"id": "a"}, {})
        self.assertTrue(ask(b, "c")["granted"])

    def test_heavy_work_without_a_slot_takes_capacity(self):
        b = make_broker()
        agent(b, "a")
        agent(b, "busy")
        b.usage["busy"] = {"cpu": 800}
        b.cpu_history["busy"] = [700, 800, 750]
        self.assertTrue(ask(b, "a")["granted"])          # nothing granted yet: the first always goes
        agent(b, "c")
        self.assertFalse(ask(b, "c")["granted"])         # a + unleased busy = 2/2

    def test_a_turn_end_releases_and_the_queue_moves(self):
        b = make_broker(slots={"build": 1})
        agent(b, "a")
        agent(b, "b")
        ask(b, "a")
        self.assertFalse(ask(b, "b")["granted"])
        b.release_slots("a", "its turn ended")
        b.grant_slots()
        self.assertTrue(ask(b, "b")["granted"])

    def test_gate_holds_grants(self):
        b = make_broker(min_free_disk_gb=10)
        b.machine = {"disk_free": 5 * 1024 ** 3, "pressure": "normal"}
        agent(b, "a")
        view = ask(b, "a")
        self.assertFalse(view["granted"])
        self.assertIn("disk", view["gate"])


class QuietAndGui(unittest.TestCase):
    def test_quiet_waits_for_low_load_and_holds_new_builds(self):
        b = make_broker(slots={"build": 2, "quiet": 1, "gui": 1}, quiet_load=4)
        b.machine = {"load": [9.0, 8, 7], "disk_free": 500 * 1024 ** 3, "pressure": "normal", "cores": 16}
        for name in ("timer", "builder"):
            agent(b, name)
        quiet = ask(b, "timer", pool="quiet")
        self.assertFalse(quiet["granted"])
        self.assertIn("load 9.0", quiet["hold"])
        build = ask(b, "builder")
        self.assertFalse(build["granted"])  # held for the waiting quiet run
        self.assertIn("quiet", build["hold"])
        b.machine["load"] = [3.0, 5, 6]
        b.grant_slots()
        self.assertTrue(ask(b, "timer", pool="quiet")["granted"])
        b.op_slot_release({"id": "timer"}, {})
        self.assertTrue(ask(b, "builder")["granted"])

    def test_build_slot_suggests_jobs(self):
        b = make_broker(slots={"build": 2})
        b.machine = {"load": [1, 1, 1], "disk_free": 500 * 1024 ** 3, "pressure": "normal", "cores": 16}
        agent(b, "a")
        self.assertEqual(ask(b, "a")["jobs"], 8)


class RunningCap(unittest.TestCase):
    def test_third_claude_turn_waits(self):
        b = make_broker()
        for name in ("p/a", "p/b", "p/c"):
            agent(b, name, tier="sub", parent="p")
        b.agents["p/a"]["turn"] = {"status": "running", "n": 1}
        b.agents["p/b"]["turn"] = {"status": "running", "n": 1}
        b.agents["p/c"]["turn"] = {"status": "sending", "n": 1}
        self.assertTrue(b.at_running_cap(b.agents["p/c"]))
        b.agents["p/b"]["turn"]["status"] = "done"
        self.assertFalse(b.at_running_cap(b.agents["p/c"]))
        b.agents["p/c"]["kind"] = "codex"  # no cap configured for codex
        b.agents["p/b"]["turn"]["status"] = "running"
        self.assertFalse(b.at_running_cap(b.agents["p/c"]))


class Ports(unittest.TestCase):
    def test_lease_skips_leased_and_listening_ports(self):
        import socket
        b = make_broker()
        agent(b, "a")
        agent(b, "b")
        holder = socket.socket()
        holder.bind(("127.0.0.1", 0))
        holder.listen()
        busy = holder.getsockname()[1]
        try:
            first = b.op_port_lease({"id": "a"}, {"low": busy, "high": busy + 50})
            self.assertNotEqual(first["port"], busy)
            second = b.op_port_lease({"id": "b"}, {"low": busy, "high": busy + 50, "prefer": first["port"]})
            self.assertNotIn(second["port"], (busy, first["port"]))
            self.assertEqual(b.release_ports("a"), 1)
        finally:
            holder.close()


class Stall(unittest.TestCase):
    def test_a_frozen_working_subagent_is_reported_once(self):
        b = make_broker(stall_minutes=15)
        agent(b, "p")
        agent(b, "p/s", tier="sub", parent="p")
        record = b.agents["p/s"]
        record.update(name="s", turn={"status": "running", "n": 1})
        screen = "• Working (12m 03s • esc to interrupt)"
        b.check_stall(record, {"agent_status": "working"}, screen)
        b.screen_marks["p/s"] = (b.screen_marks["p/s"][0], time.time() - 16 * 60)
        b.cpu_history["p/s"] = [0.5] * 6
        b.check_stall(record, {"agent_status": "working"}, screen.replace("03s", "59s"))
        notices = [d for d in b.queue if d["to"] == "p"]
        self.assertEqual(len(notices), 1)
        self.assertIn("looks stalled", notices[0]["text"])
        b.check_stall(record, {"agent_status": "working"}, screen)
        self.assertEqual(len([d for d in b.queue if d["to"] == "p"]), 1)


class Leftovers(unittest.TestCase):
    def test_a_closed_subagents_detached_process_is_ended_a_mains_is_reported(self):
        import subprocess
        b = make_broker()
        agent(b, "p")
        sub_child = subprocess.Popen(["sleep", "30"])
        main_child = subprocess.Popen(["sleep", "30"])
        try:
            b.agents["p/gone"] = {"id": "p/gone", "tier": "sub", "status": "exited", "gone_at": time.time() - 120,
                                  "created": 0}
            b.agents["old-main"] = {"id": "old-main", "tier": "main", "status": "exited", "gone_at": time.time() - 120,
                                    "created": 0}
            snap = {sub_child.pid: (1, 0, 0.0, "sleep"), main_child.pid: (1, 0, 0.0, "sleep")}
            b.handle_leftovers(snap, {sub_child.pid: "p/gone", main_child.pid: "old-main"}, {"p"})
            sub_child.wait(timeout=10)  # ended by herd
            self.assertIsNone(main_child.poll())  # a main agent's leftovers are only reported
            self.assertEqual([x["agent"] for x in b.leftovers], ["old-main"])
        finally:
            for child in (sub_child, main_child):
                if child.poll() is None:
                    child.kill()


class AgyModeSettle(unittest.TestCase):
    """settle waits for agy's login, then cycles shift+tab to the mode the profile asks for."""

    ORDER = ["auto", "plan", "default", "accept-edits"]

    def run_settle(self, start, logged_in=True):
        from herd import adapters, herdr

        class Clock:
            now = 0.0
            def monotonic(self): return self.now
            def sleep(self, seconds): self.now += seconds
            def time(self): return time.time()
            def strftime(self, fmt): return time.strftime(fmt)

        clock = Clock()
        state = {"mode": start, "presses": []}
        rule = "─" * 60

        def visible(pane, ansi=False):
            label = "" if state["mode"] == "default" else state["mode"] + " · "
            return f"{rule}\n>\n{rule}\n? for shortcuts{' ' * 60}{label}Gemini 4 Neon · xhigh\n"

        def send_keys(pane, *keys):
            state["presses"].append((clock.now, keys))
            state["mode"] = self.ORDER[(self.ORDER.index(state["mode"]) + 1) % 4]

        log = tempfile.NamedTemporaryFile("w", suffix=".log", delete=False)
        log.write("Launching CLI mode\n" + ("Experiments refreshed after login\n" if logged_in else ""))
        log.close()
        saved = (broker.time, herdr.agent_get, herdr.visible, herdr.pane_send_keys)
        broker.time = clock
        herdr.agent_get = lambda name: {"agent_status": "idle"}
        herdr.visible, herdr.pane_send_keys = visible, send_keys
        try:
            b = make_broker()
            record = {"id": "p/a", "kind": "agy", "status": "starting", "herdr": "s-a", "pane": "w1:p1",
                      "created": time.time(), "mode": "auto", "cli_log": log.name, "turn": {"n": 1}}
            b.save_agent = lambda r: None
            b.settle(record, adapters.get("agy"), timeout=120)
        finally:
            broker.time, herdr.agent_get, herdr.visible, herdr.pane_send_keys = saved
        return state

    def test_cycles_from_plan_to_auto(self):
        state = self.run_settle("plan")
        self.assertEqual(state["mode"], "auto")
        self.assertEqual([keys for _, keys in state["presses"]], [("shift+tab",)] * 3)

    def test_already_in_mode_sends_nothing(self):
        self.assertEqual(self.run_settle("auto")["presses"], [])

    def test_waits_for_login_before_switching(self):
        state = self.run_settle("default", logged_in=False)
        self.assertEqual(state["mode"], "auto")
        self.assertGreaterEqual(state["presses"][0][0], 30)  # waited out the login window first


class Reopen(unittest.TestCase):
    """After herdr restarts, herd reopens its agents in their conversations."""

    def setUp(self):
        from herd import herdr
        self.herdr = herdr
        self.saved = (herdr.server_epoch, herdr.agents, herdr.panes, herdr.pane_close)
        herdr.server_epoch = lambda: "200.000"
        herdr.agents = lambda: []
        herdr.panes = lambda: []
        herdr.pane_close = lambda pane: None
        self.b = make_broker()
        self.b.cfg.profiles = {"claude": config.Profile(name="claude", kind="claude", args=["--x"], after_start=[],
                                                        use="")}
        self.launches = []
        self.b.launch = lambda record, args, identity, label, focus: self.launches.append(list(args)) or \
            record.update(pane="w9:p1")
        self.b.settle = lambda *a, **k: None
        self.b.still_running = lambda record, seconds=8.0: True

    def tearDown(self):
        h = self.herdr
        h.server_epoch, h.agents, h.panes, h.pane_close = self.saved

    def sub(self, name, **extra):
        record = {"id": f"p/{name}", "tier": "sub", "kind": "claude", "profile": "claude", "parent": "p",
                  "name": name, "cwd": "/tmp", "herdr": f"s-p-{name}", "status": "ready", "created": 0,
                  "epoch": "100.000", "launch_args": ["--x"], "turn_n": 1, "turn": {"n": 1, "status": "done"}}
        record.update(extra)
        self.b.agents[record["id"]] = record
        return record

    def test_only_agents_of_an_earlier_server_are_reopened(self):
        agent(self.b, "p")
        old = self.sub("old")
        same = self.sub("same", epoch="200.000")
        self.b.reopen_all = lambda records: None
        self.b.recover()
        self.assertEqual(old["status"], "reopening")
        self.assertEqual(same["status"], "ready")  # same server: it exited on its own

    def test_an_agent_herdr_resumed_itself_is_replaced(self):
        agent(self.b, "p")
        kimi = self.sub("kimi", kind="kimi")
        self.herdr.agents = lambda: [{"name": "s-p-kimi", "agent_status": "idle"}]  # herdr's Kimi integration
        self.b.reopen_all = lambda records: None
        self.b.recover()
        self.assertEqual(kimi["status"], "reopening")

    def test_a_running_turn_is_interrupted_and_the_conversation_resumed(self):
        agent(self.b, "p")
        record = self.sub("fix", resume_id="abc", turn={"n": 2, "status": "running", "started": time.time(),
                                                        "interim": None})
        self.assertTrue(self.b.reopen(record))
        self.assertEqual(self.launches, [["--resume", "abc", "--x"]])
        self.assertEqual(record["turn"]["status"], "interrupted")
        notice = [d["text"] for d in self.b.queue if d["to"] == "p"][0]
        self.assertIn("in its conversation", notice)

    def test_a_first_prompt_never_sent_goes_out_after_reopening(self):
        agent(self.b, "p")
        record = self.sub("new", status="starting", pending_prompt="do it",
                          turn={"n": 1, "status": "sending", "started": time.time(), "interim": None})
        self.b.reopen(record)
        prompts = [d for d in self.b.queue if d["to"] == "p/new" and d["type"] == "prompt"]
        self.assertEqual(len(prompts), 1)
        self.assertIn("do it", prompts[0]["text"])
        self.assertEqual(record["turn"]["status"], "sending")

    def test_a_conversation_that_cannot_reopen_starts_fresh_and_says_so(self):
        agent(self.b, "p")
        record = self.sub("lost", resume_id="gone")
        self.b.still_running = lambda record, seconds=8.0: False
        self.b.reopen(record)
        self.assertEqual(self.launches, [["--resume", "gone", "--x"], ["--x"]])
        self.assertIn("remembers nothing", [d["text"] for d in self.b.queue if d["to"] == "p"][0])

    def test_no_parent_no_reopen(self):
        record = self.sub("orphan")
        self.assertFalse(self.b.reopen(record))
        self.assertEqual(record["status"], "exited")

    def test_records_survive_in_the_config_dir(self):
        record = self.sub("kept")
        self.b.save_agent(record)
        import os
        self.assertTrue(os.path.exists(self.b.durable_path("p/kept")))
        record["status"] = "exited"
        self.b.save_agent(record)
        self.assertFalse(os.path.exists(self.b.durable_path("p/kept")))


class TargetDirs(unittest.TestCase):
    def test_cargo_layouts(self):
        from herd.resources import cargo_target_root
        self.assertEqual(cargo_target_root("/tmp/x-target/lint/deps"), "/tmp/x-target")
        self.assertEqual(cargo_target_root("/w/target/release/build/foo-1a2b"), "/w/target")
        self.assertEqual(cargo_target_root("/w/target/aarch64-apple-darwin/release/deps"), "/w/target")


class Quota(unittest.TestCase):
    def test_a_limit_seen_once_holds_every_agent_of_that_cli(self):
        b = make_broker()
        agent(b, "api-codex")
        b.agents["api-codex"]["kind"] = "codex"
        b.note_quota(b.agents["api-codex"], "usage-limit",
                     "You've hit your usage limit. Visit chatgpt.com or try again at 6:30 PM.")
        reason = b.quota_block("codex")
        self.assertIn("api-codex", reason)
        self.assertIn("try again at 6:30 PM", reason)
        self.assertIsNone(b.quota_block("claude"))
        b.quota["codex"]["until"] = time.time() - 1
        self.assertIsNone(b.quota_block("codex"))


class TopVisibility(unittest.TestCase):
    def test_agents_see_other_mains_as_totals(self):
        b = make_broker()
        agent(b, "api-claude")
        agent(b, "infra-db")
        agent(b, "infra-db/build", tier="sub", parent="infra-db")
        agent(b, "api-claude/fix", tier="sub", parent="api-claude")
        b.usage = {"infra-db": {"cpu": 10, "rss": 100}, "infra-db/build": {"cpu": 400, "rss": 1000},
                   "api-claude": {"cpu": 5, "rss": 50}, "api-claude/fix": {"cpu": 50, "rss": 70}}
        rows = {r["id"]: r for r in b.top_snapshot({"id": "api-claude"})["agents"]}
        self.assertNotIn("infra-db/build", rows)
        self.assertEqual(rows["infra-db"]["cpu"], 410)
        self.assertIn("api-claude/fix", rows)
        everyone = {r["id"] for r in b.top_snapshot(None)["agents"]}
        self.assertIn("infra-db/build", everyone)


if __name__ == "__main__":
    unittest.main()
