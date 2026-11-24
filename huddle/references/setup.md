# Setting up huddle

Read this when `huddle` is not on PATH or `huddle doctor` reports a problem.
Setup changes your user's machine, so go step by step: say what each step
does, run what they agree to, and let them run anything they prefer to do
themselves. `<skill>` below is the folder this file's parent `SKILL.md` lives
in.

## 1. Check what is there

```bash
uname -s                      # Darwin or Linux; huddle does not run on Windows
python3 --version             # 3.11 or newer (or uv installed: uv --version)
herdr --version               # the terminal workspace huddle builds on
command -v claude codex kimi grok agy   # the coding agents installed
```

- **Python** older than 3.11 and no `uv`: ask your user to install a newer
  one (`brew install python`, their package manager, or
  `curl -LsSf https://astral.sh/uv/install.sh | sh`).
- **herdr** missing: it is a free, open-source terminal workspace for coding
  agents (https://herdr.dev). Install it with
  `curl -fsSL https://herdr.dev/install.sh | sh` or `brew install herdr`.
- **Coding agents**: huddle works with Claude Code (`claude`), Codex
  (`codex`), Kimi Code (`kimi`), Grok (`grok`) and Antigravity CLI (`agy`).
  One is enough; each needs to be installed and logged in by your user.

## 2. Install

```bash
<skill>/bin/huddle install
```

It lists what it will do and changes nothing until confirmed. Show your user
the list; when they agree, run it again with `--yes` (or let them answer the
prompt in their terminal). Depending on what is installed it will:

- make `~/.agents/skills/huddle` the installed copy of this skill (Codex, Kimi
  and Grok read skills there), link it into `~/.claude/skills` for Claude
  Code and copy it into `~/.gemini/config/skills` for agy;
- link `~/.local/bin/huddle` so every agent can run `huddle`;
- write the default subagent profiles to `~/.config/huddle/agents.toml`;
- install herdr's integration for each installed CLI
  (`herdr integration install <cli>`), so herdr knows which conversation runs
  in each pane;
- link huddle as a herdr plugin (`herdr plugin link`): herdr then makes each
  coding agent started in it a huddle agent;
- for Codex, set `features.daemon_auto_start = false` in
  `~/.codex/config.toml` and stop a running Codex background server. Codex
  otherwise runs sessions in one shared background process whose commands
  cannot tell which herdr pane they belong to. A Codex window attached to that
  server loses its session when it stops; `codex resume` reopens it;
- allow `Bash(huddle:*)` in `~/.claude/settings.json` (Claude Code; Grok reads
  it too) and `command(huddle)` in agy's settings, so agents can run huddle
  without a prompt each time. Settings files are backed up first
  (`*.bak-huddle`).

If it says `~/.local/bin` is not on PATH, help your user add
`export PATH="$HOME/.local/bin:$PATH"` to their shell profile.

## 3. Start working in herdr

huddle connects only agents that run inside herdr. Tell your user:

- Run `herdr` in a terminal. Inside it, `ctrl+b` then `shift+n` opens a new
  space (one per project works well), `ctrl+b` then `c` a new tab.
- Start the coding agents there as usual (`claude`, `codex`, ...). Each one
  becomes a main agent named after its project folder and CLI, shown in
  herdr's sidebar.
- Agents already running outside herdr, or started before the install, are
  not connected: restart them inside herdr. That includes you, if you are
  running outside herdr now.
- The first Codex session after the install asks once to trust herdr's hook:
  choose "Trust all and continue".

## 4. Check

```bash
huddle doctor        # every install check should pass
huddle peers         # inside herdr: the main agents running
```

`huddle selftest` drives each installed CLI for real in a separate herdr
session (a few short turns each, which cost tokens). Suggest it after the
install and after a CLI upgrade; ask before running it.

## Problems

- **"this Codex session gives its commands no herdr pane"**: Codex runs in its
  background server. Run `huddle install` and restart that Codex.
- **"sandbox cannot reach herdr and the relay is not running"**: run
  `huddle up` (it starts herdr's session and huddle's relay).
- **An agent is missing from `huddle peers`**: it runs outside herdr, or
  started before huddle was linked into herdr. Restart it inside herdr, or run
  `huddle up` to pick up agents already running.
- **Every huddle command asks for permission**: run `huddle install` again
  (it adds the rules for Claude Code, Grok and agy). Kimi asks before
  commands unless started with `-y`; approve huddle when it asks.
- **`huddle doctor` warns about a CLI version**: huddle reads each CLI's screen
  and transcripts, which can change between versions. Run
  `huddle selftest <cli>` to check that CLI.

To update huddle: run `bin/huddle install` from the new version's folder. It
keeps the user's profiles and charters; running agents switch over without a
restart.

To remove huddle: `huddle uninstall` (it lists what it removes; `--purge` also
removes the user's profiles and charters).
