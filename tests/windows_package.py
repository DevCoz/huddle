"""Exercise the shipped launcher, installer and daemon in a disposable Windows profile."""

from concurrent.futures import ThreadPoolExecutor
import http.client
import json
import os
from pathlib import Path
import re
import socket
import subprocess
import sys
import tempfile
import zipfile


def check_package(package, root):
    with zipfile.ZipFile(package) as archive:
        archive.extractall(root / "unpacked skill")
    skill = root / "unpacked skill" / "huddle"
    launcher = skill / "bin" / "huddle.cmd"
    home = root / "profile"
    bin_dir = root / "commands"
    bin_dir.mkdir()
    # Satisfy the installer's backend/CLI prerequisites without a provider account.
    (bin_dir / "hc.cmd").write_text("@exit /b 1\n")
    (bin_dir / "codex.cmd").write_text("@exit /b 1\n")
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        port = sock.getsockname()[1]

    env = {k: v for k, v in os.environ.items()
           if not k.startswith(("HUDDLE_", "HERDR_", "HC_", "CODEX_"))}
    system = Path(env["SYSTEMROOT"]) / "System32"
    env.update(USERPROFILE=str(home), HOME=str(home),
               LOCALAPPDATA=str(home / "local"), APPDATA=str(home / "roaming"),
               HUDDLE_RUNTIME=str(root / "run"), HUDDLE_RELAY=str(root / "relay"),
               HUDDLE_MCP_PORT=str(port),
               PATH=os.pathsep.join(map(str, [bin_dir, system, system / "WindowsPowerShell/v1.0"])))
    installed = home / ".agents/skills/huddle/bin/windows-amd64/huddle.exe"

    def run(exe, *args):
        result = subprocess.run([str(exe), *args], cwd=root, env=env, timeout=45,
                                capture_output=True, encoding="utf-8", errors="replace")
        if result.returncode:
            raise RuntimeError(f"{args[0]} exited {result.returncode}: {result.stderr}")
        return result.stdout

    def status_pid():
        return int(re.search(r"^pid:\s+(\d+)", run(launcher, "status"), re.M)[1])

    try:
        with ThreadPoolExecutor(2) as workers:
            pids = list(workers.map(lambda _: status_pid(), range(2)))
        assert pids[0] == pids[1]
        run(launcher, "install", "--yes")
        assert installed.is_file()
        assert "nothing to do" in run(launcher, "install", "--yes")
        assert any(p["name"] == "codex" for p in json.loads(run(installed, "profiles", "--json")))

        conn = http.client.HTTPConnection("127.0.0.1", port, timeout=15)
        try:
            token = (home / "roaming/huddle/mcp-token").read_text().strip()
            body = json.dumps({"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
            conn.request("POST", "/mcp", body=body, headers={"Authorization": "Bearer " + token})
            response = conn.getresponse()
            assert response.status == 200, response.status
            assert "list_agents" in {t["name"] for t in json.load(response)["result"]["tools"]}
        finally:
            conn.close()
        run(installed, "uninstall", "--yes")
        assert not installed.exists()
        assert (home / "roaming/huddle/agents.json").is_file()
        assert not (root / "run/huddle.sock").exists()
        assert not list((home / "roaming/Microsoft").rglob("huddle-daemon.cmd"))
    finally:
        if (root / "run/huddle.sock").exists():
            run(launcher, "uninstall", "--yes")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory(prefix="huddle-") as temp:
        check_package(Path(sys.argv[1]).resolve(), Path(temp))
    print("Windows package smoke test passed")
