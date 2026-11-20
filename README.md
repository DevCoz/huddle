# herd

让在 herdr 里运行的 coding agent（Claude Code、Codex、Kimi、Grok、Antigravity/agy）互相配合：
同一个 herdr session 里不同项目的主 agent 可以互相发消息，任何 agent 都可以起任意 CLI 的子
agent 并拿回它的回答。agent 怎么用 herd 写在 `skill/SKILL.md`，它会装进各 CLI 的 skill 目录；这份
文件只给人看。

正常用 herdr 就行：在 herdr 里开的 Claude Code、Codex、Kimi、Grok、agy 会被自动认出来，成为
主 agent（名字是"项目名-CLI 名"，显示在侧边栏），不需要敲 herd 命令。同一个 herdr session 里
的 agent 都能互相找到，不管在哪个 space（新建 space：`ctrl+b` 再按 `shift+n`）。herd 本身也是
一个 herdr 插件：herdr 发现 agent 时登记它，session 启动时拉起 relay，主 agent 的 pane 关掉时
关掉它起的子 agent。

别的 agent 发来的消息，要等目标 agent 空闲、并且输入框里没有你没发出去的字时才会打进去，不会
和你正在写的内容混在一起。

herd 没有常驻的调度进程，状态都在 herdr 里：每个 agent 的身份、职责、在做什么记在它的 pane
上（herdr 侧边栏显示），忙闲状态来自 herdr，会话 id 来自 herdr 的各 CLI 集成，回合的回答从
CLI 自己的对话记录里读。唯一的后台进程是 relay：Codex 等 CLI 的沙盒连不上 herdr，它们的
herd 命令由 relay 在沙盒外代为执行。

## 安装

需要 `python3.12` 和 `herdr`。在仓库里执行 `bin/herd install`，它先列出要做的事，确认后执行
（`--yes` 直接执行）：

- 建立 `~/.local/bin/herd` 链接，第一次时写入默认配置 `~/.config/herd/agents.toml`；
- 把 skill 装进 `~/.agents/skills/herd`（Codex、Kimi、Grok 读这里），给 Claude Code 建软链接，
  给 agy 放副本；
- 装上 herdr 对五个 CLI 的集成（`herdr integration install …`），让 herdr 知道每个 pane 的会话 id；
- 把这个仓库链接成 herdr 插件（`herdr plugin link`）；
- 在 `~/.codex/config.toml` 里设 `features.daemon_auto_start = false`，并停掉已经在跑的 Codex 后台
  服务：Codex 默认把会话放在一个共享的后台服务里运行，那里执行的命令不知道自己在哪个 herdr pane，
  herd 和 herdr 就认不出它。之后用 `codex remote-control` 或 `codex agents` 会重新拉起它，
  `herd doctor` 会提示；
- 加上 Claude 的 `Bash(herd:*)` 和 agy 的 `command(herd)` 权限规则（先备份）。

装完后第一次开 Codex 会问是否信任 herdr 的 hook，选 "Trust all and continue"。

## 命令（都不是必需的）

```bash
herd claude                    # 在当前项目启动主 agent 并打开 herdr；也可以是 codex、kimi、grok、agy
herd claude --name db --charter "维护本地数据库"   # 指定身份和职责（agent 也可以自己用 herd me 声明）
herd attach                    # 打开 herdr，查看所有 agent
herd peers                     # 所有主 agent、职责和在做什么
herd ls                        # 所有子 agent
herd up                        # 启动 herdr session 和 relay
herd doctor                    # 检查安装、版本、登录
herd selftest                  # 用真实 CLI 跑一遍（CLI 升级后跑）
```

## 文件在哪

- `~/.config/herd/agents.toml`：子 agent 的 profile、主 agent 的启动参数、子 agent 数量上限。
- `~/.config/herd/mains.json`：主 agent 的职责，下次同名 agent 启动时沿用。
- `/tmp/herd-<session>/`（默认 session 是 `/tmp/herd-default/`）：运行目录，回合结果、待投递
  的消息、`bg.log`（后台投递）、`relay.log`。
