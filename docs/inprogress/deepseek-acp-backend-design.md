# DeepSeek Harness (`dsh --profile acp`) 后端接入设计

> Type: `inprogress`
> Updated: `2026-12-01`
> Summary: 完成 `@deepseek-ai/dsh` (`dsh --profile acp`) 接入设计：涵盖 `0.2.2-rc.5` 真机协议探针事实、多 Profile + 本机 `default` 继承机制、离线只读会话目录、`DialectDeepSeek` ACP 扩展、单聊与 AI 团队全能力以及 6 项已识别副作用的硬性防护。

---

## 1. 结论与核心设计原则

将 DeepSeek 官方开源 Agent 运行时 **DeepSeek Harness**（`deepseek-ai/deepseek-harness`，npm 包 `@deepseek-ai/dsh`，命令 `dsh`）作为第 5 个一等后端（`BackendDeepSeek = "deepseek"`，交互别名 `"dsh"`）接入 `codex-remote-feishu`，一次性打通 **单聊（Private / Direct Surface）**、**AI 团队协作（Team Mode）** 与 **Web 管理台（多 Profile 管理 + 宿主机运行检测/升级）**。

设计原则：

1. **走 `dsh --profile acp`，复用并扩展通用 ACP 协议层**：直接对接 `@deepseek-ai/dsh-acp`（标准 JSON-RPC 2.0 over `stdio`）+ `--patch <compiled-patch.json>`（valid YAML 1.2），不走私有 SDK 协议或本地 Web 控制面。
2. **多 Profile + 本机 `default`（双模并用）**：
   - **内置 `default`（`本机默认`）**：保持机器上原有配置不变（`~/.dsh`、`.credentials.yaml`、`DEEPSEEK_API_KEY`），并**白名单提取** `~/.dsh/profiles/web/cordis.patch.yml` 中的非 UI Provider/模型条目及 `agent-default-model` 到临时 `--patch`，解决用户仅通过 `dsh web` 配置模型时 `acp` profile 读不到自定义 Provider 的问题。
   - **自定义多 Profile（`deepseek.profiles[]`，最多 50 个）**：支持 `deepseek_official`（官方 Messages 接口）、`openai_compatible`（OpenAI Completions 兼容端点，可选 `thinkingFormat: deepseek`）与 `anthropic_compatible`（Anthropic Messages 接口）；API Key 仅通过独立非冲突环境变量 **`CODEX_REMOTE_DSH_PROFILE_API_KEY`** 传入子进程，绝不落盘进临时 YAML/JSON，也不被 `$DSH_HOME/.credentials.yaml` 中的同名 ref 阴影覆盖。
3. **只读离线会话目录（`internal/deepseekstate`）**：直接只读扫描 `$DSH_HOME/storages/session_projcache/sessions/*.json` 明文投影缓存，无需打开/解压 Zstd JSONL 或抢占 `session.lock`，毫秒级支撑未连实例时的 `/history`、最近工作区和重连恢复。

---

## 2. 真机实测协议事实与避坑基线（`dsh 0.2.2-rc.5`）

已通过全隔离临时 `DSH_HOME`（未触碰 `~/.dsh` 与真实凭据）在宿主机 `~/.local/bin/dsh`（`0.2.2-rc.5`，Node `v24.22.2`，满足 `engines.node >= 24.9.0`）完成完整实测验证：

1. **`initialize` 握手**：
   - `protocolVersion: 1`，`agentInfo: {"name": "deepseek-harness-acp", "version": "0.0.1"}`
   - `agentCapabilities`：`mcpCapabilities: {"http": true}`、`promptCapabilities: {"image": true|false, "audio": false, "embeddedContext": false}`（按启动默认模型静态计算）、`sessionCapabilities: {"close": {}, "list": {}, "resume": {}}`。
   - **确认不支持**：`session/load`（返回 `-32601 "Method not found"`）、`session/fork`、并发 mid-turn `session/prompt`（报 `a prompt is already in flight` -> `TurnSteer: false`）。
2. **`configOptions` 模型与思考档位格式**：
   - `model` 选项是**分组结构**：`options: [{group, name, options: [{value: "[\"provider\",\"model\"]", name}]}]`，`value` 为 JSON 编码的二元组。
   - `reasoning_effort`（`category: "thought_level"`）随 `model` 变化动态更新（含 `""` 代表 `Provider default`），通过 `session/set_config_option` 串行生效。
3. **飞书 Streamable HTTP MCP 实测直通**：
   - `session/new` 携带 `mcpServers: [{type: "http", name: "feishu", url: "...?caller_instance_id=...", headers: [{name: "Authorization", value: "Bearer ..."}]}]` 后，`dsh-acp` 自动完成 MCP `initialize`、`tools/list` 与实际工具调用（`mcp__feishu__*`）。
4. **工具流式更新与权限审批**：
   - 推送 `agent_thought_chunk`、`agent_message_chunk`、`tool_call`、`tool_call_update` 与 `usage_update`（`used` / `size`）。
   - `dsh-acp` 发出 `tool_call` 时 **`kind` 统一为 `"other"`**，`title` 为真实工具名（如 `bash`、`write`、`edit`、`read`、`mcp__feishu__*`）。
   - 权限请求 `session/request_permission` 仅携带 `{sessionId, toolCall: {toolCallId}, options: [allow-once, reject-once]}`（无 `allow_always`），前置 `tool_call` 会通过 `drainUpdates()` 先送达客户端缓存供富化展示。
5. **沙盒与系统提示词边界**：
   - `DSH_PERMISSION_MODE=read-only` 实测物理拦截写入工具并返回 `[sandbox: file access denied under read-only mode]`；有效取值为 `read-only` / `workspace-write` / `danger-full-access`。
   - `system-prompt.config.personaSuffix` 成功注入到 OpenAI 请求侧 `role: "developer"` 系统提示词尾部，且工作区 `AGENTS.md` 自动加载；但 **`personaSuffix` 若包含未注册的 `{{var}}` 会直接触发 `-32603`**（仅内置 `provider`、`model` 变量）。
   - 遥测关闭须设置 `DSH_TELEMETRY_MODE=DISABLED`（`"OFF"` 会产生 Cordis schema 校验告警）。
6. **`session/list` 与活跃会话隔离**：
   - `session/list` 只返回 persistence 中未在当前连接激活的会话（且不含标题）；同进程内对已打开会话再次 `session/resume` 会报 `session is already active`。

---

## 3. 已识别的 6 项副作用与对应硬性防护

| # | 潜在副作用 / 陷阱 | 根因 | 本方案硬性对策 |
| --- | --- | --- | --- |
| 1 | 所有工具/权限卡被识别成通用工具，Team 漏判 `teamctl msg send` | `dsh-acp` 固定下发 `kind: "other"`，真实工具名放在 `title` | ACP `toolItemKind` 在 `DialectDeepSeek` 下对 `"other"` 按 `title` 二次分类（`bash`/`write`/`edit`/`read`/`glob`/`grep`/`web_fetch`/`mcp__*`） |
| 2 | 本机 `default` 丢掉 `dsh web` 配置、且仍落回内置 `deepseek-official` | 宿主机配置在 `profiles/web/cordis.patch.yml`，`acp` bundle 自身写了默认 `provider: deepseek-official` | `default` 模式白名单抽取 `web/cordis.patch.yml` 的 `{llm-deepseek, llm-deepseek-account, llm-pi-ai, agent-default-model}`，并将 `agent-default-model` 同步写入 `acp` 入口 |
| 3 | Team Mode 模型错用 DSH 自带 `send_message` 而不是飞书 `teamctl` | `dsh-acp` 默认挂载 `@deepseek-ai/dsh-tool-agent-team` | Team Mode 编译出的 `--patch` 显式写入 `{"id": "tool-agent-team", "disabled": true}` |
| 4 | 自定义角色 prompt / 审阅指令含 `{{` 导致整轮报错，或临时 `--patch` 文件泄漏 | `dsh-system-prompt` 严格校验 `{{...}}` 模板变量；wrapper 退出需清理临时文件 | `SanitizePersonaSuffix` 将 `{{` 替换为 `{ {`；API Key 永不入文件（只走 env）；`deepseekBackendRuntime.Cleanup()` 删除临时 patch 文件 |
| 5 | `$DSH_HOME/.credentials.yaml` 覆盖自定义 Profile 的 Key | `@deepseek-ai/dsh-credentials-local` 文件优先级高于环境变量 | 自定义 Profile 统一固定使用非冲突 ref 名 `CODEX_REMOTE_DSH_PROFILE_API_KEY` |
| 6 | 点 `/history` 报 `-32601`、同进程重复 `session/resume` 失败、纯文本模型发图报错 | `dsh-acp` 无 `session/load`；同进程禁止重入 `resume`；非视觉模型拒收 inline image | 根据 `serverCaps.LoadSession` 优雅退回缓存/空结果；跟踪 `openSessions` 避免重复 `session/resume`；非视觉 Profile/模型通过 `tool_vision.go` 自动提供 `describe_image` |

---

## 4. 实施分阶段路线

- **Phase 1**：设计文档、`agentproto`/`state`/`config`（多 Profile + `default`）、`internal/deepseekstate` 只读离线目录、`internal/app/deepseekprofile` `--patch` 编译器、launcher/runtime 模式注册。
- **Phase 2**：`internal/adapter/acp` 扩展 `DialectDeepSeek`（分组 `configOptions`、`other` 工具标题归类、`openSessions` 跟踪、`loadSession` 能力门禁）、`internal/app/wrapper` 子进程启动、真机 `go test` smoke 验证。
- **Phase 3**：`orchestrator` & `daemon`（单聊路由、`/mode deepseek`、`/profile`、`/model`、`/reasoning`、`/access`、`/review`、视觉降级、Team Mode、Node 版本检测 & `backendupgrade`）。
- **Phase 4**：Web Admin UI（DeepSeek Harness 配置与多 Profile 管理页面 + 运行时升级检测面板）与全仓测试、`pre-commit.sh` 验收。
