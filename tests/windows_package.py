"""Exercise the shipped launcher, installer and daemon in a disposable Windows profile."""

from concurrent.futures import ThreadPoolExecutor
import http.client
import json
import os
from pathlib import Path
import re
import socket
import struct
import subprocess
import sys
import tempfile
import winreg
import zipfile


def user_path():
    with winreg.OpenKey(winreg.HKEY_CURRENT_USER, "Environment") as key:
        try:
            return winreg.QueryValueEx(key, "Path")
        except FileNotFoundError:
            return None


def check_package(package, root, check_user_path):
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
    if not check_user_path:
        env["HUDDLE_MANAGE_PATH"] = "0"
    before_path = user_path() if check_user_path else None
    cache = home / "local/huddle/cache"
    startup = home / "roaming/Microsoft/Windows/Start Menu/Programs/Startup/huddle-daemon.exe"
    legacy = startup.with_suffix(".cmd")
    legacy.parent.mkdir(parents=True)
    legacy.write_bytes(b'@echo off\r\n"%USERPROFILE%\\.agents\\skills\\huddle\\bin\\windows-amd64\\huddle.exe" status >nul\r\n')

    def run(exe, *args):
        result = subprocess.run([str(exe), *args], cwd=root, env=env, timeout=45,
                                capture_output=True, encoding="utf-8", errors="replace")
        if result.returncode:
            raise RuntimeError(f"{exe.name} {args} exited {result.returncode}: {result.stderr}")
        return result.stdout

    def status_pid():
        return int(re.search(r"^pid:\s+(\d+)", run(launcher, "status"), re.M)[1])

    try:
        with ThreadPoolExecutor(2) as workers:
            pids = list(workers.map(lambda _: status_pid(), range(2)))
        assert pids[0] == pids[1]
        run(launcher, "install", "--yes")
        assert installed.is_file()
        assert not legacy.exists()
        startup_image = startup.read_bytes()
        pe = struct.unpack_from("<I", startup_image, 0x3c)[0]
        assert struct.unpack_from("<H", startup_image, pe + 24 + 68)[0] == 2  # Windows GUI
        if check_user_path:
            assert str(installed.parent) in user_path()[0].split(";")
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
        assert not startup.exists() and not cache.exists()
        if check_user_path:
            assert user_path() == before_path

        # Launch the actual sign-in executable with the daemon initially stopped.
        env["HUDDLE_SERVICE"] = "none"
        run(launcher, "install", "--yes")
        assert not (root / "run/huddle.sock").exists()
        run(startup)
        assert (root / "run/huddle.sock").exists()
        assert status_pid() > 0
        unrelated = cache / "keep.txt"
        unrelated.write_text("keep")
        # The compressed launcher is itself running from the cache during removal.
        run(launcher, "uninstall", "--yes")
        assert list(cache.iterdir()) == [unrelated]
        assert unrelated.read_text() == "keep"
        if check_user_path:
            assert user_path() == before_path
    finally:
        if installed.exists() or (root / "run/huddle.sock").exists():
            run(launcher, "uninstall", "--yes")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory(prefix="huddle-") as temp:
        check_package(Path(sys.argv[1]).resolve(), Path(temp), "--check-user-path" in sys.argv[2:])
    print("Windows package smoke test passed")
