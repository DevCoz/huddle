# huddle

[English](README.md)

让你的 coding agent 协同工作。huddle 让你在 [herdr](https://herdr.dev) 里运行的
agent（Claude Code、Codex、Kimi Code、Grok、Antigravity CLI）能互相找到、互相求助，
还能把活交给任意一种 CLI 的子 agent，而你在 herdr 的侧边栏里就能看到这一切。

- **不同项目的 agent 能对话。** `api` 仓库里的 agent 可以请负责数据库的 agent 清空一张表，
  回复会直接回到它自己的对话里。
- **任何 agent 都能起任意 CLI 的子 agent。** Claude Code 可以把修复交给一个 Codex 子
  agent，把评审交给 Antigravity 上的 Gemini，然后像用自带的子 agent 一样跟每个接着聊。
- **每个 agent 都会说明自己负责什么。** agent 可以声明自己的职责（"维护本地 Postgres"）
  和正在做的事，herdr 侧边栏会显示出来，其他 agent 也据此决定该找谁。
- **不用学新东西。** 你照常跟 agent 说话就行，其余的 skill 会教给它们。

## 用起来是什么样

你在 herdr 里开几个 agent，每个项目一个。huddle 按"项目名-CLI 名"给它们起名
（`api-claude`、`infra-codex`），并在侧边栏显示每个负责什么、正在做什么。然后你只要说：

> 记住：这个会话负责本地的 Postgres 和 Redis。

> 请数据库那个 agent 把 dev 的 users 表清空，然后重跑登录测试。

> 让一个 Codex 子 agent 修好失败的 auth 测试，再让一个 agy 子 agent 评审这个修复。

剩下的 agent 会用 huddle 完成。别的 agent 发来的消息以 `[huddle]` 开头，agent 会把它当成
同事的请求而不是你的指令：任何破坏性的、或超出它职责的事，都会回来问你。

## 环境要求

- macOS 或 Linux
- [herdr](https://herdr.dev) 0.9.5 或更新（免费、开源）
- Python 3.11 或更新（或者装了 [uv](https://docs.astral.sh/uv/)，它会自动准备）
- 至少装好并登录以下之一：Claude Code、Codex、Kimi Code、Grok、Antigravity CLI

## 安装

**让 agent 来装。** 给你的 coding agent 装上这个 skill 后，对它说：*"帮我设置 huddle"*。
skill 会带它走完每一步（[references/setup.md](references/setup.md)）：需要时安装 herdr、运行
安装程序、检查结果。改动你的系统之前它会先问你。

**或者自己装：**

```bash
curl -fsSL https://herdr.dev/install.sh | sh   # 还没装 herdr 的话（或 brew install herdr）
<skill 目录>/bin/huddle install               # 列出要做的事，确认后执行
huddle doctor                                 # 检查结果
```

`huddle install` 会做这些事：
- 把 `~/.agents/skills/huddle` 作为安装好的那份（Claude Code 用软链接，Antigravity 用副本）；
- 把 `huddle` 命令放进 `~/.local/bin`；
- 为你装的每个 CLI 安装 herdr 的集成；
- 把 huddle 作为插件链接进 herdr；
- 让 Codex 的每个会话在自己的终端里运行；
- 在 Claude Code 和 Antigravity 的权限设置里放行 `huddle`（改之前先备份）。

**更新**：把新版压缩包解压到任意位置，运行其中的 `bin/huddle install`（或者让 agent 去运行它）。
你的 profile 和职责记录都会保留，正在运行的 agent 不用重启就会用上新版。

然后运行 `herdr`，在里面启动你的 agent。安装前已经在跑的、或者在 herdr 外面开的 agent，
要在 herdr 里重启一下。安装后第一次开 Codex 会问是否信任 herdr 的 hook，选
*Trust all and continue*。

## 日常使用

平时照常用 herdr：`ctrl+b` 再按 `shift+n` 新建一个 space（一个项目一个就很好），`ctrl+b`
再按 `c` 新建 tab。你在里面启动的每个 coding agent 都会自动加入。有几点值得知道：

- **职责。** 告诉 agent 它负责什么，它会记成自己的职责（charter），其他 agent 找它之前会先看
  这个。同名的 agent 下次启动时，huddle 会沿用这份职责。
- **谁来回应。** 被别的 agent 求助时，agent 只在你允许的范围内回应；破坏性的、或对外的
  请求（删数据、push、部署、花钱）会回来问你。
- **子 agent** 以 tab 的形式开在项目的 space 里，侧边栏显示为 `名字 ← 父 agent`。你可以看着
  它们干活，也可以直接在里面打字。关掉主 agent 的 pane，它的子 agent 会一起关掉。
- **消息不会打断你。** 发给某个 agent 的消息，要等它空闲、并且输入框里没有你没发出去的字时
  才会打进去，不会跟你正在写的内容混在一起，也不会跑进你对它所提问题的回答里。
- **能互相找到的范围是同一个 herdr session**，跨这个 session 里的所有 space。直接运行
  `herdr` 打开的就是默认 session。

## 子 agent 的 profile

profile 就是一个 CLI 加上它的启动参数，默认有 `claude`、`codex`、`kimi`、`kimi-scan`、
`grok`、`agy`、`agy-boost`、`agy-swarm`。每个都用该 CLI 的默认模型，并以自动审查模式运行：
常规操作直接执行，有风险的操作由该 CLI 自己的审查机制判断（Kimi 没有审查机制，遇到敏感操作
会询问）。

编辑 `~/.config/huddle/agents.toml` 可以：
- 修改默认的 profile；
- 新增自己的 profile，比如指定模型和推理强度的 Codex；
- 调整数量上限，默认每个 agent 最多 4 个在跑的子 agent，总共 10 个。

`huddle profiles` 显示 agent 能看到的 profile。

## 命令

这些命令平时很少需要你自己敲，主要是 agent 在用。

```bash
huddle peers                   # 所有主 agent：名字、CLI、项目、状态、职责、正在做什么
huddle doctor                  # 检查安装、CLI 版本和登录
huddle up                      # 不打开 herdr，只启动 herdr session 和 huddle 的 relay
huddle claude                  # 在当前项目启动主 agent 并打开 herdr（也可以是 codex、kimi、grok、agy）
huddle claude --name db --charter "维护本地 Postgres"   # 指定名字和职责
huddle selftest                # 用每个已装的 CLI 真实地跑一遍（每个几轮简短对话）
huddle uninstall               # 撤销安装（--purge 连 profile 和职责记录一起删）
```

agent 用的是 `huddle me`、`ask`、`tell`、`reply`、`spawn`、`send`、`wait`、`result`、
`steer`、`stop`、`close`、`ls`、`peek`、`answer`，见 [SKILL.md](SKILL.md)。

## 工作原理

herdr 就是登记处：
- 每个 agent 的名字、职责和当前工作记在它的 pane 上；
- herdr 告诉 huddle 每个 CLI 是在工作还是空闲；
- herdr 的集成告诉 huddle 哪个对话在哪个 pane 里运行。

消息和任务在目标 agent 空闲时打进它的 pane，子 agent 的回答从它所用 CLI 自己的对话记录里读取。

huddle 没有自己的服务进程。唯一的例外是每个 session 一个小小的 relay，给沙盒连不上 herdr 的
agent（Codex、Grok）用：它们的 huddle 命令通过 `/tmp/huddle-<session>/` 里的文件交给 relay，
由 relay 在沙盒外执行。

## 隐私与安全

- 一切都在你的机器上运行，huddle 不向任何地方发送数据。每个子 agent 会把它的任务和读到的内容
  发给它所用 CLI 的服务商，这跟你平时直接用那个 CLI 一样。
- 别的 agent 的请求不等于你的授权。skill 会要求 agent 守在你给的范围内，破坏性或对外的事先问你。
- 子 agent 的操作由它所用 CLI 自己的审查机制把关：Claude Code 的 auto 模式、Codex 的自动审查、
  Grok 和 Antigravity 的 auto 模式。Kimi 没有审查机制，敏感操作前会询问。想换一种方式运行，
  改 profile 的参数即可。

## 排查问题

运行 `huddle doctor`，它发现的每个问题都附带修复命令。常见情况见
[references/setup.md](references/setup.md#problems)。huddle 会读取各 CLI 的屏幕和对话记录，
这些可能随 CLI 版本变化；CLI 升级后，用 `huddle selftest <cli>` 检查一下。

已测试版本：herdr 0.9.5、Claude Code 2.1.331、Codex 0.170.0、Kimi Code 2.7.0、Grok 1.0.92、
Antigravity CLI 1.5.15。

## 文件位置

- `~/.agents/skills/huddle/`：安装好的 skill 和程序
- `~/.config/huddle/agents.toml`：你的 profile 和数量上限
- `~/.config/huddle/mains.json`：每个主 agent 的职责，下次沿用
- `/tmp/huddle-<session>/`：运行目录（回合结果、待投递的消息、日志）
