# 单聊与 Raft 风格群团队：极简重构设计与实施路线

> Type: `inprogress`
> Updated: `2026-11-25`
> Summary: 以干净单聊基线为基础，确立单聊直连、群团队单库十表、一致性分级与强制终态收敛的架构边界，并给出四阶段实施路线。

## 1. 为什么从干净基线重新开始

此前在另一条演进路径上采用的多库事件溯源方案（5 个独立 SQLite 数据库、203 张表、约 10 万行外围胶水与跨库证明链）已经暴露出根本性的架构失衡：

1. **错误的一致性模型强加给高容错聊天 UI**：把临时进度卡（“工作中”）、表情 reaction 与用户答复全部纳入严格因果持久化链；Feishu 正常的频率限制（`code=230429`）或本地未发送错误被统一记为永久 `unknown` 且禁止重试，直接锁死同轮后续进度更新、同卡更新与回复排队。
2. **最差组合的混合状态机**：用全局单锁 + 整份 checkpoint JSON 外壳包装原本可变的内存 `orchestrator.Service`，提交失败即全局置位 `poisoned` 永久砖化单聊服务，而 `/healthz` 仍返回 `200 OK`。
3. **跨库证明膨胀与生命周期不收敛**：状态拆散在 4~5 个 SQLite 库和进程外文件之间，既无跨库原子性又不得不持续叠加 proof/fence/intent/receipt 表；部分异步操作（如未结束停止核对、历史 `prepared` 命令、入站重试）缺少强制终态与超时出口，退化为每秒轮询扫描和越来越复杂的 JSON-in-SQL 过滤补丁。

相比之下，基线提交 `edffb35f`（代码树与 `master` 提交 `36b1e1e6` 完全一致）上的 `internal/core/orchestrator`、`internal/adapter/feishu`、`internal/app/daemon` 与 `statestore` 保持了完整、跟手、低延迟的单聊体验；而 `codex/feishu-interaction-repair` 中真正有长期价值的成果——Codex 0.171 协议对齐、独立临时 review、完整权限对象、非阻塞提问、OAuth `loginId` 关联、`codexmanaged` 固定版本解析、飞书清单与权限完善——几乎全部集中在协议适配层与核心层，完全可以独立抽离移植。

因此本分支从 `36b1e1e6`（`edffb35f` 代码基线）出发，彻底抛弃多库过度防御外壳，移植高价值纯能力修复，并用极简务实的架构重新实现 Raft 风格群协作。

## 2. 不可违背的架构红线

1. **单聊零退化原则（`p2p` 直连轻量路径）**
   - 单聊入口继续沿用 `Feishu Gateway -> HandleGatewayAction -> orchestrator.Service -> app_ui` + `statestore` 的低延迟链路。
   - 单聊**不引入**持久化因果账本、`private-chat.db` 式事件溯源壳、进度卡严格前置依赖链或 `ErrProcessorPoisoned` 全局锁死机制。
   - 单聊只保留用户明确需要的能力：原卡同步替换、Slash Command、reaction、图文排队、点赞/鼓掌追加、停止、连续对话、重启接续与多后端（Codex / Claude / OpenCode）。
   - 已明确取消的功能（Cron、VS Code 人工接管、`/bendtomywill`、旧群聊按需接续）彻底移除，不再保留入口或隐藏开关。
2. **群团队单库预算红线（`team.db`，严格 ≤ 10 张表）**
   - 所有群团队持久化状态必须收敛进**单个 SQLite 数据库**（`team.db`，开启 `WAL`、`busy_timeout=5000`、`foreign_keys=ON`），严禁拆分多个业务库或制造跨库分布式证明/fence/receipt 表。
   - **禁止**再次以任何方式把单聊塞进团队任务、Attempt 或 ProcessingReport 状态机。
3. **一致性分级（严格区分强保底与尽力而为）**
   - **强保底（持久化 + 有界重试）**：平台入站去重（防重启重放）、团队任务/收件箱/工作记录、Artifact 元数据与版本、共享记忆/偏好、面向人的关键出站消息与审批卡（指数退避 + 明确重试上限；耗尽后转终态 `failed` 并输出可诊断原因）。
   - **尽力而为 / 内存合并（绝不建持久因果链）**：执行中的进度卡刷新（“工作中”）、THINKING reaction、状态摘要刷写——遇 `230429` 频控或瞬时错误直接退避或被下一帧最新快照覆盖，**绝不写入永久 `unknown` 阻塞后续正常消息**。
4. **异步操作强制终态收敛**
   - 团队引擎中的所有异步作业（入站投递、成员运行、载体停止、出站发送、文档写入）必须且只能收敛到明确终态（`done` / `failed` / `canceled`），均配备超时上限与取消路径。
   - **严禁设计会阻塞整个用户或整个 Bot 后续消息的永久 `unknown` 人工核对门禁**；对外部写可能已部分成功但最终超时的场景，允许如实标记 `failed`（附带“结果可能已部分生效，请核对后决定是否重发”）并立即释放通道。
5. **共享底层进程，严格隔离业务归属**
   - 单聊与群团队共享 `internal/app/wrapper`、`internal/adapter/relayws` 与 `internal/adapter/{codex,claude,acp}`，在注册 carrier 时仅附带轻量的内存/单表 `OwnerKind`（`private` vs `team`）与 `OwnerID` 标记。
   - `p2p` 与 `group` 在 `HandleGatewayAction` 入口处做一级路由分流，互不干扰。

## 3. 单聊与群聊的一级分流边界

```text
Feishu MultiGateway
   │
   ▼  (携带 chat_type / gateway_id / app_id / sender)
HandleGatewayAction
   ├── chat_type == "p2p"   ──▶ 单聊直连链路 (orchestrator.Service + app_ui + statestore)
   └── chat_type == "group" ──▶ 团队协作成引擎 (internal/app/team + team.db)
```

- 私人菜单、单聊 `/new` `/use` `/model` `/stop` 等交互全部留在 `p2p` 分支，响应延迟直接受飞书交互回执窗口约束（纯本地卡片替换不经过任何外部重查询）。
- 群聊消息、群卡片点击、群成员变动、群 reaction/撤回全部进入 `GroupActionHandler`，严禁回退或泄漏到单聊 `orchestrator.Service`（反之亦然）。
- 多 Bot 群场景下，同一消息可能被同群多个 Bot 投递：入站层以 `(chat_id, platform_message_id)` 或特定接收角色精确去重与归属判定，Bot 自身发出的消息与内部回显直接标记忽略，避免死循环互相 @ 触发。

## 4. `team.db` 10 表核心模型

整个团队协作引擎只维护以下 10 张 SQLite 表（全部位于单一 `team.db`）：

| # | 表名 | 职责 | 关键字段与状态枚举 |
| --- | --- | --- | --- |
| 1 | `roles` | 可复用 AI 同事定义 | `id PK`, `name`, `is_leader`, `responsibilities`, `backend`, `model_profile`, `gateway_id`, `bot_app_id`, `bot_open_id`, `created_at`, `updated_at` |
| 2 | `projects` | 长期项目范围与主群绑定 | `id PK`, `name`, `chat_id UNIQUE`, `leader_role_id`, `workspace_root`, `repo_origin`, `participation_mode`, `doc_home_token`, `wiki_space_id`, `status` (`active\|paused\|archived`), `created_at`, `updated_at` |
| 3 | `project_members` | 项目内生效成员与独立工作位置 | `project_id`, `role_id`, `PK(project_id, role_id)`, `worktree_path`, `native_session_id`, `status` (`active\|paused\|removed`), `joined_at` |
| 4 | `tasks` | 需要持续跟踪的工作项 | `id PK`, `project_id`, `parent_task_id`, `title`, `description`, `owner_role_id`, `thread_root_msg_id`, `spec_version`, `status` (`pending\|running\|waiting_human\|review\|done\|canceled\|failed`), `result_summary`, `created_at`, `updated_at` |
| 5 | `inbox_messages` | 入站去重 + 同事/任务收件箱 | `id PK`, `dedup_key UNIQUE`, `project_id`, `task_id`, `target_role_id`, `from_actor`, `source_msg_id`, `content`, `attachments_json`, `status` (`pending\|claimed\|done\|canceled`), `created_at`, `claimed_at` |
| 6 | `agent_runs` | 载体进程与执行轮次追踪 | `id PK`, `project_id`, `role_id`, `task_id`, `carrier_instance_id`, `native_session_id`, `native_turn_id`, `worktree_path`, `status` (`starting\|running\|stopping\|done\|failed\|canceled`), `exit_reason`, `started_at`, `ended_at` |
| 7 | `artifacts` | 面向人的显式交付物与版本 | `id PK`, `project_id`, `task_id`, `author_role_id`, `kind` (`report\|doc\|file\|patch`), `title`, `version`, `external_url`, `doc_token`, `local_path`, `summary`, `created_at` |
| 8 | `memories` | 可追溯、可纠正的长期记忆与约定 | `id PK`, `scope` (`project\|role\|global`), `scope_id`, `key`, `content`, `source_msg_id`, `status` (`active\|superseded\|revoked`), `version`, `updated_at` |
| 9 | `human_decisions` | 显式请求人类判断的阻塞事项 | `id PK`, `project_id`, `task_id`, `requested_by_role_id`, `question`, `options_json`, `card_msg_id`, `status` (`pending\|decided\|canceled\|expired`), `decision`, `decided_by`, `decided_at` |
| 10 | `outbox` | 有界重试的关键飞书消息发布队列 | `id PK`, `gateway_id`, `chat_id`, `reply_to_msg_id`, `thread_id`, `msg_kind` (`text\|card\|update_card\|file`), `payload_json`, `external_msg_id`, `status` (`pending\|sending\|sent\|failed\|canceled`), `attempts`, `next_retry_at`, `last_error`, `created_at`, `updated_at` |

### 关键设计约束

- **工作过程变更处理**：当人类更新任务要求时，原子递增 `tasks.spec_version`，把未处理的 `inbox_messages` 更新或转交，若旧 `agent_runs` 仍在运行，下发停止命令并置 `stopping`（设硬超时，超时强杀），新轮次启动前读取最新 `spec_version` 与 `memories`。
- **话题 vs 主群信息分层**：任务细节和专家互相讨论发往对应 `tasks.thread_root_msg_id` 话题；主群仅发负责人承接回执、关键阻塞决策（`human_decisions`）、阶段交付摘要（`artifacts`）与项目状态变更。
- **出站退避与收敛**：`outbox` 遇到飞书瞬时错误或 `230429` 按指数退避重试（例如 1s → 2s → 4s → 8s → 16s，最多 5 次）；若超过上限仍失败，标记 `status = 'failed'` 并记录 `last_error`，绝不阻塞同一群其他消息或任何单聊消息。

## 5. Agent 显式交付工具面（借鉴 Raft.Build）

团队模式下的 AI 同事通过独立轻量工具接口（随环境注入的一次性本地 bearer token 鉴权 + CLI `teamctl`，直接访问 daemon HTTP Tool API）进行显式协作；底层 Codex/Claude/OpenCode 的普通 stdout 文本仅作执行轨迹，**不自动转发为群消息**，必须调用工具才算对外交付：

| 工具子命令 | 对应核心动作 | 权限与边界约束 |
| --- | --- | --- |
| `teamctl msg send` | 向群主消息流、指定任务话题或某位同事发送消息 | 只有被授予群发布身份的正式项目成员可向群/话题发文；临时执行助手只能向父角色汇报 |
| `teamctl delegate` | 负责人拆解并委派任务给某位成员（写入 `tasks` + `inbox_messages` 并唤醒调度） | 验证目标成员已加入当前项目且状态不为 `paused/removed` |
| `teamctl task update` | 领取、推进、阻塞、完成或关闭任务 | 状态转换受单库事务保护 |
| `teamctl artifact publish` | 发布明确交付物（文档/报告/文件/摘要）到项目首页、飞书云文档或群消息 | 同一 `title/doc_token` 原位迭代递增 `version`，保留变更摘要 |
| `teamctl decision ask` | 遇到需要人类拍板的选项时，发送可交互决策卡并挂起对应任务 | 与 `human_decisions` 绑定，卡片点击后原子更新决定并恢复任务 |
| `teamctl memory put/get/revoke` | 按 `project`/`role`/`global` 读取、沉淀或纠正长期约定 | 携带 `source_msg_id` 来源，避免跨项目或私聊污染 |

## 6. 四阶段实施路线

| 里程碑 | 目标范围 | 关键交付与验收标准 |
| --- | --- | --- |
| **M1（基线确立与纯能力移植）** | 建分支、落盘本文档、裁剪废弃功能、建立 `p2p/group` 一级分流、移植 `codex/feishu-interaction-repair` 纯能力修复 | Cron / VS Code 接管 / `/bendtomywill` / 旧群按需接续彻底移除；Codex 0.171（权限对象、独立 review、非阻塞问题、OAuth `loginId`、`thread/read` 报错传播）、`codexmanaged` 固定版本解析、飞书清单与配置修复移植完成；`go test ./...`、race、Windows 构建与 `pre-commit.sh` 全绿 |
| **M2（团队核心引擎）** | 实现 `internal/app/team`：10 表 `team.db`、Coordinator/Dispatcher/Outbox、Git worktree 与成员工作区、`teamctl` 工具接口、共享 `wrapper/relayws` 注册隔离 | 完整的纯 Go 单元测试与集成测试，证明单库事务、崩溃重启恢复、有限退避收敛、工作变更打断旧 run 不误发旧结果、且对单聊零影响 |
| **M3（飞书多 Bot 群协作闭环）** | 接入 `GroupActionHandler`：群入站去重与回显隔离、自然语言建群/选仓、负责人分工与专家并行、话题与主群分层、云文档/Wiki 薄封装交付、暂停/急停/恢复 | 受控多 Bot 飞书网关完整跑通 US 级关键用户旅程（建项目 → 需求拆解 → 并行协作 → 改需求 → 决策卡 → 交付 → 暂停恢复），`230429` 限流注入下不卡死 |
| **M4（Web 管理端与切流上线）** | Web 端补齐 AI 同事/角色与团队配置界面、单聊旧体验完整回归、安全停旧服务与升级切流 | Web 单测与构建通过、单聊全流程验证通过、线上单一服务平滑切换并观察稳定 |
