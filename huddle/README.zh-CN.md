# huddle

[English](README.md)

让你的 coding agent 协同工作。huddle 让你在 [herdr-app](https://herdr.dev) 或 herdr
里运行的 agent（Claude Code、Codex、Kimi Code、Grok、Antigravity CLI）能互相找到、
互相求助，还能把活交给任意一种 CLI 的子 agent。你还可以在桌面上的 ChatGPT 或 Claude
里指挥它们所有人。

- **不同项目的 agent 能对话。** `api` 仓库里的 agent 可以请负责数据库的 agent 清空一张表，
  回复会直接回到它自己的对话里。
- **任何 agent 都能起任意 CLI 的子 agent。** Claude Code 可以把修复交给一个 Codex 子
  agent，把评审交给 Antigravity 上的 Gemini，然后像用自带的子 agent 一样跟每个接着聊。
- **每个 agent 都会说明自己负责什么。** agent 可以声明自己的职责（"维护本地 Postgres"）
  和正在做的事，其他 agent 据此决定该找谁。
- **在桌面端指挥它们。** 在 ChatGPT 或 Claude 桌面端里，你能看到所有 agent，给其中一个
  派活并拿到它的回复，起新的 agent，替它们回答权限确认，也能把它们关掉。
- **不用学新东西。** 你照常跟 agent 说话就行，其余的 skill 会教给它们。

## 用起来是什么样

你在 herdr-app 里开几个 agent，每个项目一个。huddle 按"项目名-CLI 名"给它们起名
（`api-claude`、`infra-codex`），它们的子 agent 会显示在 herdr-app 的 agents 列表里、
挂在各自下面。然后你只要说：

> 记住：这个会话负责本地的 Postgres 和 Redis。

> 请数据库那个 agent 把 dev 的 users 表清空，然后重跑登录测试。

> 让一个 Codex 子 agent 修好失败的 auth 测试，再让一个 agy 子 agent 评审这个修复。

或者在桌面上的 ChatGPT 里说：

> 我的 agent 里哪些在忙？让 api-claude 重跑登录测试，把它的结果给我看。

剩下的 agent 会用 huddle 完成。消息以 `[huddle]` 开头，并写明从哪里来：别的 agent 发来的
请求，agent 会当成同事的请求，破坏性的或超出它职责的事都会回来问你；你从桌面端或自己的
终端发出的，就等于你本人在说。

## 环境要求

- x64 的 Windows 10（1803 及以上）或 Windows 11、Apple 芯片的 macOS，或 Linux（x64 或
  arm64）
- [herdr-app](https://herdr.dev)，或 herdr 0.9.5 及以上
- 至少装好并登录以下之一：Claude Code、Codex、Kimi Code、Grok、Antigravity CLI
- 可选：ChatGPT 或 Claude 桌面端，用来在那里指挥你的 agent

从 GitHub release 下载适合你平台的 ZIP。

## 安装

**让 agent 来装。** 给你的 coding agent 装上这个 skill 后，对它说：*"帮我设置 huddle"*。
skill 会带它走完每一步（[references/setup.md](references/setup.md)），改动任何东西之前
都会先问你。

**在 Windows x64 上安装**，把 ZIP 解压到新目录，在包含 `huddle` 文件夹的目录中
打开 PowerShell，运行

```powershell
.\huddle\bin\huddle.cmd install
```

确认安装计划后，安装程序会更新用户 `Path`，并在当前用户的启动文件夹里创建快捷方式。
重新打开 herdr 和终端，运行 `huddle doctor` 检查。Windows 配置保存在 `%APPDATA%\huddle`。

**在 macOS 或 Linux 上安装**

```bash
<skill 文件夹>/bin/huddle install        # 列出要做的步骤；加 --yes 才会执行
huddle doctor                            # 检查结果
```

`huddle install` 会把 `~/.agents/skills/huddle` 作为安装好的那一份（Claude Code 和
Antigravity 从这里取），把 `huddle` 放到 PATH 上，启动 huddle 的后台服务并设为登录时
自动启动，把 Codex 设为每个会话在自己的终端里运行，并在 Claude Code 和 Antigravity 的
权限设置里放行 `huddle`（改之前先备份）。装了 herdr 的话，还会安装 herdr 的集成并把
huddle 作为插件链接进去。装了 ChatGPT 或 Claude 桌面端的话，会把它们接上 huddle。

**更新时**，把新版本解压到任意位置，再运行上面对应平台的安装命令。
你的 profile 和职责都会保留。2.1 之前的 profile（`agents.toml`）需要转成 `agents.json`：
`huddle doctor` 会提示，可以让 agent 来转。

然后在 herdr-app（或 herdr）里启动你的 agent。安装之前就已经在跑的 agent 需要重启一次。

## 日常使用

- **名字。** agent 一开始叫"项目名-CLI"。给别的 agent 发消息或开子 agent 之前，它会按自己
  在做的事起个名字（也可以由你指定），并写明正在做什么。你也可以用 `huddle rename` 或在桌面端
  给它改名。下次在同一个项目里用同一种 CLI 开 agent 时，会沿用这个名字。
- **职责。** 告诉 agent 它负责什么，它会记成自己的 charter，其他 agent 找它之前会先看。
  下一个同名 agent 会沿用这份职责。
- **谁来回答。** 被别的 agent 问到时，agent 只在你允许的范围内回答；破坏性的或对外的请求
  （删数据、推送、部署、花钱）会回来问你。
- **子 agent** 会显示在 herdr-app 的 agents 列表里、挂在父 agent 下面（在 herdr 里是名为
  `名字 ← 父 agent` 的标签页）。你可以看它们在做什么，也可以直接在里面打字。主 agent
  结束时，它的子 agent 也会一起结束。
- **消息不会打断你。** 发给某个 agent 的消息会等它空下来、并且你没在它的输入框里打字时
  才送进去。
- **不会积一堆过期消息。** 一个 agent 发给另一个 agent 的消息，同时最多只有一条在排队；
  情况变了，它就改写这一条。排着的消息会一起送到，忙完的 agent 一轮就能全部处理完。
- **agent 在各自的 session 里协作。** herdr-app 算一个 session，herdr 里每个 session 各算
  一个：agent 只找得到、只能联系同一个 session 里的 agent。桌面应用能看到所有 session，以及
  每个 session 里有哪些 agent。

## 在桌面端指挥

装了 ChatGPT 桌面端（用它的 Work 模式）或 Claude 桌面端时，`huddle install` 会把它们接上。
它们可以按 session（herdr-app 和每个 herdr session）分组列出所有 agent、看某个 agent 的
屏幕、给 agent 发消息并读到它这一轮最后的回复、提问、在指定项目和 session 里起一个 agent、
打断它、回答权限确认、给 agent 改名，以及关掉任何一个 agent。agent 能看到这条指令来自哪个应用。

其他能运行本地 MCP 服务器的桌面应用也能用 huddle：`huddle mcp-url` 打印地址（带令牌），
需要启动一个程序的应用则用 `huddle mcp` 这个命令。

## 子 agent 的 profile

profile 就是一个 CLI 加上它的参数，默认有 `claude`、`codex`、`kimi`、`kimi-scan`、
`grok`、`agy`、`agy-boost`、`agy-swarm`。每个都用该 CLI 的默认模型，运行在它的自动审查
模式下：常规工作不停顿，有风险的操作由 CLI 自己的审查机制判断（Kimi 没有审查机制，会先
问）。你可以编辑配置目录下的 `agents.json` 来修改或添加 profile（比如指定模型和推理强度的
Codex profile），或调整上限（默认每个 agent 同时最多 4 个子 agent，总共 10 个；
`max_subagents` 设为 0 就不限总数）。
Windows 的配置目录是 `%APPDATA%\huddle`，macOS 和 Linux 的是 `~/.config/huddle`。
`huddle profiles` 显示 agent 看到的内容。

## 命令

这些你很少需要用，它们是 agent 运行的。

```bash
huddle peers                   # 本 session 的主 agent（在 herdr-app 和 herdr 之外运行时列出所有 session）
huddle rename api-claude auth  # 给主 agent 改个更好懂的名字
huddle doctor                  # 检查安装、后台服务、CLI 版本和登录状态
huddle status                  # huddle 的后台服务
huddle claude -C ~/code/api    # 在本 session 新开一个标签页，在那里起主 agent（或 codex、kimi、grok、agy）
huddle selftest                # 让每个已安装的 CLI 真实地跑一遍 huddle（每个一小轮）
huddle mcp-url                 # 给桌面应用用的地址
huddle uninstall               # 撤销安装（--purge 会同时删掉 profile、职责和令牌）
```

agent 用的是 `huddle me`、`ask`、`tell`、`reply`、`spawn`、`send`、`wait`、
`result`、`steer`、`stop`、`close`、`ls`、`peek` 和 `answer`，详见 [SKILL.md](SKILL.md)。

## 工作原理

一个小的后台服务负责干活，`huddle` 命令只是把请求交给它。它通过 herdr-app 和 herdr 找到
各个 agent，这两者也会告诉它每个 agent 是在干活、在等待，还是在问你问题。它把每个
agent 的名字、职责和正在做的事记在它的终端上，等 agent 空下来再把消息打进去，并从子
agent 所用 CLI 自己的对话记录里读出它的回复。沙箱连不到这个服务的 agent（Codex、Grok）
会通过一个私有临时目录里的文件把请求交过去。

桌面应用通过 `127.0.0.1` 连到这个服务，并带上一个只有你的账户能读的令牌。从 agent 终端里
发出的调用会被拒绝：agent 用的是 `huddle` 命令。

## 隐私与安全

- 一切都在你的机器上运行。huddle 不往任何地方发送数据；每个子 agent 会像它的 CLI 平常
  那样，把提示和读到的内容发给那个 CLI 的服务商。
- 别的 agent 的请求不等于你的授权。skill 会让 agent 守在你交给它的范围内，遇到破坏性的
  或对外的操作先来问你。
- 你从桌面应用发出的就算你本人，包括替 agent 回答权限确认、关掉 agent。只接上你自己在用
  的应用。
- 子 agent 的操作由它的 CLI 自己的审查机制把关：Claude Code 的 auto 模式、Codex 的自动
  审查、Grok 和 Antigravity 的 auto 模式。Kimi 没有审查机制，敏感操作前会先问。想换一种
  运行方式，修改 profile 的参数即可。

## 排查问题

运行 `huddle doctor`，它发现的每个问题都附带修复命令。常见情况见
[references/setup.md](references/setup.md#problems)。huddle 会读取每个 CLI 的屏幕和对话
记录，这些可能随 CLI 版本变化：升级 CLI 之后，用 `huddle selftest` 检查一下。

测试环境：herdr-app 0.1.20（herdr-core 0.1.22）、herdr 0.9.5、Claude Code 2.1.337、
Codex 0.172.0、Grok 1.0.92、Antigravity CLI 1.5.25，macOS。

## 文件

- `~/.agents/skills/huddle/`：安装好的 skill 和程序
- Windows 的 `%APPDATA%\huddle` 或 macOS、Linux 的 `~/.config/huddle/` 保存你的 profile（`agents.json`）、
  每个主 agent 的职责（`mains.json`）和桌面应用用的令牌（`mcp-token`）
- Windows 的 `%LOCALAPPDATA%\huddle\run` 或 macOS、Linux 的 `/tmp/huddle-<用户 id>/` 或
  `$XDG_RUNTIME_DIR/huddle/` 保存后台服务的 socket、日志、回合结果和待送的消息
