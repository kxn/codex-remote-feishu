# 飞书手机端 AI 团队可见性与默认协作升级设计

> Type: `inprogress`
> Updated: `2026-12-05`
> Summary: 面向手机端飞书群场景，补齐接单即亮 reaction、群置顶实时状态总控卡（含权限/仅群主降级一次性引导与 `/pin-status` 重钉）、决策卡自包含对比/内置补充意见表单/群底纯文本自动闭环/同轮防重发硬拦与 @人强提醒、主云文档自动挂群 Tab、多模型专长与同角色并发池（Task 级目录/Git 分支/会话隔离与连续打回 3 轮负责人仲裁），以及基于飞书新版群公告的项目共享手册（建群三档预设引导、全员常驻注入与轻量同步提示）。

## 1. 背景与目标场景

本设计面向**手机端飞书遥控 AI 团队**的使用场景：

- 人类管理者多数时间在外面用手机看飞书，注意力宝贵，不方便打开 Web 管理页围观细节；
- Web 后台只承担一次性配置，团队的**实时态、防跑偏确认、决策拍板与最终交付**全部长在飞书群自身界面里；
- 核心解决 4 个体验短板：
  1. 发完需求后长达数十秒毫无表情/反馈（仅在最后调用 `msg send` 时短暂贴 `OneSecond`）；
  2. `teamctl decision ask` 与 `teamctl msg send` 时序倒挂或重复，“卡先出、说明文字后出”；
  3. 群内看不到“谁正在干活 / 在干什么 / 耗时多久”，过程讨论全收在任务话题里像黑盒；
  4. 协调者默认没有自带软件研发分工 SOP（开局防跑偏短计划 → 派开发实现 → 转独立验收 → 汇总交付）。

### 不可违背红线

1. **单聊零侵入**：`chat_type == "p2p"` 继续独占 `orchestrator.Service` + `statestore`，本设计全部局限在 `internal/app/team`、群面 `feishu` adapter 与群状态卡独立回调路径；
2. **单库 `team.db` ≤ 12 张表**：不新增 SQLite 表，只对 `projects` 和 `human_decisions` 做幂等补列；
3. **飞书 API 统一走 `FeishuCallBroker`**：`top_notice` 与 `chat_tabs` 接口均通过 `DoSDK` 接入限流、重试与权限诊断；
4. **新增权限零阻塞降级**：新增可选权限 `im:chat.top_notice:write_only`（及既有群主限权错误 `232014` / `232033`）全部做静默降级，不中断任何团队工作流。

---

## 2. 手机端飞书群四层界面设计

1. **顶部 Tab 栏 (`chat_tabs`, `tab_type = doc`)**：通过 `teamctl artifact publish --kind doc` 发布的项目主云文档自动挂载或原地更新为群 Tab，手机端原生阅读并保留批注入口；不挂本地 Web `localhost` URL。
2. **群置顶栏 (`top_notice`, `action_type = "1"`)**：每个项目仅维护**唯一一张「项目实时状态卡」**并置顶。
   - **手机端收起态 1 行标题（`header.title`）**：按优先级显示最关键摘要（待你拍板数 > 已暂停 > 在忙成员与耗时 > 团队空闲与已完成数）；
   - **点开卡片正文**：成员实时阶段（思考中/读代码/改文件/跑命令/发消息/子代理执行中/空闲 + 耗时）、最多 5 条活跃任务摘要、待拍板摘要与更新时间；
   - **底部单手按钮**：`[刷新]` 与 `[暂停团队]` / `[恢复团队]`（复用 `card.action.trigger` 长连接同步原地换卡）。
3. **主群消息流**：
   - 人类发言触发启动的 **Run 建立瞬间即贴 `👀 (LOOKS)`**，本轮结束或发回群消息时自动撤除；
   - 预计 >30s 的需求，协调者 10 秒内先回 2–3 行防跑偏计划再派活；
   - 决策卡直接用 `--context` 自包含背景、利弊与推荐项，禁止卡后再发重复文本；
   - 决策卡、交付验收卡、崩溃熔断告警对有 `ou_...` 的人类拼 `<at id="ou_..."></at>` 触发手机 `@我` 强提醒。
4. **任务锚点卡话题 (`#group:#N`)**：开发与测试的过程交接继续留在工作间话题，主群不刷屏。

---

## 3. 飞书卡片六项约束核查清单

对照 [飞书卡片 API 硬约束规范](../general/feishu-card-api-constraints.md) 第 6 节：

1. **体积预算**：状态卡单卡正文限 5 条任务 + 3 条待拍板，角色按活跃成员数精简单行呈现，整卡远低于 30 KB（通常 1–4 KB）。
2. **组件预算**：状态卡仅含 `markdown` 正文与 1 个 `column_set` / `button_group`（2 个按钮），组件总数 < 10（远低于 200 上限）。
3. **table 预算**：不使用飞书 Markdown `table` 组件，全部采用紧凑条目列表。
4. **更新预算**：
   - 状态跃迁（Run 启停、任务变更、决策变更、项目暂停/恢复）走 **1 秒合并窗口** `PATCH`；
   - 运行中工具阶段与耗时更新最小间隔 **8 秒**；
   - 对卡片可见正文（不含时间戳）计算内容哈希，无变化直接跳过请求（远低于 5 QPS 限制）。
5. **交互预算**：卡片 `[刷新]` / `[暂停团队]` / `[恢复团队]` 同步在 `ActionResult.ReplaceCurrentCard` 内 3 秒返回，且设置 `CardUpdateMulti: true`（群共享可见）；**距建卡超过 13 天或遇到消息过期错误时自动重发新卡并重新 `PutTopNotice` 替换置顶**。
6. **降级路径**：
   - 未开通 `im:chat.top_notice:write_only`（`99991672`）或群设置“仅群主可置顶”（`232014`）：降级为群内可原地刷新普通状态卡并记录降级状态，不再刷错重试；
   - 群设置“仅群主可管标签页”（`232033`）或缺少 Tab 权限：跳过建 Tab，交付卡仍保留云文档链接。

---

## 4. 存储模型与契约扩展

- **`team.db` 幂等补列（表数保持 12 张）**：
  - `projects`：`status_card_msg_id`、`status_card_created_at`、`doc_tab_id`、`owner_open_id`
  - `human_decisions`：`context`、`target_user_open_id`
- **Manifest**：[internal/feishuapp/manifest.go](../../internal/feishuapp/manifest.go) 与 [deploy/feishu/app-template.json](../../deploy/feishu/app-template.json) 新增可选权限 `im:chat.top_notice:write_only`（`Required: false`）。
- **卡片回调协议**：在 [internal/core/frontstagecontract/callback_payload.go](../../internal/core/frontstagecontract/callback_payload.go) 与 [feishu-card-ui-state-machine.md](../general/feishu-card-ui-state-machine.md) 登记 `team_status_control`（`ActionTeamStatusControl`）。

---

## 5. 协调者默认研发工作流与防呆

- **Leader / `pa-coordinator` 常驻提示词**（[internal/app/team/standing_prompt.go](../../internal/app/team/standing_prompt.go)）：当同项目存在执行者或独立验收门禁角色时，默认遵循“早回执防跑偏 → 自动分级拆卡派开发 → 带证据交付后转独立测试盲审 → 复核汇总 `@人` 交付”，同时允许人类在群内的偏好指令写入 `MEMORY.md` 覆盖默认。
- **Web 配置防呆**（[TeamSection.tsx](../../web/src/routes/admin/TeamSection.tsx)）：勾选“设为团队负责人”但原型非 `pa-coordinator` 时展示一行切换建议提示。

---

## 6. 实测反馈与 v2 体验收口升级

根据首轮实测反馈，补充 5 项体验收口改造（全部采用“过程留话题、终局单聊风卡片压轴在最底”的协同模式）：

1. **附件/图片真正回复进任务话题**：扩展 [im_file.go](../../internal/adapter/feishu/im_file.go) 与 [im_image.go](../../internal/adapter/feishu/im_image.go) 支持 `ReplyToMessageID` + `ReplyInThread`，[enqueueTeamOutboxAttachments](../../internal/app/team/tool_api_wavec.go) 透传 `ThreadID`，不再把过程截图和归档包丢到主群最外层；
2. **修复任务锚点卡 PATCH `230001` 跨机器人错误**：[enqueueTaskAnchorSync](../../internal/app/team/feishu_workroom.go) 优先按 `external_msg_id` 查原建卡机器人（及 Leader 机器人）执行 `PATCH`，确保主群任务状态卡实时变绿；
3. **总负责人专属「单聊同款总结卡片」与底部锚定排序**：`teamctl msg send --card --title --subtitle --theme [--mention-owner]` 走 CardKit v2 渲染（支持 `final`/`success`/`progress`/`error`）；终局交付同时附 `--image`/`--file` 时，先发最终成品图再压轴发总结卡，确保总结卡片留在聊天最底部；
4. **角色分级 `@人` 与过程噪音护栏**：非 Leader 调用 `--mention-owner` 自动抑制强提醒，非 Leader `artifact publish --notify` 存在任务锚点时留在 `#group:#N` 话题内且不覆写群 Doc Tab；
5. **消除 30 分钟静默断线感与云文档外链缺失**：Leader 派活后即交棒退回事件等待；触发 `run_timeout` 或全部任务完成却漏发终局卡片时自动发回执/收口提醒；[doc_delivery.go](../../internal/app/team/doc_delivery.go) 自动通过 `drive.v1.meta.batch_query`（并兜底 `feishu.cn/docx/<id>`）回填外链。

---

## 7. v3 决策卡契约与防卡死升级

针对群内“选项不合适无法原地补充”“直接群底回复不解卡”“先出卡后补重复文本”和“停下等拍板却只发纯文本”四个高频断点，补充闭环：

1. **决策卡内置「补充意见」输入框与 3500 字上下文**：[BuildDecisionCardOperation](../../internal/app/team/feishu_outbox.go) 将 `--context` 上限提至 `3500` 字，并在按钮区下方嵌入 CardKit v2 `form`（`input[name="comment"]` + `提交补充意见` 按钮），复用 `team_decision` 长连接回调，不新增回调协议字段；
2. **群底纯文本自动闭环 + 多机器人去重**：[feishu_decision_flow.go](../../internal/app/team/feishu_decision_flow.go) 在无显式回复/工作间引用且未 `@` 其他角色时，自动用群底文本解决最新待拍板阻塞决策、原地 `PATCH` 封印旧卡并解锁任务与唤醒请求者，同一条 `MessageID` 在多机器人并发投递下仅处理一次（绝不劫持 `artifact_review` 或工作间回复）；
3. **项目级新决策自动取代旧待拍板**：通过 [SupersedePendingProjectDecisions](../../internal/app/team/store_workflow.go) 将同项目尚未确认的旧项目级决策置为 `已被新的决策卡取代`（`system:superseded`）并 `PATCH` 旧卡为 `⚪ 已被新方案取代`，清除幽灵 `🟡 待你拍板` 计数且不产生伪唤醒；
4. **同轮发卡后硬拦重复文本 + 人类拍板契约**：[GuardTracker](../../internal/app/team/guards.go) 与 [tool_api_raft.go](../../internal/app/team/tool_api_raft.go) 记录同轮 `DecisionAsked`，一旦调过 `decision ask` 再向 `#group` 发 `msg send` 直接返回 HTTP `409 decision_already_posted`；同时在 [standing_prompt.go](../../internal/app/team/standing_prompt.go) 与 Leader 响应中强化「停等拍板必发决策卡、长提案用 `--card`」契约。

---

## 8. 第一期：多模型专长分工、同角色并发池与打回仲裁

为支持按不同模型/审美专长配置飞书角色，并让单个低成本执行角色同时并发承接多个独立小任务，同时不新增 SQLite 表，第一期落地以下 5 项能力：

1. **角色专长与并发上限字段（[models.go](../../internal/app/team/models.go)、[store_migrate.go](../../internal/app/team/store_migrate.go)、[TeamSection.tsx](../../web/src/routes/admin/TeamSection.tsx)）**：
   - `roles` 表幂等补列 `specialties` 与 `max_concurrency`（默认 `1`，上限 `6`）；
   - Web 管理后台与 [admin_team.go](../../internal/app/daemon/admin_team.go) 支持配置并展示专长标签与并发上限；
   - [standing_prompt.go](../../internal/app/team/standing_prompt.go) 花名册移除原 80 字截断限制，完整透传 `Specialties` 与 `并发=active/max`。
2. **并发调度与 Task 级 4 项硬隔离（[store_ops.go](../../internal/app/team/store_ops.go)、[task_concurrency.go](../../internal/app/team/task_concurrency.go)、[team_runtime_pool.go](../../internal/app/daemon/team_runtime_pool.go)）**：
   - `ClaimNextInbox` 按角色活跃 Run 数 `< max_concurrency` 与同一 `task_id`（含无任务群聊 `task_id=''`）互斥放行；
   - `max_concurrency > 1` 且带 `task_id` 的任务启用 Task 级隔离：独立 `tasks.worktree_path` / `tasks.native_session_id`、独立 `tokens/<task_id>.token`（[memory_home.go](../../internal/app/team/memory_home.go)）、独立暖槽位 `warmSlotKey`；多槽位并发期间 `SteerActiveTurn` 拒绝盲投并回退安全入箱按 `task_id` 路由。
3. **Git 仓并发保护带（[worktree.go](../../internal/app/team/worktree.go)、[tool_api.go](../../internal/app/team/tool_api.go)）**：
   - 仅当群绑定了本地 Git 仓库且任务启用并发隔离时，按 `team/<proj>/task-<N>` 分配 `git worktree`；
   - 任务更新为 `review`/`done` 时自动收集相对 `HEAD` 的 `diff --stat`、工作区脏改动与同项目未合并分支的 `merge-tree` 冲突预检摘要，附入交接通知。
4. **视觉基准验收护栏与连续 3 轮打回负责人仲裁（[task_concurrency.go](../../internal/app/team/task_concurrency.go)、[store_messages.go](../../internal/app/team/store_messages.go)）**：
   - `tasks.reject_count` 统计审核退回次数；第 1–2 轮退回照常迭代，第 3 轮打回拦截拉锯并自动升级改派给项目负责人触发 `[连续打回仲裁]`（评估换强模型、补约束重修、微差覆盖放行或发决策卡请人拍板），负责人重新 `task assign` 后清零计数。
5. **新成员入群即时回执与状态卡并发展示（[feishu_ingress.go](../../internal/app/team/feishu_ingress.go)、[feishu_status_card.go](../../internal/app/team/feishu_status_card.go)）**：
   - 向已有群临时拉入新机器人时在主群发轻量加入回执并刷新置顶状态卡；状态卡把多槽位并发成员聚合成 `角色 (busy/max)：#N 阶段(耗时)` 紧凑单行。

---

## 9. 项目共享手册（飞书新版群公告方案 B）与置顶降级引导

为让每个项目群拥有人类可直接查看编辑、所有本地与远端机器人共享遵守的“项目版 `AGENTS.md`”（协作原则 + Git/服务器/命令等公共知识），并改善状态卡置顶权限失败时静默不可见的问题，落地以下能力：

1. **飞书新版群公告载体（[project_announcement.go](../../internal/adapter/feishu/project_announcement.go)、[manifest.go](../../internal/feishuapp/manifest.go)、[app-template.json](../../deploy/feishu/app-template.json)）**：
   - 通过 `FeishuCallBroker`（`DoSDK`）封装 `docx/v1/chats/:chat_id/announcement` 读取与区块整段替换（`ReadChatAnnouncementText` / `ReplaceChatAnnouncement`）；
   - 清单与模板新增可选权限 `im:chat.announcement:read` 与 `im:chat.announcement:write_only`（缺权或“仅群主可改公告”时优雅降级为本地持久化，不阻塞团队运行）。
2. **存储缓存与三档预设引导（[models.go](../../internal/app/team/models.go)、[store_migrate.go](../../internal/app/team/store_migrate.go)、[store_handbook.go](../../internal/app/team/store_handbook.go)、[handbook.go](../../internal/app/team/handbook.go)）**：
   - `projects` 表幂等补列 `handbook_revision`、`handbook_content`、`handbook_hash`、`handbook_synced_at`（表数保持 12 张）；
   - 提供三档开局预设：`fine`（精管互动模式）、`standard`（标准研发闭环）、`result`（只看最终结果）；
   - 新群建群（`handleBotAdded`）发现群公告为空时，由 Leader 主动向人类发出交互引导（或通过决策卡询问），支持选三档预设或边聊边共建，再由 Leader 写入群公告。
3. **工具命令、全员注入与轻量同步提示（[ctl_handbook.go](../../internal/app/team/ctl_handbook.go)、[tool_api_handbook.go](../../internal/app/team/tool_api_handbook.go)、[standing_prompt.go](../../internal/app/team/standing_prompt.go)、[prompt.go](../../internal/app/team/prompt.go)、[ctl_git.go](../../internal/app/team/ctl_git.go)）**：
   - 新增 `teamctl handbook get|presets|set`，仅 Leader 允许写/改项目手册（非 Leader 返回 `403`，支持 `--preset` / `--content` / `-`，写公告失败自动降级本地保存）；
   - [standing_prompt.go](../../internal/app/team/standing_prompt.go) 通过 `## 1.8 本项目共享手册` 向全部角色（含远端节点）注入共享手册内容，明确高于默认工作流偏好，并叠加跨机可达铁律（禁用他机 `localhost`/未标注归属节点路径，按 Git 中继或非 Git `exchange://` 约定流转）；[prompt.go](../../internal/app/team/prompt.go) 与 [ctl_git.go](../../internal/app/team/ctl_git.go) 显式区分 Git 中继与非 Git Seed 模式；
   - `SyncProjectHandbook` 带 5 秒节流冷却与本系统写入哈希去重：人类在飞书界面手动编辑群公告并触发入站同步时，向主群发出不 `@` 人的轻量提示（`清凉提示`），且不因机器人自写重复刷屏。
4. **状态卡置顶降级一次性引导与 `/pin-status` 重钉（[feishu_status_pin.go](../../internal/app/team/feishu_status_pin.go)、[feishu_ingress.go](../../internal/app/team/feishu_ingress.go)、[feishu_status_card.go](../../internal/app/team/feishu_status_card.go)）**：
   - `top_notice` 遇到缺权限（`99991672`）或“仅群主可置顶”（`232014`）降级时，发出一次性明确引导提示（说明原因与开启方式/群设置），不再完全静默；
   - 群内支持 `/pin-status` 指令及状态卡 `[刷新]` 触发重新尝试置顶。
5. **出站卡片 `exchange://` 产物可读预览与零拷贝下载闭环（[exchange_meta.go](../../internal/app/team/exchange_meta.go)、[feishu_card_preview_exchange.go](../../internal/app/team/feishu_card_preview_exchange.go)、[external_artifact_preview.go](../../internal/adapter/feishu/preview/external_artifact_preview.go)、[team_preview_exchange.go](../../internal/app/daemon/team_preview_exchange.go)）**：
   - `exchange_objects` 幂等补列 `display_name`、`source_path` 并由服务端按扩展名/文件头统一确定权威 MIME；`teamctl exchange put` 支持 `--name`/`--mime` 并自动探测；
   - 仅面向人类的飞书出站卡片（总结卡/交付卡/决策卡等）自动将 `exchange://obj_...` 改写为 `[可读文件名](链接)`（同名紧邻前缀如 `report.py：exchange://...` 自动合并为 `[report.py](链接)`，纯文本消息及代码块/命令行内原样保留）：`.md` 自动入飞书 Drive（含 Web 预览兜底）、源码/图片/PDF 进 Web 预览页、压缩包/二进制直出零拷贝流式下载页并按需续期 TTL。
