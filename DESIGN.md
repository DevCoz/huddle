# herd 设计

herd 让本机的 coding agent（Claude Code、Codex、Kimi、Grok、Antigravity CLI/agy，以后可加别的）
都跑在同一个 herdr session 里：你能看到全部；不同项目的主 agent 平等互通；
每个 agent 都能像用原生 subagent 一样起自己的子 agent。

## 两层结构

- **主 agent**：你用 `herd claude|codex|kimi|grok|agy` 在某个项目目录启动的会话。
  主 agent 之间平等，能互相发现（`herd peers` / `herd find`）、发消息、提问、回复。
- **子 agent**：某个 agent 通过 `herd spawn` 起的。只有它的父 agent 能看到、
  派活、拿结果、关闭；别的 agent 列不出来，也发不进消息。默认不能再派子 agent
  （`max_depth = 1`，可配）。
- **你**：在 herdr 里看到全部；`herd tree` 打印完整的树。

任何 CLI 都能当主 agent，也都能派任何 CLI 当子 agent。CLI 和参数只是
`agents.toml` 里的一个 profile。

## 自我声明

每个主 agent 有两项声明，显示在 herdr 侧栏和 `herd peers` 里：

- **charter（职责）**：长期的。负责什么、别人可以找它做什么。
- **doing（当前在做）**：短期的，阶段切换时更新。

agent 自己主动声明和更新（skill 要求它这样做），也可以在启动时由你给出：
`herd claude --name db --charter "负责本机 Postgres/Redis：启停、迁移、备份、清理 dev 数据"`。

## 消息（主 agent 之间）

```
herd peers                    # 名字、CLI、项目、状态、charter、doing
herd find <关键词>            # 按 charter/doing 搜
herd tell <peer> <<'EOF' … EOF   # 单向通知
herd ask  <peer> <<'EOF' … EOF   # 要回复；立即返回消息 ID
herd reply <msg-id> <<'EOF' … EOF
herd inbox                    # 收到但还没处理的消息
```

- 全部经 herd：一本地址簿、一套命令，每条消息记在 herdr 里 herd broker 的 tab 中。
- 送达：只在对方空闲且输入框为空时，通过 herdr 打进对方输入框；正文较长时
  只打一行提示，正文用 `herd inbox <id>` 读。
- 消息头写明发件人，并注明不是用户指令。对方请求不等于用户授权：
  做不做、做到哪，按接收方的用户给它的交代（例如 charter 里写明的范围）。
- 防打转：每条消息带 thread 和跳数，同一 thread 超过 6 跳拒收；每对 agent 有速率上限。

## 子 agent

```
herd spawn <profile> -n <name> -d "<一句话描述>" <<'EOF'
就是一段普通的 prompt，没有交接样板
EOF
herd send  <name> <<'EOF' … EOF   # 续聊，保留上下文
herd stop  <name>                 # 打断当前这一轮，保留上下文
herd close <name>
herd ls                           # 自己的子 agent：状态、正在做什么、耗时
herd peek  <name>                 # 最近几步
herd steer <name> "补一句"        # 往正在跑的这一轮里加话
herd answer <name> <选项>         # 替它回答卡住的对话框
```

- `spawn`/`send` 默认阻塞到这一轮结束，stdout 是它的最终回答。
  Claude 用后台 Bash 跑（完成自动通知）；Codex/Kimi/Grok 用 `--no-wait`，
  结果由 herd 推回。
- 停在对话框、额度用完、卡死：命令以非零退出并说明原因和下一步。
- 子 agent 的身份说明（你是谁的子 agent、最终回答会原样交回、不能问用户）
  在启动时一次性注入，不写进每条 prompt。

## agents.toml

`~/.config/herd/agents.toml`。每个 profile = CLI + 参数 + 一段简短用法说明
（`herd profiles` 打印，skill 引用它来选 profile）。

```toml
[profile.codex-xhigh]
kind = "codex"
args = ["-s", "workspace-write", "-a", "never", "-m", "gpt-6.2-astra",
        "-c", 'model_reasoning_effort="xhigh"']
use = "一条推理线能完成的工作：实现功能、单一区域重构、对着测试的修-跑循环。默认的 Codex。"

[profile.grok-search]
kind = "grok"
args = ["--sandbox", "read-only", "--permission-mode", "dontAsk", "-m", "grok-4.7-build-fast"]
after_start = ["/context-window 500k"]
use = "必须是最新答案的单个联网搜索问题；要明确要求实时搜索。"
```

每种 CLI（kind）需要一次性的适配器：怎么判断一轮结束、从哪拿最终回答、
对话框长什么样、启动时怎么注入身份说明。适配器写在代码里，profile 只是参数。

## 架构

- **herd CLI**（Python，`~/.local/bin/herd`）：agent 和你都用它。
- **broker**：常驻进程，跑在 herdr session `herd` 的一个 tab 里，日志可见。
  所有改动 herdr 的操作、消息投递、等待对方空闲、监视子 agent 完成、推送结果都由它做。
- **IPC**：CLI 往 `/tmp/herd/req/` 写请求文件，broker 回写 `/tmp/herd/resp/`。
  四种 CLI 的沙箱都允许写 `/tmp`，所以不用放宽任何沙箱。
- **状态**：herdr pane 的 metadata tokens 是权威来源（broker 重启后可重建）；
  `/tmp/herd/` 放消息、每轮结果和日志。
- **可见性**：herdr workspace 按项目；每个主 agent 一个 tab；子 agent 的 tab
  在父 agent 的项目 workspace 里，侧栏显示 `codex·xhigh auth-fix ← db`。
- **限制**：每个 agent 最多 4 个活着的子 agent，全局 10 个；可配。父 agent 退出后
  子 agent 做完当前一轮，空闲 10 分钟后关闭。

旧的 lane skill（Claude 的 codex-kimi-loop、grok-grind，Codex 的 codex-cursor-kimi-loop，Kimi 的 kimi-codex-loop，Grok 的 codex-kimi）已于 2026-11-19 停用，移到 `~/.local/share/retired-skills/2026-11-19/`。

## 安装：`herd install`

一次性，改动前先展示要改什么：

1. `~/.local/bin/herd` 链接；默认 `~/.config/herd/agents.toml`（已存在则不动）。
2. herd skill 装进通用的 `~/.agents/skills/herd`，再按下面"共享 skill 同步"分发给
   Claude Code 和 agy。早先装在 `~/.codex/skills`、`~/.kimi-code/skills`、`~/.grok/skills`
   的 herd 副本由 install 删除。
3. 允许规则 `Bash(herd:*)` 写进 `~/.claude/settings.json` 的 `permissions.allow`。
   这样 Claude 在自动模式下调用 herd 不会被拦；Grok 默认也读这个文件的规则。
   派出什么、用什么参数由 `agents.toml` 决定，不是 agent 在命令行里临时拼。
4. Grok 的 hook 文件 `~/.grok/hooks/herd.json`，只在设置了 `HERD_ID` 时生效。
5. Codex 的 hook 按次通过 `-c hooks.*` 注入。Codex 按 hook 定义的哈希记住信任，
   所以 hook 命令字符串必须固定，可变信息走环境变量。首次出现 "Hooks need review"
   时由 herd 代答（见下文"启动对话框"）。

Claude 的 hook 通过 `--settings <herd 的文件>` 按次注入，不改全局配置。
Kimi 不需要 herd 的 hook：用已装的 herdr Kimi 集成拿状态和会话 ID，再读会话日志。

## 已验证（2026-11-19，临时 session `herd-probe`，测完已删除）

| | Claude | Codex | Kimi | Grok |
|---|---|---|---|---|
| 环境变量传到 agent 执行的命令 | ✓ | ✓（名字带 TOKEN 的也不过滤） | ✓ | ✓ |
| `HERDR_PANE_ID` 在命令里可见 | ✓ | ✓ | ✓ | ✓ |
| 一轮结束 + 最终回答 | Stop hook `last_assistant_message` ✓ | Stop hook `last_assistant_message` ✓；rollout `task_complete.last_agent_message` ✓ | `wire.jsonl` 里 `finishReason=end_turn` 那一步的 text ✓；会话 ID 来自 herdr（`agent_session`） | Stop hook `last_assistant_message`（同时有 camelCase 版本，≤32K）✓；全文在 `chat_history.jsonl` |
| 启动时注入身份说明 | `--append-system-prompt` ✓ | `-c developer_instructions=…` ✓ | 无对应参数：首条消息前加简短身份头 | `--rules` ✓ |
| 输入框为空 | `❯` 后为空（启动时是灰色占位提示） | 底栏 `? for shortcuts`；有字时变 `tab to queue message` | `│ >` 后为空 | `│ ❯` 后为空 |
| 多行消息原样送达 | ✓ | ✓（旧 skill 实测 13 KB） | ✓ | ✓ |
| 打断当前一轮 | Esc ✓ | Esc ✓ | Esc ✓ | **Ctrl+C** ✓（Esc 无效） |
| 运行中补一句（steer） | ✓ | ✓ | ✓ | ✓ |

实现上要注意：

- **身份**直接用 `HERDR_PANE_ID`：broker 把 pane 映射到 agent。Codex 沙箱里 `ps`
  被禁，不能靠进程树。这是协作式的约束，不是安全边界。
- **Claude（以及 Grok）可能在后台任务没结束时就结束一轮**，等后台任务完成再起新一轮。
  Stop hook 的 `background_tasks` 不为空时不算完成，等到为空的那次 Stop。
- **Esc 打断后，已经启动的 shell 命令会转到后台继续跑**（Claude、Codex 都是）。
  `herd stop` 的说明里要写清楚。
- **Grok 启动后 herdr 已报告就绪，但紧接着发的第一条消息会丢。** 所有 CLI 发消息后都要
  确认这一轮真的开始了（状态变 working 或回显出现），没开始就重发。
- Grok 用 `-m grok-4.7-build-fast`（界面显示 Grok 4.7 Fast，推理强度 xhigh 是你的默认配置），
  500K 上下文没有启动参数，启动后发 `/context-window 500k`（已验证）。profile 因此有
  `after_start` 字段：启动后依次执行的命令。
- Grok 的 `--permission-mode dontAsk`：文档说只放行预先允许的工具，实测（1.0.89）
  grok-build 照样执行命令、写文件。profile 仍带 `--allow 'Bash(herd *)'`，保证 herd 可用。
- Codex 每次启动可能弹升级提示（选 Skip）；新会话可能误报
  "model list doesn't include gpt-6.2-astra"，实际可用。
- 启动对话框一律由 herd 代答，主 agent 和子 agent 都是（主 agent 是你在那个目录启动的；
  子 agent 的目录是派它的 agent 选的）：目录信任、Codex 升级提示（跳过）、Codex 的
  "Hooks need review"。最后这个先核实：对话框写明 N 个待审 hook，herd 记得自己那几个
  hook 被 Codex 信任时的哈希（`~/.config/herd/codex-hook-trust.json`），N 正好等于
  herd 自己未被信任的数量才选"全部信任"；herd 的都已信任、剩下的来自别处时选"不信任、
  继续"（那些 hook 在这个会话里不跑）；两者都有时全部信任并写进 broker 日志。
  运行中出现的升级提示也自动跳过。
- herdr 识别不出某个 CLI 时（启动对话框挡住，或进程名不对），herd 通过 pane 按键答掉
  对话框，再在新 tab 里重启一次 CLI。
- **Kimi 会把进程名改写进原 argv 的内存**：命令行太短（`kimi -y`）时进程名被截成
  `kimi-co`，herdr 认不出。适配器在没写 `-m` 时补上 `-m <默认模型>`。
- Kimi 的 hook 只能拒绝不能放行，它的通配规则也覆盖不了带路径或换行的命令，
  所以 Kimi 主 agent 用 `-y`（Ask When Needed）：herd 这类常规命令不问，危险操作仍问。
- broker 在 pane 里由一个循环守护，崩溃 2 秒后自动重启；重启后接着处理启动中的
  agent（子 agent 的首条 prompt 存在记录里）。能连上 herdr 的 agent 发现 broker 没跑
  会自己拉起来。

## 端到端测试（2026-11-19，隔离 session `herd-test`，测完已删除）

真实 CLI，全程无人工干预：

- 主 agent：Claude、Codex、Grok、Kimi 各自启动，目录信任、Codex 升级提示由 herd 代答；
  Grok 主 agent 启动后设为 500K 上下文。
- 子 agent：Claude（10s）、Kimi（19s）、Codex xhigh（23s，含首次 hook 审核由 herd
  核实后信任）、Grok build（21s，执行命令并写文件，500K 上下文）。续聊、steer、
  stop（退出码 3）、`--no-wait` 结果推送到父 agent。
- agent 自己用 skill：Claude 主 agent 撞到子 agent 上限后问用户关哪个，关掉后派 Kimi
  子 agent、取回结果、关闭、更新 doing；Codex 主 agent 在沙箱里派 Claude 子 agent
  （`--no-wait`），收到推送后关闭并 `herd reply`；Codex 用 `herd find` 按 charter 找到
  Kimi 主 agent、`herd ask --no-wait`、收到推回的回复再转答。Kimi、Grok 主 agent 用
  `herd reply` 回复。
- 可见性：子 agent 不能给其他 agent 发消息；别的主 agent 看不到、操作不了你的子 agent。
- broker 被杀后 2 秒内自动重启，队列里的通知照常送达。

## Antigravity CLI（agy，2026-11-19 接入，agy 1.5.12）

- 模型 `gemini-4-neon-xhigh`（推理强度含在模型 ID 里），`--mode auto`：编辑和安全命令
  自动执行（实测 `herd` 命令不问），读工作区外的文件或危险命令会弹对话框。
- hook：全局 `~/.gemini/config/hooks.json`，`herd install` 合并一个 `"herd"` 条目
  （SessionStart、Stop），命令在没有 HERD_ID 时立即回 `{}`。agy 要求每个 hook 都在
  stdout 回一个 JSON 对象。skill 在 `~/.gemini/config/skills/herd`。
- SessionStart 在对话的第一条消息时才触发，可以注入 system message：herd 用它给
  agent 注入身份说明（实测生效，`/clear` 开新对话会再次注入）。
- Stop 每轮触发，带 `terminationReason`（`NO_TOOL_CALL` 正常结束、`USER_CANCELED`、
  `ERROR`、`MAX_*`）和 `fullyIdle`，不带回答正文；回答取 `transcriptPath`
  （`brain/<对话>/.system_generated/logs/transcript_full.jsonl`）里最后一个用户输入之后
  的最后一条 `PLANNER_RESPONSE`。
- Esc 打断，打断时不触发 Stop（与 Claude 相同，走"空闲判定"）。
- 运行中补的话不进入当前一轮，而是排成下一轮，所以 `herd steer` 对 agy 拒绝。
- 对话框（读工作区外文件等）出现时 herdr 报 `idle` 而不是 `blocked`，只能从屏幕识别。
- 登录过期时 agy 要求浏览器授权（"Click here to authenticate"），归为只能用户处理的情况。
- 输入框：两条分隔线之间以 `>` 开头的一行；空时是灰色占位提示并显示 `? for shortcuts`，
  有草稿时这个提示消失。目录信任对话框默认选中 "Yes"，回车即可。
- 后台工作：Stop 的 `fullyIdle` 为 false 时按"后台还有工作"处理；任何 CLI 停在这种状态
  超过 10 分钟，herd 结束这一轮并注明后台可能仍在运行。
- **命令沙箱**：agy 在 auto 模式下先把命令放进自己的沙箱，沙箱只能读写工作区、`/tmp`、
  它的数据目录和少数工具链（uv 的 Python 可以），读不了 `~/Workspace/herd`、
  `~/.local/share`、`~/.config/herd`，所以沙箱里执行 `herd` 报 "operation not
  permitted"，agy 再用 BypassSandbox 重试，而这需要批准。处理：`herd install` 在
  `~/.gemini/antigravity-cli/settings.json`
  写入 `permissions.allow = ["command(herd)"]`；skill 告诉 agy 一开始就用 BypassSandbox
  运行 herd（agy 的系统提示允许"另有说明"时不先试沙箱）。实测新会话第一次就成功、不弹窗。
- agy 在退出时会把内存里的设置写回 settings.json；在写入允许规则之前启动的 agy 会话
  可能把它覆盖掉，`herd install` 可以再补上。

端到端（agy，隔离 session）：agy 主 agent 启动 4s（目录信任由 herd 代答）；agy 子 agent
11s 返回、续聊记得自己替谁工作（身份注入生效）；steer 被拒并给出替代做法；stop 返回
退出码 3；`--no-wait` 结果推进 agy 主 agent；读工作区外文件时报 blocked（approval），
`herd answer a1 enter` 后 `herd wait` 拿到结果；agy 主 agent 自己派 Claude 子 agent、
收到推送、关闭并 `herd reply`。

## 第二轮改进（2026-11-19）

- **命名 = 工作区 + 身份**：主 agent 的 id 是 `<工作区>-<身份>`，工作区取 git 仓库根目录名
  （不在仓库里就取目录名），身份是 `--name`，没给就用 CLI 名：`herd claude` 在
  `~/Workspace/api` 里是 `api-claude`，`herd claude --name db` 在 `~/Workspace/infra` 里是
  `infra-db`。子 agent 是 `<父>/<名字>`。herdr 里的 agent 名也改成可读的
  （`m-infra-db`、`s-infra-db-auth-fix`，超过 32 字符时截断加短哈希）。名字只为好认，
  不防冒充。
- **主 agent 重启后保留身份**：`~/.config/herd/mains.json` 按 id 记住 CLI、目录、职责和
  最近一次"跑完过一轮"的会话 ID（只在 Stop 时记录：没收到过消息的会话无法恢复）。
  同名重启时自动带回职责；`--resume` 用各 CLI 的恢复参数接上那次对话（Claude
  `--resume <id>`、Codex `resume <id>`、Kimi `-S <id>`、Grok `-r <id>`、agy
  `--conversation <id>`）。恢复失败时 CLI 会立即退出，herd 5 秒内发现并报告
  "could not reopen …"，不留 pane。
- **启动失败快速发现**：herdr 的 `agent start` 对一启动就退出的 CLI 会等满超时；herd 把它
  放到后台线程，同时查看 pane，前台回到 shell 就立即判定退出（不再重试）。herdr 的启动
  等待从 90 秒降到 45 秒，超时但已被识别的 CLI 交给就绪判定继续等。
- **需要用户的事直接告诉用户**：登录过期、额度用完、目录信任这类只有你能处理的情况，
  broker 发 herdr 通知；herdr 的弹窗默认关闭（`[ui.toast] delivery = "off"`，返回
  `shown: false`），此时改发 macOS 系统通知（`osascript`）。同一个 agent 同一件事 10 分钟
  内只通知一次。
- **`herd doctor`**：检查安装（链接、hook 文件、skill 是否最新、Claude 与 agy 的权限规则、
  Codex 对 herd hook 的信任）、各 CLI 版本是否是验证过的版本、Codex 与 Grok 的登录、
  broker 状态、磁盘剩余空间和各 CLI 会话记录的体积。只读，每个问题给出修复命令。
- **`herd selftest`**：在独立 session `herd-selftest`（独立运行目录和配置）里，每种 CLI
  并行派一个子 agent 跑两轮最小真实对话（第二轮验证续聊），再各启动一次主 agent 验证
  就绪；项目目录固定为 `/tmp/herd-selftest-project`，各 CLI 的目录信任只记录一次。
  父 agent 是一个没有 CLI 的占位记录（只在 selftest session 里允许）。全部五种 CLI 约
  35 秒。CLI 升级后跑一次，就知道 herd 的屏幕识别还对不对。
- 暂不做：子 agent 的 worktree 隔离（担心并行时磁盘占用：worktree 共享对象库，但每份
  依赖和构建产物各占一份）；Claude 主 agent 改用原生跨会话消息（herd 投递的每条消息已由
  broker 加上发件人前缀）；旧 skill 稍后停用。

## 资源协调（2026-11-19）

起因：翻了 `matrix-runtime-rs-reborn-project` 和 `Agentic-Browser-Interstellar-Project`
两个项目的 Claude 会话历史，并行会话互相抢资源的情况如下：

- **磁盘**：前者约 20 次、后者约 7 次磁盘告急。单个 lane 的 cargo target 有 40–300GB，
  `/tmp/ckl-*` 合计 270–450GB，写满时 ENOSPC 让 Claude Code 自己都写不了会话记录。
  清理时有过"只管自己的项目的，不要动别的项目"的规矩；APFS 克隆让 du 报的数比实际
  能释放的多。
- **CPU**：负载常见 30 以上，最高 189；负载到 3–4 以上，带超时的计时测试就开始随机失败，
  4 以下才稳定。
- **其他**：两个 Chrome 冒烟测试的窗口互相遮挡；cargo 锁等待，两个 worktree 共用一个
  target 目录导致测试跑的是另一棵树的代码；Postgres/Redis 端口冲突、遗留的孤儿 redis、
  TIME_WAIT 耗尽；macOS 每天清理 3 天没碰过的 `/tmp` 文件。
- **额度**：Codex 的 usage limit 和 "at capacity" 约 15 次；同时跑 3 个 Opus 子 agent 时
  出现 429，2 个时没有。
- **静默卡死**：Codex 偶尔在"Working"里不动也不报错。

herd 据此做了两层：

**看得见（`herd top`）。** broker 每 5 秒按 pane 的 shell pid 汇总每个 agent 的进程树
（CPU、内存），五种 CLI 都验证过进程树能对上；`nohup … &` 脱离进程树的后台进程靠
进程环境里的 `HERD_ID` 认领（`ps eww`，约 40ms）。另外采集：负载、内存余量与压力
（`kern.memorystatus_level`、`vm_pressure_level`、压缩内存）、swap、磁盘、
TIME_WAIT 数、用户空闲时间；每 30 秒读一次各 CLI 会话记录里的 token 用量；从 rustc 的
`--out-dir` 推出每个 agent 正在用的 cargo target 目录；每 10 分钟后台统计各工作区的
构建产物体积；还列出 herd 之外占用 CPU 的进程。agent 看别的工作区只看到主 agent 的
合计（子 agent 只有父 agent 自己看得见），端口和 target 目录所有人都看得见。

**互相让（broker 强制）。**

- **槽位**：`herd slot acquire build|quiet|gui`，先到先得，默认 build 2、quiet 1、gui 1。
  build 授予时给出建议的并行数（`cores // build 槽位数`，16 核时是 8）。quiet 只在
  1 分钟负载 ≤ `quiet_load` 时授予，并且在它等待或运行期间不再发新的 build 槽位。
  持续占用 3 核以上却没拿槽位的 agent 也算占一个 build 名额。回合结束、拿到 2 分钟后 agent 已空闲且不占 CPU
  以上、超过 90 分钟、agent 退出时自动收回。
- **闸门**：磁盘剩余低于 `min_free_disk_gb`（50GB）或内存压力 critical 时，不再启动
  子 agent，也不发槽位，并说明原因。
- **额度**：任何一个 agent 的屏幕出现 usage limit/quota，该 CLI 的所有 agent 30 分钟内
  不再新启动（"at capacity" 是 10 分钟），提示里带上发现者和"try again at …"原文。
- **并发上限**：同时在跑的 Claude 子 agent 回合最多 2 个（`[running]`），第三个排队到有
  回合结束再投递。
- **磁盘通知**：剩余低于 `disk_warn_gb`（100GB）时，每个工作区收到一条只列它自己构建
  产物的清单（每 6 小时最多一次），由各自清理；herd 不删任何东西。
- **共用 target 目录**：看到两个 agent 往同一个 cargo target 目录编译，两边都会收到提醒。
- **端口**：`herd port lease` 在 20000–29999 里分一个既没被租出、也没在监听的端口，
  `herd top`/`herd port` 显示每个监听端口属于哪个 agent。
- **卡死**：子 agent 处于 working，但屏幕（去掉数字后）15 分钟没变化且没有 CPU，
  告诉父 agent 一次。
- **收尾**：`herd close` 结束子 agent 的整棵进程树和它脱离出去的后台进程；子 agent
  消失 60 秒后还留着的后台进程由 broker 结束；主 agent 退出后留下的只报告，不动。
- 运行目录每 12 小时 touch 一次，躲开 `/tmp` 的定期清理。

阈值都在 `agents.toml` 的 `[limits]`、`[slots]`、`[running]` 里。这些只约束 herd 启动的
agent；herd 之外的进程只显示，不管。skill 的 "Sharing the machine" 一节告诉 agent 什么时候
拿槽位、按建议的并行数编译、租端口、每个并行 worktree 用自己的 `CARGO_TARGET_DIR`。
单测在 `tests/test_broker.py`（不需要 herdr）。

## 共享 skill 同步（2026-11-19）

`~/.agents/skills` 是所有 skill 的唯一来源。各 CLI 读用户级 skill 的位置（都已实测）：

| CLI | 读哪里 | herd 怎么给 |
|---|---|---|
| Codex | `~/.agents/skills`（另读已过时的 `~/.codex/skills`） | 不用给 |
| Kimi | `~/.agents/skills`、`~/.kimi-code/skills` | 不用给 |
| Grok | `~/.grok`、`~/.agents`、`~/.claude`、`~/.cursor`，同名只取优先级高的 | 不用给 |
| Claude Code | 只读 `~/.claude/skills`，跟随软链接 | 软链接 |
| agy | 只读 `~/.gemini/config/skills` | 真实副本 |

agy 能读软链接，但它按真实路径判断：指到配置目录以外的 skill，每次读都要求
`read_file` 权限，非交互模式下直接被拒；放在自己目录里的副本则不需要授权。所以 agy
拿副本。

`herd skills` 列出每个共享 skill 在各 CLI 的状态，`herd skills sync` 同步。
`herd install` 会同步一次，broker 每 2 分钟同步一次，只对真实配置生效，selftest 不碰。
同步规则：缺的补上（Claude 建链接，agy 复制）；agy 的副本在源变化后刷新；源里删掉的
skill，herd 建的链接和没被改过的副本一并删掉。herd 只动自己放的东西：指向
`~/.agents/skills` 的链接，或内容和 herd 上次写入一致的副本（哈希记在
`~/.config/herd/skill-sync.json`，忽略 `__pycache__`、`.DS_Store`）。别人建的或被改过的
同名目录只报告不动；和源完全相同的独立副本换成链接；Codex、Kimi、Grok 自己目录里与
`~/.agents` 同名的 skill 报告为重复。doctor 报告待同步的改动和这些冲突。

只能手动调用的 skill 要写两处：`SKILL.md` 头部的 `disable-model-invocation: true`
（Claude Code、Kimi、Grok、agy 认），以及 `agents/openai.yaml` 里的
`policy.allow_implicit_invocation: false`（Codex 只认这个）。现有的 aihub-logs 和
android-device-debug 两处都写了，五个 CLI 都实测过不会被模型自动调用。

## agy 的 `--mode`（2026-11-19，agy 1.5.12）

启动时 agy 提示 "--mode auto is not available for this account"，但账号其实支持 auto。
从日志看，auto 受一个灰度开关控制，开关要登录后才从服务器取到。agy 在登录前处理命令行
的 `--mode`，此时开关读作关闭，于是丢弃参数、退回默认模式。登录完成（日志
"Experiments refreshed after login"）后，agy 再套用自己设置里的默认模式（当前是 auto）。
plan 和 accept-edits 不受这个开关限制，启动时直接生效。会话里按 shift+tab 只改当前会话，
新会话仍从默认模式开始（实测）。

所以 herd 起的 agy 是什么模式，原本取决于 agy 设置里的默认模式，而不是 profile 写的
`--mode`。现在 herd 用 `--log-file` 让 agy 把日志写到
`~/.gemini/antigravity-cli/log/cli-herd-<id>-<时间>.log`。启动时 herd 等这份日志出现登录
完成那一行（最多 30 秒），再读界面底部的模式（auto、plan、无标签即默认、accept-edits，
shift+tab 按这个顺序循环）。和 profile 不一致就按 shift+tab，最多 4 下，切不过去只记日志、
不阻塞启动。主 agent 和子 agent 都这样处理。第一条消息因此在 agy 登录完成后才发出，
agy 启动比以前多约 3 秒。

## 重启恢复（2026-11-19）

herdr server 重启后（崩溃、`herdr server stop`、升级或机器重启），herdr 按原样恢复
workspace、tab 和 pane 编号，但每个 pane 只是一个新 shell：原来的进程都结束了，herd 在
创建 pane 时设的环境变量（`HERD_ID` 等）也没了。broker 跑在 herdr 的 pane 里，也一起
结束。herdr 自带的集成恢复能力有限：只在有客户端连上后才对装了集成的 CLI 敲一行
`<cli> --resume <id>`，不带 herd 的参数和环境变量。herd 用的 CLI 里只有 Kimi 装了 herdr
集成，它会被 herdr 光秃秃地恢复。

所以恢复由 herd 统一来做：

- **判断重启**：每个 agent 启动时记下 herdr server 的纪元，取 session socket
  （`~/.config/herdr/sessions/<session>/herdr.sock`）的创建时间，server 每次启动都会重建
  它。新 broker 启动时，记录里的纪元和当前不同，就说明原来的 CLI 已经不在。即使 herdr
  在那里显示有 agent（Kimi 被 herdr 自己恢复了），也要替换掉。纪元相同而 agent 不见了，
  是它自己退出或被关掉，照旧当作已退出。
- **重新打开**：先关掉 herdr 恢复出来的旧 pane（只关同一目录的，绝不关 broker 自己的
  pane），再用原来的启动参数、身份说明和环境变量在新 tab 里启动，并加上各 CLI 的恢复
  参数（Claude `--resume`、Codex `resume`、Kimi `-S`、Grok `-r`、agy `--conversation`）
  接上对话；启动后要执行的命令重新执行。先恢复主 agent，再恢复子 agent，每批最多 3 个
  并行；父 agent 已经不在的子 agent 不恢复。接不上对话（CLI 立即退出）就全新启动，并明确
  告诉父 agent 它什么都不记得了。全部完成后发一条系统通知。
- **会话 ID**：五种 CLI 都在完成一轮后记下可恢复的会话 ID（Claude、Codex、Grok、agy 来自
  Stop hook，Kimi 来自 herdr 报告的会话）。主 agent 另外记在 `mains.json`。
- **回合**：正在跑的回合以 interrupted 结束，结果通知里说明 herdr 重启过、子 agent 已在
  原对话里恢复，让父 agent 检查做到哪一步再 `herd send` 剩下的。还没送出的第一条提示词在
  恢复后照常送出，算同一个回合；旧 CLI 已收到的投递不再重发。
- **机器重启**：运行目录在 `/tmp`（Codex 沙盒只能写这里），重启后会被清空。所以 broker
  把每个活着的 agent 记录另存一份到 `~/.config/herd/agents/`，退出时删掉。新 broker 在
  运行目录里找不到的记录，就从这里读。
- **触发**：broker 一启动就恢复。任何 herd 命令（包括 `herd attach`、`herd up`）都会在
  需要时拉起 herdr 和 broker。只用 `herdr session attach herd` 打开界面不会拉起 broker，
  要执行一次 herd 命令。herdr 自己的"恢复命令"机制没有采用：它要等客户端连上，而且会给
  pane 开新 shell，可能冲掉 herd 已经拉起的 broker。

`herd selftest` 增加了重启这一步：五种 CLI 各开一个主 agent 和一个完成过一轮的子 agent，
停掉 herdr server，执行一次 herd 命令，等所有 agent 回来，再问每个子 agent 上一轮回复了
什么，以此验证对话确实接上了；最后检查有没有遗留的空 shell。机器重启另外手工验证过：
删掉整个运行目录后，子 agent 凭 `~/.config/herd/agents/` 里的记录恢复，并接上了原来的对话。
