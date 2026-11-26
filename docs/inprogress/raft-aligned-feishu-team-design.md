# 飞书 AI 团队：Raft.Build 协作内核对齐与实施设计

> Type: `inprogress`
> Updated: `2026-11-26`
> Summary: 梳理团队协作内核向 Raft.Build 全面对齐的 15 项核心机制与依赖链、飞书呈现映射、三后端能力差异及 R1–R4 实施路线。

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
3. **团队载体未接管原生工具审批事件**：[team_runtime.go](../../internal/app/daemon/team_runtime.go) 目前只监听了 turn 生命周期与系统错误事件，未处理 `EventRequestOpened`。若后端配置需要命令审批，AI 执行 `shell` 调工具时就会挂起等待授权直至超时。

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

## 5. 后端接入能力差异矩阵（本仓三后端 vs Raft Drivers）

目前本仓团队载体复用单聊相同的三后端适配层，但 Raft 针对多 Agent 协作在原生驱动层做了多项专门工程化处理。下面基于对本仓源码与 Raft `codex.ts`、`claude.ts`、`opencode.ts` 的核查，列出真实能力差距与补齐方案：

| 能力维度 | Raft 驱动现状 | 本仓 Codex (`app-server`) | 本仓 Claude Code (`stream-json`) | 本仓 OpenCode (`opencode acp`) | 团队接入处理方案 |
| --- | --- | --- | --- | --- | --- |
| **1. Standing System Prompt 独立通道** | 三后端均标 `supportsNativeStandingPrompt = true`；Codex 用 `developerInstructions`（additive），Claude 用 `--append-system-prompt-file`，OpenCode 在首轮或 session config 注入 | [translator_commands.go](../../internal/adapter/codex/translator_commands.go) 已有 `DeveloperInstruction` 字段，但 [team_runtime.go](../../internal/app/daemon/team_runtime.go) **尚未在团队载体透传** | [app_headless_claude.go](../../internal/app/wrapper/app_headless_claude.go) 支持 `CODEX_REMOTE_CLAUDE_APPEND_SYSTEM_PROMPT` → `appendSystemPrompt`，但团队侧**尚未叠加角色常驻提示** | [adapter/acp](../../internal/adapter/acp/translator.go) **暂无系统级指令字段** | **R1**：为团队载体构建统一的 `TeamStandingPrompt + Role.Responsibilities`；Codex 经 launch 环境变量/ResumePolicy 传入 `developerInstructions`；Claude 拼接到 `ClaudeAppendSystemPromptEnv`；OpenCode 在冷启首条输入前置 `<standing-instructions>` 区块（不覆盖用户配置） |
| **2. 免审批与团队权限策略** | 统一走受控全权限免手动点审批，安全边界靠 CLI/目录隔离保证 | 由 profile 决定，若设交互审批则 [team_runtime.go](../../internal/app/daemon/team_runtime.go) 未处理 `EventRequestOpened` 会卡死 | 启动参数含 `--allow-dangerously-skip-permissions`，可切 `bypassPermissions` | 由 profile `PermissionMode` 控制，支持回环审批 | **R1**：团队角色提供独立的执行权限策略（默认全自动 `never`/`bypassPermissions`，禁止团队后台因跑 `teamctl` 弹原生权限卡）；若启用受限模式，补接 `EventRequestOpened` 转飞书卡片 |
| **3. 禁用后端自带 Auto-Memory** | `claude.ts` 显式注入防双写规则避免 Claude 自动记忆污染工作区 `MEMORY.md` | 不适用（Codex 无同构自动写入 `MEMORY.md` 冲突机制） | 目前仅隔离 settings，未针对团队禁用原生 auto-memory（可参照环境变量关闭） | 不适用 | **R1**：Claude 团队载体注入 `CLAUDE_CODE_DISABLE_AUTO_MEMORY=1`，保证团队角色记忆唯一权威源为 `<teamHome>/MEMORY.md` |
| **4. 忙时投递（`busyDeliveryMode`）** | **注意真实事实**：`claude.ts` 为 `"direct"`（直接写入 stdin）；`codex.ts` 和 `opencode.ts` 均为 **`"none"`**（稳妥起见等当前 turn 结束或显式打断后再喂新输入） | 协议虽支持 `TurnSteer`，但中断改需求以外普通并发输入宜排到 turn 边界 | `DefaultCapabilitiesForBackend` 声明 `TurnSteer: true`，支持直接打入忙碌会话 | [translator.go](../../internal/adapter/acp/translator.go) 明确返回 `opencode_steer_not_supported` | **一致策略**：日常新消息走安全边界投递（turn 结束或显式 `/update`/中断）；只有 Claude 忙时按需启用直投或排队合并；绝不假定 OpenCode 能中途 Steer |
| **5. `cwd`（代码目录）vs `TEAM_HOME`（个人记忆目录）** | 工作目录保持在独立隔离位置，`MEMORY.md` / `notes/` 放角色个人目录 | 依赖 `worktreePath`（Git worktree 为 `team-worktrees/<proj>/<role>`） | 同左，但注意 `--setting-sources` 与工作区配置文件关系 | 通过 `--cwd` 传入 `acp` 子进程 | **分离两类路径**：进程 `cwd` 指向项目代码目录（确保能读仓库 `AGENTS.md` / `CLAUDE.md` 与 Git worktree）；另通过 env `CODEX_REMOTE_TEAM_HOME=<stateDir>/team-homes/<role>` 传个人目录路径给提示词与记忆块 |
| **6. Prompt Cache 与上下文重置（`WakeSessionRecycle`）** | 通用：`lastTurnAt` 超冷却期且旧上下文大 → 主动清空 `sessionId` 开新 session 并喂 `<memory-index>` | 另支持原生 `ThreadCompactStart` | 有压缩观测但缺少稳定主动 compact RPC | 无主动 compact RPC | **完美抹平差异**：不依赖各后端不一致的原生 compact 接口，统一由平台侧 `WakeSessionRecycle`（超窗+过期自动重建 fresh 会话并注 `<memory-index>`）统一解决三后端老化问题 |
| **7. 忙时旁问分叉（`Side Ask`）** | 仅对 Claude 启用 `--resume --fork-session --no-session-persistence`；状态速答全后端通用 | 暂无等价一次性无副作用分叉机制 | 原生具备所需全部参数（后续可在 wrapper 加薄封装） | 暂无无持久化只读分叉机制 | **分级降级**：第 1 级“问当前状态/进展”全三后端 100% 通用（内存态零模型秒回）；第 2 级“只读上下文深问”仅对 Claude 开放，Codex/OpenCode 返回状态摘要并提示等本轮或插队 |
| **8. 本地 `teamctl` 通信与代理隔离** | 本地 `daemon` agentProxy 走 loopback 隔离 | [ctl.go](../../internal/app/team/ctl.go) 已对 `127.0.0.1` / `localhost` / `::1` 显式置 `Proxy = nil` | 同左 | 同左 | **已有地基**：补齐按次启动生成 `teamctl` wrapper 并注入 `PATH` 即可三后端无差异使用 |
| **9. 进程按轮回收 vs 短保活** | 按冷空闲阈值回收；OpenCode `opencode.ts` 显式设 `terminateProcessOnTurnEnd = true` | 可长驻复用，断线可靠重连 | 可常驻 `stream-json`，注意 `turn_end` 后才算 fresh session 可恢复 | `acp` 子进程亦支持会话复用或轮后回收 | **R3**：为 Codex/Claude 启用 3~5 分钟空闲短保活；OpenCode 如稳定性有波动可保留保守回收策略 |

---

## 6. 单库 `team.db` 轻量化扩展与同构工具面

### 6.1 `team.db`（严格控制在 12 张表以内）

沿用 [store_schema.go](../../internal/app/team/store_schema.go) 现有 10 张表（`roles`、`projects`、`project_members`、`tasks`、`inbox_messages`、`agent_runs`、`artifacts`、`memories`、`human_decisions`、`outbox`），仅做最小幅度扩展：

1. **新增表 11 — `messages`（统一对话与工作间消息流）**：
   - 关键列：`id`（短 ID / full ID）、`seq INTEGER`（单调递增序号，支撑 `read_cursors` 和排序）、`project_id`、`target`（规范目标：`#group` / `#group:<msgShortId>` / `#group:#<taskNum>`）、`thread_root_msg_id`、`task_id`、`sender_kind`（`human` / `agent` / `system`）、`sender_id`、`sender_name`、`content`、`attachments_json`、`platform_msg_id`（关联飞书消息 ID）、`created_at`。
   - **用途**：① 为新拉入群的同事提供历史回溯；② 作为 `message read` / `message search` / `task read` 的真实数据源；③ 支撑 `VisibleDeliveryLedger` 与写前新鲜度检查。
2. **新增表 12 — `read_cursors`（每角色每目标的已读游标、关注态与草稿）**：
   - 关键列：`project_id`、`role_id`、`target`、`PK(project_id, role_id, target)`、`last_seen_seq`、`following`（`0/1`，支持 `follow`/`unfollow`）、`draft_text`、`draft_msg_kind`、`held_at_seq`、`updated_at`。
   - **用途**：唯一事实维护谁读到了哪、谁关注哪个话题/任务、以及被 `hold` 暂存的草稿。
3. **现有表轻量补列（不拆库）**：
   - `tasks`：增加 `task_number INTEGER`（项目内自增短号 `#1, #2...`，形成可读 ref `#group:#7`）、`source_msg_id TEXT`（来源消息）、`workroom_card_msg_id TEXT`（飞书锚点卡 ID）、`assignee_reason TEXT`、`revision INTEGER`。
   - `projects`：允许 `member` 状态随飞书入群/退群同步，明确仅群成员可参与本项目调度。

### 6.2 Raft 同构 CLI 命令面（`teamctl`）

保持命令名和核心参数语义尽量与 `raft` 对齐，方便直接复用 Raft Standing Prompt 与 Recipes 心智：

| 命令家族 | 子命令与关键能力 | 新鲜度规则 |
| --- | --- | --- |
| **观测与收件箱** | `teamctl inbox check [--view mentions]` | 只读；列出未读会话/任务行数及对应读取命令 |
| **消息读写搜** | `teamctl msg send --to <target> [--send-draft\|--discard-draft]`（优先 stdin heredoc）<br>`teamctl msg read --target <target> [--unread\|--around <id>] [--limit N]`<br>`teamctl msg search --query <text> [--target <target>]`<br>`teamctl channel members` | `send` 为 **`hold`**（看 `all`）；`read` 推进已读游标 |
| **关注控制** | `teamctl thread follow\|unfollow --target <target>`<br>`teamctl task follow\|unfollow --task <#N>` | 仅更新 `read_cursors.following` |
| **任务生命周期** | `teamctl task list [--status ... \| --mine]`<br>`teamctl task view --task <#N>`<br>`teamctl task create --source <msgId> --title ... [--desc ...] [--assignee <role>]`<br>`teamctl task claim --task <#N>` / `unclaim`<br>`teamctl task assign --task <#N> --to <role> --reason "<等待对方做什么>"`<br>`teamctl task update --task <#N> --status <status> [--summary ...]`<br>`teamctl task amend --task <#N> [--title ...] [--desc ...]`<br>`teamctl task reply\|read --task <#N>` | `create`（`source_thread`, `hold`, `all`）<br>`claim` / `assign`（`task_conversation`, `hold`, `chat`；若设 `--reviewer-isolation` 则只报变动不透正文）<br>`unclaim` / `update` / `amend`（`task_conversation`, `attach`, `chat`） |
| **人工拍板与交付** | `teamctl action ask [--task <#N>] --question "..." [--option "..."]`<br>`teamctl artifact publish --kind doc\|report\|file\|patch --title ... [--doc-token ...]` | 发交互决策卡或更新飞书云文档/结构化交付卡 |
| **记忆与套路手册** | `teamctl manual search "<keywords>"` / `teamctl manual get <slug>`<br>`teamctl memory put\|get\|revoke`（并支持直接操作 `<teamHome>/MEMORY.md` 与 `notes/`） | 只读 / 作用域校验 |

---

## 7. 四阶段实施路线（R1–R4）

在当前 M1–M4 已稳固落地的前提下，分 4 个独立可验收阶段逐步演化；**每完成一阶段即可直接在真实飞书群使用验证**：

| 阶段 | 目标范围 | 关键交付与代码落点 | 验收标准 |
| --- | --- | --- | --- |
| **R1：打通真群基线、角色模板与三后端接线** | 立即消灭 M1–M4 的 3 个实测断点，完善建群自动同步群成员与内置角色模板 | 1. 启动时生成临时 `bin/teamctl` wrapper 注入子进程 `PATH` 首部；支持 `--reviewer-isolation` 预留标记；<br>2. [prompt.go](../../internal/app/team/prompt.go) 与三后端对齐 Standing System Prompt：注入同项目成员花名册（含后端、空闲状态）与 `TEAM_HOME`；补齐 Codex `developerInstructions`、Claude `appendSystemPrompt` + `CLAUDE_CODE_DISABLE_AUTO_MEMORY=1`、OpenCode 首轮前置指令；<br>3. 团队载体明确免审批权限策略（并接管 `EventRequestOpened` 兜底）；<br>4. 进群/加人/退人事件自动同步 `project_members`，Web 端新增 6 套内置 Raft 原型模板预设；<br>5. 专家完成任务更新状态时自动给父任务/Leader 进 inbox 唤醒 | 真实飞书群拉 3 个不同后端（如 Codex Leader + Claude 开发 + OpenCode/Codex 测试）跑通需求拆解、互相委派、`teamctl` 回群和交付云文档，零手敲路径配置错误与工具报错 |
| **R2：Raft 核心协作内核与飞书工作间投影** | 引入统一信封、消息流历史、已读游标、`VisibleDeliveryLedger`、`hold/attach` 与完整 `teamctl` 读写/认领/交棒 | 1. `team.db` 新增 `messages` + `read_cursors`（总表 12），`tasks` 增加 `task_number`；<br>2. 服务端维护 `VisibleDeliveryLedger`，实现 `msg send` / `task create|claim|assign|update|amend` 的精确 `hold` vs `attach`；<br>3. 补齐 `inbox check`、`msg read/search`、`channel members`、`task list/view/create/claim/assign/reply/read/follow` 与 stdin heredoc 传正文；<br>4. 飞书落地「源话题对人确认交付 + 群内任务锚点卡 + 锚点卡下工作间话题」双层投影，任务卡片随状态/负责人自动 patch 刷新 | 两个以上 Bot 同时关注群消息时，先抢答/建任务者的后续触发会触发 `hold` 并在读取已发结果后 `--discard-draft` 退出，零重复接单；新加群 Bot 可通过 `msg read` 补齐上下文接手工作 |
| **R3：持续记忆、Recipes 知识库与稳定性护栏** | 对齐 Raft 的抗长时间运行稳定性、缓存经济性与自动纠偏能力 | 1. 角色 `<stateDir>/team-homes/<role_id>/` 目录与 `MEMORY.md` 索引仅在 fresh/recycle 首轮注入 `<memory-index>`，保护 Prompt Cache；<br>2. 内置精选中文 `manual/recipes` 卡片库（覆盖 `pa-coordinator` / `operator` / `verify-gate` / `when-to-ask-human` / `evidence-handoff` / `discuss-then-assign` 等）+ `teamctl manual search/get`；<br>3. 载体按 `(project, role)` 短保活 + `StartPendingDeliveryBuffer` + `WakeSessionRecycle` 超窗轮换；<br>4. 落地 `WakeLoopGuard`、`stalledWithWork`（连重启上限 2）与人类唤醒轮次“防静默漏交付”补交/告警机制 | 长时间跨天测试：旧会话触发 `WakeSessionRecycle` 后仍凭 `MEMORY.md` + inbox 接续不失忆；注入 0 进展循环时 `WakeLoopGuard` 在第 2 次退避 60s、第 3 次成功挂起不再烧额度；OpenCode 假死测试自动截停重拉且不超过 2 次 |
| **R4：高阶飞书体验与协作治理** | 把 Raft 的审阅隔离、交互反馈与人机边界做到极致顺滑 | 1. 结构化**交付卡片**（版本号、摘要、原位云文档更新、批注回流、“通过 / 提修改意见”快捷入口）与 `/tasks` 项目全局看板卡；<br>2. 嗅探 `teamctl msg send` 流式参数，提前在目标飞书消息上贴/撤回「处理中」reaction；<br>3. 忙时两级旁问：通用内存态当前状态秒答 + Claude 可选 `--fork-session --no-session-persistence` 只读分叉深问；<br>4. 独立审阅角色启用 `--reviewer-isolation` 盲审隔离，对外不可逆发布/合并前启用 `sent=0` 人类最后确认卡 | 开发提交 PR/改动附五件套证据 → 测试 Bot 盲审不受自辩文本误导独立复测 → 人对交付卡留意见后原地升级 v2 并精准推送 |

---

## 8. 持续跟进 Raft 上游的维护约定

后续当 `botiverse/raft-source` 发布新改进时，按改动所属层级对应合入即可：

1. **协作话术与行为规范更新**（对应 Raft `systemPrompt.ts` / `raftCliGuide.ts`）→ 直接更新 [prompt.go](../../internal/app/team/prompt.go) 对应章节，因动词与信封格式已与 Raft 同构，可低摩擦同步；
2. **新协作场景套路**（对应 Raft `manual/recipes/*.md`）→ 翻译提炼为简明中文卡片放入内置 `recipes` 资源目录，零代码改动即可被全角色通过 `teamctl manual search/get` 检索；
3. **新运行时稳定性护栏或新 CLI 原语**（对应 Raft `packages/daemon/src` / `packages/cli/src`）→ 在 `internal/app/team` 内对照其纯状态规则单包落地，并评估飞书投影是否需要增加相应卡片/reaction，始终不得引入到 `p2p` 单聊链路或突破单库轻表约束。
