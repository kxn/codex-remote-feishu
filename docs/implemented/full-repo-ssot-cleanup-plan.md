# 全仓 SSOT 一致性、代码重复、废弃清理与测试提速审计方案

> Type: `implemented`
> Updated: `2026-11-27`
> Summary: 全仓范围（`cmd/`、`internal/`、`web/`）SSOT 一致性修复、跨层与业务去重、废弃代码清理与测试提速六阶段实施记录与实测验收报告。

---

## 1. 审计范围与基线指标

- **分支与起点**：`feat/clean-private-and-teams`，基线提交 `ff1c2cde`（`LOCAL-ONLY`）。
- **审计范围**：全仓库全部代码（涵盖历史遗留实现及近期改动：`cmd/`、`internal/`、`web/src/`）。
- **基线测试耗时（`go test -count=1 ./...`）**：
  - `internal/app/wrapper`：**48.579s**（占全仓 Go 测试超一半耗时；主因是每个单测重复无缓存执行 `<shell> -ilc` 约 1.4s/次，以及 12 次串行 `go run ./testkit/mockcodex/cmd/mockcodex`）
  - `internal/app/daemon`：**12.345s**（25+ 次无缓存 `-ilc` 探测、`bash -lc "sleep 60"`、70+ 次串行 git 子进程与保守轮询间隔）
  - `internal/app/team`：**6.812s**（`TestShortTaskRefSupportedAcrossCommandsAndTools` 单测因漏配 `StopTimeout` 阻塞默认 5s 占 **5.02s**；`coordinator_test.go` 触发默认 500ms/250ms 轮询；0 个 `t.Parallel()`）
  - `internal/adapter/feishu`：**5.115s**（卡片预算 O(N²) `json.Marshal` 循环约 2–3s、约 0.95s 固定 sleep 与未 mock 的 `FeishuCallBroker.sleep`）
  - `internal/app/install`：**2.563s**（`upgrade_probe_http_test.go:109` handler `time.Sleep(2s)` 阻塞 `server.Close()`）
  - `web/src`（Vitest）：`web/src/routes/SetupRoute.test.tsx:602-683` 实等 5 秒未启用 `vi.useFakeTimers()`（单测耗时 5.92s）
- **静态分析基线（`staticcheck ./...`）**：共 **83 条**诊断（含多处未用符号 `U1000`、死赋值 `SA4006` 及 2 处真实控制流 defect `SA4011` / `SA4004`）。

---

## 2. 全仓审计发现总览

### 2.1 SSOT（单一事实来源）与跨层一致性问题

#### High（真实 Bug / 状态机矛盾 / 静默失效）

| 编号 | 问题与根因 | 关键位置 | 统一方案（SSOT 归属） |
| --- | --- | --- | --- |
| **SSOT-H1** | **Antigravity 默认 `AccessMode` 自相矛盾**：`resolvePromptConfig` 对所有支持飞书 override 的后端默认给出 `full_access`，而 `headlessLaunchContract` 未设时默认空值（不带 `--dangerously-skip-permissions`，即 `confirm`），导致首条消息误杀重启并在重连后永久判定不兼容 | `internal/core/orchestrator/service_snapshot_prompt.go:243-246`<br>`internal/core/state/bot_capability_settings.go:123-130`<br>`internal/core/orchestrator/service_antigravity_headless_preflight.go:21-47`<br>`internal/core/orchestrator/service_surface_contract_compatibility.go:66-70` | 在 `internal/core/state` 新增 `DefaultEffectiveAccessModeForBackend(backend)`（`Codex/Claude -> full_access`，`OpenCode/Antigravity -> ""`），各层统一消费 |
| **SSOT-H2** | **5 份 headless 自动恢复失败码表各自为政且分叉**：`opencode_profile_prepare_failed`、`antigravity_binary_not_found` 等未完整收录，导致降级为非终态失败并抑制修复卡、引发静默重试循环 | `internal/app/daemon/app_headless.go:111,123,135,201`<br>`internal/core/orchestrator/service_surface_thread_selection.go:622-776`<br>`internal/core/orchestrator/service_config_drift.go:427-443`<br>`internal/app/daemon/app_surface_resume_failure_state.go:12-72`<br>`internal/app/daemon/app_surface_resume_state.go:868-896` | 收敛为单一声明式失败码描述表，覆盖全部 4 个后端，同时服务 `orchestrator` 与 `daemon` |
| **SSOT-H3** | **AI 团队群聊裸 `/workspace` 被单聊解析器截胡吞掉**：`gateway/inbound_lane.go` 无区分地按单聊解析为 `ActionWorkspaceRoot`，而 `team.GroupIngress.HandleGroupAction` 未处理该 ActionKind 导致静默丢弃（`feishu_ingress.go:457-464` 成死分支） | `internal/adapter/feishu/gateway/inbound_lane.go:481-508`<br>`internal/core/control/feishu_commands.go:478-480`<br>`internal/app/team/feishu_ingress.go:77-104,455-464` | 在 `team.GroupIngress.HandleGroupAction` 接入 `ActionWorkspaceRoot`（及校验群聊 `@bot` / 命令直通边界）并补回归测试 |
| **SSOT-H4** | **Antigravity 管理台保存后未刷新运行时状态 & 漂移修复卡清空 `/mode` 选项**：`PUT /api/admin/antigravity/settings` 未同步刷新 `AntigravityAvailability` 和离线会话目录；漂移修复卡用 `availableProfileOptionsForBackend(Antigravity)==nil` 覆盖并封死 `/mode` 卡片 | `internal/app/daemon/admin_antigravity_settings.go:39-111`<br>`internal/app/daemon/persisted_thread_catalog.go`<br>`internal/core/orchestrator/service_config_drift.go:227-310` | `handleAntigravitySettingsPut` 触发 availability + SQLite 目录热同步；`profileRepairEvents` 面对 `/mode` 时保留有效切换选项 |
| **SSOT-H5** | **能力声明 SSOT 被旁路**：`state.InstanceSupportsModelCatalog` 硬编码仅放行 `BackendCodex`，屏蔽 Antigravity `CommandModelList`；`Codex` legacy 默认声明保留 `ModelCatalog: false` / `PromptPrediction: false`，由当前 `wrapper` 显式声明两者为 `true`；`TurnSteer`、`PromptPrediction` 多处绕过 `EffectiveInstanceCapabilities` | `internal/core/agentproto/backend.go:57-97`<br>`internal/core/state/instance_capabilities.go:26-30`<br>`internal/app/wrapper/backend_runtime.go:277-284`<br>`internal/app/team/stalled_live.go:44-51`<br>`internal/core/orchestrator/service_reply_auto_steer.go:39`<br>`internal/core/orchestrator/service_surface_actions.go:518`<br>`internal/core/orchestrator/service_prompt_suggestion.go:87,309` | 以 `agentproto.DefaultCapabilitiesForBackend` + `state.EffectiveInstanceCapabilities` 为唯一事实来源，保留 legacy Codex 兼容默认值并由现代 `codexBackendRuntime` 显式声明 `ModelCatalog`/`PromptPrediction` |
| **SSOT-H6** | **群聊只读命令白名单遗漏 `/opencodeprofile`**：`orchestrator` 拦截 6 个 DM 专属配置命令，`control` 展示表仅列 5 个，导致群内 `/menu` 暴露 `/opencodeprofile` 后点击报错 | `internal/core/orchestrator/service_bot_capability_settings.go:288-300`<br>`internal/core/control/feishu_command_display_profiles.go:416-425` | 在 `internal/core/control` 导出统一的 DM 专属 Bot Capability 命令注册表供双方消费 |
| **SSOT-H7** | **AI 团队 `ModelProfile` 默认值语义与删配置引用校验不一致**：UI 同时允许 `""` 与 `native_default`/`default`/`op_default`；OpenCode `NormalizeOpenCodeProfileID("default")` 返回 `"default"` 而非 `"op_default"`；Warm Pool 与 Side-Ask 不做归一；删除 Codex/OpenCode/Claude Profile 时均漏检 AI 团队角色引用 | `web/src/routes/admin/TeamSection.tsx:553-565`<br>`internal/app/daemon/team_runtime.go:220-296`<br>`internal/app/daemon/team_runtime_pool.go:100`<br>`internal/app/daemon/team_side_ask.go:159,184`<br>`internal/app/daemon/admin_{codex,opencode,claude}_profiles.go` | 在 `internal/core/state` 提供 `NormalizeBackendProfileID` / `IsDefaultBackendProfileID`；daemon 共享档案引用扫描加入 Team 角色引用 |
| **SSOT-H8** | **Team `IsFatalBootError` 文本匹配与实际报错脱节**：匹配 `"binary not found"` 与仅 Antigravity 错误码，漏掉 `config` 实际的 `"executable not found"` 以及 wrapper/ACP 发出的 `"opencode_binary_not_found"` / `"opencode_invalid_model"` / `"opencode_auth_required"` | `internal/app/team/crash_breaker.go:58-82`<br>`internal/config/{claude,opencode}_binary.go`<br>`internal/adapter/acp/mapping_helpers.go:744,748` | 在 `internal/core/agentproto` 统一定义结构化致命启动错误码与 `IsFatalBootErrorCode` |
| **SSOT-H9** | **`AccessMode` 归一在 4 层重复且提前剥离 `"plan"`**：`NormalizePromptOverrideForBackend` 先调 `NormalizeModelConfigRecord` 把 `"plan"` 清空后再切到 Antigravity 分支，导致 `"plan"` 永远无法保留；`acp.antigravityACPModeForAccess` 漏认标准别名 | `internal/core/state/bot_capability_settings.go:132-145`<br>`internal/adapter/acp/dialect_antigravity.go:494-510`<br>`internal/core/control/feishu_commands_menu_text.go:38-46` | 收敛为 `agentproto.NormalizeAccessMode` + 按后端白名单直判原始值 |

#### Medium & Low（跨层不一致清单）

- **SSOT-M1**：`NormalizeAntigravityPromptInjectionMode`（`internal/config/antigravity.go`）在 `internal/adapter/acp/dialect_antigravity.go:34-41` 重复实现且失败语义不一致。
- **SSOT-M2**：Antigravity 模型/思考强度解析在 `daemon/admin_antigravity_models.go` 重复实现并出现 4 处漂移；思考强度白名单分散在 7 处；`wrapper/app.go:171,176` 与 `app_ingress.go:548` 对 Claude/Antigravity 推理强度归一不完整。
- **SSOT-M3**：团队与单聊不一致——飞书点赞表情 `team/send_intent.go` 用 `"CLAP"` 而单聊为 `"APPLAUSE"`；`team_runtime_pool.go:301` 漏追踪 `"websearch"` 工具导致卡死检测低估；`service_prompt_suggestion.go:15` 检查 `"team-"` 而实际 surface 为 `"team:"`。
- **SSOT-M4**：下一条建议状态机：`service_surface_actions.go:364-366` `stageImage` auto-steer 路径漏调 `s.clearPromptSuggestion(surface, true)`；`daemon/app_ui.go:84,109` 失败兜底未与 `:63` 一致使用 `orchestrator.NonTurnAgentCommand`。
- **SSOT-M5**：`daemon/admin_team.go:439` 白名单硬编码拒绝 `"agy"` 别名；`launcher/role.go:58-64` 漏列 `opencode-acp`/`antigravity-acp`；`SetupRoute.tsx:1375-1384` 就绪文案只认 Claude+Codex 两端；`admin_runtime_requirements.go` 用 `os.Environ()` 而非 `a.headlessRuntime.BaseEnv`。
- **SSOT-M6**：`adapter/acp` 在 Antigravity 方言下仍硬编码返回 `"opencode_request_not_found"`、`"OpenCode"` 标签和 `"opencode-*"` 前缀（`commands.go:148-159`、`mapping_helpers.go`、`observe.go`、`history.go`）。
- **SSOT-M7**：多处硬编码环境常量名未复用 `config.*Env`；`EnsureLoopbackNoProxy` 仅在 Antigravity 子进程生效，Codex/Claude/OpenCode 恢复代理时缺失回环绕过。
- **SSOT-M8**：`web/src/routes/shared/feishuAutoConfig.ts:180-207` 缺少 manifest 新增的 5 项 feature 中文标签；`TeamSection.tsx` 存在过时的前端 `fallbackArchetypes`。
- **SSOT-L1–L3**：`surfaceWorkspaceDefaultsBackend` 绕过 `s.surfaceBackend`（`BotCapabilitySettings`）；`NormalizeBackend("") == ""` 死分支（`agentproto.ParseBackend`）；`/mode` 用法提示漏列 `antigravity`/`agy`、`team_runtime.go:109` 硬编码 `"/ws/agent"` 而非 `relayurl.AgentPath`。

---

### 2.2 高价值重复实现与未抽离公共抽象

| 编号 | 重复位置 | 已确认漂移 / 价值 | 抽离方案 |
| --- | --- | --- | --- |
| **Dup-H1** | `env` 切片操作（`lookup`/`upsert`/`remove`/`toMap` 共 12+ 份拷贝）、`team/ctl.go:isLoopbackHost`、wrapper 子进程代理注入 | 首匹配 vs 末匹配、大小写敏感 vs `EqualFold`、`isLoopbackHost` 漏 `127/8`、`NO_PROXY` 仅 Antigravity 设置 | 新建 `internal/envutil/envutil.go`；`team/ctl.go` 复用 `netutil.IsLoopbackHost`；wrapper 抽 `baseChildEnv` + `config.RestoreChildProxyEnv` |
| **Dup-H2** | Antigravity ACP `session/new` 模型与思考档位解析（`adapter/acp` vs `daemon/admin_antigravity_models.go`） | 4 处解析漂移（category 别名、嵌套分组展开、`value` 字段、档位归一化） | 在 `internal/adapter/acp/catalog_parse.go` 导出 `AntigravityBaseACPArgs` & `ParseAntigravitySessionCatalog` 双方共用 |
| **Dup-H3** | Orchestrator headless prompt-dispatch preflight & restart（Claude / OpenCode / Antigravity 三份） | `HeadlessLaunchRecord` 字段拷贝及 contract 归一不一致 | 收敛到 `internal/core/orchestrator/service_headless_preflight.go` |
| **Dup-H4** | `/codexprofile`、`/claudeprofile`、`/opencodeprofile` 命令处理与选项构造 + catalog 物化 | 3 处逻辑分支漂移（未变更是否 apply、空 workspace 清理、inline card 保留） | 扩展 `service_profile_catalog_common.go` 为泛型表驱动 |
| **Dup-H5** | 只读 SQLite 会话目录底层（`codexstate` / `opencodestate` / `antigravitystate` 三份） | `busy_timeout`、重试退避、POSIX 路径校验、纳秒时间戳均存在漂移 | 新建 `internal/sqlitecatalog/readonly.go` 统一提供只读打开、重试、路径/时间辅助 |
| **Dup-H6** | 版本化 Profile 校验、Daemon 引用扫描/ETag/错误映射、Web Admin 卡片（Codex vs OpenCode/Claude） | **Web 线上 Bug**：`CodexProfileSection.tsx:811` `referenceKindLabel` 匹配旧枚举导致全显示 `"使用中"`；OpenCode 缺 409 状态码与 Team/resume 引用扫描 | `config/profile_common.go`、`daemon/admin_profiles_common.go`、`web/.../ProfileEditorShared.ts` 三层统一 |
| **Dup-H7** | `/access` 命令处理（`service_opencode_access.go` vs `service_antigravity_access.go`） | 约 70 行重启/挂载/提示状态机完全重复 | 合并到 `service_runtime_access.go` |
| **Dup-M1** | Team Tool API 4 个 handler 的草稿兑现 & freshness check-hold 逻辑 | `handleTaskClaim` `Unmarshal` 失败路径与报错文案漂移 | 在 `internal/app/team/freshness.go` 抽 `resolveDraftRequest` / `enforceWriteHold` |
| **Dup-M2** | `UnclaimTask` vs `UnassignTask` store 与 HTTP handler | 状态复位与工作室审计消息不一致 | 在 `store_messages.go` 合为 `releaseTaskOwner` |
| **Dup-M3** | Team SQLite 30+ 处 `WithTx` 单行/列表 scan 样板代码 | 净减少约 260–340 行 | 在 `internal/app/team/store.go` 抽泛型 `queryOne` / `queryList` |
| **Dup-M4** | 后端二进制路径解析（`config` / `wrapper` / `daemon/admin_runtime_requirements.go`） | `claude_binary.go` 与 `opencode_binary.go` 辅助函数逐字节相同 | `config/binary_resolve.go` + `wrapper` `resolveACPBinary` + `daemon` `checkBackendBinaryRequirement` |
| **Dup-M5** | Wrapper 子进程 spawn & bootstrap（Codex / Claude / ACP 三份） | 进程退出/等待修复需同步改 3 处 | `app_child_session.go` 抽 `spawnBootstrappedChildSession` |
| **Dup-M6** | Daemon headless base env、Warm Slot 回收（5 处）、Claude/OpenCode 可用性探测传 `nil` Bug | `probeClaudeNativeAvailability(nil)` 与 `probeOpenCodeNativeAvailability(nil)` 漏传 `BaseEnv` | `headless_env.go`、`retireSlotLocked`、传 `a.headlessRuntime.BaseEnv` |
| **Dup-M7** | Feishu 13 处 `DoSDK` nil/`Success()` 错误包装 & Team Outbox 卡片渲染 payload | `project_members.go` 丢弃 `resp` 元信息 | `callbroker_sdk_helpers.go` (`DoSDKChecked`) + `outboxCardPayload` |
| **Dup-L1** | 跨包工具函数重复：`FirstNonEmpty`（7+ 处）、`BuildTodoPlanSnapshot`（ACP vs Claude 漂移）、`install` 目标/停服轮询、`persisted_thread_catalog.go` 3 重 switch、`service_config_drift.go`、`noticeFromAutoConfigView` | ~230–280 行可清理，修复 Todo snapshot 语义漂移 | 统一归并到 `xutil` / `agentproto` / 原包共享 helper |

---

### 2.3 废弃、半死与错误控制流代码清单

1. **大块孤立/废弃文件与子系统**：
   - `internal/adapter/feishu/bitable_api.go`（710 行，0 调用方）+ `CallClassBitable`（`callbroker.go:35`）+ 测试过期 `cron_bitable` fixture。
   - `internal/app/desktopsession/runtime.go`、`client.go`、`runtime_test.go`（335 行，0 调用方；注意保留 `state.go` 与 daemon desktop-session 接口以维持外部兼容性）。
   - M1 退役的 VS Code 接管遗留代码：`internal/adapter/editor/{settings.go,settings_decode.go}`、已废方法（保留 `bundle_entrypoints.go`、`DetectManagedShim`、`ManagedShimRealBinaryPath` 与 `vscodeshim` 运行时兼容）；`App.detectPlatformDefaults`；`onboardingWorkflowResponse.VSCode`；半死字段 `WrapperConfig.IntegrationMode` / `WrapperIntegrationModeEnv`；`seedVSCodeResumeInstance`；前端死类型 `VSCodeSettingsStatus` / `VSCodeDetectResponse` 等。
   - 废弃飞书测试卡与孤立接口：`internal/adapter/feishu/app_test_cards.go`（92 行）、`project_wiki_space_get.go`（41 行）。
2. **控制流缺陷与半死路径**：
   - `internal/app/daemon/app_ui.go:367`：`SA4011` `switch` 内无效 `break`（未能跳出外层 `for _, operation := range operations` 循环）。
   - `internal/app/daemon/app_codex_oauth_probe.go:91`：`SA4004` 循环尾部无条件 `return err` 导致外层 `for` 退化。
   - `internal/core/state/types.go:796` `RequestPromptRecord.LocalKind` 与 `service_request.go:30-32` / `respondLocalRequest` 不可达死路径。
3. **`staticcheck U1000` / `SA4006` 及未引用符号**：
   - `AdminRuntimeOptions` 冗余字段（`admin.go:36-38`，甚至包含按值传递锁的死字段）、`probeAntigravityModelsACP`、5 个 ACP 单方言废包装、unread `serverCapabilities` 字段与 `turnState.MessageIDs`。
   - `internal/app/team` 未使用字段/方法/替代包装（`DisableWarmPool`、`AmendTask`、`UpdateProjectDocHome`、`UpdateTaskThreadRoot`、`RevokeByTask`、`SetDocDeliverer`、`SetReactionClient`、`SetNow`、`IsActiveRunStatus`、`callerContextKey`、`ErrUnauthorized`/`ErrRunSuperseded`、`ProjectArchived`/`DecisionExpired`/`OutboxCanceled`、`BuildReadOnlyForkPromptDispatchPlan`、`ShouldRecycleSession`、`ClaimCoalescedInbox`、`NewDecisionCardSentHook`、`BuildRunPrompt`）。
   - `internal/app/codexmanaged/{pin.go,ensure.go}`（`PinInstalledRelease`、`VerifyExactBinaryWithEnv`、`ResolveVerifiedConfiguredBinary`、`Ensure`）、`internal/codexcatalog/deepseek.go` 废包装、`daemon`/`orchestrator`/`control`/`frontstagecontract`/`state`/`config`/`feishu` `U1000` 与 `SA4006` 死赋值及 `owner_card.go:32` 过期 M1 注释。
4. **前端废弃 UI 库与 CSS**：
   - `web/src/components/ui.tsx` 中 9/11 未使用导出（仅留 `NoticeTone`、`BrandLockup`、`Toast`）；`web/src/styles.css` 中 39 个 0 引用旧 CSS 类；`web/src/lib/types.ts` 与 `feishuAutoConfig.ts` 中少量废类型与旧辅助函数。

---

### 2.4 测试耗时瓶颈与过度防御清理清单

#### Category A：零覆盖损失测试提速（核心瓶颈）

1. **阻断单测无缓存启动交互式登录 Shell（`<shell> -ilc`）+ 预编译 `mockcodex`（预计省 45s+）**：
   - `internal/config/codex_model_provider_env.go` 导出受控测试 hook `SetUserShellEnvLookupForTest`。
   - 新建 `internal/app/wrapper/main_test.go`（隔离 `HOME`/`XDG_*`、禁用真实 shell lookup、默认 stub `claudeSupportsPromptSuggestionsFn`、退出清理构建产物临时目录）；`mockcodex` 像 `mockclaude` 一样 `sync.Once` 预编译一次，消除 12 次 `go run`。
   - `internal/app/daemon/main_test.go` 与 `internal/config/antigravity_test.go` 启用测试 hook 消除 25+ 次无意义真实 `-ilc` 子进程；`app_child_session_claude.go:117` 仅在符合条件时才调用 `resolveClaudeBinary()`。
2. **修复超长 Timer / `Sleep` / O(N²) CPU 热点**：
   - `internal/app/team/r6_hardening_test.go:90`：补传 `StopTimeout: 10ms, PollInterval: 5ms`（**5.02s -> ~0.03s**）。
   - `internal/app/team/coordinator_test.go:215-241`：补传 `PollInterval: 5ms`（消除 500ms/250ms 默认轮询）。
   - `internal/app/team/r1_test.go:331`：修复 `StopTimeout: 20`（20 纳秒笔误）为 `20 * time.Millisecond`。
   - `internal/app/install/upgrade_probe_http_test.go:109`：handler 的 `time.Sleep(2s)` 改为阻塞到 `r.Context().Done()`/`release` 关闭（**2.0s -> ~0.02s**）。
   - `internal/adapter/feishu/{gateway_runtime.go:490,projector_final_split.go:81}`：将卡片预算线性缩减改为二分搜索；`project_test_helpers_test.go` 注入 noop `broker.sleep`；`gateway_inbound_lane_test.go` 与 `gateway_runtime_test.go` 用 fence/channel 替代固定 100–150ms sleep，并修复 `gateway_runtime_test.go` `server.Close()` 与 `close(holdConn)` defer 逆序阻塞问题。
   - `internal/runtime/daemon_process_unix_test.go`：将 `sleep 1` 循环改为 `sleep 30 & wait $!` 实现毫秒级 SIGTERM 退出；收紧 `externalaccess`、`daemon/team_*_test.go`、`wrapper` 过度保守的延时与轮询间隔（保持在 `-race` 下稳定）。
   - `web/src/routes/SetupRoute.test.tsx:602-683`：启用 `vi.useFakeTimers()` + `vi.advanceTimersByTimeAsync(5_000)`（**~5.1s -> ~0.03s**）。

#### Category B：安全精简的冗余与过度防御测试

- 删除 5 个针对已废弃命名或纯字符串计数/空格匹配的源码 grep 脆弱测试：`admin_feishu_setup_facade_structure_test.go`、`app_recovery_pipeline_structure_test.go`、`setup_client_structure_test.go`、`projector_operation_builder_structure_test.go`、`gateway_runtime_structure_test.go`。
- 将 `internal/core/orchestrator/` 下 11 个重复全目录扫描文件私有字段的 `service_*_structure_test.go` 合并/收敛（保留 `service_eventcontract_producer_guard_test.go`）。
- 删除纯重复用例：`r6_hardening_test.go:588-597`（重复 `store_test.go` 12 表检查）、`gateway_test.go:1588-1596`、`gateway/legacy_compat_removal_test.go:80-101`。
- 将 `feishu` 中 5 份拷贝粘贴的 `50ms` 卡片同步等待测试（`gateway_submission_anchor_test.go` + `gateway_test.go:1421,1529`）收敛为 1 份同步等待 harness + 1 组 `control` 表驱动单测；将 `team/feishu_e2e_test.go:603` 90 行重复退避测试收口为 `NewFeishuOutboxSender` `230429` 可重试分类单测。
- 修复 `daemon/team_antigravity_test.go:120-156` 无断言死代码块（补全 send-intent 响应断言）。
- 清理纯常量镜像/空指针零断言测试（`toolservicecontract_test.go:145-149`、`trycloudflare_test.go:20-25`、`claude_test.go:271-276`、`gateway/action_payload_contract_test.go`）。

#### 显式保留白名单（严禁误删）

- `internal/execlaunch/guardrail_test.go`（禁止生产 Go 裸 `exec.Command` 护栏）
- `internal/core/orchestrator/service_eventcontract_producer_guard_test.go`（UI 事件生产边界护栏）
- `internal/app/daemon/app_async_result_structure_test.go`（防锁重入死锁护栏）
- `internal/feishuapp/manifest_test.go`（`deploy/feishu/app-template.json` 与权限声明同步护栏）
- `internal/core/state/bot_capability_settings_test.go`、`internal/core/control/feishu_command_*_test.go`
- `service_prompt_suggestion_test.go` 与 `daemon/app_prompt_suggestion_test.go`（分别覆盖核心状态机与飞书卡片投影）
- `daemon/team_*_test.go`（端到端集成覆盖，仅通过 Category A 提速与补齐断言，不删覆盖面）

---

## 3. 保护边界与工程约束

1. **禁止触碰宿主机服务**：全程不重启、不修改宿主机 `codex-remote.service`；当前分支保持 `LOCAL-ONLY`，不向远端推送。
2. **文件长度门禁**：每份生产 `.go` 文件严格控制在 `<= 1000` 行（`scripts/check/go-file-length.sh`）；尤其是 `service_surface_actions.go`（998 行）等临界文件只减不增。
3. **进程与路径合规**：生产 Go 统一使用 `internal/execlaunch`，不得写入机器本地绝对路径（`scripts/check/no-local-paths.sh`）。
4. **兼容性保留**：保留 `manifest.go` `bitable:app`、保留 `desktopsession/state.go` 及 daemon `/api/admin/desktop-session/*` 接口、保留 `vscodeshim` 对存量用户的平滑兼容、保留 `codexstate` 历史 cron 目录过滤模式。

---

## 4. 六阶段实施路线与交接进度表

> 说明：每完成一个阶段，须立即运行对应验证、通过 `bash scripts/check/pre-commit.sh`、创建独立本地 commit，并同步回填下方状态表（便于任意时刻交接续做）。

| 阶段 | 状态 | 核心交付物与主要修改面 | 验证门槛 | 本地 Commit |
| --- | --- | --- | --- | --- |
| **Phase 0：方案落盘** | `[x]` 已完成 | 本文档 `docs/inprogress/full-repo-ssot-cleanup-plan.md` 与 `docs/README.md` 索引更新 | `bash scripts/check/pre-commit.sh` 通过 | `537843b3` |
| **Phase 1：测试提速与冗余清理** | `[x]` 已完成 | `config.SetUserShellEnvLookupForTest`、`wrapper/main_test.go` + 预编译 `mockcodex`、`daemon/main_test.go`、`team` timer 修复与真实 send-intent 测试、`install` HTTP 超时阻断修复、`feishu` 卡片预算二分与 noop broker、`SetupRoute` fake timers、结构 grep 与重复/无断言测试清理；全仓 `go test -count=1 ./...` 降至 **11.996s**（`wrapper` 48.58s→4.39s、`daemon` 12.35s→5.40s、`team` 6.81s→1.15s、`feishu` 5.12s→3.27s、`install` 2.56s→0.68s、`runtime` 1.44s→0.37s、`externalaccess` 1.29s→0.21s），Web 3.46s | `go test -count=1 ./...`、`go test -race`（core packages）、`cd web && npm test -- --run`、`pre-commit.sh` 通过 | `b67db4bf` |
| **Phase 2：高危 SSOT 与 Bug 修复** | `[x]` 已完成 | Antigravity 默认 `AccessMode` 一致性 & `"plan"` 保留、`handleAntigravitySettingsPut` 热同步 & `/mode` 修复卡选项、`ModelCatalog`/`TurnSteer`/`PromptPrediction` 能力 SSOT、群聊裸 `/workspace` 路由、DM 只读命令注册表（补 `/opencodeprofile`）、Team `ModelProfile` 默认值与 `crash_breaker` 错误码、Claude/OpenCode 探测传 `BaseEnv`、`app_ui.go` SA4011 & `app_codex_oauth_probe.go` SA4004、`CLAP->APPLAUSE`/`websearch`/ACP 方言泄漏/Web 过期引用标签与 4 后端文案 | 相关包 `go test -race -count=1` 全绿；`go test -count=1 ./...` & Web 单测全绿；`pre-commit.sh` 通过 | `afdf3405` |
| **Phase 3：跨层基础抽象抽离** | `[x]` 已完成 | `internal/envutil` + `config.RestoreChildProxyEnv`（全 4 后端回环 `NO_PROXY`）、`netutil.IsLoopbackHost`、`launcher/role.go` ACP 模式与 effort 归一；`adapter/acp/catalog_parse.go` 统一 Antigravity 目录与 prompt injection 归一；`internal/sqlitecatalog` 统一三套只读 SQLite；5 合 1 `SSOT-H2` headless 恢复失败码表（补全 OpenCode/Antigravity/Codex catalog 错误码）；`config/binary_resolve.go` + `daemon/admin_runtime_requirements` 共用 `BaseEnv` 与检查 helper | `go test -race` 覆盖全部受影响包 + `go test -count=1 ./...` 全绿；`pre-commit.sh` 通过 | `09e88df8` |
| **Phase 4：业务层与前端去重** | `[x]` 已完成 | Orchestrator（`service_runtime_access`、`service_headless_preflight`、`service_profile_catalog_common`、`service_config_drift`）；Wrapper（`spawnBootstrappedChildSession` + `resolveACPBinary`）；Daemon（`headless_env`、`catalogForBackend`、`retireSlotLocked`、`admin_profiles_common` 含 3 后端 Team 角色引用扫描与 409 修复）；Team（`resolveDraftRequest`/`enforceWriteHold`、`releaseTaskOwner`、`store.go` 泛型查询、`outboxCardPayload`）；Feishu `checkSDKResp` + `drivePreviewAPIError`、`agentproto.BuildTodoPlanSnapshot`、`install`（`buildInstallTargetEndpoints` + `pollUntilServiceStopped`）、Web（`ProfileEditorShared`、`feishuAutoConfig` 5 项新标签 + `noticeFromAutoConfigView`、移除 `TeamSection` 过时 `fallbackArchetypes`） | 相关包 `-race` + 全仓 `go test -count=1 ./...` & `cd web && npm test -- --run` 全绿；全文件 `<= 1000` 行；`pre-commit.sh` 通过 | `bd843fdd` |
| **Phase 5：安全移除废弃代码** | `[x]` 已完成 | 删除 `bitable_api.go`、`desktopsession/{runtime,client}.go`、退役 VS Code 接管/设置/半死 `IntegrationMode`、`app_test_cards.go`、`project_wiki_space_get.go`、`LocalKind`、`staticcheck U1000/SA4006/SA1012/SA2001`（`team`/`acp`/`daemon`/`install`/`codexmanaged`/`codexcatalog`/`editor`/`orchestrator` 等 83→0 清理）、前端 `ui.tsx` 仅留 `BrandLockup`/`Toast`、废 CSS 类与废 `vscode` 类型/测试 mock | `staticcheck ./...` 零警告；`go test -count=1 ./...` & Web 单测打包全绿；`pre-commit.sh` 通过 | `f19262f6` |
| **Phase 6：文档定稿与全仓终验** | `[x]` 已完成 | 同步 [remote-surface-state-machine.md](../general/remote-surface-state-machine.md)、[antigravity-acp-backend-design.md](./antigravity-acp-backend-design.md) 与 [docs/README.md](../README.md)，本文档迁入 `docs/implemented/` 并记录实测对比；`make web-build` 重建 `adminui/dist`；Windows 交叉编译与全仓 `-race` 终验 | 全仓 `staticcheck`、`go test -count=1 ./...`、核心包 `-race`、Web test/build、Windows build、`pre-commit.sh` 全绿 | 本提交 |

---

## 5. 前后对比与终验指标实测

- **静态分析（`staticcheck ./...`）**：由基线 **83 条**（含 `SA4011`、`SA4004`、`SA4006`、`SA1012`、`SA2001`、`U1000`）清零至 **0 条**（Phase 5 实测通过）。
- **测试耗时前后对比**（基线 `ff1c2cde` vs Phase 5 实测）：
  - `internal/app/wrapper`：**48.579s → 4.599s**
  - `internal/app/daemon`：**12.345s → 5.710s**
  - `internal/app/team`：**6.812s → 1.217s**
  - `internal/adapter/feishu`：**5.115s → 3.860s**
  - `internal/app/install`：**2.563s → 0.708s**
  - `internal/runtime`：**1.44s → 0.363s**
  - `internal/externalaccess`：**1.29s → 0.214s**
  - `web/src`（Vitest）：**5.92s → 3.40s**（13 files / 80 tests 全绿，production bundle CSS 18.23 kB / JS 309.32 kB）
- **六阶段本地 Commit 序列（`feat/clean-private-and-teams`，`LOCAL-ONLY` 未推送）**：
  1. `537843b3` — Phase 0 方案落盘
  2. `b67db4bf` — Phase 1 测试提速与冗余清理
  3. `afdf3405` — Phase 2 高危 SSOT 与 Bug 修复
  4. `09e88df8` — Phase 3 跨层基础抽象抽离
  5. `bd843fdd` — Phase 4 业务层与前端去重
  6. `f19262f6` — Phase 5 废弃代码与前端旧样式清理
  7. 本提交 — Phase 6 文档定稿、`adminui/dist` 重建与全仓终验
