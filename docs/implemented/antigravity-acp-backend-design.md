# Antigravity CLI (`agy acp`) 后端接入设计

> Type: `implemented`
> Updated: `2026-11-27`
> Summary: 已完成 Antigravity CLI (`agy acp`) 在单聊与 AI 团队协作场景下的全量接入，涵盖真机实测协议、只读 SQLite 离线会话目录、双模式系统规则/提示词注入（默认官方 `--add-dir` + 隔离 `AGENTS.md`、可选 `_meta.antigravity.systemPrompt.append`）、团队角色级模型指定、只读 `/review` 及动态权限/模型/推理控制。

---

## 1. 结论与设计原则

将 Antigravity CLI（`agy acp`）作为继 Codex、Claude Code、OpenCode 之后的第四个一等后端（`BackendAntigravity = "antigravity"`，交互别名 `"agy"`）接入 `codex-remote-feishu`，同时完整覆盖 **单聊（Private / Direct Surface）** 与 **AI 团队协作（Team Mode）**。

本方案确立四项核心边界：

1. **协议零 Hack**：运行时通信严格基于 ACP 标准接口与 `agy acp` 官方公开参数（默认使用官方公开 `--add-dir <isolatedRuleDir>` + `AGENTS.md` 规则文件目录；`system_prompt_append` 模式作为全局可选开关按需启用 `_meta.antigravity.systemPrompt.append`），复用并泛化现有 [ACP 适配器](../../internal/adapter/acp/translator.go)，不复制第二套 ACP 协议栈。
2. **单聊仅内置 `default` 登录态**：Antigravity 主要面向 Google OAuth 账号体系（兼容 `GEMINI_API_KEY` / ADC 环境变量），单聊不新增多 profile CRUD、数据库表或 `/agyprofile` 命令，直接复用宿主机已登录的 `agy`（或 `agy acp --login`）凭据；同时通过 `configOptions` 原生支持账号内动态 `/model` 与 `/reasoning` 切换。
3. **AI 团队角色按需单独指定模型**：AI 团队同一群内可能存在统筹、开发、验收等多个职责各异的同事角色，因此复用现有 `team.Role.ModelProfile` 字段允许角色可选指定一个 `agy` 模型（如 `gemini-4-neon`、`claude-opus-5-5-high`），留空或 `"default"` 时跟随宿主机默认。
4. **可控只读离线会话目录**：在不逆向修改私有状态、不为了拉取历史列表而冷启动运行实例的前提下，通过独立包 `internal/antigravitystate` 以 SQLite **严格只读模式（`mode=ro`）** 查询本地 `~/.gemini/antigravity-cli/conversation_summaries.db`，秒级支撑未连接实例时的最近工作区与历史会话展示，并做好 schema 变更优雅降级。

---

## 2. 真机实测协议事实与避坑基线（`agy 1.5.18`）

以下结论均已在宿主机实际安装的 `agy 1.5.18`（已登录 `Google AI Pro` 账号）上通过真实 `agy acp --process-per-session` 进程实测验证：

### 2.1 `initialize` 能力声明与认证

- 服务端标识：`protocolVersion: 1`，`agentInfo: {"name": "Antigravity ACP Server", "version": "1.5.18"}`。
- `agentCapabilities` 关键字段：
  - `loadSession: true`
  - `promptCapabilities`: `{"image": true, "audio": false, "embeddedContext": true}`
  - `mcpCapabilities`: `{"http": true}`
  - `sessionCapabilities`: `{"resume": {}, "close": {}, "load": {}, "list": {}, "additionalDirectories": {}}`（**确认不包含 `fork`**）
  - 官方扩展 `_meta.antigravity`: `{"tier": true, "systemPrompt": {"append": true}}`
- `authMethods`：`oauth-personal`、`oauth-business`、`gemini-api-key`、`agent-platform`。
  - 复用已登录凭据时，无需额外客户端认证 RPC；未登录时返回标准 JSON-RPC error `-32000`（`Authentication required`）。

### 2.2 `session/new`、`session/resume`、`models` 与 `configOptions`

- 返回 `sessionId`（UUID）。
- 返回 `models`：
  - `currentModelId`（例如 `"gemini-4-neon-high"`）
  - `availableModels`（组合 ID 列表，例如 `gemini-4-neon-high`、`gemini-4-neon-xhigh`、`gemini-4-hydrogen-low`、`claude-opus-5-5-high`、`gemini-pro-orchestrator-neon`、`gpt-oss-120b-medium`，与 `agy models` 输出一致）。
- 返回 `modes`：
  - `currentModeId`（默认 `"default"`）
  - `availableModes`：`default` / `accept-edits` / `auto` / `plan`。
- 返回 3 个标准 `configOptions`（每个均携带标准 ACP `category` 字段）：
  1. `id: "model"`, `category: "model"`, `type: "select"`：账号下全部基础模型（实测在 `clientInfo.name = "codex-remote-feishu"` 下 11 个模型全部开放，包含 Gemini 4 系列、Orchestrator、Gemini 3.8 Flash、Claude Opus/Sonnet 5.5、GPT-OSS 120B）。
  2. `id: "thought_level"`, `category: "thought_level"`, `type: "select"`：`low` / `medium` / `high` / `xhigh`（可选值随所选模型动态变化，例如 `gemini-pro-orchestrator-*` 无独立思考档位，Claude 5.5 含 `low`/`medium`/`high`）。
  3. `id: "mode"`, `category: "mode"`, `type: "select"`：`default` / `accept-edits` / `auto` / `plan`。
- 实测 `session/set_config_option` 修改 `model`、`thought_level`、`mode` 均立即返回成功，且在 `session/resume` 时自动保持上次设定。

### 2.3 双模式规则与系统提示词注入（默认 `--add-dir` 规则文件 / 可选 `_meta`）

- **官方规则文件模式（默认：`rule_file`）**：
  - 官方文档明确记录 `agy acp --add-dir <dir>` 与工作区/目录级 `AGENTS.md` 规则加载，且宿主机真机实测验证：`--add-dir <isolatedRuleDir>` 会同时加载工作区 `AGENTS.md` 与隔离规则目录 `AGENTS.md`，保留全部默认读写与命令工具，不改写工作区 Git 目录或 `~/.gemini/`，且修改规则目录 `AGENTS.md` 后在同会话下一轮即时热加载；单文件官方建议上限为 24,000 bytes（24KB）。
- **ACP 系统提示词追加模式（可选开关：`system_prompt_append`）**：
  - 若用户在全局配置或 Web 管理台显式开启 `system_prompt_append`，可在 `session/new` 和 `session/resume` 的 `params` 中传入：
    ```json
    {
      "_meta": {
        "antigravity": {
          "systemPrompt": {
            "append": "..."
          }
        }
      }
    }
    ```
  - 默认 `rule_file` 模式下，客户端 fail-closed，**完全不发送**上述 `_meta.antigravity.systemPrompt.append` 扩展字段。

### 2.4 飞书 Streamable HTTP MCP 实测直通

- 启动 `agy acp` 时**必须携带 `--process-per-session`**（官方明确说明客户端传入 HTTP MCP 依赖按会话隔离 worker）。
- 实测对接本仓库真实 `github.com/modelcontextprotocol/go-sdk v1.4.0` 的 `mcp.NewStreamableHTTPHandler`（`JSONResponse: true`，路径携带 `?caller_instance_id=...` 与 `Authorization: Bearer ...` header，环境变量设置 `NO_PROXY=127.0.0.1,localhost`）：
  1. `agy` 客户端首先探测性 POST `server/discover`；
  2. 随后发起标准 MCP `initialize`（`protocolVersion: "2025-11-25"`）；
  3. 发送 `notifications/initialized` → `tools/list` → `tools/call`，工具调用与返回值完整打通。
- 可零改造直接复用 [tool_mcp.go](../../internal/app/daemon/tool_mcp.go) 与 [tool_service.go](../../internal/app/daemon/tool_service.go)。

### 2.5 Steering、`/compact` 与上下文用量

- **Mid-turn Steering**：在工具执行过程中向同一 `sessionId` 发送第二条 `session/prompt`，模型成功并入当前轮执行并响应追加指令。
- **`/compact`**：通过 `session/prompt` 发送 `"/compact"`，`agy` 正常执行摘要压缩并返回 `stopReason: "end_turn"`。
- **上下文用量**：turn 期间持续推送 `{"sessionUpdate": "usage_update", "used": N, "size": 1048576}`；turn 结束 response 附带完整 `usage`（`inputTokens`、`outputTokens`、`cachedReadTokens`、`cachedWriteTokens`、`thoughtTokens`、`totalTokens`）。

### 2.6 实测发现的 5 个关键线协议差异（必须显式处理）

| # | 实测差异 | 若不处理的影响 | 本方案对策 |
| --- | --- | --- | --- |
| 1 | `sessionCapabilities` **无 `fork`** | 直接发 `session/fork` 会失败 | `[什么？]`（`fork_ephemeral`）按后端/能力明确拦截提示；`/review` 改用 `StartEphemeral` + `mode=plan` + 只读守则替代 |
| 2 | `tool_call` / `session/request_permission` 的 `rawInput` 使用 PascalCase 键（如 `CommandLine`、`Path`、`AbsolutePath`、`TargetFile`），而非 `cmd`/`command`/`filePath` | 单聊权限审批卡丢失命令与路径细节；AI 团队 `DetectSendIntentCommand` 漏识 `teamctl msg send` | 在 [mapping_helpers.go](../../internal/adapter/acp/mapping_helpers.go) 与 [history.go](../../internal/adapter/acp/history.go) 中兼容 PascalCase + snake/camelCase 键名，并兜底 `title` |
| 3 | 现有 [observe.go](../../internal/adapter/acp/observe.go) 的 `observeUsageUpdate` 仅打印调试日志，未发 `EventThreadTokenUsageUpdated` | 单聊 `/status` 看不到上下文占用；AI 团队 80% 上下文回收与 RFC 070 冷缓存回收失效 | 补齐 `usage_update` 与 `prompt` 响应 `usage` 到 `agentproto.EventThreadTokenUsageUpdated` 的映射 |
| 4 | Mid-turn Steering 并发发送第二条 `session/prompt` 时，`agy acp` 会先后返回**两条** `stopReason: "end_turn"` 响应 | 第一条/提前返回的 response 会让适配器误判整轮结束、提前关 turn 或触发错乱恢复 | `turnState` 维护活跃 `PendingPromptRequestIDs` 引用计数；仅当计数归零才发 `EventTurnCompleted` |
| 5 | `session/list` 即便传了 `cwd` 参数，仍会返回宿主机其他工作区的全部会话（经实测确认） | `/history` 会混入其他项目历史会话 | 在 [observe.go](../../internal/adapter/acp/observe.go) 中按当前规范化 `workspaceRoot` 严格过滤 `session/list` 结果 |

---

## 3. Backend Identity、State Contract 与配置模型

遵循 [adding-new-ai-backend.md](../general/adding-new-ai-backend.md) 的标准七步集成结构：

### 3.1 `internal/core/agentproto`

- 文件：[backend.go](../../internal/core/agentproto/backend.go)
- 新增常量：`BackendAntigravity Backend = "antigravity"`。
- `ParseBackend` 同时识别 `"antigravity"` 与别名 `"agy"`（`NormalizeBackend` 归一为 `BackendAntigravity`）。
- `BackendDisplayName` 返回 `"Antigravity"`。
- `DefaultCapabilitiesForBackend(BackendAntigravity)`：
  ```go
  Capabilities{
      ThreadsRefresh:       true,
      TurnSteer:            true,
      RequestRespond:       true,
      SessionCatalog:       true,
      ModelCatalog:         true,
      ResumeByThreadID:     true,
      RequiresCWDForResume: true,
  }
  ```
  说明：`ThreadShellCommand: false`、`PromptPrediction: false`、`VSCodeMode: false`。

### 3.2 启动模式与 Launcher 调度

- [appserverargs.go](../../internal/app/appserverargs/appserverargs.go)：新增 `ModeAntigravity Mode = "antigravity-acp"`。
- [headless_process.go](../../internal/runtime/headless_process.go)：新增 `HeadlessLaunchModeAntigravityACP = "antigravity-acp"`，纳入 `normalizeHeadlessLaunchMode`。
- [role.go](../../internal/app/launcher/role.go) 与 [launcher.go](../../internal/app/launcher/launcher.go)：将 `"antigravity-acp"` 路由到 `RoleWrapper`，补充帮助文案。
- [entry.go](../../internal/app/wrapper/entry.go)：`RunMain()` 将 `ModeAntigravity` 映射到 `agentproto.BackendAntigravity`。

### 3.3 配置与二进制探测（无多 Profile 表）

- 新建 `internal/config/antigravity.go`（与 [configfile.go](../../internal/config/configfile.go) 联动）：
  - `AntigravitySettings` 结构体挂在 `AppConfig.Antigravity`：
    ```go
    type AntigravitySettings struct {
        BinaryPath          string `json:"binaryPath,omitempty"`
        StateDBPath         string `json:"stateDbPath,omitempty"`
        PromptInjectionMode string `json:"promptInjectionMode,omitempty"` // "rule_file" (默认) | "system_prompt_append"
    }
    ```
  - 提示词注入模式解析：`EffectiveAntigravityPromptInjectionMode(env, configured)` 遵循 `CODEX_REMOTE_ANTIGRAVITY_PROMPT_INJECTION_MODE` > `antigravity.promptInjectionMode` > 默认 `rule_file`。
  - 二进制解析函数 `ResolveAntigravityBinary(env []string, configuredBinary string) (string, error)`，优先级：
    1. `CODEX_REMOTE_ANTIGRAVITY_BINARY` → `AGY_BIN` → `ANTIGRAVITY_BIN`
    2. `antigravity.binaryPath`
    3. login-shell `PATH` → 进程 `PATH` 中的 `agy`
    4. 常见用户安装位置兜底：`~/.local/bin/agy`、`~/.antigravity/bin/agy`
  - 环境变量常量：
    - `AntigravityConfiguredBinaryEnv = "CODEX_REMOTE_ANTIGRAVITY_BINARY"`
    - `AntigravityBinaryEnv = "AGY_BIN"`
    - `AntigravityAltBinaryEnv = "ANTIGRAVITY_BIN"`
    - `AntigravityStateDBEnv = "CODEX_REMOTE_ANTIGRAVITY_STATE_DB"`
    - `AntigravityPromptInjectionModeEnv = "CODEX_REMOTE_ANTIGRAVITY_PROMPT_INJECTION_MODE"`
    - `AntigravityRuleDirEnv = "CODEX_REMOTE_ANTIGRAVITY_RULE_DIR"`
    - `AntigravityAppendSystemPromptEnv = "CODEX_REMOTE_ANTIGRAVITY_APPEND_SYSTEM_PROMPT"`
    - `AntigravityModelEnv = "CODEX_REMOTE_ANTIGRAVITY_MODEL"`
    - `AntigravityEffortEnv = "CODEX_REMOTE_ANTIGRAVITY_EFFORT"`
    - `AntigravityRuntimeAccessModeEnv = "CODEX_REMOTE_ANTIGRAVITY_RUNTIME_ACCESS_MODE"`

### 3.4 状态契约与 Built-in Default / Config Drift

- [surface_backend.go](../../internal/core/state/surface_backend.go)：
  - `SurfaceBackendContract` / `InstanceBackendContract` / `HeadlessLaunchContract` 增加 `AntigravityRuntimeAccessMode string`；**不增加 Profile ID 字段**（始终以隐式 `default` 运行）。
  - `antigravityLaunchContractMatches`（[service_antigravity_headless_preflight.go](../../internal/core/orchestrator/service_antigravity_headless_preflight.go)）按 `AntigravityLaunchUsesSkipPermissions` 比对：仅在 `full_access`（需 `--dangerously-skip-permissions`）与非全放行模式之间切换时触发重启；`confirm` / `accept_edits` / `auto` / `plan` 之间的切换通过 ACP `session/set_config_option` 零重启完成。
- [bot_capability_settings.go](../../internal/core/state/bot_capability_settings.go) 与 [surfaceresume/state.go](../../internal/app/daemon/surfaceresume/state.go)：
  - `BotCapabilitySettings` 增加 `AntigravityPromptOverride`（记录 `Model`、`ReasoningEffort`、`AccessMode`、`PlanMode`、`PlanModeOverrideSet`）。
  - `NormalizePromptOverrideForBackend` 在 `BackendAntigravity` 下保留合法 `Model`、`ReasoningEffort`、`AccessMode`、`PlanMode`。
- **内置 `default` 可用性探测与 Config Drift（[service_config_drift.go](../../internal/core/orchestrator/service_config_drift.go)）**：
  - Daemon / Wrapper / Orchestrator 接入内置 `default` 可用性状态：
    - 若宿主机未检测到 `agy` 可执行文件，`/mode antigravity` 或派发前给出清晰诊断提示并阻断无效启动，同时**不影响**其他后端正常工作；
    - 运行中若收到 ACP `-32000` (`Authentication required`)，映射为不可盲目重试（non-retryable）的引导提示，告知用户在宿主机终端执行一次 `agy acp --login` 或交互式 `agy` 登录；
    - 模型切换后（含 `/model` 切换模型、`session/new` / `session/load` 回报实际模型与支持列表），复用已落地的 Config Drift 守卫（[service_prompt_override_guard.go](../../internal/core/orchestrator/service_prompt_override_guard.go)）检查当前 `ReasoningEffort` 是否被目标模型支持，不兼容时自动剥离并弹出 `/reasoning` 交互修复卡片。

---

## 4. 只读离线会话目录设计（`internal/antigravitystate`）

### 4.1 解决的问题

当前单聊切工作区、`/history` 与重连恢复需要读取历史会话与最近工作区目录。若仅依赖在线 ACP `session/list`，必须在未连实例时冷启动一次 `agy acp` 进程，延迟高且可能触发无意义 worker 创建。

实测确认：宿主机 `~/.gemini/antigravity-cli/conversation_summaries.db` 已由 Antigravity 统一维护，**同时索引 `app_data_dir='antigravity-cli'`（CLI/ACP 会话）和 `app_data_dir='antigravity'`（IDE/桌面会话）** 的元数据，且 SQLite 结构清晰，完全满足只读目录检索需求。

### 4.2 实现架构与安全边界

新建包 `internal/antigravitystate`（架构与 [internal/opencodestate/sqlite_catalog.go](../../internal/opencodestate/sqlite_catalog.go) 完全对称）：

- **严格只读打开**：
  - 使用仓库已有 `modernc.org/sqlite`，构造只读 URI：`file:<escaped-path>?mode=ro&_pragma=busy_timeout(2000)`；
  - 每次查询短连接 + `defer db.Close()`，并发冲突时最多重试 3 次（指数退避 5ms/15ms）；**绝不写入数据库、绝不创建或修改 `-wal`/`-shm` 文件**。
- **DB 路径解析策略**：
  1. `CODEX_REMOTE_ANTIGRAVITY_STATE_DB` 环境变量（`:memory:` 显式跳过，相对路径不盲拼）
  2. `AppConfig.Antigravity.StateDBPath`
  3. `~/.gemini/antigravity-cli/conversation_summaries.db`
  4. 若第 3 项不存在，兜底检查 `~/.gemini/antigravity/conversation_summaries.db`
  - 若均不存在，返回 `(nil, nil)`，视为空目录处理。
- **表与字段映射（仅读取 `conversation_summaries`，不读 `raw_summary` blob 与 `conversations_fts`）**：
  - 查询语句核心条件：
    ```sql
    SELECT conversation_id, title, preview, step_count, last_modified_time, workspace_uris
    FROM conversation_summaries
    WHERE TRIM(COALESCE(parent_conversation_id, '')) = ''
      AND nesting_depth = 0
      AND killed = 0
      AND step_count > 0
      AND TRIM(COALESCE(workspace_uris, '')) NOT IN ('', '[]')
    ORDER BY last_modified_time DESC, conversation_id DESC
    LIMIT ?
    ```
    - 过滤意义：自动排除内部 subagent（`parent_conversation_id != ''` / `nesting_depth > 0`）、被强制终止或未发送任何消息的空会话（`step_count == 0`，如本次探针产生的 `6c4c60ce...` 记录 `last_modified_time = 0001-01-01`）。
  - **字段映射**：
    - `ThreadID`: `conversation_id`
    - `Name`: `COALESCE(NULLIF(TRIM(title), ''), NULLIF(TRIM(preview), ''))`
    - `CWD`: 解析 `workspace_uris`（JSON string 数组 `["file:///..."]`），提取首个合法 `file://` URI（URL unescape、兼容 Windows `file:///C:/...`、转为 `pathcanon.Native`）
    - `UpdatedAt` / `CreatedAt`: 兼容 Go `time.Time` 字符串（含纳秒精度如 `2026-11-26 22:20:44.228319448+00:00`）、RFC3339 及 Unix 毫秒/秒，忽略 `0001-01-01` 零值时间。
- **接口与注入点**：
  - 实现 `RecentThreads(limit int)`、`RecentWorkspaces(limit int)`、`ThreadByID(threadID string)`；
  - 在 [persisted_thread_catalog.go](../../internal/app/daemon/persisted_thread_catalog.go) 的 `daemonPersistedThreadCatalog` 新增 `antigravity *antigravitystate.SQLiteThreadCatalog`，接入 `RecentThreadsForBackend`、`RecentWorkspacesForBackend`、`ThreadByIDForBackend`。
- **Schema 漂移容错**：
  - 若未来 `agy` 升级改动私有 SQLite 表名/列名，捕获 SQL prepare/query 错误，记录去重 warning 日志并优雅返回空集 `(nil, nil)`，**绝不阻塞 daemon 启动、不阻止会话派发、不影响连上实例后在线 ACP `session/list` 的正常工作**。
  - 实例在线期间，仍以 ACP `session/list` 返回的实时会话列表为准覆盖刷新（按 `cwd` 过滤）。

---

## 5. 通用 ACP 适配器泛化设计（`internal/adapter/acp`）

当前 [translator.go](../../internal/adapter/acp/translator.go) 已涵盖 ACP JSON-RPC 2.0 生命周期，但内部掺杂了若干 OpenCode 专用假设（写死的 `"opencode"`/`"OpenCode"` 字样、`id=="effort"`、吞掉 `usage_update`、忽略 `model` 的 `set_config_option`、单请求 turn 等）。本次通过引入轻量 `Dialect` 配置将其泛化为标准多后端 ACP 适配器：

### 5.1 Dialect 抽象与初始化探测

```go
type Dialect string

const (
    DialectOpenCode    Dialect = "opencode"
    DialectAntigravity Dialect = "antigravity"
)
```

- 默认 `NewTranslator(...)` 保持 `DialectOpenCode`，确保现有 OpenCode 行为与全套单元测试/Golden 测试零回归。
- 新增 `NewTranslatorWithOptions(TranslatorOptions{...})`（含 `Dialect`、`WorkspaceRoot`、`AppendSystemPrompt`、`InitialModel`、`InitialEffort`、`InitialMode`）。
- 在 `initialize` 响应解析中保存服务端能力快照：
  - `supportsLoadSession`、`supportsResume`、`supportsList`、`supportsClose`、`supportsFork`
  - `supportsHTTPMCP`、`supportsSystemPromptAppend`（检查 `result.agentCapabilities._meta.antigravity.systemPrompt.append`）

### 5.2 `_meta.antigravity.systemPrompt.append` 门禁与双模式隔离

- `TranslatorOptions` 接收 `PromptInjectionMode`（未设置或未知值时 fail-closed 归一为 `rule_file`）：
  - 当 `PromptInjectionMode == "rule_file"`（默认）时：`allowsSystemPromptAppend()` 恒返回 `false`，`session/new`、`session/resume` 以及只读 `/review` **均不发送任何 `_meta` 字段**，彻底避免在默认路径发送未公开系统提示词扩展参数；
  - 仅当全局配置或环境变量显式启用 `"system_prompt_append"`、且服务端在 `initialize` 能力中声明支持时，才构造 `params._meta.antigravity.systemPrompt.append`（涵盖长期 `AppendSystemPrompt` 与单次只读 `/review` 审阅只读约束，互不污染）。

### 5.3 `configOptions` 与 `models.availableModels` 统一解析

1. **按 `category` 优先识别**：
   - `model` 选项：`category == "model"` 或 `id == "model"` → 记录真实 `configId`（如 `"model"`）与候选列表；
   - `thought_level` 选项：`category == "thought_level"` 或 `id ∈ {"thought_level", "thinking_level", "effort"}` → 记录真实 `configId`（Antigravity 为 `"thought_level"`，OpenCode 为 `"effort"`）与候选档位；
   - `mode` 选项：`category == "mode"` 或 `id == "mode"` → 记录真实 `configId`（`"mode"`）与候选模式。
2. **精确构建每模型的思考强度支持列表（驱动 `ModelCatalog` 与 Drift 检查）**：
   - 仅靠 `configOptions[thought_level]` 只能看到“当前选定模型”的可用档位，而 `session/new` / `session/resume` / `session/load` 同时返回了全量 `models.availableModels` 组合条目（如 `gemini-4-neon-xhigh`、`claude-opus-5-5-high`、`gemini-pro-orchestrator-neon`）。
   - 解析器通过共享函数 `acp.ParseAntigravitySessionCatalog`（[catalog_parse.go](../../internal/adapter/acp/catalog_parse.go)）统一将 `configOptions[model].options` 的基础模型前缀与 `models.availableModels` 匹配，同时解析默认模型/推理/mode 与支持 mode 列表，供 ACP 翻译层与 `GET /api/admin/antigravity/models` 探测共用；自动归并出每个基础模型实际支持的 `SupportedReasoningEfforts`：
     - 例：`gemini-4-neon` → `[low, medium, high, xhigh]`（默认归属按 `currentModelId` 或 `high`/`medium`）
     - 例：`claude-opus-5-5` → `[low, medium, high]`
     - 例：`gemini-pro-orchestrator-neon` → `[]`（无独立思考强度，切到该模型时可被 Drift 守卫准确识别）
   - 若服务端通过 `config_option_update` 变更 `thought_level` 的可选项，即时合并并刷新 `EventModelCatalogUpdated`。
3. **动态下发 `session/set_config_option`**：
   - 在 `promptConfigSequence` 中，允许 `DialectAntigravity` 按 `PromptOverrides` 下发 `model`、`thought_level`（对应 `ReasoningEffort`）、`mode`（对应 `PlanMode` 或受限 `AccessMode`）。
   - 对于模型首次启动即指定模型/思考强度的场景（含 AI 团队角色指定模型，见 7.2 节），在首个 prompt 前自动通过 `session/set_config_option` 切换到目标值后再发送 `session/prompt`。

### 5.4 上下文用量 `usage_update` & `prompt` Usage 映射

- `observeUsageUpdate`（[observe.go](../../internal/adapter/acp/observe.go)）：
  - 当 `used > 0 || size > 0` 时，构造并缓存会话上下文快照 `ThreadTokenUsage`（`ModelContextWindow = &size`、`Last.TotalTokens = used`），同时发出 `agentproto.EventThreadTokenUsageUpdated`。
- `observePromptResponse`（[observe_prompt_response.go](../../internal/adapter/acp/observe_prompt_response.go)）：
  - 若 response `result.usage` 包含 `inputTokens`/`outputTokens`/`cachedReadTokens`/`thoughtTokens`/`totalTokens`，合并入该 session 的 `ThreadTokenUsage` 细项并同步触发更新（保留已观察到的 `ModelContextWindow`）。

### 5.5 工具/权限 `rawInput` 兼容与日志身份解耦

- 扩展 [mapping_helpers.go](../../internal/adapter/acp/mapping_helpers.go) 与 [history.go](../../internal/adapter/acp/history.go)：
  - 命令提取：`firstMapString(rawInput, "cmd", "command", "CommandLine", "command_line")`，必要时回退 `update["title"]`；
  - 路径提取：`firstMapString(rawInput, "filePath", "file_path", "path", "Path", "AbsolutePath", "TargetFile")`；
  - 检索词提取：`firstMapString(rawInput, "pattern", "glob", "query", "Pattern", "Query")`。
- `FocusSource`（[observe.go](../../internal/adapter/acp/observe.go#L99)）按 dialect 设为 `"opencode_acp"` / `"antigravity_acp"`；权限兜底文案按 dialect 显示 `"OpenCode"` / `"Antigravity"`。

### 5.6 `session/list` 按工作目录过滤

- `observeSessionListResponse` 在 `DialectAntigravity` 下：
  - 将每条会话的 `cwd` 与当前 translator 绑定的 `workspaceRoot` 均通过 `pathcanon.Native` + 路径等价比较（兼容 Linux 大小写与 Windows 盘符大小写）过滤，只保留属于当前工作区的会话。

### 5.7 并发 `session/prompt` Turn Steering 与双 `end_turn` 收敛

- 实现 `CommandTurnSteer`：
  - 检查 `t.capabilities.TurnSteer` 及当前 session 处于活跃 turn；
  - 直接向同一 `sessionId` 发送一条新的 `session/prompt`（支持文本与本地图片），将其 request ID 记入该 `turnState` 的活跃请求集合（标注为 steer 请求）。
- 响应收敛规则：
  - `observePromptResponse` / `observeRPCError` 收到某个 `session/prompt` 响应后，从活跃请求集合移除对应 ID；
  - 若是 steer 请求自身出错且主请求仍在运行，仅针对 steer 发送拒绝/通知结果，不终止活跃 turn；
  - **仅当该 turn 下全部活跃 `session/prompt` 请求均已结束，才发出 `EventTurnCompleted` 并清理 `turnState`**；
  - 若发出 `session/cancel` 取消整个 turn，所有未返回 response 的请求同时进入中止状态并在返回后统一收敛。

### 5.8 `/compact` 与只读 `session/close`

- `CommandThreadCompact`：在 `DialectAntigravity` 下构造文本为 `"/compact"` 的 `session/prompt` 发往目标 `sessionId`，将其标记为 compact turn，完成后自动刷新用量与会话状态。
- 新增内部关闭会话能力（审阅结束或显式关闭临时会话时）：向 `agy acp` 发送 `session/close`，主动释放对应 `--process-per-session` worker 进程。

---

## 6. Wrapper 启动与单聊完整能力方案

### 6.1 Wrapper Runtime 与子进程启动

- 新增 `internal/app/wrapper/app_child_session_antigravity.go`，并在 [backend_runtime.go](../../internal/app/wrapper/backend_runtime.go) 注册 `antigravityBackendRuntime`。
- 严格遵循 `internal/execlaunch.CommandContext` 启动子进程，禁止裸 `exec.Command`。
- CLI 基础启动参数由共享辅助 `acp.AntigravityBaseACPArgs()` 提供，并与运行期可选项组合：
  ```text
  agy acp --process-per-session --disable-telemetry [--add-dir <ruleDir>] [--dangerously-skip-permissions]
  ```
  - 仅在 `rule_file` 模式下且 `CODEX_REMOTE_ANTIGRAVITY_RULE_DIR` 非空时追加 `--add-dir <ruleDir>`（并去重避免重复参数）；`system_prompt_append` 模式下不追加 `--add-dir`。
  - 当单聊生效权限为 `full_access` 或运行时为 AI 团队（`team-*`）时附加 `--dangerously-skip-permissions`；其余情况保持标准权限检查并通过 ACP `session/request_permission` 上报飞书审批卡。
- 环境变量处理：
  - 通过共享 `config.RestoreChildProxyEnv(baseEnv, a.config.ChildProxyEnv)`（[proxyenv.go](../../internal/config/proxyenv.go)）过滤宿主外部代理、恢复配置的 `ChildProxyEnv`，并确保 `NO_PROXY` / `no_proxy` 包含 `127.0.0.1,localhost`（防止本地 MCP 与 `teamctl` 回环请求误走代理）。
- 飞书 HTTP MCP 注入：
  - 将 [app_child_mcp.go](../../internal/app/wrapper/app_child_mcp.go) 中 `openCodeFeishuMCPServers()` 抽为通用 ACP helper `feishuACPMCPServers()`，复用于 OpenCode 与 Antigravity，自动携带 `?caller_instance_id=<id>` 与 `Authorization: Bearer <token>`。
- 视觉辅助工具规则（[tool_vision.go](../../internal/app/daemon/tool_vision.go)）：
  - `instanceProfileVisionSupported` 在 `case agentproto.BackendAntigravity:` 返回 `true`（`promptCapabilities.image = true`），因此 `callerRequestNeedsVisionAssist` 保持 `false`，不额外注入降级工具 `describe_image`。

### 6.2 单聊 `/access` 与 `/plan` 映射（最小重启）

| 飞书指令 | 生效状态 | 子进程与 ACP 动作 | 是否重启子进程 |
| --- | --- | --- | --- |
| `/access confirm` | 默认询问 | ACP `set_config_option(mode="default")` | **否**（仅从 `full` 退出时重启移除 flag） |
| `/access accept-edits`（别名 `auto_edit` / `auto-edit`） | 自动改文件（`AccessModeAcceptEdits`） | ACP `set_config_option(mode="accept-edits")` | **否**（同上） |
| `/access auto` | 自动执行（沙盒内，`AccessModeAuto`） | ACP `set_config_option(mode="auto")` | **否**（同上） |
| `/plan on` | 只读规划 | ACP `set_config_option(mode="plan")` | **否**（同上） |
| `/access full` | 全放行（AI 全自主） | 启动参数加 `--dangerously-skip-permissions` | **是**（安全升级需重建进程） |

> 说明：在 [service_antigravity_access.go](../../internal/core/orchestrator/service_antigravity_access.go)、[service_antigravity_headless_preflight.go](../../internal/core/orchestrator/service_antigravity_headless_preflight.go) 与 [service_surface_command_settings.go](../../internal/core/orchestrator/service_surface_command_settings.go) 中，为 `BackendAntigravity` 提供无重启/按需重启访问模式切换与 detached 状态反馈文案。

### 6.3 单聊只读 `/review` 完整闭环

由于 `agy acp` 没有 `session/fork`，本方案利用 `PromptExecutionModeStartEphemeral` + **三重原生只读防线** + **`full_access` 降权启动保护** 实现无害、可控的独立代码审阅（同时支持未提交改动与指定 Commit SHA）：

1. **状态与执行器定义**：
   - [internal/core/state/types.go](../../internal/core/state/types.go) 新增 `ReviewExecutorAntigravityACPNew ReviewExecutorKind = "antigravity_acp_new"`。
   - [service_review_uncommitted.go](../../internal/core/orchestrator/service_review_uncommitted.go) 在 `startReview` 中：对 `BackendAntigravity`，调用 `buildReviewTargetContext` 准备 diff/commit 上下文，按 `PromptExecutionModeStartEphemeral` + `PromptPurposeReview` 派发（不依赖 `ParentThreadID` fork）。
   - [service_queue.go](../../internal/core/orchestrator/service_queue.go)：对 `PromptPurposeReview` 强制冻结 `FrozenPlanMode = on`；若当前会话或运行中实例处于 `full_access`（`--dangerously-skip-permissions`），在审阅队列表项上临时将 `FrozenOverride.AccessMode` 降权为 `AccessModeConfirm` 触发无 skip-permissions 的安全重启执行审阅，而不改写用户持久化的 `PromptOverride.AccessMode`；若该重启失败/中断，由 [service_recovery_core.go](../../internal/core/orchestrator/service_recovery_core.go) 自动清理 `Pending` 状态的 `ReviewSession`。
2. **多防线原生 ACP 只读隔离**：
   - **只读审阅语义与模式**：[service_review_uncommitted.go](../../internal/core/orchestrator/service_review_uncommitted.go) 在 `buildReviewTargetContext` 生成的审阅提示词中明确要求只读审查，同时 `session/new` 返回后由 ACP 适配器自动发送 `session/set_config_option(mode="plan")`，由 Antigravity 服务端原生切入规划只读模式；
   - **可选系统追加**：仅在用户显式启用 `system_prompt_append` 模式时，额外通过本次 `session/new` 的 `_meta.antigravity.systemPrompt.append` 注入只读审阅约束（默认 `rule_file` 模式下零 `_meta`）；
   - **客户端硬闸门**：复用 [observe.go](../../internal/adapter/acp/observe.go#L714) `reviewSessionReadOnly(sessionID)`，拦截并拒绝任何 `fs/write_text_file` 及写入/执行类权限请求。
3. **生命周期回收**：
   - 审阅卡片上的“继续追问”继续路由到 `ReviewThreadID`（`ResumeExisting` + `PromptPurposeReview`，保持 `mode="plan"`）；
   - 点击“退出审阅”或按意见改代码切换回主会话后，向该审阅 `sessionId` 发 `session/close` 回收独立 worker 进程，父主会话完全零污染。

### 6.4 单聊命令矩阵与能力对比

在 [feishu_command_display_profiles.go](../../internal/core/control/feishu_command_display_profiles.go) 中新增 `"antigravity"` profile（[feishu_commands.go](../../internal/core/control/feishu_commands.go) 的 `/mode` 新增 `antigravity` 选项并解析 `agy` 别名）：

- **可见且支持（Native / Approximation / Passthrough）**：
  - 核心交互：`/stop`、`/steer`（Native，含 [service_reply_auto_steer.go](../../internal/core/orchestrator/service_reply_auto_steer.go) 引用回复自动插话）、`/compact`（Passthrough）、`/new`、`/status`、`/verbose`、`/sendfile`
  - 配置控制：`/model`（Native）、`/reasoning`（Native）、`/access`（Native/按需重启）、`/plan`（Native）、`/mode`
  - 工作区与历史：`/workspace`、`/workspace list/new/new_dir/new_git/new_worktree/detach`、`/history`、`/primary`、`/coworkers`
  - 审阅与旁路：`/review`（Approximation：`antigravity_acp_new` 独立只读 ACP 新会话）、`[耸肩摊手]`（`start_ephemeral`）
  - 系统：`/admin`、`/upgrade`、`/debug`、`/help`、`/menu`
- **明确隐藏并拒绝（Reject）**：
  - `/codexprofile`、`/claudeprofile`、`/opencodeprofile`（Antigravity 使用内置 `default` 登录态，无此类 profile）
  - `/follow`（仅 VSCode 模式）
  - `/autowhip`、`/autocontinue`（Codex 专属）
  - `[什么？]`（`fork_ephemeral`，在 `service_detour.go` 对不支持 fork 的后端给出明确提示，建议改用 `[耸肩摊手]`）
  - `PromptSuggestion`（ACP 无下一步建议能力，自动不展示，与 OpenCode 一致）

### 6.5 Web Admin 环境检测与设置面板

- [admin_runtime_requirements.go](../../internal/app/daemon/admin_runtime_requirements.go) 新增 `antigravity_binary` 检测项与 `ResolvedAntigravityBinary` 返回字段：未安装或未登录不阻塞服务整体启动，若启用 Antigravity 角色或单聊切换前可在 Web 状态页直接看到二进制定位结果。
- 新增 `GET/PUT /api/admin/antigravity/settings`（[admin_antigravity_settings.go](../../internal/app/daemon/admin_antigravity_settings.go)）与 Web 管理台 **对话后端 → Antigravity** 选项卡（[AntigravitySettingsSection.tsx](../../web/src/routes/admin/AntigravitySettingsSection.tsx)、[AdminRoute.tsx](../../web/src/routes/AdminRoute.tsx)）：支持可视化查看 `agy` 可用状态、环境变量覆盖提示以及全局切换 `promptInjectionMode`（`rule_file` / `system_prompt_append`）；`PUT` 保存时会按需清掉模型缓存（`BinaryPath` 变更）、热刷新 `antigravitystate` 离线目录（`StateDBPath` 变更），并同步更新 `Root.AntigravityAvailability` 运行时状态。

---

## 7. AI 团队协作（Team Mode）完整设计

对照 `internal/app/team` 与 `internal/app/daemon/team_*` 中的 13 项 Raft 对齐协作机制，Antigravity 可全部接入且无核心能力短板：

### 7.1 角色定义与后端白名单

- [admin_team.go](../../internal/app/daemon/admin_team.go)：`isSupportedTeamRoleBackend` 加入 `"antigravity"`（拒绝提示文案更新为 `codex / claude / opencode / antigravity`）。
- [TeamSection.tsx](../../web/src/routes/admin/TeamSection.tsx) & [types.ts](../../web/src/lib/types.ts)：
  - `backendOptions` 新增 `{ value: "antigravity", label: "Antigravity (agy)" }`。
  - 新增只读管理接口 `GET /api/admin/antigravity/models`（[admin_antigravity_models.go](../../internal/app/daemon/admin_antigravity_models.go)）：daemon 侧复用 `a.headlessRuntime.BaseEnv`（保留代理环境并合并回环 `NO_PROXY`），通过 `internal/execlaunch.CommandContext` 启动短生命周期 `agy`（参数由 `acp.AntigravityBaseACPArgs()` 提供）完成 `initialize -> session/new -> session/close`，并经 `acp.ParseAntigravitySessionCatalog` 探测模型与各自支持的 `thought_level`（无思考模型 `efforts` 置空，缺失 `models.availableModels` 时回退 `configOptions[model]`，结果内存缓存 60 秒；命令不可用时返回静默空列表与提示信息，不报错阻塞 UI）。
  - 选择 `antigravity` 后端时，角色编辑表单中的模型栏显示：默认选项 `跟随本机 agy 默认`（空/`default`） + `GET /api/admin/antigravity/models` 拉取的账号模型列表（并支持手动输入合法模型 ID）。

### 7.2 角色级模型指定与 Fail-Fast 语义

- 复用现有 `team.Role.ModelProfile` 字段（零 SQLite schema 迁移）：
  - `""` 或 `"default"`（不区分大小写）：不传覆盖参数，沿用宿主机 `agy` 默认模型与思考强度；
  - 显式模型 ID（例：`gemini-4-neon`、`gemini-4-neon-xhigh`、`claude-opus-5-5-high`、`gemini-pro-orchestrator-neon`）：
    1. `team_runtime.go` 在 `Launch` 时校验并通过 `CODEX_REMOTE_ANTIGRAVITY_MODEL`（及拆解后的 `EFFORT`）传入 wrapper；
    2. Wrapper 启动 `agy acp` 完成 `session/new` / `session/resume` 后，根据返回的 `models.availableModels` 与 `configOptions` 做精确匹配：
       - 若匹配到完整组合模型 ID（如 `gemini-4-neon-xhigh`），解析出基础 `model`（`gemini-4-neon`）与 `thought_level`（`xhigh`），在首条 prompt 前依次下发 `session/set_config_option`；
       - 若匹配到基础模型 ID（如 `gemini-4-neon`、`gemini-pro-orchestrator-neon`），仅下发 `session/set_config_option(model)`；
       - **严格 Fail-Fast**：若配置的模型 ID（或组合 suffix 变体）在当前账号 `availableModels` / `configOptions[model]` 中不存在，立即停止启动并上抛带 `antigravity_model_unavailable` 结构化错误码（`Retryable: false`，列出可用模型范围），经 [team_runtime.go](../../internal/app/daemon/team_runtime.go) `formatCarrierErrorReason` 保留错误码传给 [crash_breaker.go](../../internal/app/team/crash_breaker.go)，在首次失败即触发熔断（涵盖 `antigravity_model_unavailable`、`antigravity_invalid_model`、`antigravity_auth_required`、`antigravity_binary_not_found`），**绝不静默降级或盲目重试**。

### 7.3 常驻守则（`StandingPrompt`）双模式注入与热刷新

- 与 OpenCode（只能混入首轮 user prompt）不同，Antigravity 同时支持两种独立的系统级守则注入方式（全局默认 `rule_file`，可随时切换至 `system_prompt_append`，均不污染首轮用户消息；[coordinator.go](../../internal/app/team/coordinator.go#L414) 的 `IncludeStandingInPrompt` 仍仅保留给 `BackendOpenCode`）：
  1. **官方规则文件模式（默认：`rule_file`）**：
     - [team_antigravity_rules.go](../../internal/app/daemon/team_antigravity_rules.go) 与 [team_runtime.go](../../internal/app/daemon/team_runtime.go) 将 `req.StandingPrompt` 原子写入成员隔离目录 `<TeamHomeDir>/antigravity-rules/AGENTS.md`（无 `TeamHomeDir` 时落到 `<StateDir>/team-antigravity-rules/<project>/<role>/AGENTS.md`），绝不写入成员 Git worktree 或 `~/.gemini/`；若规则超过 24,000 bytes 官方软上限则打印告警，若清空则自动删除旧 `AGENTS.md`；
     - Daemon 将路径写入 `CODEX_REMOTE_ANTIGRAVITY_RULE_DIR`（并剥离 `CODEX_REMOTE_ANTIGRAVITY_APPEND_SYSTEM_PROMPT`），Wrapper 通过公开参数 `agy acp ... --add-dir <ruleDir>` 加载，ACP 适配器**零 `_meta` 发送**。
  2. **ACP 系统提示词追加模式（可选：`system_prompt_append`）**：
     - 当全局配置或环境变量切为 `system_prompt_append` 时，Daemon 写入 `CODEX_REMOTE_ANTIGRAVITY_APPEND_SYSTEM_PROMPT` 并剥离 `CODEX_REMOTE_ANTIGRAVITY_RULE_DIR`，Wrapper 与 ACP 适配器不传 `--add-dir`，改为通过 `_meta.antigravity.systemPrompt.append` 随 `session/new` / `session/resume` 发送。
- **热刷新与 Warm Pool 隔离**：
  - 当同事花名册/守则更新触发 `StandingPromptRefresh` 时，Warm Pool 因 `slot.standingPrompt != req.StandingPrompt` 自动淘汰旧进程，同步覆盖更新 `antigravity-rules/AGENTS.md`；
  - 当管理员通过配置或 Web 管理台切换注入模式时，[team_runtime_pool.go](../../internal/app/daemon/team_runtime_pool.go) 的 `tryAcquireWarmSlot` 会校验 `slot.promptInjectionMode`，立即淘汰与当前全局模式不一致的 Warm Slot 并用新模式重建进程。

### 7.4 全自动执行、CLI 工具与生命周期全打通

| AI 团队机制 | Antigravity 实现细节 | 涉及文件 |
| --- | --- | --- |
| **Worktree 隔离 & `cwd`** | `workspaces.EnsureMemberWorkspace` → `cmd.Dir` + ACP `cwd` | [team_runtime.go](../../internal/app/daemon/team_runtime.go) |
| **`teamctl` CLI & 热令牌** | `PATH` 前置 `teamBinDir` + `TEAMCTL_URL` + `TEAMCTL_TOKEN_FILE` + `CODEX_REMOTE_TEAM_HOME` | [team_runtime.go](../../internal/app/daemon/team_runtime.go) |
| **零确认自治权限** | Team 启动固定携带 `--process-per-session --dangerously-skip-permissions --disable-telemetry`，保留 `handleCarrierRequestStarted` 兜底自动放行与拒绝人工输入 | [team_runtime.go](../../internal/app/daemon/team_runtime.go) |
| **Warm Carrier Pool** | `defaultWarmIdleTTLMap()` 注册 `agentproto.BackendAntigravity: 3 * time.Minute`，支持连续唤醒与热替换 `TEAMCTL_TOKEN_FILE` | [team_runtime_pool.go](../../internal/app/daemon/team_runtime_pool.go) |
| **Busy Mid-Turn Steer** | `SupportsLiveTurnSteer` 返回 `true`，允许忙时向运行中角色并发发 `session/prompt` 直接插话纠偏 | [stalled_live.go](../../internal/app/team/stalled_live.go)、[team_runtime_pool.go](../../internal/app/daemon/team_runtime_pool.go) |
| **Stall 检测 (`stalledWithWork`)** | 因支持 live steer，自动适用 **15 分钟**卡死阈值与最多 2 次自动重启，无需等待 60 分钟 | [stalled_live.go](../../internal/app/team/stalled_live.go) |
| **Token Usage & RFC 070 回收** | 打通 `usage_update` + `prompt` response usage → `observeTokenUsage` 自动统计 ContextPct 与 ColdCacheGap 回收 | [observe.go](../../internal/adapter/acp/observe.go)、[team_runtime_pool.go](../../internal/app/daemon/team_runtime_pool.go) |
| **发送意图 & 反沉默 & WakeLoop** | 兼容 `rawInput.CommandLine` → `DetectSendIntentCommand` 识别 `teamctl msg send` 触发 👀 表情与本地工具进展计数 | [mapping_helpers.go](../../internal/adapter/acp/mapping_helpers.go)、[team_runtime_pool.go](../../internal/app/daemon/team_runtime_pool.go) |
| **ReviewerIsolation / 409 / 拍板 / 记忆 / 定时提醒** | 完全由 `teamctl` API + `StandingPrompt` 驱动，零额外改造全兼容 | [standing_prompt.go](../../internal/app/team/standing_prompt.go) |
| **Side-Ask 只读旁问 (`/ask`)** | 与 Codex、OpenCode 一致（仅 Claude 支持 fork side-ask），不打断主队列，直接返回实时角色状态快照 | [side_ask.go](../../internal/app/team/side_ask.go) |

---

## 8. 完整文件改动清单与分阶段实施顺序

> **代码质量红线**：遵循仓库 `scripts/check/go-file-length.sh` 文件长度限制与 `internal/execlaunch` 进程启动约束；新增或拆分逻辑严格控制单文件体量并抽共享 helper，不复制 OpenCode 代码块。

### Phase 1：底层协议与只读状态包（独立可单测）
1. `internal/antigravitystate/sqlite_catalog.go` + `_test.go`（新建）：只读 `conversation_summaries.db`、URI/时间解析、过滤与 schema 降级测试。
2. `internal/adapter/acp/`（泛化）：
   - `translator.go`、`commands.go`、`observe.go`、`observe_prompt_response.go`、`mapping_helpers.go`、`history.go`
   - 支持 `Dialect`、`initialize` 能力缓存、`_meta.antigravity.systemPrompt.append`、`category` 匹配与复合模型聚合、`usage_update` 事件化、`CommandLine`/PascalCase 提取、`session/list` `cwd` 过滤、并发 steering 双 `end_turn` 收敛、`/compact`、`-32000` 认证失败错误分类、`session/close` 命令。
   - 基于真机抓取 payload 补齐单元测试，且验证全部现有 `opencode` golden 测试保持 100% 通过。

### Phase 2：Backend 身份、配置与 Wrapper 运行时
1. [internal/core/agentproto/backend.go](../../internal/core/agentproto/backend.go)（+ `_test.go`）：`BackendAntigravity`、`"agy"` 别名、默认能力。
2. `internal/config/antigravity.go` + `_test.go`（新建）及 [configfile.go](../../internal/config/configfile.go)：`AntigravitySettings`、二进制与 DB 路径解析。
3. [internal/app/appserverargs/appserverargs.go](../../internal/app/appserverargs/appserverargs.go)、[internal/runtime/headless_process.go](../../internal/runtime/headless_process.go)、[internal/app/launcher/role.go](../../internal/app/launcher/role.go)、[internal/app/launcher/launcher.go](../../internal/app/launcher/launcher.go)、[internal/app/wrapper/entry.go](../../internal/app/wrapper/entry.go)：接入 `"antigravity-acp"` 启动模式。
4. `internal/app/wrapper/app_child_session_antigravity.go`（新建）、[backend_runtime.go](../../internal/app/wrapper/backend_runtime.go)、[app_child_mcp.go](../../internal/app/wrapper/app_child_mcp.go)、[app.go](../../internal/app/wrapper/app.go)：实现 `antigravityBackendRuntime`、HTTP MCP 复用、模型覆盖 Fail-Fast 校验与启动。

### Phase 3：Daemon、单聊 Orchestrator 与命令控制面
1. [internal/core/state/surface_backend.go](../../internal/core/state/surface_backend.go)、[types.go](../../internal/core/state/types.go)、[bot_capability_settings.go](../../internal/core/state/bot_capability_settings.go)、[internal/app/daemon/surfaceresume/state.go](../../internal/app/daemon/surfaceresume/state.go)。
2. [internal/app/daemon/persisted_thread_catalog.go](../../internal/app/daemon/persisted_thread_catalog.go)：接入 `antigravitystate.SQLiteThreadCatalog`。
3. [internal/app/daemon/app_headless.go](../../internal/app/daemon/app_headless.go)、[app_ingress.go](../../internal/app/daemon/app_ingress.go)、[tool_vision.go](../../internal/app/daemon/tool_vision.go)、[admin_runtime_requirements.go](../../internal/app/daemon/admin_runtime_requirements.go)：headless 启动、默认可用性探测、视觉能力声明与运行环境检测页。
4. [internal/core/control/feishu_commands.go](../../internal/core/control/feishu_commands.go)、[feishu_command_display_profiles.go](../../internal/core/control/feishu_command_display_profiles.go)：`/mode antigravity` 与命令可见矩阵。
5. `internal/core/orchestrator/`：`/access`（零重启热切 + `full` 按需重启）、`/model`、`/reasoning` & Drift 校对、`/steer`（[service_reply_auto_steer.go](../../internal/core/orchestrator/service_reply_auto_steer.go)）、`/compact`、`[什么？]` 阻断提示、`ReviewExecutorAntigravityACPNew` 只读 `/review`（[service_review_uncommitted.go](../../internal/core/orchestrator/service_review_uncommitted.go)、[service_review_session.go](../../internal/core/orchestrator/service_review_session.go)）。

### Phase 4：AI 团队协作与 Web 管理端
1. [internal/app/team/stalled_live.go](../../internal/app/team/stalled_live.go)：`SupportsLiveTurnSteer` 接入 `BackendAntigravity`。
2. [internal/app/daemon/team_runtime.go](../../internal/app/daemon/team_runtime.go)、[team_antigravity_rules.go](../../internal/app/daemon/team_antigravity_rules.go)、[team_runtime_pool.go](../../internal/app/daemon/team_runtime_pool.go)：双模式 `StandingPrompt` 注入、`ModelProfile`、`promptInjectionMode` Warm Pool 校验与 TTL。
3. [internal/app/daemon/admin_team.go](../../internal/app/daemon/admin_team.go)、[admin_antigravity_models.go](../../internal/app/daemon/admin_antigravity_models.go) & [admin_antigravity_settings.go](../../internal/app/daemon/admin_antigravity_settings.go)（`GET /api/admin/antigravity/models`、`GET/PUT /api/admin/antigravity/settings`）。
4. [web/src/routes/admin/TeamSection.tsx](../../web/src/routes/admin/TeamSection.tsx)、[web/src/routes/admin/AntigravitySettingsSection.tsx](../../web/src/routes/admin/AntigravitySettingsSection.tsx)、[web/src/routes/AdminRoute.tsx](../../web/src/routes/AdminRoute.tsx)、[web/src/lib/types.ts](../../web/src/lib/types.ts)（+ 对应前端测试与重新打包 `internal/app/daemon/adminui/dist`）。

### Phase 5：规范同步、门禁与真机验收
1. 同步 [remote-surface-state-machine.md](../general/remote-surface-state-machine.md) 及状态机 guardrail 核查；将本设计文档在全部实现合并后迁入 `docs/implemented/`。
2. 执行 Go / 前端单测与真机端到端验收。

---

## 9. 测试矩阵与验收标准

### 9.1 自动化测试覆盖

1. **`internal/antigravitystate`**：
   - 只读读取样本 SQLite（含 WAL 模式并存场景，断言无写锁、不修改 mtime）；
   - 正确过滤 `nesting_depth > 0`、`parent_conversation_id != ''`、`killed = 1`、`step_count = 0`；
   - `title` 为空回退 `preview`、多种 RFC3339/纳秒时间戳与 Unix/Windows `file://` URI 解析；
   - 文件缺失或异常 schema 优雅返回空集而非崩溃。
2. **`internal/adapter/acp`**：
   - 基于真机抓取响应的 golden 回归测试（`initialize`、`session/new`、`config_option_update`、`usage_update`、`session/request_permission`）；
   - 并发 steering 双 `end_turn` 计数收敛（主轮未完成前绝不误发 `EventTurnCompleted`；steer 报错隔离）；
   - `_meta.antigravity.systemPrompt.append` 在 `session/new` / `session/resume` / 只读 review 中的注入与隔离；
   - `rawInput.CommandLine`、`Path`/`TargetFile` 解析与 `session/list` `cwd` 过滤。
3. **`internal/core/control` & `internal/core/orchestrator` & `internal/app/wrapper`**：
   - `/mode antigravity` & `/mode agy` 解析；命令矩阵（含拒绝 `/codexprofile`/`/claudeprofile`/`/opencodeprofile`/`/follow`/`[什么？]`）；
   - `/model` + `/reasoning` 切换与模型不支持某推理强度时的 Config Drift 修复卡；
   - `/access`（`confirm`/`accept-edits`/`auto_edit`/`auto`/`plan` 零重启 vs `full` 重启）；
   - `ReviewExecutorAntigravityACPNew` 创建只读临时审阅会话、追问与退出 `session/close`；
   - 指定无效模型 Fail-Fast、`agy` 缺失与 `-32000` 引导提示。
4. **`internal/app/daemon`（Team Parity） & Web 前端**：
   - Team 启动参数、环境变量注入（`TEAMCTL_*`、`RULE_DIR` / `APPEND_SYSTEM_PROMPT`、`PROMPT_INJECTION_MODE`、`MODEL`）、隔离目录 `AGENTS.md` 物化与清理、Warm Pool 复用及 `standingPrompt`/`promptInjectionMode` 变更淘汰、Steer 路由、`usage_update` 触发 RFC 070 回收、`DetectSendIntentCommand` 识别 `teamctl msg send`；
   - `GET /api/admin/antigravity/models`、`GET/PUT /api/admin/antigravity/settings` 鉴权、部分更新字段保留、缓存与异常降级；`TeamSection.test.tsx`、`AntigravitySettingsSection.test.tsx`、`AdminRoute.test.tsx` 覆盖模型选择与注入模式切换保存。

### 9.2 真机端到端验收清单（本机 `agy 1.5.18`）

1. **单聊**：
   - 未启动实例时发送 `/workspace`、`/history` 能即时读取 `conversation_summaries.db` 展示最近工作区与会话；
   - `/mode antigravity` 后首轮对话成功创建会话，`AGENTS.md` 自动生效；
   - `/model` 与 `/reasoning` 热切换后继续对话生效，切到无独立推理档位模型触发 Drift 提示；
   - 发送图片 + 触发 `feishu_send_im_image`（Streamable HTTP MCP），群/私聊成功收到回传图片；
   - 受限模式下命令执行在飞书正确弹出 Allow/Deny 审批卡并可放行；
   - 执行中 `/steer` 或引用回复插话成功并入当前轮；`/compact` 正常压缩；
   - `/review`（未提交变更与指定 commit）在不污染主工作区文件与主会话历史的前提下完成审阅并可退出关闭。
2. **AI 团队协作**：
   - 在 Web Admin 创建至少两个 `antigravity` 角色（如统筹指定默认或 `gemini-4-neon-high`，开发指定 `claude-opus-5-5-high`）；
   - 在协作群派发任务后，角色收到原生 `StandingPrompt`（首轮 user prompt 干净），通过 `teamctl msg send` / `task claim` / `task update` 正常汇报，daemon 成功贴 👀 反应；
   - 角色忙时群内继续派发消息可触发 mid-turn steer。

### 9.3 仓库门禁

- 相关变更包及跨层集成测试 `go test -race ...` 全绿
- `web/` `npm test` 与 `npm run build` 全绿
- `bash scripts/check/pre-commit.sh` 通过（含文件长度门禁、文档索引/元信息门禁、本地路径检查）
- 通过 `safe-push.sh` 前完成状态机与文档检查
