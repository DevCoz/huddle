# huddle

[中文](README.zh-CN.md)

Your coding agents, working together. huddle lets the agents you run in
[herdr](https://herdr.dev) (Claude Code, Codex, Kimi Code, Grok, Antigravity
CLI) find each other, ask each other for help, and hand work to subagents on
any of those CLIs, while you watch all of it in herdr's sidebar.

- **Agents in different projects talk.** The agent in your `api` repo can ask
  the agent that looks after your database to reset a table, and gets the
  answer back in its own conversation.
- **Any agent can run subagents of any CLI.** Claude Code can hand a fix to a
  Codex subagent and a review to Gemini through Antigravity, then continue
  the conversation with each, like with its own native subagents.
- **Everyone says what they do.** Each agent can declare its responsibility
  ("maintains the local Postgres") and what it is doing right now; herdr's
  sidebar shows both, and other agents choose whom to ask by them.
- **Nothing to learn.** You keep talking to your agents. The skill teaches
  them the rest.

## What it looks like

You open a few agents in herdr, one per project. huddle names each after its
project and CLI (`api-claude`, `infra-codex`) and shows in the sidebar what
each is responsible for and doing. Then you just ask:

> Remember: this session looks after the local Postgres and Redis.

> Ask the database agent to empty the dev users table, then rerun the login tests.

> Have a Codex subagent fix the failing auth tests, then get an agy subagent to review the fix.

The agent does the rest with huddle. Messages from other agents reach it
marked `[huddle]`, and it treats them as coming from a colleague, not from
you: anything destructive or outside its job comes back to you to approve.

## Requirements

- macOS or Linux
- [herdr](https://herdr.dev) 0.9.5 or newer (free, open source)
- Python 3.11 or newer (or [uv](https://docs.astral.sh/uv/), which fetches one)
- At least one of: Claude Code, Codex, Kimi Code, Grok, Antigravity CLI,
  installed and logged in

## Install

**Let your agent do it.** With the skill installed for your coding agent,
say: *"Set up huddle."* The skill walks it through every step
([references/setup.md](references/setup.md)): installing herdr if needed,
running the installer, and checking the result. It asks you before changing
anything.

**Or do it yourself:**

```bash
curl -fsSL https://herdr.dev/install.sh | sh   # if herdr is not installed (or: brew install herdr)
<skill folder>/bin/huddle install             # lists the steps, asks, then applies them
huddle doctor                                 # checks the result
```

`huddle install` makes `~/.agents/skills/huddle` the installed copy (Claude
Code gets a link, Antigravity a copy), puts `huddle` in `~/.local/bin`,
installs herdr's integration for each of your CLIs, links huddle into herdr as
a plugin, sets Codex to run each session in its own terminal, and allows
`huddle` in Claude Code's and Antigravity's permission settings (with backups).

**To update**, unzip the new version anywhere and run its `bin/huddle install`
(or ask your agent to run it). Your profiles and charters are kept, and agents
already running switch over without a restart.

Then run `herdr`, and start your agents inside it. Agents started before the
install, or outside herdr, need a restart inside herdr. The first Codex
session asks once to trust herdr's hook: choose *Trust all and continue*.

## Using it

Day to day you use herdr as usual: `ctrl+b` `shift+n` opens a new space (one
per project works well), `ctrl+b` `c` a new tab. Every coding agent you start
there joins in. A few things worth knowing:

- **Responsibilities.** Tell an agent what it is in charge of. It records that
  as its charter, which other agents read before asking it for anything.
  huddle remembers the charter for the next agent with the same name.
- **Who answers.** An agent asked something by another agent answers within
  what you allowed it; destructive or outward-facing requests (deleting data,
  pushing, deploying, spending money) come back to you.
- **Subagents** open as tabs in the project's space, named `name ← parent`.
  You can watch or type into them. Closing a main agent's pane closes its
  subagents.
- **Messages never interrupt you.** A message for an agent waits until it is
  idle and its input box is empty, so it never mixes with what you are typing
  or lands in your answer to a question the agent asked you.
- **Agents find each other within one herdr session**, across all its spaces.
  `herdr` alone opens the default session.

## Subagent profiles

A profile is a CLI plus its arguments: `claude`, `codex`, `kimi`,
`kimi-scan`, `grok`, `agy`, `agy-boost`, `agy-swarm` by default. Each runs on
that CLI's default model in its auto-review mode: routine work runs without
stopping, and the CLI's own reviewer judges risky actions (Kimi, which has no
reviewer, asks). Edit
`~/.config/huddle/agents.toml` to change them, add your own (for example a
Codex profile on a specific model and reasoning effort), or change the limits
(by default 4 live subagents per agent, 10 in total).
`huddle profiles` shows what your agents see.

## Commands

You rarely need these; they are what your agents run.

```bash
huddle peers                   # main agents: name, CLI, project, state, charter, what they are doing
huddle doctor                  # check the install, CLI versions and logins
huddle up                      # start herdr's session and huddle's relay without opening herdr
huddle claude                  # start a main agent in this project and open herdr (or codex, kimi, grok, agy)
huddle claude --name db --charter "Maintains the local Postgres"   # with a name and a charter
huddle selftest                # drive each installed CLI through huddle for real (a few short turns each)
huddle uninstall               # undo the install (--purge also removes profiles and charters)
```

Agents use `huddle me`, `ask`, `tell`, `reply`, `spawn`, `send`, `wait`,
`result`, `steer`, `stop`, `close`, `ls`, `peek` and `answer`; see
[SKILL.md](SKILL.md).

## How it works

herdr is the registry: each agent's name, charter and current work are
recorded on its pane, herdr reports whether each CLI is working or idle, and
herdr's integrations tell which conversation runs where. A message or prompt
is typed into the target's pane once it is free, and a subagent's answer is
read from its CLI's own conversation log. There is no server of huddle's own
except one small relay per session for agents whose sandbox cannot reach
herdr (Codex, Grok): their huddle commands go through files in
`/tmp/huddle-<session>/`, and the relay runs them outside the sandbox.

## Privacy and safety

- Everything runs on your machine. huddle sends nothing anywhere; each
  subagent sends its prompt and what it reads to its own CLI's provider, as
  that CLI always does.
- A request from another agent is not your authorization. The skill tells
  agents to keep within what you gave them and to ask you about anything
  destructive or outward-facing.
- A subagent's actions are checked by its CLI's own reviewer: Claude Code's
  auto mode, Codex's auto-review, Grok's and Antigravity's auto mode. Kimi has
  no reviewer; it asks before sensitive actions. Change a profile's arguments
  to run it differently.

## Troubleshooting

Run `huddle doctor`; every problem it finds comes with the command that
fixes it. Common cases are in [references/setup.md](references/setup.md#problems).
huddle reads each CLI's screen and conversation log, which can change between
CLI versions: after an upgrade, `huddle selftest <cli>` checks that CLI.

Tested with herdr 0.9.5, Claude Code 2.1.331, Codex 0.170.0, Kimi Code 2.7.0,
Grok 1.0.92 and Antigravity CLI 1.5.15.

## Files

- `~/.agents/skills/huddle/`: the installed skill and program
- `~/.config/huddle/agents.toml`: your profiles and limits
- `~/.config/huddle/mains.json`: each main agent's charter, kept for next time
- `/tmp/huddle-<session>/`: runtime (turn results, pending messages, logs)
