# 飞书 AI 团队：Raft.Build 协作内核对齐与实施设计

> Type: `inprogress`
> Updated: `2026-11-26`
> Summary: 梳理团队协作内核向 Raft.Build 全面对齐的 15 项核心机制与依赖链、飞书呈现映射、三后端能力差异及 R1–R6 实施与双向审计/老 MCP 隔离/原生媒体发送落地状态。

## 1. 目标定位与架构边界

本设计建立在 [单聊与 Raft 风格群团队：极简重构设计与实施路线](./clean-private-and-teams-design.md) 已落地的 M1–M4 基础之上。M1–M4 已经证明“单聊零退化 + 单库十表 + 强制终态收敛”工程骨架稳定可用；本阶段的唯一目标，是在**不碰单聊路径、不回退多库 203 张表**的前提下，把群聊团队协作内核向 `Raft.Build`（参考快照 `botiverse/raft-source`）的高复用协作范式对齐，让用户在不了解复杂团队管理技巧时，也能靠这套经过实战打磨的默契机制把多 Bot 协作跑顺，并能在日后持续跟进 Raft 上游新能力。

必须死守的四条红线：

1. **单聊完全零侵入**：`chat_type == "p2p"` 继续独占 `orchestrator.Service` + `app_ui` + `statestore`，不让团队收件箱、读游标或任务工作间渗入私人单聊。
2. **双层解耦，便于跟进 Raft**：
   - **协作内核层（Raft 同构）**：统一寻址、`inbox`、读游标与分级新鲜度写拦截（`hold` / `attach`）、任务认领与交棒（`claim` / `assign --reason`）、`MEMORY.md` 索引与按需 `manual/recipes` 尽量保持和 Raft 同一套词法与心智；后续 Raft 优化 Prompt、补充新 recipe 或新工具原语时可以低成本同步。
   - **飞书展现层（舒适映射）**：不生搬 Raft 的侧边栏与桌面布局，将 Channel、Source Thread、Task Workroom、Action Card、Artifact 与 Activity 面板映射成飞书群内最顺手的消息、话题、交互卡片与云文档入口。
3. **单库轻量收敛（`team.db` ≤ 12 表）**：所有团队协作持久状态继续收敛在单个 SQLite 数据库 `team.db` 内（在现有 10 表基础上最多增补 2 张轻表），严禁拆分多业务库或重造跨库证明链。
4. **任何异步操作强收敛**：成员运行、载体停止、出站发送、假死自愈与唤醒循环熔断都必须有界收敛到明确状态（`done` / `failed` / `canceled` / `parked`），严禁制造会锁死整个群或用户的永久 `unknown` 门禁。

---

## 2. 当前 M1–M4 基线的真实差距与立即可见缺口

### 2.1 真群实测前必堵的 3 处接线缺口

对照当前已上线代码，若现在直接拉飞书群跑真实多 Bot 协作，会立刻撞上 3 个具体断点：

1. **CLI 调用命令与环境变量名不一致**：[entry.go](../../internal/app/daemon/entry.go) 与 [team_runtime.go](../../internal/app/daemon/team_runtime.go) 向子进程注入的是 `CODEX_REMOTE_TEAMCTL_PATH`（指向主二进制，需以 `codex-remote teamctl ...` 运行），但 [prompt.go](../../internal/app/team/prompt.go) 教 AI 跑裸命令 `teamctl msg send ...`，环境 `PATH` 里并不存在独立的 `teamctl` 可执行文件。
2. **Prompt 未注入项目成员花名册**：[prompt.go](../../internal/app/team/prompt.go) 注入了角色自身信息、项目、任务、记忆和最近交付物，但没有列出同项目其他同事的 `role_id`、名称与职责，导致 Leader 想调用 `delegate` 或发私信给某位同事时不知道目标 ID。
3. **团队载体未接管原生工具审批事件**：[team_runtime.go](../../internal/app/daemon/team_runtime.go) 目前只监听了 turn 生命周期与系统错误事件，未处理 `EventRequestStarted`。若后端配置需要命令审批，AI 执行 `shell` 调工具时就会挂起等待授权直至超时。

### 2.2 协作范式层面的根本差距

当前 M1–M4 更像“中心 Leader 派活 + Daemon 盲推单条消息”的骨架，而 Raft 是**“共享房间 + 自主拉取上下文 + 写前新鲜度拦截 + 认领交棒 + 独立任务工作间 + 精炼提示与按需套路库”**：

- **无上下文观测能力**：AI 看不到历史消息、搜不到过往讨论、查不到同群有哪些同事及其状态，完全被锁死在单次 Prompt 喂给它的那条文本里；
- **无防抢答/防重复接单约束**：多个 Bot 同时被唤醒或新消息插队时，缺少“未读即拦截存草稿”的结构性门禁；
- **无自动回流与防静默闭环**：子任务更新为 `done` / `review` 不会自动唤醒父负责人；人类发消息后如果模型只在 stdout 打文字没调工具，群里会彻底沉默；
- **无清晰的多空间分离**：对人类的接单确认/交付结果与团队内部的技术讨论/评审未隔离成清晰的“源话题 vs 任务工作间”；
- **无热会话与持续个人记忆目录**：每轮冷启拉起又立刻杀掉进程，且缺少独立工作目录下的 `MEMORY.md` + `notes/` 渐进式知识沉淀。

---

## 3. Raft 15 项核心机制与完整依赖链

深入拆解 `botiverse/raft-source`（`packages/daemon/src`、`packages/shared/src`、`packages/cli/src`、`manual/`）后，其看似简单的团队顺滑感，实则由 **15 项相互依存的机制** 共同支撑。单移其中几项会因为缺少前置地基而失效或产生新问题（例如没有 `VisibleDeliveryLedger` 就做不出精确的 `hold/attach` 写拦截；没有 `StandPending` 缓冲与消息级标识就做不出 `WakeLoopGuard`）。

```mermaid
flowchart TD
    M1["M1: 统一寻址与标准化消息信封"] --> M3["M3: 已见消息账本 VisibleDeliveryLedger"]
    M2["M2: 稳定 CLI Wrapper 入 PATH 与免代理 Client"] --> M4["M4: 分级新鲜度写拦截 hold 与 attach"]
    M3 --> M4
    M3 --> M5["M5: 按需观测与注意力管理 inbox / read / search / follow"]
    M1 --> M5
    M4 --> M6["M6: 任务工作间 #group:#N 与 claim / assign --reason 交棒"]
    M5 --> M6
    M6 --> M8["M8: Standing System Prompt 与按需 manual/recipes"]
    M7["M7: 角色独立目录 MEMORY.md 与仅冷启 memory-index"] --> M8
    M4 --> M9["M9: 协作治理契约 问人三分法 / 五件套 / 盲审 / sent=0"]
    M6 --> M9
    M2 --> M10["M10: 载体短保活与启动期输入缓冲 StartPendingDeliveryBuffer"]
    M10 --> M11["M11: 唤醒期会话轮换 WakeSessionRecycle 与重构简报面板"]
    M7 --> M11
    M1 --> M12["M12: 唤醒死循环熔断器 WakeLoopGuard 2次退避/3次挂起"]
    M10 --> M12
    M10 --> M13["M13: 积压假死精准自愈 stalledWithWork 最多连重启2次"]
    M2 --> M14["M14: 防静默漏交付检查与 SendIntent 提前贴状态"]
    M10 --> M15["M15: 忙时零开销状态速答与可选只读旁问分叉 Side Ask"]
```

### 3.1 15 项机制明细与前置依赖表

| 编号 | 机制名称 | Raft 参考出处 | 解决的核心痛点 | 前置依赖 | 不做的后果 |
| --- | --- | --- | --- | --- | --- |
| **M1** | 统一寻址与标准消息信封 | `drivers/systemPrompt.ts` | `[target=#proj:msgId msg=shortId time=... type=human\|agent\|system]` 让 AI 原样复用 `target` 回对位置、防重复处理同 `msg=` | `messages` 存储表 | 回复错位置（话题回成主群）、同消息多次唤醒重复干活 |
| **M2** | CLI Wrapper 入 PATH + 免代理免转义 | `cliTransport.ts`, `bundledRaftCli.ts` | 启动时在临时 launch bin 生成 `teamctl` 包装放入 `PATH` 首部，支持 stdin heredoc 传正文，隔离外部代理 env | `ctl.go` 已支持回环免代理 | 模型执行 `teamctl` 报 `command not found`，或长代码文本被 shell 引号破坏 |
| **M3** | 已见消息账本（`VisibleDeliveryLedger`） | `agentVisibleDeliveryLedger.ts` | 区分“已入队列待发”“唤醒时塞进输入”“主动 `read` 拉取”和“被压缩丢失”，精确跟踪模型**此刻脑子里真正看过哪些消息** | M1 + `read_cursors` | 后续无法判断 AI 说话前有没有漏看新消息 |
| **M4** | 分级新鲜度写拦截（`hold` vs `attach`） | `agentWriteLanding.ts` | `msg send`、`task create/claim/assign` 遇到对应落点（`target` / `source_thread` / `task_conversation`）有未读新消息时**强拦截存草稿并吐出未读**（`hold`）；`task update/unclaim/amend` 直接成功并顺带返回未读（`attach`）。`task create` 看 `all` 消息、`claim/assign` 只看 `chat` | M2 + M3 | 多 Bot 同时抢答同一需求、同时建重复任务、或白多跑无效往返 |
| **M5** | 按需观测与注意力管理 | `inbox/*.ts`, `message/{read,search}`, `focus/*.ts` | AI 自主用 `inbox check` 看未读、`message read --unread / --around` 读上下文、`message search` 查历史、`channel members` 查人、`thread/task follow\|unfollow` 退订无关讨论 | M1 + M3 | Agent 成了聋子和瞎子，换话题/中途入群完全不知道前面聊了什么 |
| **M6** | 任务工作间 `#group:#N` 与 `claim`/`assign` | `manual/agent-knowledge/task.md` | 严格分离“源话题（对人报平安/交付）”与“任务工作间（内部讨论/评审）”；`claim` 作原子并发锁，`assign @who --reason` 作显式交棒并唤醒对方；评审/询问不交权只 `@reviewer`；更新/交棒自动给关联方进 inbox | M4 + M5 | 任务状态变更没人知道，Leader 无法统筹，内部技术争论刷屏主群 |
| **M7** | 角色独立目录 + 仅冷启 `<memory-index>` | `startupMemoryBlock.ts`, `memory-hygiene.md` | 每个角色固定 `<stateDir>/team-homes/<role_id>/` 存放 `MEMORY.md`（限字节作为恢复索引）与 `notes/`；**只在 fresh/recycle 会话首轮注入 `<memory-index>`**，resume 绝不重复注以保护 Prompt Cache；整理提示只在空闲触发 | 角色目录初始化 + 载体生命周期 | 上下文越滚越大或压缩后失忆；每次唤醒重算整个 cache 又慢又贵 |
| **M8** | Standing System Prompt + 按需 `manual/recipes` | `systemPrompt.ts`, `raftCliGuide.ts`, `manual/recipes/` | 常驻提示词讲透默认协作礼仪（不抢答、Owner 优先、不播报空闲、用人话、原生子代理不得直接对外发言），33 份实战套路做按需检索的 `manual search/get` | M2 + M6 + M7 + 三后端系统指令通道 | 提示词要么太弱模型乱来，要么塞太长把窗口撑爆；子代理偷跑发群消息 |
| **M9** | 协作治理契约 | `when-to-ask-human.md`, `evidence-handoff.md`, `discuss-then-assign.md`, `reviewerIsolation.ts`, `sent-zero.md`, `structural-enforcement.md` | 落地五大规则：① 问人三分法（可逆自决/偏好带默认值/不可逆硬停）；② 交接五件套（改动/句柄/实测证据/明确边界与非验证项/下一步）；③ 看真实首份产出才交棒；④ 盲审隔离 `--reviewer-isolation`（Freshness Hold 不透传他人正文防洗脑）；⑤ `sent=0` 人类最后点击；⑥ 结构化强约束优先于加感叹号提示词 | M4 + M6 + M8 | 审阅者被开发带偏、交接缺 commit/路径、“收到”完却没后文、频繁无脑请示人类 |
| **M10** | 载体短保活 + 启动期缓冲（`StartPendingDeliveryBuffer`） | `agentStartPendingDeliveryBuffer.ts`, `runtimeBusyDeliveryCoordinator.ts` | 载体空闲保留几分钟不立刻杀；处于“正在启动但尚未就绪”窗口到达的新消息严格暂存缓冲、就绪后去重一次交付（不漏不重） | 载体状态管理重构 | 每轮冷启等待十几秒；启动窗口进来的追问直接丢包或重投两次 |
| **M11** | 唤醒期会话轮换（`WakeSessionRecycle`） | `wakeSessionRecycle.ts`, `wakeBriefingPanel.ts` | Prompt Cache 肯定已过期且旧原生会话体积很大时，不再 `--resume` 巨型上下文（避免缓存重建高费用与慢首字），而是主动重置为 fresh 会话并喂 `<memory-index>` + 构造简洁未读简报 | M7 + M10 | 长跑项目几天后每醒一次先烧几十万 token、延迟骤增 |
| **M12** | 唤醒死循环熔断（`WakeLoopGuard`） | `agentWakeLoopGuard.ts` | 按 `(roleId, msgKey)` 记“clean end 但 0 工具/0 发信的空转次数”：连续 2 次冷却 60 秒，连续 3 次 `park` 挂起不再反复叫醒，有实质进展立即清零 | M1 + M3 + M10 | 某一故障或无响应模式导致同一条消息一分钟唤醒几十轮烧干额度 |
| **M13** | 积压假死精准自愈（`stalledWithWork`） | `stalledWithWork.ts` | 仅当同时满足“inbox 有待处理 + turn 进行中 + 超时静默 + 无活跃工具（或 stdin 已断）”才强杀重启恢复，连续自愈最多 2 次即显式报错止损 | M10 | OpenCode/Claude 卡死 `thinking` 小时级不释放队列，或普通长测试被误杀重启 |
| **M14** | 防静默漏交付 + `SendIntent` 提前亮态 | `agentSendIntentTracker.ts` | ① 人类直发唤醒的一轮若 clean end 且未调 `msg send` / `task update` / `action ask`，触发一次短补交提醒或显式失败提示；② 扫描流式工具参数嗅探到 `msg send` 立即提前反馈状态 | M2 + M3 | AI 干完活把答案打印到黑洞 stdout 群里一片寂静；发送长文时人以为卡死 |
| **M15** | 忙时零开销状态速答 & 可选只读旁问（`Side Ask`） | `agentSideAsk.ts`, `group-chat-debug.md` | 查询“你现在干啥/进度”零模型消耗直接从内存态/Todo 秒回；对支持 session fork 的后端（Claude）支持拉一次性无写入只读分叉秒答问题，主任务不停摆 | M10 + M8 | 忙碌期间人完全插不上话，一问进度就要么干等几十分钟要么粗暴打断重来 |

---

## 4. 飞书舒适呈现映射与极简开项目体验

### 4.1 飞书舒适呈现映射（内核语义不变，交互贴合飞书）

飞书没有 Raft 独立 Web 工作台的左侧栏和弹窗列表，必须映射到飞书原生最自然的载体上：

| Raft 原生概念 | 飞书舒适呈现设计 | 核心原因 |
| --- | --- | --- |
| **Channel** (`#proj`) | 飞书**项目主群** | 人只看主群就能掌握项目大方向、重大拍板与阶段成果，不被过程工具日志轰炸 |
| **Source Thread** (`#proj:<msgShortId>`) | 人类需求原消息下的**飞书话题回复** | “人在哪说话就在哪回”：接单确认（做什么/由谁做）和最终汇报直接回在该消息下，天然聚合不丢上下文 |
| **Task Workroom** (`#proj:#N`) | **群内任务锚点卡 + 锚点卡下的话题**（新建任务时可选折叠发或按 `/tasks` 集中索引） | 同事间技术排查、代码互审、测试打回全部落在该锚点卡的话题中；锚点卡本身支持原位 patch 更新当前状态（进行中/等待谁）与负责人，主群干净、人想旁观随时点开话题即可 |
| **Action Card** (`question:ask`) | **飞书交互卡片**（单选按钮 + 补充说明输入框） | 人类仅在必须拍板时点击，点击后立即原位替换成已定稿卡片，并在后台把决定回写任务唤醒提问 Agent |
| **Raft Artifact** | **飞书云文档 / Wiki + 群内结构化交付卡片**（标题、版本号 vN、本次改动摘要、原位查看链接 + 一键「验收通过 / 提修改意见」） | 规避飞书群发长篇 Markdown 难读的问题；版本迭代更新同一篇文档并保留记录，人直接回复卡片就能把意见喂回作者 |
| **Activity / Open Tasks 面板** | **`/status` 或 `/tasks` 实时看板卡** | 一张动态卡片集中列出当前待人拍板、进行中任务（含卡点与负责人）与最新交付物链接 |
| **Send Intent（正在输入）** | 在目标消息/话题上临时贴飞书轻量 **reaction 表情**（如敲键盘/思考），发出正文或轮次结束即撤回 | 飞书机器人无法像独立 App 显示“对方正在输入…”条，用 reaction 最轻量且不产生垃圾消息 |

### 4.2 开新项目极简流程与内置 6 大角色原型

#### 为什么后台仍需一次“招人”绑定？

在飞书体系下，每一个具备独立头像、名称和 `@提及` 路由能力的 AI 同事，必须对应配置中的一个飞书机器人应用。因此需要在 Web 后台 **「AI 团队 → AI 同事」** 一次性配好“可复用员工库”（配好一次，以后开任意多个项目永久复用，不用按项目重配）。

#### Web 端内置 6 套 Raft 原型模板（解决不会写提示词的问题）

在 Web 端「新增 AI 同事」面板内置来自 Raft `manual/recipes/archetype/` 的 6 个经典角色模板，选中模板即自动填充经过实践验证的极简职责描述（支持随时微调）：

1. **`pa-coordinator`（统筹协调官 · 推荐设为 Leader）**：「负责项目统筹与路由：把具体实现与验证分配给合适同事，不自己包办全部细节；向人汇报关键变化、结论与风险，始终维护一份带上下文的待人类拍板清单。」
2. **`operator`（端到端执行工程师）**：「端到端负责功能实现与问题修复：动工前先明确范围并防范围悄悄膨胀；每次交付必须附带可核查的运行/测试/预览证据，没有运行证明不算完成。」
3. **`verify-gate`（独立测试 / 验收门禁）**：「负责独立验收与代码审查：所有结论必须对照真实代码、命令输出或实际界面核查，绝不轻信实现者的文字总结；只报告问题、复现步骤与核查依据，绝不自己动手改代码；测不到的部分诚实标明未验证。」
4. **`analyst`（调研与数据分析师）**：「负责调研与数据分析：输出面向决策的结论——发生了什么、为什么重要、建议怎么做，并附事实与查询来源；绝不凭记忆臆测数据，未现查内容标明未验证。」
5. **`designer`（界面与原型设计师）**：「负责界面与原型设计，交付可编辑的源稿与效果图：先锁定信息结构再做视觉打磨；基于真实界面参考设计；已锁定的文案逐字保留，放不下时提出问题而非偷偷删字。」
6. **`writer`（文档与文案起草员）**：「负责按团队风格起草文档和文案，最终由人确认发布：持续积累真实用词偏好与纠错清单并自检；绝不代人直接对外发送。」

#### 以后每开一个新项目只需 2 步（日常零配置卡片）

1. **拉飞书群 = 选项目成员**：建一个普通飞书群，把这次需要的几个机器人拉进去（例如只要 1 个协调官 + 1 个开发 + 1 个测试）。系统**以群内当前在线的机器人成员自动构成项目成员列表**，中途把第 4 个机器人拉进群就自动入组开干，退群自动暂停其投递，不需要进后台勾成员。
2. **直接用自然语言提第一句需求**：
   - 非代码项目（调研/写文档/策划）直接说需求，AI 确认接单后直接开工，**0 张配置卡片**；
   - 代码项目直接在第一句说明代码目录路径；只有未说明仓库却要改代码时，才发一次目录选择卡让用户点选。
   - **仅 3 类情况出现交互卡片**：① 需要人拍板的业务选择题（`decision`）；② 未指定目录且需要写代码时的仓库选择；③ 结构化成果交付与项目任务看板。

---

## 5.5 已验证的代码接缝与依赖全图（Implementation-Ready Seam Audit）

动工前已完成全仓关键代码接缝与三后端/飞书 SDK 依赖核查，确认 R1–R4 全部落地路径均无需临时改方案：

1. **`teamctl` 执行与 stdin heredoc 链路**：
   - 入口路由：`cmd/codex-remote/main.go` → `internal/app/launcher/role.go`（`RoleTeamctl`）→ `internal/app/launcher/launcher.go`（补传 `opts.Stdin` 到 `RunTeamctl`，并保留现有 5 参签名兼容 `team.RunCLI`）→ `internal/app/team/ctl.go`（`RunCLIWithIO` 支持 `--text` 缺省时读取非交互 `stdin`）。
   - 子进程发现：`internal/app/team/cli_wrapper.go` 在 `<stateDir>/team-bin/` 生成跨平台轻量包装器 `teamctl`（调用 `$CODEX_REMOTE_TEAMCTL_PATH teamctl "$@"`），在 `TeamCarrierRuntime.Launch` 把该目录置于子进程 `PATH` 最前并注入 `CODEX_REMOTE_TEAM_HOME`。
   - 代理隔离：`internal/app/team/ctl.go` 已为 `127.0.0.1` / `localhost` / `::1` 显式设置 `Proxy: nil`。

2. **三后端 Standing Prompt 与免审批契约**：
   - **Codex (`internal/adapter/codex/translator_config.go`, `internal/core/agentproto/codex_resume_policy.go`)**：`daemon` 侧通过 `applyCodexHeadlessProfileConfigWithProjection` 解析连接契约后构建 `*agentproto.CodexResumePolicy`（若无托管 profile 则构造 `InheritNativeProvider: true`、`Mode: CodexResumeApplyTargetProfile`、`ConnectionContractID: "team-fallback"`、`ThreadPolicyID: "team-standing"` 以通过 `NormalizeCodexResumePolicy` 非空校验），将团队常驻指令合并到 `DeveloperInstruction`；并在 `SendPrompt` 设置 `PromptOverrides{AccessMode: agentproto.AccessModeFullAccess}`。
   - **Claude Code (`internal/app/wrapper/app_headless_claude.go`, `internal/app/daemon/app_headless_claude_profile.go`)**：`applyClaudeHeadlessProfileEnv` 之后，将团队常驻指令追加拼接到 `config.ClaudeAppendSystemPromptEnv`（不覆盖 profile 原有指令），同时强制注入 `CLAUDE_CODE_DISABLE_AUTO_MEMORY=1`，并在 `SendPrompt` 设置 `PromptOverrides{AccessMode: agentproto.AccessModeFullAccess}`；`app_child_session_claude.go` 已原生支持 `--fork-session`。
   - **OpenCode (`internal/adapter/acp/`)**：`acp` 尚无原生系统指令通道且明确不支持中途 `CommandTurnSteer`（返回 `opencode_steer_not_supported`），因此在冷启/轮换后的首轮输入前置 `<standing-instructions>` 区块，并发消息统一按 turn 边界唤醒。
   - **统一 `EventRequestStarted` 兜底 (`internal/app/daemon/team_runtime.go`)**：监听 `agentproto.EventRequestStarted`（`types.go` 定义为 `"request.started"`），对工具审批/权限请求按三后端通用格式（`type: "approval"`, `decision: "accept"`, `approved: true`, `optionId`）自动放行，对交互式 `RequestTypeRequestUserInput` 等请求立即拒绝并提示改用 `teamctl decision ask`，彻底杜绝 30 分钟挂死。

3. **飞书网关与云文档现有能力接缝**：
   - 群成员校验：`MultiGatewayController.ProjectChatAPI(gatewayID)`（`internal/adapter/feishu/controller_gateway.go` + `project_members.go`）已暴露 `IsCallerInChat(ctx, chatID)`，可直接校验每个配置角色 Bot 是否真在当前飞书群内。
   - Bot 入群 / 退群事件：`gateway_runtime.go` 已监听 `OnP2ChatMemberBotAddedV1`；Go SDK 已提供 `OnP2ChatMemberBotDeletedV1`，补齐 `control.ActionFeishuBotRemovedFromGroup` 即可实现退群自动停活、加群自动入组。
   - 卡片 / Reaction / 云文档：`feishu_outbox.go` 已支持 `SendCard` + `UpdateCard` + `ThreadID`（`ReplyInThread=true`）；`gateway_runtime.go` 已实现 `OperationAddReaction` 与 `OperationRemoveReaction`；`ProjectDocumentAPI`（`project_documents.go` / `project_documents_blocks.go`）已实现 `ListDocumentBlocksPage` 与 `UpdateDocumentBlocks`，可直接做原地文档更新（无删块接口时对多余旧块保留清楚版本区段或安全回退）。

---

## 6. 单库 `team.db` 轻量化扩展、文件划分与同构工具面

### 6.1 `team.db`（严格控制在 12 张表以内 + 幂等迁移）

在现有 [store_schema.go](../../internal/app/team/store_schema.go) 10 张表基础上通过 `CREATE TABLE IF NOT EXISTS` 与 [store_migrate.go](../../internal/app/team/store_migrate.go) 的幂等 `PRAGMA table_info` 检查平滑升级线上库：

1. **新增表 11 — `messages`（统一对话与工作间消息流）**：
   - 关键列：`seq INTEGER PRIMARY KEY AUTOINCREMENT`（全局单调序号）、`id TEXT NOT NULL UNIQUE`、`short_id TEXT NOT NULL`（短引用如 `m1a`）、`project_id`、`target`（规范目标 `#group` / `#group:<msgShortId>` / `#group:#<taskNum>` / `dm:<role>`）、`sender_type`（`human` / `agent` / `system`）、`sender_id`、`sender_name`、`kind`（`chat` / `system`）、`body`、`feishu_msg_id`、`source_msg_id`、`task_id`、`attachments_json`、`created_at`。
   - 索引：`idx_messages_target(project_id, target, seq)`、`idx_messages_short(project_id, short_id)`。
2. **新增表 12 — `read_cursors`（每角色每目标的已读游标与关注态）**：
   - 主键：`PRIMARY KEY (project_id, role_id, target)`，列：`last_read_seq`、`last_read_msg_id`、`following INTEGER DEFAULT 1`、`muted INTEGER DEFAULT 0`、`updated_at`。
   - 写拦截暂存草稿由服务端内存草稿池按 `(run_id, draft_id)` 短周期托管，避免额外建表。
3. **现有表幂等补列**：
   - `roles`：`archetype TEXT NOT NULL DEFAULT ''`、`reviewer_isolation INTEGER NOT NULL DEFAULT 0`；
   - `project_members`：`session_turn_count INTEGER NOT NULL DEFAULT 0`、`session_started_at TEXT NOT NULL DEFAULT ''`、`last_active_at TEXT NOT NULL DEFAULT ''`；
   - `tasks`：`task_number INTEGER NOT NULL DEFAULT 0`、`source_msg_id TEXT NOT NULL DEFAULT ''`、`workroom_card_msg_id TEXT NOT NULL DEFAULT ''`、`assignee_reason TEXT NOT NULL DEFAULT ''`、`revision INTEGER NOT NULL DEFAULT 1`（迁移时为既有历史任务按项目回填 `task_number`）；
   - `human_decisions`：`decision_kind TEXT NOT NULL DEFAULT 'decision'`（支持 `decision` / `artifact_review` / `external_commit`）。

### 6.2 Raft 同构 CLI 命令面（`teamctl`）

保持命令名和核心参数语义尽量与 `raft` 对齐，方便直接复用 Raft Standing Prompt 与 Recipes 心智：

| 命令家族 | 子命令与关键能力 | 新鲜度规则 |
| --- | --- | --- |
| **观测与收件箱** | `teamctl inbox check [--view mentions]` | 只读；列出未读会话/任务行数及对应读取命令 |
| **消息读写搜** | `teamctl msg send --to <target> [--image <path>] [--file <path>] [--send-draft\|--discard-draft]`（支持 `--text` 与 stdin heredoc，并支持群内原图/文件发送与 `dm:<role>` 附件投递）<br>`teamctl msg read --target <target> [--unread\|--around <id>] [--limit N]`<br>`teamctl msg search --query <text> [--target <target>]`<br>`teamctl channel members` | `send` 为 **`hold`**（看 `all`）；`read` 推进已读游标 |
| **关注控制** | `teamctl thread follow\|unfollow --target <target>`<br>`teamctl task follow\|unfollow --task <#N>` | 仅更新 `read_cursors.following` |
| **任务生命周期** | `teamctl task list [--status ... \| --mine]`<br>`teamctl task view --task <#N>`<br>`teamctl task create --source <msgId> --title ... [--desc ...] [--assignee <role>]`<br>`teamctl task claim --task <#N>` / `unclaim`<br>`teamctl task assign --task <#N> --to <role> --reason "<等待对方做什么>"`<br>`teamctl task update --task <#N> --status <status> [--summary ...]`<br>`teamctl task amend --task <#N> [--title ...] [--desc ...]`<br>`teamctl task reply\|read --task <#N>` | `create`（`source_thread`, `hold`, `all`）<br>`claim` / `assign`（`task_conversation`, `hold`, `chat`；若设 `reviewerIsolation` 则只报变动不透正文）<br>`unclaim` / `update` / `amend`（`task_conversation`, `attach`, `chat`） |
| **人工拍板与交付** | `teamctl decision ask [--task <#N>] [--kind decision\|external_commit] --question "..." [--option "..."]`<br>`teamctl artifact publish --kind doc\|report\|file\|patch --title ... [--doc-token ...]` | 发交互决策卡、不可逆外部操作确认卡或原地更新飞书云文档/交付卡 |
| **记忆与套路手册** | `teamctl manual search "<keywords>"` / `teamctl manual get <slug>`<br>`teamctl memory put\|get\|revoke`（并配合 `<teamHome>/MEMORY.md` 与 `notes/`） | 只读 / 作用域校验 |

### 6.3 模块拆分与文件行数门禁（每文件 ≤ 850 行，严格低于 1000 行上限）

| 阶段 | 新增 / 主要扩展文件 | 核心职责 |
| --- | --- | --- |
| **R1** | `store_migrate.go`、`archetypes.go`、`cli_wrapper.go`、`standing_prompt.go`；改 `ctl.go`、`launcher.go`、`team_runtime.go`、`feishu_ingress.go`、`gateway_runtime.go`、`admin_team.go`、`TeamSection.tsx` | 角色模板与盲审标识、PATH `teamctl` 与 heredoc、三后端系统提示注入、`EventRequestStarted` 审批放行、真实群成员同步、任务终态自动回流唤醒 |
| **R2** | `store_messages.go`、`addressing.go`、`envelope.go`、`freshness.go`、`tool_api_raft.go`、`ctl_raft.go`、`feishu_workroom.go` | 12 表消息流/游标、`VisibleDeliveryLedger`、`hold/attach` 写拦截、全套 `teamctl` 命令、任务锚点卡 + 话题工作间双层投影 |
| **R3** | `memory_home.go`、`recipes.go`、`carrier_pool.go`、`guards.go`、`team_runtime_pool.go` | 角色目录 `<memory-index>` 仅冷启注入、内置中文套路手册、载体短保活+输入缓冲+会话轮换、`WakeLoopGuard` / `stalledWithWork` / 防静默检查 |
| **R4** | `feishu_delivery_cards.go`、`send_intent.go`、`side_ask.go`；改 `doc_delivery.go` | 结构化交付卡（验收通过/修改意见）、云文档块级原位更新、`/tasks` 全局看板、`SendIntent` reaction、忙时两级 Side Ask、`sent=0` 确认卡 |
| **R5** | `stalled_live.go`、`standing_refresh.go`、`recipes_extra.go`、`reminders.go`、`cleaner.go`、`crash_breaker.go`、`store_task_extras.go`、`tool_api_wavec.go`、`ctl_wavec.go`、`team_side_ask.go` | Raft 反向审计 17 项全面补齐（Wave A/B/C）：流式事件兼容、逐条去抖防误伤、真实 `stalledWithWork`、Claude 只读分叉、RFC 070 冷缓存轮换、常驻指令动态刷新、忙时 `TurnSteer`、25 套套路手册、持久化闹钟、`msg react`、空闲记忆瘦身、启动熔断与完整任务辅助工具 |
| **R6** | 改 `wrapper/app_child_mcp.go`、`daemon/app_headless.go`、`daemon/team_runtime.go`、`daemon/team_bootstrap.go`、`daemon/app_feishu_facts.go`、`team/worktree.go`、`team/store_outbox.go`、`team/feishu_outbox.go`、`team/feishu_ingress.go`、`team/tool_api_raft.go`、`team/tool_api_wavec.go` | 双向端到端审计收口：老单聊 `codex_remote_feishu` MCP 对 `team-*` 隔离 + Claude MCP 按实例分文件；OpenCode Profile 编译投影；冻结热池 `StandingPrompt`；`bot_open_id` 晚到自动回填；`#N` 全命令贯通、`inbox check --view mentions`、富文本截图与引用上下文解析、`/pause` 明确回执、交付卡移除误点按钮、空仓 `/workspace` 阻断、待发锚点卡合并去重，以及 `teamctl msg send --image/--file` 原生媒体发送 |

---

## 7. 实施路线与 R5–R6 双向审计整改（R1–R6）

在当前 M1–M4 已稳固落地的前提下，分 4 个独立可验收阶段逐步演化；**每完成一阶段即可直接在真实飞书群使用验证**：

| 阶段 | 目标范围 | 关键交付与代码落点 | 验收标准 |
| --- | --- | --- | --- |
| **R1：打通真群基线、角色模板与三后端接线** | 立即消灭 M1–M4 的 3 个实测断点，完善建群自动同步群成员与内置角色模板 | 1. 在 `<stateDir>/team-bin/` 生成跨平台 `teamctl` wrapper 注入子进程 `PATH` 首部，支持 stdin heredoc，角色表增补 `archetype` / `reviewer_isolation`；<br>2. 新增 [standing_prompt.go](../../internal/app/team/standing_prompt.go)，[prompt.go](../../internal/app/team/prompt.go) 保持精炼唤醒上下文并注入同项目成员花名册（含后端、状态）与 `TEAM_HOME`；补齐 Codex `DeveloperInstruction`、Claude `ClaudeAppendSystemPromptEnv` + `CLAUDE_CODE_DISABLE_AUTO_MEMORY=1`、OpenCode 冷启前置 `<standing-instructions>`；<br>3. 团队载体以 `AccessModeFullAccess` 运行，并在 [team_runtime.go](../../internal/app/daemon/team_runtime.go) 统一接管 `EventRequestStarted`（自动放行工具审批，拒绝阻塞式前端追问并提示走 `teamctl decision ask`）；<br>4. 接入 `OnP2ChatMemberBotAddedV1` / `OnP2ChatMemberBotDeletedV1` 与 `ProjectChatAPI.IsCallerInChat` 自动同步 `project_members`，Web 端新增 6 套内置 Raft 原型模板预设；<br>5. 任务更新为 `done` / `review` / `failed` 时自动唤醒父任务负责人或 Leader | 真实飞书群拉 3 个不同后端（如 Codex Leader + Claude 开发 + OpenCode/Codex 测试）跑通需求拆解、互相委派、`teamctl` 回群和交付云文档，零手敲路径配置错误与工具报错 |
| **R2：Raft 核心协作内核与飞书工作间投影** | 引入统一信封、消息流历史、已读游标、`VisibleDeliveryLedger`、`hold/attach` 与完整 `teamctl` 读写/认领/交棒 | 1. `team.db` 新增 `messages` + `read_cursors`（总表 12），`tasks` 增加 `task_number`；<br>2. 服务端维护 `VisibleDeliveryLedger`，实现 `msg send` / `task create|claim|assign|update|amend` 的精确 `hold` vs `attach`；<br>3. 补齐 `inbox check`、`msg read/search`、`channel members`、`task list/view/create/claim/assign/reply/read/follow` 与 stdin heredoc 传正文；<br>4. 飞书落地「源话题对人确认交付 + 群内任务锚点卡 + 锚点卡下工作间话题」双层投影，任务卡片随状态/负责人自动 patch 刷新 | 两个以上 Bot 同时关注群消息时，先抢答/建任务者的后续触发会触发 `hold` 并在读取已发结果后 `--discard-draft` 退出，零重复接单；新加群 Bot 可通过 `msg read` 补齐上下文接手工作 |
| **R3：持续记忆、Recipes 知识库与稳定性护栏** | 对齐 Raft 的抗长时间运行稳定性、缓存经济性与自动纠偏能力 | 1. 角色 `<stateDir>/team-homes/<role_id>/` 目录与 `MEMORY.md` 索引仅在 fresh/recycle 首轮注入 `<memory-index>`，保护 Prompt Cache；<br>2. 内置精选中文 `manual/recipes` 卡片库（覆盖 `pa-coordinator` / `operator` / `verify-gate` / `when-to-ask-human` / `evidence-handoff` / `discuss-then-assign` 等）+ `teamctl manual search/get`；<br>3. 载体按 `(project, role)` 短保活 + `StartPendingDeliveryBuffer` + `WakeSessionRecycle` 超窗轮换；<br>4. 落地 `WakeLoopGuard`、`stalledWithWork`（连重启上限 2）与人类唤醒轮次“防静默漏交付”补交/告警机制 | 长时间跨天测试：旧会话触发 `WakeSessionRecycle` 后仍凭 `MEMORY.md` + inbox 接续不失忆；注入 0 进展循环时 `WakeLoopGuard` 在第 2 次退避 60s、第 3 次成功挂起不再烧额度；OpenCode 假死测试自动截停重拉且不超过 2 次 |
| **R4：高阶飞书体验与协作治理** | 把 Raft 的审阅隔离、交互反馈与人机边界做到极致顺滑 | 1. 结构化**交付卡片**（版本号、摘要、原位云文档更新、批注回流、“通过 / 提修改意见”快捷入口）与 `/tasks` 项目全局看板卡；<br>2. 嗅探 `teamctl msg send` 流式参数，提前在目标飞书消息上贴/撤回「处理中」reaction；<br>3. 忙时两级旁问：通用内存态当前状态秒答 + Claude 可选 `--fork-session --no-session-persistence` 只读分叉深问；<br>4. 独立审阅角色启用 `--reviewer-isolation` 盲审隔离，对外不可逆发布/合并前启用 `sent=0` 人类最后确认卡 | 开发提交 PR/改动附五件套证据 → 测试 Bot 盲审不受自辩文本误导独立复测 → 人对交付卡留意见后原地升级 v2 并精准推送 |
| **R5：Raft 反向审计整改（Wave A / B / C）** | 按 `raft-source` 代码逐条对标，修补遗漏缺陷、半接入机制与缺失原语，同时严格保持单库 12 张 SQLite 表与零单聊回归 | **Wave A（关键缺陷修复）**：<br>1. `team_runtime_pool.go` 规范化 snake_case/camelCase `ItemKind` 并补全本地工具计步；<br>2. [standing_prompt.go](../../internal/app/team/standing_prompt.go) 第 4 节同步完整 `teamctl` 工具面与示例；<br>3. [guards.go](../../internal/app/team/guards.go) 将 `WakeLoopGuard` 细化为 `(role, msgKey)` 维度并计入本地工具、只读接口及 `409 held`；<br>4. [prompt.go](../../internal/app/team/prompt.go) 渲染随附图片与文件 `AttachmentsJSON`；<br>5. [freshness.go](../../internal/app/team/freshness.go) 区分会期首次重置基线且仅逐条跳过本人 `system` 消息，避免跨过未读消息。<br>**Wave B（机制补完与策略升级）**：<br>6. [stalled_live.go](../../internal/app/team/stalled_live.go) 实现纯判决型实时 `stalledWithWork`（区分 Stdin 15m / Non-Stdin 60m、未闭环工具不误杀、最多自动重启 2 次）；<br>7. [team_side_ask.go](../../internal/app/daemon/team_side_ask.go) 实现 Claude `--fork-session --no-session-persistence --tools Read,Grep,Glob --permission-mode dontAsk --strict-mcp-config` 沙箱只读旁问并剔除 `TEAMCTL_*` / `CODEX_REMOTE_*`；<br>8. [carrier_pool.go](../../internal/app/team/carrier_pool.go) 增加 RFC 070 冷缓存阈值（`ColdCacheGap=60m` 且 `ColdMinTokens>=64k` 轮换）；<br>9. [standing_refresh.go](../../internal/app/team/standing_refresh.go) 按角色保存 `.standing-prompt.json` 哈希，恢复会期成员变更时注入 `<standing-instructions-update>`；<br>10. [feishu_ingress.go](../../internal/app/team/feishu_ingress.go) 忙时收到人工 `@mention` 优先尝试 `CommandTurnSteer` 实时并入，不支持后端自动回退队列；<br>11. [recipes_extra.go](../../internal/app/team/recipes_extra.go) 将内置套路手册扩充至 25 篇。<br>**Wave C（缺失原语补全，零新增 SQLite 表）**：<br>12. [reminders.go](../../internal/app/team/reminders.go) 使用 `<stateDir>/team-reminders.json` 原子持久化定时与周期提醒（`teamctl reminder schedule|list|snooze|update|cancel|log` + 协同器到点投递）；<br>13. [send_intent.go](../../internal/app/team/send_intent.go) + `teamctl msg react` 支持角色主动贴/撤飞书表情回应；<br>14. [cleaner.go](../../internal/app/team/cleaner.go) + [memory_home.go](../../internal/app/team/memory_home.go) 将 `<memory-index>` 截断页脚改为纯事实统计，并将超限整理移入空闲巡检（`system:cleaner`）；<br>15. [crash_breaker.go](../../internal/app/team/crash_breaker.go) 落地启动崩溃熔断器（致命配置错误立即拦截，连续 3 次 60s 内异常退出或 5 次启动失败触发熔断并群内告警，人工 `@mention` 或 `/resume` 重置）；<br>16. [store_task_extras.go](../../internal/app/team/store_task_extras.go) + [tool_api_wavec.go](../../internal/app/team/tool_api_wavec.go) 补齐 `task unassign|delete|history|convert|receipt`（工作回执同时写入工作间 `#group:#N` 与 `report` 交付物）。 | [raft_parity_test.go](../../internal/app/team/raft_parity_test.go) 与 [daemon/team_parity_test.go](../../internal/app/daemon/team_parity_test.go) 全量 `-race` 通过，`team.db` 保持 12 张表不变（`reminders` 存 JSON、`standing-prompt` 哈希存 `.standing-prompt.json`），`pre-commit.sh` 全检通过并完成实机平滑切换 |
| **R6：双向审计收口、单聊 MCP 隔离、OpenCode Profile 接入与原生媒体发送** | 修复“单聊老 MCP 误注入团队实例、OpenCode 缺 Profile 编译、`#N` 与富文本/暂停/交付卡 UX 断链”，并补齐团队主动发图/发文件能力 | 1. **注入与载体隔离**：[app_child_mcp.go](../../internal/app/wrapper/app_child_mcp.go) 禁止 `team-*` 载体注入 `codex_remote_feishu` MCP，并将 Claude 默认 MCP 配置文件隔离到 `claude-mcp/<instanceID>.json`；[team_runtime.go](../../internal/app/daemon/team_runtime.go) 为 OpenCode 接入 `applyOpenCodeHeadlessProfileConfig`（自定义 Profile 失败按致命启动错误熔断）；[coordinator.go](../../internal/app/team/coordinator.go) 热池复用冻结版 `BuildStableStandingPromptForHash` 消除 `ActiveBusy` 假失效；[team_bootstrap.go](../../internal/app/daemon/team_bootstrap.go) 与 [app_feishu_facts.go](../../internal/app/daemon/app_feishu_facts.go) 自动回填晚到的 `roles.bot_open_id`；<br>2. **工作流断链修复**：[feishu_ingress.go](../../internal/app/team/feishu_ingress.go) 与 [tool_api.go](../../internal/app/team/tool_api.go) 全线贯通 `#N` 短引用（`/stop`、`/update`、`artifact publish`、`decision ask`、`commit request`）、富文本截图/引用上下文解析、`/pause` 消息暂存与明确回执；[worktree.go](../../internal/app/team/worktree.go) 阻断空 Git 仓绑定；[feishu_delivery_cards.go](../../internal/app/team/feishu_delivery_cards.go) 交付卡仅留“验收通过”按钮并引导直接回复提意见；[store_outbox.go](../../internal/app/team/store_outbox.go) 合并去重待发锚点卡；[tool_api_wavec.go](../../internal/app/team/tool_api_wavec.go) 落地 `teamctl inbox check --view mentions`；<br>3. **原生媒体发送**：[ctl.go](../../internal/app/team/ctl.go)、[tool_api_raft.go](../../internal/app/team/tool_api_raft.go) 与 [feishu_outbox.go](../../internal/app/team/feishu_outbox.go) 落地 `teamctl msg send --image <path> --file <path>`（支持相对工作树路径转绝对路径、`OutboxKindImage`/`OutboxKindFile` 直传飞书与 `dm:<role>` 附件投递）。 | [r6_hardening_test.go](../../internal/app/team/r6_hardening_test.go)、[daemon/team_parity_test.go](../../internal/app/daemon/team_parity_test.go) 与 [wrapper/app_child_mcp_test.go](../../internal/app/wrapper/app_child_mcp_test.go) 全量 `-race` 通过，`team.db` 保持 12 张表不变，完成本地提交与实机平滑切换验证 |

---

## 8. 持续跟进 Raft 上游的维护约定

后续当 `botiverse/raft-source` 发布新改进时，按改动所属层级对应合入即可：

1. **协作话术与行为规范更新**（对应 Raft `systemPrompt.ts` / `raftCliGuide.ts`）→ 直接更新 [prompt.go](../../internal/app/team/prompt.go) 对应章节，因动词与信封格式已与 Raft 同构，可低摩擦同步；
2. **新协作场景套路**（对应 Raft `manual/recipes/*.md`）→ 翻译提炼为简明中文卡片放入内置 `recipes` 资源目录，零代码改动即可被全角色通过 `teamctl manual search/get` 检索；
3. **新运行时稳定性护栏或新 CLI 原语**（对应 Raft `packages/daemon/src` / `packages/cli/src`）→ 在 `internal/app/team` 内对照其纯状态规则单包落地，并评估飞书投影是否需要增加相应卡片/reaction，始终不得引入到 `p2p` 单聊链路或突破单库轻表约束。
