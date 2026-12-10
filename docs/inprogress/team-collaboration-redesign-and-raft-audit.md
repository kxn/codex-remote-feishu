# 飞书 AI 团队协作抽象重构方案与 Raft 全套原则对标审计

> Type: `inprogress`
> Updated: `2026-12-10`
> Summary: 收敛精简为六条核心轨道的 `inprogress` 实施方案：取消新增数据库表与前端日志页及新按钮，定稿 15m 进展停滞检测、全链路 `turn/steer`、可逆 Task 与 2 轮仲裁、调度者按需 `enable-git` 与同机零硬链接 `exchange get`、四维开工自检与拍板契约及只读看板活动轨迹升级。

## 1. 背景与问题诊断（真实复杂研发复盘摘要）

在一次持续约 14 小时的真实复杂研发项目（Android TV + 专网环境 + 真实硬件设备 + 模拟器/实流调试）实测中（累计 `8` 个任务、`106` 次 `agent_runs`、`134` 条 `inbox_messages`、`109` 条 `messages`、`12` 个自建 `reminders`、`6` 条 `human_decisions`），暴露出当前 AI 团队协作内核并非模型或单一业务问题，而是底层抽象机制与实际工程研发需求之间存在 **5 处结构性错位**：

1. **执行模型错位：「30 分钟硬斩首 + 失忆 + 耳聋 + 拍差竞态」**
   - `internal/app/team/coordinator.go` 中的 `watchRunTimeout` 在 30 分钟后无条件触发 `stopRun(..., "run_timeout", false)`。
   - `internal/app/team/coordinator_lifecycle.go` 仅在 `RunDone` 或 `runtime_exit_before_turn_completed` 时持久化 `native_session_id`，`run_timeout` 分支未保存会话；同时 `internal/app/daemon/team_runtime.go` 的 `Interrupt` 下发了命令 ID（`tcmd_...`）而非后端真实 `turnId`，被 Codex 拒绝（`-32600 expected active turn id tcmd_...`）后强杀进程。导致长任务连续多次撞满 30 分钟超时、全轮从空会话重启失忆。
   - `TrySteerActiveRole` / `SteerActiveTurn` 目前只接在飞书人类直发入口（`internal/app/team/feishu_ingress.go`），负责人往任务工作间发的纠偏与排障只能通过 `EnqueueInbox` 排队死等。
   - 30 分钟一到，`stopRun` 刚释放活跃运行锁，队列里的旧消息即刻拉起开发下一轮运行；数秒后 `timeout-guard` 才唤醒负责人，负责人查完现场发出的新清单又滞后落入排队，形成「开发永远在跑上一轮过期指令、负责人永远在给下一轮写信」的固定拍差竞态。

2. **Leader 角色抽象错位：「派完即休眠的事件审批官」vs.「主动带教的 Tech Lead」**
   - `internal/app/team/standing_prompt.go` 与 `internal/app/team/archetypes.go` 将 `pa-coordinator` 制度性地限制为“派完单即结束本轮等唤醒，严禁越位替开发写代码”。
   - 缺少按场景允许 Tech Lead 破局的边界，且开局采用脱离实时上下文的静态三档问卷（`fine` / `standard` / `result`），容易与项目真实阶段诉求脱节。

3. **任务、验收与工作区错位：「不可重开的死工单 + 形式化盲审 + 单机跨机税」**
   - `internal/app/team/models.go` 与 `store_ops.go` 将 `failed` 设为 `IsTerminalTaskStatus` 终态，测试打回后原单不可重开，迫使同一问题连续裂变多张新工单，且每张新单 `reject_count` 归零，直接绕穿仲裁护栏（`internal/app/team/task_concurrency.go`）。
   - 验收与汇报缺少“内部自检 vs 真实验收面”的双层区分，导致离线 Mock 绿灯易被当成真实环境完成。
   - 本地未预先 `.git` 化的目录被 `internal/app/team/worktree.go` 永久判为 `non_git` 隔离孤岛，同机多角色每次交接都必须打包 `tar.gz` 走 HTTP `exchange://` 并各自解包、割裂构建缓存，而调度者（Leader）却无权按需启用 Git 同步。

4. **控制面与对话面混用：「工作间聊天广播 = 调度器唤醒」**
   - `internal/app/team/tool_api_raft.go` 中 `wakeTargetSubscribersAndMentions` 会因工作间消息广播唤醒非当前 owner 的被动关注者；`internal/app/team/inbox_routing.go` 与唤醒路径对非当前 owner 抹空 `task_id`，导致开发在角色通用工作目录抢跑，与正式带 `task_id` 派出的任务工作树发生竞争并引发大量取消与自建定时轮询闹钟。

5. **人类交互面与运行边界错位：「内部交接噪声刷屏 + 执行现场黑盒 + 子进程残留」**
   - `internal/app/team/tool_api.go` 中调用 `artifact publish --notify` 会自动生成 `DecisionKind = "artifact_review"` 的 `human_decisions` 记录，制造出大量无意义 `pending` 人类待办。
   - 飞书主群状态卡只展示一行粗糙阶段与耗时，人类看不到最近做了什么、是否存在阻塞停滞或纠偏指令是否已消费。
   - 子进程清理需要完整覆盖整个进程组（PGID），避免后台/长驻子进程在主进程退出后脱离残留。

---

## 2. 核心改造原则与飞书展现面映射

改造的核心目标不是盲目堆砌新的数据库表和交互按钮，而是把 Raft 真正顺滑的协作底座（常驻连续会话、全链路低干扰 `turn/steer`、轻量可逆 Task、真实表面验收）严丝合缝地适配到飞书的产品边界内，保持收敛、低维护成本。

### 2.1 飞书平台约束基线与载体映射

所有飞书交互与卡片更新严格遵守 `docs/general/feishu-card-api-constraints.md` 中的硬约束（卡片体积 `≤ 30 KB`、JSON 2.0 组件数 `≤ 200`、单卡 `≤ 5` 个 Table、`message.patch` 单卡 `≤ 5 QPS` / CardKit `≤ 10 QPS`）：

| Raft 协作原语 | 飞书最佳承载形态 | 设计约束与体验目标 |
|---|---|---|
| `#channel` 根目录（低噪共识面） | **飞书主群** | 只放：开工四维确认卡、关键决策卡、关键假设 2 行轻通告、终局交付卡与 1 张置顶看板卡；禁止过程图与长日志刷屏。 |
| `Thread`（按事聚合的深度讨论） | **任务工作间** | 同一任务从开发、排障、返工到测试复验全部在同一任务内闭环，不再裂变新卡。 |
| 侧边栏 `AgentActivityLog` 轨迹 | **1 张主群「实时作战看板卡」（只读升级）** | 利用现有事件流节流更新，展示各角色活跃状态、最近 2 条压缩动作、`steer` 未消费提醒、compaction 状态与停滞黄灯提示；保留既有 `[刷新]` / `[暂停/恢复]`，不新增按钮、不拼本地 Web 日志外链。 |
| 随时 `@` 忙碌中的同事插话 | **全链路 Content-free `turn/steer`** | 无论人类还是负责人在话题/群内发话，命中运行中任务或角色时经 3 秒防抖聚合后注入短通知，不打断当前原子步骤。 |
| 项目协作备忘录 | **群公告 `handbook` + 双层汇报** | 复用既有群公告项目手册与 `MEMORY.md` 的 `Active Context` 承载活约束与真实验收标准，不另建冗余表与 CLI 命令族。 |

### 2.2 七项关键设计规则（收敛定稿）

1. **后端能力分层（`turn/steer` 能力矩阵）**
   - 依据 `internal/core/agentproto/backend.go` 的 `DefaultCapabilitiesForBackend`：
     - **Tier 1（实时插话主力，`TurnSteer: true`）**：`Codex`、`Claude`、`Antigravity`。适合担当需要长期连贯、随时纠偏的 **负责人** 与 **开发主力**。
     - **Tier 2（回合制辅助，`TurnSteer: false`）**：`OpenCode`、`DeepSeek`。适合边界清晰的短轮次任务（**独立审查/测试**、文档整理等），不适合充当数小时长联调的实时插话主力。

2. **Tech Lead 分工原则（修正 `pa-coordinator` 激进化分叉）**
   - 回到 Raft `lane-design` 本意：按业务/职责域切分，反对 `Absorbing instead of routing` 是为了防止负责人一上来包揽全部 CRUD，而非禁止破局：
   - **默认分工**：开发承担主体实现、常规修复、构建与自测；负责人统筹、拆解、指导与把关。
   - **显式允许负责人出手写代码/改现场的 3 种情形**：
     1. 关键高风险探路或核心骨架原型；
     2. 开发在同一卡点经 **1–2 轮指导后仍未打通**；
     3. 人类在群内明确点名要求负责人直接出手。
   - **唯一不可逾越的独立性红线**（对齐 `verify-gate`）：**谁写的代码谁不能自己宣告“验收通过”**。负责人动手破局后，仍须交回开发收尾回归，并经真实环境或独立角色验证通过。

3. **阶段分级验收与 2 轮止损仲裁**
   - **探索/联调期（真实主链路未打通前）**：验收聚焦“主链路不通、破坏编译、核心功能缺失”；边缘防呆记为 `P2` 备忘，不阻塞主链路。
   - **终局交付前（真实主链路已通）**：开启完整严格验收。
   - **2 轮升级仲裁**：同一任务打回阈值从 `3` 调为 `2`（`defaultRejectionArbitrationThreshold = 2`），且 `task update` 将 `review` 退回重做时同样累计数；连续第 `2` 轮触发负责人仲裁（换将 / 砍掉过度设计 / 放行 / 交人拍板）。

4. **双层验收汇报（复用 `handbook`，不重造数据库表）**
   - 所有验证与阶段汇报显式拆成 **`内部自检`（单测 / Lint / Mock）** 与 **`真实验收面`（用户最终使用的真实环境）** 两栏，并强制声明 **“本次证明了什么 / 未证明什么”**；项目级真实验收边界记录在群公告 `handbook` 与 `<TEAM_HOME>/MEMORY.md` 的 `Active Context` 中随讨论实时维护。

5. **长任务上下文保护**
   - 去掉 30 分钟固定强杀，改用基于真实运行时事件进展的 **15 分钟停滞监控 + 3 分钟 `steer` 消费监控**（compaction 期间自动豁免）；在长任务开始前先向 `MEMORY.md` 写入 `Active Context` 锚点防止自动压缩失忆。

6. **跨机与本机统一的工作区及文件共享策略（零模型分支、禁用硬链接）**
   - **持久核心资产（代码、配置、长期文档）→ 由调度者按需启用 Git 同步**：新增 `teamctl workspace enable-git`（仅 Leader 可调）。研发/代码/长期文档项目自动在目标目录原地 `git init` + 初始 commit 并绑定 Hub bare Git Relay；纯一次性资料整理可不开启。开启后模型统一执行 Git 分支流（同机毫秒级本地 bare 仓同步，跨机统一分支流，无模型路径分支）。
   - **临时/二进制/非 Git 产物（APK、截图、抓包、报告）→ 统一走 `teamctl exchange put/get`**：**严禁使用硬链接（hardlink）**（避免跨卷/跨文件系统失败）；同节点在 `exchange get` 底层透明探测本地路径做本地直接读取（`--path-only`）或本地高速文件拷贝（跳过 HTTP 数据流传输），跨节点透明走 HTTP 流式下载。
   - **物理机独占资源（模拟器、专网网卡、本地私有凭据）→ 明确绑定归属节点**：派给同节点角色执行；跨机仅传脱敏样本或构建产物。

7. **废除三档开局问卷，改为「负责人开工完备性自检 + 四维拍板卡」**
   - 移除 `system:handbook-onboarding` 的 `fine` / `standard` / `result` 三档静态套餐选择卡，保留群公告 `handbook` 作为活的项目协作备忘录。
   - 改为 Leader 在开工派单前的 **四维完备性自检与默认补全契约**：
     1. **目标与真实验收标准**（区分内部自检与真实环境交付边界）；
     2. **运行环境与同步方式**（是否需要执行 `teamctl workspace enable-git`、本机/跨机节点分工、独占硬件/环境红线）；
     3. **分工与破局边界**（开发/测试/负责人分工，含 Tech Lead 三种出手破局授权及“谁写的不自证通过”红线）；
     4. **沟通与止损节奏**（过程留工作间、重要假设或连续 2 轮卡点发短通告、仅不可逆/重大路线分歧停下请人拍板）。
   - 若人类先前提的需求存在关键缺口，Leader 先发有针对性的短追问；对未明说的通用偏好，Leader 主动用合理方案补全。最终发出的开工拍板交互卡（`decision ask`）**必须完整呈现上述 4 项**，经人类确认后写入 `handbook` 并开跑。

---

## 3. 六条核心实施轨道（Engineering Tracks）

### 轨道 1：运行时止血（30m 取消、会话即时落库、TurnID 修复、停滞恢复与 PGID 清理）
- **关键文件**：
  - `internal/app/team/store_workflow.go`：新增 `UpdateRunRuntimeBinding`（允许 `starting`/`running` 阶段随时更新 `native_session_id` 与 `native_turn_id`）。
  - `internal/app/team/coordinator.go`、`coordinator_progress.go`（新文件）、`coordinator_lifecycle.go`：
    - 默认 `RunTimeout = 0`（取消 30 分钟无条件强杀）；新增 `StallTimeout = 15m`、`StallPollInterval = 15s`、`SteerConsumeTimeout = 3m`、`SteerDebounceWindow = 3s`。
    - `RecordRunBinding` 在拿到 `threadId`/`turnId` 时即时持久化 `native_session_id` 到任务/成员。
    - `watchRunProgress` 取代 `watchRunTimeout`：超过 `StallTimeout/2` 标记黄灯告警并刷新看板卡；超过 `StallTimeout`（非 compaction 状态）触发 `handleRunStallRecovery`。
    - `DeliveryConsumptionWatch`：发过 `turn/steer` 后超过 `SteerConsumeTimeout` 仍未消费，先重试 1 次，再未消费则判为停滞并终止。
    - 任何非正常结束只要已有 `sessionID` 一律通过 `RecordInterruptedRunSession` 保活。
    - 停滞恢复（`handleRunStallRecovery`）不再把工人自身 inbox 原地 0 秒重排拉起，而是将非 Leader 工人的活跃任务先置为可重开的 `failed` 状态（退出自动抢跑队列，直至 Leader 介入）并仅通知 Leader 决策，消除拍差竞态。
  - `internal/app/daemon/team_runtime.go`：`EventThreadDiscovered`/`EventTurnStarted` 即时上报绑定；`Interrupt` 优先使用 `slot.turnID`，避免下发 `tcmd_...`。
  - `internal/runtime/process_unix.go`：终止主进程后兜底检查并清理同进程组（`PGID == pid`）残留子孙进程。

### 轨道 2：全链路 Content-free `turn/steer`（人工 + Agent 间实时插话）
- **关键文件**：
  - `internal/app/team/carrier_pool.go` & `internal/app/daemon/team_runtime_pool.go`：新增 `TaskAwareSteerController`（按 `(projectID, roleID, taskID)` 精确定位并发槽位）与 `ErrCarrierCompacting`。
  - `internal/app/team/coordinator_steer.go`（新文件）：实现统一 3 秒防抖聚合、Content-free 短提示注入、compaction 期间暂存并在压缩完成后自动 flush、`msg read`/`inbox check` 消费确认，以及“turn 在尚未消费 steer 时提前结束则自动补写 inbox 唤醒”的零丢信兜底。
  - `internal/app/team/tool_api_raft.go`：工作间消息优先走 `ScheduleAgentSteer`，目标空闲或后端不支持 `turn/steer` 时回退 `EnqueueInbox` + `Wake`。

### 轨道 3：任务状态机可逆流转、调度解耦与去伪待办
- **关键文件**：
  - `internal/app/team/models.go`、`store_ops.go`、`store_messages.go`、`inbox_routing.go`：`TaskFailed` 移出 `IsTerminalTaskStatus`（允许原单重开与重新指派），同时 `resolveInboxTaskBinding` 继续保护 `failed` 父任务不吞并跨角色收口唤醒。
  - `internal/app/team/task_concurrency.go`、`tool_api.go`：`defaultRejectionArbitrationThreshold = 2`；`review -> running/pending` 返工真实递增 `reject_count`。
  - `internal/app/team/tool_api_raft.go`：工作间消息**禁止无 `@mention` 广播唤醒被动关注者**；有 `@mention` 仅唤醒被提及成员，无 `@mention` 在 `#group:#N` 仅通知当前 `OwnerRoleID`；保留 owner 的 `TaskID`（修复通用目录抢跑与工作树竞争），协查者以附带澄清前缀的方式单独唤醒。
  - `internal/app/team/tool_api.go`：移除 `artifact publish --notify` 自动写入 `DecisionKind: "artifact_review"` 的 `HumanDecision` 逻辑（保留只读群通知，不制造虚假人类待办）。

### 轨道 4：Leader 按需 `enable-git` 与同机零硬链接 `exchange get`
- **关键文件**：
  - `internal/app/team/workspace_git_enable.go`（新文件）、`ctl_workspace.go`（新文件）、`ctl.go`、`tool_api.go`、`internal/app/daemon/team_workspace_git.go`（新文件）、`team_workspace_remote.go`、`admin_nodes.go`：新增 `teamctl workspace enable-git [--path <dir>]`（仅 Leader 可调用），按需原地 `git init` + 初始提交 + 创建/绑定 Hub bare Git Relay（生产 Go 代码统一经由 `internal/execlaunch` 调用 `git`）。
  - `internal/app/exchange/local_cas.go`、`internal/app/daemon/team_runtime_remote.go`、`internal/app/team/tool_api_exchange.go`、`ctl_exchange.go`：新增 `GET /api/team/v1/exchange/resolve/{id}`；同节点调用 `exchange get` 时透明走本地拷贝（`local_copy`）或 `--path-only` 只读本地直出（`local_direct`），**严禁硬链接**；跨节点自动回退 HTTP 流（`http_stream`）。

### 轨道 5：开局体验、Tech Lead 规范与 Raft 提示词吸收
- **关键文件**：
  - `internal/app/team/handbook.go`：取消空手册初始化时向人类抛 `fine/standard/result` 三档问卷的 `system:handbook-onboarding` 入队（保留已有非空群公告加载与预设查询 API 兼容）。
  - `internal/app/team/standing_prompt.go`、`prompt.go`、`archetypes.go`、`recipes.go`：
    - 落地「四维开工完备性自检 + 默认补全 + 开工拍板卡」与 `enable-git` 指引；
    - 落地 Tech Lead 3 种可出手破局边界 + “谁写的不自证通过”红线 + 2 轮仲裁；
    - 吸收第 4 节 Raft 核心原则（正念推荐、Live Constraints、人话与禁日志墙、双层验收与证明边界、Compaction `Active Context`、子代理 `Stay Reachable`、修正 `group-chat-debug` 误译）。

### 轨道 6：飞书主群「实时作战看板卡」只读升级
- **关键文件**：
  - `internal/app/team/feishu_status_card.go`、`feishu_status_card_activity.go`（新文件）、`task_concurrency.go`、`internal/app/daemon/team_runtime.go`、`internal/app/daemon/team_runtime_activity.go`（新文件）：
    - 捕获运行期文件/命令事件与 compaction 事件，记录最近 3 条（展示最近 2 条）紧凑人类可读动作；
    - 看板卡展示活跃成员最近 2 条动作、`📩 新指令待读`（未消费 `steer`）、`🗜️ 上下文压缩中` 与 `🟡 静默 Xm，监控中` 停滞黄灯（只读升级，**不新增交互按钮、不拼 Web 日志链接**）。

---

## 4. Raft 全套原则与常驻提示词深度对标审计

本节对照 Raft 核心理念与我们飞书多机器人架构下的取舍：

### 4.1 吸收、修正与刻意不照搬总表

| 原则 / 提示词条目 | 我方现状诊断 | 飞书模式舒适度与最终处置决策 |
|---|---|---|
| **1. 提示词元原则：主动推荐替代“严禁”堆砌** | 规则过多互相绑手（如绝对禁止负责人改代码） | **舒适 · 吸收**：改用职责边界 + 允许例外场景 + 唯一红线 |
| **2. Content-free Notice + `group-chat-debug` 原意** | 原 `recipes.go` 误译为“409 写入草稿排障” | **极舒适 · 必吸收**：配合 `turn/steer` 还原“完成当前原子步后读未读并分流”原意 |
| **3. Live Constraints（活约束四要素）** | 缺现查与变更扩散约束，旧前提易被当永久偷懒借口 | **极舒适 · 必吸收**：写入常驻提示词与 `Active Context` |
| **4. 人话沟通 + Anti-Chatbot Voice + 禁日志墙** | 群内常见内部 ID、`exchange://` 与客套长文 | **极舒适 · 必吸收**：主群仅给结论、真实风险/未验项与下一步 |
| **5. Acceptance Surface + 两层汇报** | 缺少 `内部自检` vs `真实验收面` 分栏 | **极舒适 · 必吸收**：强制声明证明了什么与未证明什么 |
| **6. Compaction Safety（长任务前先写 `Active Context`）** | 只有 `MEMORY.md` 行数上限 | **舒适 · 吸收**：长任务前写 `Active Context` 防长跑失忆 |
| **7. Stay Reachable + Structural Enforcement** | 高频失效规则靠背提示词 | **极舒适 · 必吸收**：会话持久化、可逆 Task、2 轮仲裁、`steer` 全部代码门禁化 |
| **8. 频道全员被动唤醒 / 完全平权无主协调** | 飞书端多群并发易引发惊群抢答 | **刻意不照搬**：坚持 `@mention`/Owner 精准唤醒与单一 Tech Lead 主界面 |

---

## 5. 默认工程参数与明确边界（Non-Goals）

为保持实现简洁可控、贴合真实工作流，本轮采用以下直接内置的工程默认值，不再引入额外配置面板或重度基建：

1. **停滞判定默认阈值**：`StallTimeout = 15 分钟`无进展事件（半程 `7.5 分钟` 在看板卡亮停滞黄灯）；`SteerConsumeTimeout = 3 分钟`；`SteerDebounceWindow = 3 秒`；单任务返工仲裁阈值 `2` 轮。
2. **本轮明确不做（Non-Goals）**：
   - 不新建 Web 实时任务日志页面，也不在飞书卡片拼接本地 Web 日志链接；
   - 不新建 `acceptance_items` 数据库表或 `teamctl acceptance` 命令族（复用群公告 `handbook` + `MEMORY.md` + 双层验收汇报）；
   - 不在飞书看板卡或通知卡上新增交互按钮（看板卡保持既有按钮做只读观测升级）；
   - `exchange get` 禁止使用硬链接（避免跨卷失效），同节点走本地直接读路径或本地拷贝；
   - 不针对单一业务场景硬编码宿主特权命令行沙箱锁（仅做通用 PGID 进程组兜底清理）。
