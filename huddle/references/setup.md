# Setting up huddle

Read this when `huddle` is not on PATH or `huddle doctor` reports a problem.
Setup changes your user's machine, so go step by step: say what each step
does, run what they agree to, and let them run anything they prefer to do
themselves. `<skill>` below is the folder this file's parent `SKILL.md` lives
in.

## 1. Check what is there

**Windows x64** — open PowerShell in the extracted skill folder (the one
containing `SKILL.md`). Check which programs are available.

```powershell
Get-Command herdr,hc,claude,codex,kimi,grok,agy,tar.exe -ErrorAction SilentlyContinue
```

**macOS or Linux**

```bash
uname -sm                     # Darwin arm64, or Linux x86_64/aarch64
command -v xz                 # Linux only: needed once, to unpack the program
hc --version                  # herdr-app's terminal core, if herdr-app is installed
herdr --version               # herdr, if installed (0.9.5 or newer)
command -v claude codex kimi grok agy   # the coding agents installed
```

- **Platform**: huddle runs on Windows x64, macOS on Apple silicon and Linux (x64, arm64).
  Each platform has its own zip; the program sits in it as
  `bin/<platform>/huddle.tar.xz`. On Windows, the launcher uses PowerShell and
  the built-in `tar.exe` to unpack it on first run. Linux uses `xz`, provided
  by the xz-utils package on most distributions.
- **herdr-app or herdr**: huddle connects the agents that run inside one of
  them. If neither is installed, point your user to https://herdr.dev for
  herdr-app.
- **Coding agents**: huddle works with Claude Code (`claude`), Codex
  (`codex`), Kimi Code (`kimi`), Grok (`grok`) and Antigravity CLI (`agy`).
  One is enough; each needs to be installed and logged in by your user.

## 2. Install

**Windows PowerShell**, from the extracted skill folder

```powershell
.\bin\huddle.cmd install
```

**macOS or Linux**

```bash
<skill>/bin/huddle install
```

It lists what it will do and changes nothing until confirmed. Show your user
the list; when they agree, run it again with `--yes` (or let them run it in
their terminal). Depending on what is installed it will:

- make `~/.agents/skills/huddle` the installed copy of this skill (Codex, Kimi
  and Grok read skills there), link it into `~/.claude/skills` for Claude
  Code and copy it into `~/.gemini/config/skills` for agy;
- add the installed executable directory to the Windows user Path, or link
  `huddle` into `~/.local/bin` on macOS and Linux;
- start huddle's background service and register it to start at login
  (a shortcut to the installed launcher in the Windows Startup folder, a
  LaunchAgent on macOS, or a systemd user unit on Linux);
- for Codex, set `features.daemon_auto_start = false` in
  `~/.codex/config.toml` and stop a running Codex background server. Codex
  otherwise runs sessions in one shared background process whose commands
  cannot tell which terminal they belong to. A Codex window attached to that
  server loses its session when it stops; `codex resume` reopens it;
- allow `Bash(huddle:*)` in `~/.claude/settings.json` (Claude Code; Grok reads
  it too) and `command(huddle)` in agy's settings, so agents can run huddle
  without a prompt each time. Settings files are backed up first
  (`*.bak-huddle`);
- with herdr installed: install herdr's integration for each installed CLI
  and link huddle as a herdr plugin;
- with ChatGPT desktop installed: add huddle to `~/.codex/config.toml` as an
  MCP server (ChatGPT desktop reads its MCP servers there); with Claude
  desktop installed: add `huddle mcp` to its MCP servers.

On Windows, reopen herdr and your terminal to inherit the updated user Path.
If you manage Path separately, set `$env:HUDDLE_MANAGE_PATH = '0'` before
installation. On macOS or Linux, if `~/.local/bin` is missing from PATH, add
`export PATH="$HOME/.local/bin:$PATH"` to the user's shell profile.

### Migrate profiles from before 2.1

If `huddle doctor` reports a legacy `agents.toml`, open the configuration
folder. In Windows PowerShell it is `$env:APPDATA\huddle`. On macOS and Linux
it is `~/.config/huddle`. An explicit `HUDDLE_CONFIG` overrides either path.
Create `agents.json` alongside `agents.toml`, preserving the profile order.

```json
{
  "limits": {"max_children": 4, "max_subagents": 10},
  "main": {"kimi": {"args": ["-y"]}},
  "profiles": [
    {"name": "claude", "kind": "claude", "args": ["--permission-mode", "auto"],
     "after_start": [], "use": "..."}
  ]
}
```

Each `[profile.<name>]` table becomes an entry of `profiles`, and each
`[main.<cli>]` an entry of `main`. Show your user the result, then rename the
old file to `agents.toml.bak`. `huddle profiles` lists what huddle reads.

## 3. Start working

huddle connects only agents that run inside herdr-app or herdr. Tell your
user:

- **herdr-app**: open it and start the coding agents in its tabs, as usual
  (`claude`, `codex`, ... or the agent menu). Each one becomes a main agent
  named after its project folder and CLI. Subagents show up under their
  parent in the agents list.
- **herdr**: run `herdr` in a terminal and start the agents inside it. The
  first Codex session there asks once to trust herdr's hook: choose
  "Trust all and continue".
- Agents already running elsewhere, or started before the install, are not
  connected: restart them inside herdr-app or herdr. That includes you, if
  you are running outside them now.

## 4. Desktop apps (optional)

After the install, your user restarts ChatGPT desktop or Claude desktop so
it picks huddle up. In ChatGPT, huddle's tools are available in Work mode.
For another desktop app that runs local MCP servers, give it the address
from `huddle mcp-url`, or `huddle mcp` as the command for apps that start a
program.

## 5. Check

```text
huddle doctor        # every install check should pass
huddle peers         # the main agents running
```

`huddle selftest` drives each installed CLI for real (a short turn each,
which costs tokens). Suggest it after the install and after a CLI upgrade;
ask before running it.

## Problems

- **`bin/huddle` cannot unpack the program**: on Linux, install `xz`
  (xz-utils); the message says what failed.
- **Legacy profiles** — convert `agents.toml` in `%APPDATA%\huddle` on
  Windows or `~/.config/huddle` on macOS and Linux, following step 2.
- **PowerShell cannot find huddle** — run `.\bin\huddle.cmd install` from
  the extracted skill folder, then reopen herdr and your terminal.
- **"this Codex session gives its commands no terminal"**: Codex runs in its
  background server. Run `huddle install` and restart that Codex.
- **An agent is missing from `huddle peers`**: `huddle peers` lists the
  agents in the same session (herdr-app, or one herdr session), so the agent
  may run in another session. Otherwise it runs outside herdr-app and herdr,
  or started before the install: restart it inside one of them.
- **huddle's background service is not running**: `huddle status` starts it;
  `huddle doctor` says whether it is registered to start at login, and
  `huddle install` registers it.
- **Every huddle command asks for permission**: run `huddle install` again
  (it adds the rules for Claude Code, Grok and agy). Kimi asks before
  commands unless started with `-y`; approve huddle when it asks.
- **A desktop app does not show huddle**: restart the app (ChatGPT: use Work
  mode). `huddle doctor` checks that its entry points at the current
  address and token.
- **`huddle doctor` warns about a CLI version**: huddle reads each CLI's
  screen and conversation log, which can change between versions. Run
  `huddle selftest` to check.

To update, extract the new package and repeat step 2 from its skill folder.
The installer keeps the user's profiles and charters.

To remove huddle: `huddle uninstall` (it lists what it removes; `--purge` also
removes the user's profiles, charters and the desktop apps' token).
