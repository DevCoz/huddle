# herd

让这台机器上的 coding agent（Claude Code、Codex、Kimi、Grok、Antigravity/agy）都跑在同一个
herdr session 里：不同项目的主 agent 可以互相发消息，任何 agent 都可以起任意 CLI 的子 agent，
大家共用机器时按槽位、端口和额度协调。agent 怎么用 herd 写在 `skill/SKILL.md`，它会装进
各 CLI 的 skill 目录；这份文件只给人看。

## 安装

需要 `python3.12` 和 `herdr`。在仓库里执行 `bin/herd install`，它先列出要做的事，确认后执行
（`--yes` 直接执行）：

- 建立 `~/.local/bin/herd` 链接，第一次时写入默认配置 `~/.config/herd/agents.toml`；
- 写入 Claude、Grok、agy 的 hook 文件（只在 herd 启动的会话里生效）；
- 把 skill 装进 `~/.agents/skills/herd`（Codex、Kimi、Grok 读这里），给 Claude Code 建软链接，
  给 agy 放副本；`~/.agents/skills` 里的其他 skill 也一并这样同步；
- 加上 Claude 的 `Bash(herd:*)` 和 agy 的 `command(herd)` 权限规则（先备份）；
- 加一个登录启动项（`~/Library/LaunchAgents/local.herd.up.plist`），登录时恢复重启前的 agent。

## 常用命令

```bash
herd claude                    # 在当前项目启动主 agent 并打开 herdr；也可以是 codex、kimi、grok、agy
herd claude --name db --charter "维护本地数据库"   # 指定身份和职责
herd claude --name db --resume # 接上这个身份上次的对话
herd attach                    # 打开 herdr，查看所有 agent
herd top                       # 资源占用、槽位、端口、谁在用什么
herd peers                     # 所有主 agent 和它们的职责
herd skills [sync]             # 共享 skill 在各 CLI 的状态 / 立即同步
herd doctor                    # 检查安装、版本、登录、磁盘
herd selftest                  # 用真实 CLI 跑一遍（CLI 升级后跑），约 3 分半
```

herdr 或机器重启后，任何一个 herd 命令都会重新打开之前的 agent，并接上原来的对话。

## 文件在哪

- `~/.config/herd/agents.toml`：子 agent 的 profile、主 agent 的启动参数、各种上限、槽位数。
- `~/.config/herd/`：`mains.json`（主 agent 的身份和上次对话）、`agents/`（运行中 agent 的记录，
  用来重启恢复）、`skill-sync.json`、`codex-hook-trust.json`。
- `/tmp/herd/`：运行目录，broker 日志在 `broker.log`。
- `~/Library/Logs/herd-up.log`：登录启动项的输出。

移除登录启动项：`launchctl bootout gui/$(id -u)/local.herd.up; rm ~/Library/LaunchAgents/local.herd.up.plist`。
