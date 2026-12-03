# 异构多机 AI 团队（Hub + Edge Node）详尽架构与实施规格

> Type: `draft`
> Updated: `2026-12-03`
> Summary: 升级为实施级详细设计：补齐 CLI/配对/自启、双通道线协议（WS 控制面 + HTTP 数据面）、SQLite DDL 与迁移、Go 接口与包结构、5 后端物化矩阵、Bot 双身份切换合同、全仓 30 项单机耦合全表、安全/故障/并发不变量及 Phase 1-4 文件改造清单与验收门禁。

---

## 1. 架构目标与已拍板边界

本规格面向“**单 Hub + 多异构 Edge Node**”团队协同架构，解决 Windows/macOS/Linux 等多台机器上的 CLI Harness 作为正式团队成员协同工作，同时彻底消除代码库现存的 30 项本机假设（单机耦合）。

### 1.1 已拍板核心边界

| 维度 | 已拍板决策 | 明确不做（Non-Goals） |
| :--- | :--- | :--- |
| **网络拓扑** | 仅支持同一局域网（LAN）或 Tailscale 私网内 Edge Node 主动长连接 Hub | 不通过临时公网隧道传输 Node↔Hub 控制面或大文件数据面 |
| **节点身份** | 自注册节点上报固定事实（`node_id`/`os`/`arch`/`hostname`/已装 Harness/无密钥本机 Profile 名/在线心跳）；本机抽象为固定节点 `node:local` | **不上报动态软件能力标签**（如 VS2022/PS 写在人工编辑的 Role 描述中） |
| **绑定模型** | 静态绑定、**N Roles → 1 Node**（同机可跑多个彼此隔离的同事）；只有绑定到 Role 的 Harness 才会被团队或飞书调度 | **不做动态 Node Pool 抢占调度**；未绑定 Role 的远端 Harness 永不自动接单 |
| **Bot 双身份** | **未绑定 Role 的 Bot** = 自由单聊工作台（兼容传统单聊与 `/mode` / `/*profile` 临时切换，固定 Hub 本机，无 `/node` 切机）；**绑定 Role 的 Bot** = 固定人格团队成员（DM 与群聊 100% 同源同配置，禁用模式/Profile 切换，取消 `DirectChatEnabled=false` 退回旧单聊） | 不允许已绑定 Role 的 Bot 在单聊和群聊呈现两种 Harness/模型/人格 |
| **旧单聊切入团队** | 绑定为 Role 时保留磁盘原始 session（`~/.codex`、`~/.claude` 等），仅重置 Bot 原有单聊会话映射/选型缓存/队列并 fence 旧卡片，Admin UI 二次确认（`confirmResetSingleChat`） | 不直接静默丢弃物理转录文件，也不在绑定后继续沿用旧单聊选型 |
| **离线同事私聊** | 绑定的 Role 所在节点离线时，DM **直接回复离线拒绝卡片、不入队**（防止上线后意外自动执行） | 仅群聊中 Leader 显式派发才支持 `waiting_node` 等候上线队列 |
| **模型与凭据** | 双模式二选一：`node_local`（远端默认或本机已发现无密钥 Profile）或 `hub_dispatch`（仅 Hub Admin 手工配置 API-Key 的 `ModelProvider`） | **严禁下发 OAuth 登录态及任何宿主机原生登录凭据**（UI 过滤 + 服务端 fail-closed） |
| **交换存储** | 可插拔 `ObjectStore` + 可选 `DirectTransferStore` 接口；**Phase 2 仅实现内置 `local` CAS 后端** | S3/OSS/Seafile 仅保留接口扩展点，Phase 2 不实现；不把所有临时/大产物塞入飞书云盘 |
| **防膨胀治理** | 三层防膨胀：TTL 自动 GC（含 5 分钟上传宽限期） + `storage-hygiene` 技能与 `teamctl` 检查点提醒 + 80%/100% 配额告警与 HTTP 507 反压 | 不允许共享目录无界增长 |
| **最终块预览** | 飞书认证、Drive 上传、Web Preview 静态页生成、`externalaccess`/Cloudflare **全部留在 Hub**；Edge Node 仅配合 Step 1 拉取（单文件 `<= 10MB` & Markdown 相对路径内联图片）；`> 10MB` 降级为 Exchange 下载链 | 不向 Edge Node 分发飞书 AppSecret、云盘 Token 或 Cloudflare 隧道凭据 |
| **跨机 Git/非 Git** | Git 仓走 Hub 托管 Bare/Relay + `git-http-backend` CGI（per-command `http.extraHeader` 鉴权）+ 支持纯远端权威仓（`<node_id>:<path>`）；非 Git 仓走按需 Seed 分发与 `exchange://` 产物交换 | 不在两台机器共享同一 `.git/worktrees` 物理目录，不把 Bearer Token 写入 `.git/config` |

### 1.2 全局请求与执行拓扑

```mermaid
flowchart LR
  User["Feishu User / Group / DM"] --> FeishuGW["Hub Feishu Gateway & AppIngress"]
  FeishuGW -->|"Unbound Bot"| FreeDM["Hub Free Workbench (orchestrator)"]
  FeishuGW -->|"Bound Bot DM / Group"| TeamOrch["Hub Coordinator & RoleDMController"]
  TeamOrch -->|"NodeProvider: node:local"| LocalRunner["Hub LocalNodeProvider"]
  TeamOrch -->|"WS /ws/node (Control RPC)"| NodeHub["Hub nodeListener (Auth + CIDR + TLS)"]
  NodeHub <-->|"Tailscale / LAN"| EdgeAgent["Edge Node (codex-remote node)"]
  EdgeAgent <-->|"HTTP /api/node/v1/* (Exchange CAS / Git CGI)"| NodeHub
  TeamOrch -->|"Preview Step 2 / ExternalAccess"| FeishuGW
```

---

## 2. 包结构、核心 Go 接口与配置模型

### 2.1 新增与复用包布局

| 包路径 | 职责 | 说明 |
| :--- | :--- | :--- |
| `internal/app/node`（新增） | Edge Node 运行态主包 | WS 客户端重连/心跳、5 后端物化器、本机 Git 同步与 worktree 管理、RoleHome/RoleKit/Memory 目录维护、`PrepareRunContext`、`node.preview.fetch_refs`、`node.doctor`/`logs.tail`/`procs`/`run.bundle` |
| `internal/app/nodehub`（新增） | Hub 侧节点控制与数据服务 | 独立 `nodeListener`、Token/Pairing 校验、`NodeRegistry`、`RemoteNodeProvider`、WS RPC 调度器、Exchange HTTP handler、Git Relay CGI router |
| `internal/app/exchange`（新增） | 可插拔对象存储引擎 | `ObjectStore`、`DirectTransferStore` 接口、Phase 2 `LocalCASStore`、配额统计与带宽限期 TTL GC |
| `internal/app/team`（扩展） | 团队领域编排与状态持久化 | 引入 `NodeProvider` 接口替代直接本地调 `worktree`/`memory_home`/`runtime`；扩展 `team.db` 至 15 表及 `Role`/`Task`/`Project` 字段 |
| `internal/app/daemon`（扩展） | 守护进程、Admin API、Bot 路由 | `nodeHub` 生命周期管理、Bot 双身份互斥与 cutover fencing、Remote DM 路由、`node_local`/`hub_dispatch` 解析、ModelProvider OAuth 硬过滤 |
| `internal/app/launcher`（扩展） | 统一多路子命令入口 | 新增 `RoleNode`（`codex-remote node ...`） |
| `internal/app/install`（扩展） | 跨平台系统服务安装 | 支持 `codex-remote-node` 独立服务名安装/卸载，与 Hub `codex-remote` 守护进程完全隔离 |

> 工程约束（遵循仓库 `AGENTS.md`）：所有新建生产 Go 代码严禁直接调用 `exec.Command` / `exec.CommandContext`，统一通过 [internal/execlaunch](../../internal/execlaunch/cmdescape_parse.go) 创建并跟踪子进程。

### 2.2 核心 Go 接口定义

```go
package team

import (
	"context"
	"io"
	"time"
)

// NodeCapabilitySummary 描述节点自注册上报的固定与运行态事实（无动态软件标签）。
type NodeCapabilitySummary struct {
	NodeID        string              `json:"node_id"`
	Hostname      string              `json:"hostname"`
	OS            string              `json:"os"`   // linux | darwin | windows
	Arch          string              `json:"arch"` // amd64 | arm64
	AgentVersion  string              `json:"agent_version"`
	Backends      []string            `json:"backends"`       // e.g. ["codex","claude","opencode","antigravity","deepseek"]
	LocalProfiles map[string][]string `json:"local_profiles"` // backend -> discovered profile names (zero secrets)
	Online        bool                `json:"online"`
	LastHeartbeat time.Time           `json:"last_heartbeat"`
}

// PrepareRunRequest 将 Coordinator/RoleDMController 原本 ~8 次本机盘操作折叠为单次 RPC。
type PrepareRunRequest struct {
	ProjectID            string            `json:"project_id"`
	TaskID               string            `json:"task_id,omitempty"`
	Mode                 string            `json:"mode"` // "team" | "dm"
	ChatID               string            `json:"chat_id,omitempty"`
	RoleID               string            `json:"role_id"`
	RoleName             string            `json:"role_name"`
	Backend              string            `json:"backend"`
	ModelSource          string            `json:"model_source"` // "node_local" | "hub_dispatch"
	LocalProfileName     string            `json:"local_profile_name,omitempty"`
	HubProvider          *DispatchedModel  `json:"hub_provider,omitempty"` // 仅 API-Key Provider，严禁 OAuth
	StandingPrompt       string            `json:"standing_prompt"`
	StandingPromptSHA256 string            `json:"standing_prompt_sha256"`
	RoleKitSyncManifest  []RoleKitSyncItem `json:"role_kit_sync_manifest,omitempty"`
	MemorySyncDelta      []MemorySyncItem  `json:"memory_sync_delta,omitempty"`
	WorkspaceKind        string            `json:"workspace_kind"` // "git" | "non_git" | "none"
	WorkspacePath        string            `json:"workspace_path,omitempty"`
	WorktreeBranch       string            `json:"worktree_branch,omitempty"`
	BaseCommitSHA        string            `json:"base_commit_sha,omitempty"`
	SeedObjectSHA256     string            `json:"seed_object_sha256,omitempty"`
	RoleToken            string            `json:"role_token"`
	TaskToken            string            `json:"task_token,omitempty"`
	HubTeamAPIURL        string            `json:"hub_team_api_url"`
	PreviousSessionID    string            `json:"previous_session_id,omitempty"`
	PreviousSessionNode  string            `json:"previous_session_node,omitempty"`
}

type PrepareRunResult struct {
	WorkDir             string `json:"work_dir"`
	RoleHome            string `json:"role_home"`
	TokenFilePath       string `json:"token_file_path"`
	EffectiveSessionID  string `json:"effective_session_id,omitempty"` // 若切换过节点则清空
	GitStatusBefore     string `json:"git_status_before,omitempty"`
	StartupMemoryDigest string `json:"startup_memory_digest,omitempty"`
	ResolvedWorktreeSHA string `json:"resolved_worktree_sha,omitempty"`
}

// NodeProvider 抽象本地 node:local 与远端 Edge Node 的统一执行契约。
type NodeProvider interface {
	NodeID() string
	Capability(ctx context.Context) (*NodeCapabilitySummary, error)
	ValidateWorkspace(ctx context.Context, path string) (*WorkspaceProbeResult, error)
	PrepareRunContext(ctx context.Context, req *PrepareRunRequest) (*PrepareRunResult, error)
	EnsureSlotAndRun(ctx context.Context, req *RunDispatchRequest, onEvent func(RunStreamEvent)) (*RunDispatchResult, error)
	CancelRun(ctx context.Context, runID string, reason string) error
	FetchPreviewRefs(ctx context.Context, req *PreviewFetchRequest) (*PreviewFetchResult, error)
	RunGitVerify(ctx context.Context, req *GitVerifyRequest) (*GitVerifyResult, error)
	Doctor(ctx context.Context) (*NodeDoctorReport, error)
	TailLogs(ctx context.Context, req *LogTailRequest) ([]string, error)
	ListProcs(ctx context.Context) ([]ManagedProcInfo, error)
	ExportRunBundle(ctx context.Context, runID string) (*ExchangeUploadRef, error)
}
```

### 2.3 可插拔 `ObjectStore` 与 `DirectTransferStore`

```go
package exchange

// ObjectStore 定义 Exchange 对象存储的最小必需接口；Phase 2 仅内置 local 实现。
type ObjectStore interface {
	Driver() string // Phase 2: "local"；预留 "s3" | "seafile"
	Put(ctx context.Context, meta PutMeta, r io.Reader) (*StoredObjectMeta, error)
	Open(ctx context.Context, objectID string) (io.ReadCloser, *StoredObjectMeta, error)
	Head(ctx context.Context, objectID string) (*StoredObjectMeta, error)
	Delete(ctx context.Context, objectID string) error
	UsageStats(ctx context.Context) (*StorageUsage, error)
}

// DirectTransferStore 为未来 OSS/Seafile 预签直传预留的可选扩展接口（Phase 2 不实现）。
type DirectTransferStore interface {
	ObjectStore
	PresignPut(ctx context.Context, meta PutMeta, ttl time.Duration) (string, map[string]string, error)
	PresignGet(ctx context.Context, objectID string, ttl time.Duration) (string, error)
}
```

### 2.4 Hub `nodeHub` 与 Node `node-config.json` 配置模型

Hub 配置文件新增 `nodeHub` 块（默认关闭，绝不隐式把本地无鉴权 `apiListener` / `toolListener` 暴露到 `0.0.0.0`）：

```json
{
  "nodeHub": {
    "enabled": false,
    "bindHost": "100.64.x.x",
    "port": 9580,
    "tls": { "enabled": false, "certFile": "", "keyFile": "" },
    "allowedCIDRs": ["10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10"],
    "exchange": {
      "driver": "local",
      "rootDir": "",
      "quotaBytes": 10737418240,
      "warnPercent": 80,
      "defaultTTLHours": 168,
      "uploadGraceSeconds": 300
    },
    "gitRelay": {
      "enabled": true,
      "maxSeedUploadBytes": 268435456
    }
  }
}
```

Edge Node 独立使用 `<nodeStateDir>/node-config.json`，与 Hub 的 `daemon` 配置目录彻底分离（支持同一台机器上同时安装并运行 Hub 与 Edge Node 两个进程而不发生端口或文件锁碰撞）：

```json
{
  "nodeId": "win-dev-01",
  "displayName": "Windows-VS2022",
  "hubBaseURL": "http://100.64.0.10:9580",
  "nodeSecret": "<per-node-long-token>",
  "tlsInsecureSkipVerify": false,
  "stateDir": "<platform-app-data>/codex-remote-node",
  "workspaceRootDir": "D:\\work\\agent-workspaces",
  "heartbeatIntervalSec": 15,
  "maxConcurrentRuns": 4
}
```

---

## 3. `codex-remote node` CLI、配对引导、自启与自升级

### 3.1 `launcher.RoleNode` 子命令

在 [internal/app/launcher/role.go](../../internal/app/launcher/role.go) 注册 `RoleNode`（`codex-remote node <subcommand>`）：

| 命令 | 用途 | 关键行为 |
| :--- | :--- | :--- |
| `codex-remote node pair --hub <url> --token <pairing-token> [--node-id <id>]` | 一次性配对绑定 | 向 Hub `/api/node/v1/pair` 提交一次性 15 分钟有效 Pairing Token + 节点指纹；Hub 返回持久 `node_secret` 并写入 `node-config.json`（文件权限 `0600`） |
| `codex-remote node run [--config <path>]` | 前台常驻运行 | 建立 WS `/ws/node`、启动本地进程监管器、周期性上报心跳与无密钥 Profile 发现 |
| `codex-remote node install` / `uninstall` | 系统服务注册/卸载 | 复用 [internal/app/install](../../internal/app/install/autostart.go)，服务名固定为 **`codex-remote-node`**（区别于 Hub 的 `codex-remote`），Windows Task Scheduler / macOS LaunchAgent / Linux systemd user unit 均带独立日志目录 |
| `codex-remote node status` | 离线/在线本地诊断 | 检查 `node-config.json`、WS 连接状态、本机 5 后端二进制可发现性、磁盘剩余空间 |
| `codex-remote node doctor` | 执行本机自检 | 输出 JSON 诊断包（CLI 版本、Git 版本、`git-http-backend` 存在性、Proxy 环境、5 后端 CLI & 无密钥 Profile 列表） |

### 3.2 同机共存与远程升级边界

1. **同机共存（#30）**：若某台机器既作为临时 Hub 测试又启动 Edge Node，两者通过不同的 service name（`codex-remote` vs `codex-remote-node`）、不同的状态目录与 `node:local` 固定 ID 区分；Edge Node 禁止使用 `node:local` 作为自注册 `node_id`。
2. **远程 Harness / CLI 升级（#21）**：管理员在 Hub UI 点击对节点或某 Role 触发后端升级时，Hub 通过 WS RPC `node.harness.upgrade` 仅在目标节点已在线且无活跃任务时执行升级；Node 本身的二进制升级不走在线覆盖自杀，仅提示管理员或通过服务管理器触发重启。

---

## 4. 双通道线协议设计（WS 控制面 + LAN HTTP 数据面）

### 4.1 网络监听安全模型（#23）

Hub 在 [internal/app/daemon/entry.go](../../internal/app/daemon/entry.go) 中新增第 4 类监听器 **`nodeListener`**：
- 与 loopback 专属的 `toolListener`（`127.0.0.1:9502`）及本地免密 Admin UI 规则完全物理隔离。
- 所有 `nodeListener` 入站连接必须同时满足：
  1. `nodeHub.enabled == true`；
  2. 源 IP 命中 `nodeHub.allowedCIDRs`（默认 RFC1918 + Tailscale CGNAT `100.64.0.0/10`）；
  3. 除 `/api/node/v1/pair` 使用一次性 Pairing Token 外，所有 WS 与 HTTP 路由强制校验 `Authorization: Bearer <node_secret>` 与 `X-Node-ID`（常量时间比较 SHA-256 摘要）。
  4. 启用 `nodeHub.tls.enabled` 时强制 `wss://` + `https://`。

### 4.2 控制面：WebSocket `/ws/node`

采用带关联 ID 的全双工 JSON 信封（与现有 [relayws](../../internal/adapter/relayws/server.go) 解耦使用独立帧类型 `node.rpc.v1`）：

```json
{
  "v": 1,
  "type": "req | resp | event | ping | pong",
  "id": "uuid-or-seq",
  "method": "node.run.prepare",
  "node_id": "win-dev-01",
  "ts_ms": 1733210000000,
  "payload": {},
  "error": { "code": "NODE_OFFLINE", "message": "..." }
}
```

#### Hub ↔ Edge Node 核心 RPC 与事件清单

| 方向 | Method / Event | 用途 | 关键 Payload / 超时约束 |
| :--- | :--- | :--- | :--- |
| Node → Hub | `node.register` / `node.heartbeat` | 注册固定事实与心跳 | `os/arch/hostname/backends/local_profiles/agent_version/active_runs`；间隔 15s，45s 无心跳标为 `offline` |
| Hub → Node | `node.workspace.validate` | 校验节点本机路径（#07, #26） | `path` → `{exists, is_git, repo_root, head_sha, is_dirty, dirty_files}`（10s） |
| Hub → Node | `node.run.prepare` | 单次往返准备全部运行上下文（#24） | `PrepareRunRequest`（RoleHome/RoleKit/MemoryDelta/StandingPrompt/TokenFile/Worktree/Seed/Model）→ `PrepareRunResult`（30s，含大文件 Seed 下载） |
| Hub → Node | `node.run.start` / `node.run.cancel` | 启动/中止 Harness 子进程或复用 Warm Slot | `run_id`, `role_id`, `task_id`, `prompt`, `model_config`, `attachments`；支持幂等 `run_id` 去重 |
| Node → Hub | `node.run.stream` | 增量流式事件回传 | 仅回传精简结构化事件（`thinking`/`tool_use`/`final_message`/`turn_diff`/`token_usage`/`exit`），大文本/日志落本地后按需切片传 |
| Hub → Node | `node.preview.fetch_refs` | Step 1 产物预览与 Markdown 内联图批量拉取（#11, #12） | `base_dir`, `refs[{path, kind}]`, `max_bytes=10485760` → `{items[{path, status, mime, size, content_base64_or_exchange_id}]}`（20s） |
| Hub → Node | `node.git.verify` | 执行远端 `verify_commands` 并上报 git verify | `worktree_path`, `commands[]`, `timeout_sec` → `{passed, exit_code, head_sha, summary}` |
| Hub → Node | `node.harness.upgrade` | 升级本机指定 Harness CLI（#21） | `backend`, `target_version` → `{before, after, status}` |
| Hub → Node | `node.doctor` / `node.logs.tail` / `node.procs` / `node.run.bundle` | 跨机调试与排障（#22） | 日志按行/字节限流（默认最近 200 行，上限 256KB）；诊断包自动打包脱敏后上传 Exchange |
| Node ↔ Hub | `node.team.proxy_http` | **通用工具回调用隧道（可选/备用）**；默认由 Node 内 CLI 直接通过 LAN HTTP 访问 Hub `/api/team/v1/*` | 当仅允许单一 WS 出站口或需兼容无回调通道时，支持通过 WS 封装 `teamctl` 请求 |

### 4.3 数据面：LAN HTTP(S) `/api/node/v1/*`

Edge Node（包括其拉起的 `teamctl` 子进程与 Git 客户端）直接向 Hub `nodeListener` 发起受认证 HTTP 请求：

| HTTP 路由 | 鉴权方式 | 用途 | 大小与流控约束 |
| :--- | :--- | :--- | :--- |
| `POST /api/node/v1/pair` | 一次性 `pairing_token` | 节点配对换取持久 `node_secret` | 15 分钟 TTL，单次消费即作废 |
| `PUT /api/node/v1/exchange/objects` | `Bearer <node_secret>` + `TaskToken/RoleToken` | 流式上传产物或 Non-Git Seed 包到 `LocalCASStore` | 头带 `X-Content-SHA256`、`X-Project-ID`、`X-Scope`、`X-TTL-Hours`；配额超 100% 返回 **HTTP 507** |
| `GET /api/node/v1/exchange/objects/{id}` | `Bearer <node_secret>`（或 Hub 本机预览代理） | 流式下载 Exchange 对象，支持 `Range` | 下载后校验 CAS SHA-256 |
| `HEAD /api/node/v1/exchange/objects/{id}` | `Bearer <node_secret>` | 秒传去重检查（CAS 命中直接跳过上传） | 200 OK 返回元信息与大小 |
| `POST /api/node/v1/exchange/gc` | Admin API / Hub 内部调用 | 手动触发配额或 TTL 清理 | 强制保留 `uploadGraceSeconds=300` 内新建对象 |
| `/api/node/v1/git/{projectID}.git/*` | `Authorization: Bearer <node_secret>`（禁止 URL 内嵌凭证） | Hub Git Smart HTTP（`git-http-backend` CGI） | 仅允许 `refs/team/*` 推送；`refs/heads/main` 等受保护分支默认只读 |
| `ALL /api/team/v1/*`（在 `nodeListener` 上暴露的受控子集） | `Authorization: Bearer <task_or_role_token>` + `X-Node-ID` | 供远端机器的 `teamctl`（[cmd/teamctl](../../cmd/teamctl/main.go)）上报阶段/派活/写入共享记忆/查询文件 | 校验 `RoleToken`/`TaskToken` 所属项目及绑定节点与 `X-Node-ID` 一致，防止越权跨节点伪造 |

---

## 5. SQLite DDL、迁移与向后兼容契约

现有 [internal/app/team/store_test.go](../../internal/app/team/store_test.go#L62) 硬编码断言 `team.db` 为 `<= 12` 张表（目前恰好 12 张）。本设计在 [store_schema.go](../../internal/app/team/store_schema.go) 中新增 **3 张表**（总计升至 **15 张表**，Phase 1/2 同步更新 `store_test.go` 断言与 schema 注释），并在现有表通过 [store_migrate.go](../../internal/app/team/store_migrate.go) 的 `ensureColumnTx` 幂等追加列。

### 5.1 新增 3 张核心表 DDL

```sql
-- 13. 节点注册表（含系统保留内置的 node:local 记录）
CREATE TABLE IF NOT EXISTS nodes (
    id                  TEXT PRIMARY KEY,              -- e.g. 'node:local', 'win-dev-01'
    display_name        TEXT NOT NULL DEFAULT '',
    is_local            INTEGER NOT NULL DEFAULT 0,    -- 1 only for 'node:local'
    os                  TEXT NOT NULL DEFAULT '',
    arch                TEXT NOT NULL DEFAULT '',
    hostname            TEXT NOT NULL DEFAULT '',
    agent_version       TEXT NOT NULL DEFAULT '',
    secret_hash         TEXT NOT NULL DEFAULT '',      -- SHA-256 of node_secret (empty for node:local)
    backends_json       TEXT NOT NULL DEFAULT '[]',    -- JSON []string
    local_profiles_json TEXT NOT NULL DEFAULT '{}',    -- JSON map[string][]string (zero secrets)
    status              TEXT NOT NULL DEFAULT 'offline', -- 'online' | 'offline' | 'disabled'
    last_heartbeat_at   TEXT NOT NULL DEFAULT '',
    created_at          TEXT NOT NULL,
    updated_at          TEXT NOT NULL
);

-- 14. 项目在各节点上的独立工作区/本地锚点目录映射
CREATE TABLE IF NOT EXISTS project_node_workspaces (
    project_id          TEXT NOT NULL,
    node_id             TEXT NOT NULL,
    workspace_kind      TEXT NOT NULL DEFAULT 'git',   -- 'git' | 'non_git'
    local_root_path     TEXT NOT NULL DEFAULT '',      -- 节点本机真实路径（如 D:\repos\app）
    last_verified_sha   TEXT NOT NULL DEFAULT '',      -- Git 仓最近验证 SHA / 非 Git Seed SHA
    sync_status         TEXT NOT NULL DEFAULT 'ready', -- 'ready' | 'needs_sync' | 'dirty_blocked' | 'invalid'
    updated_at          TEXT NOT NULL,
    PRIMARY KEY (project_id, node_id),
    FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE,
    FOREIGN KEY (node_id)    REFERENCES nodes(id)    ON DELETE CASCADE
);

-- 15. Exchange CAS 对象元数据与生命周期控制表
CREATE TABLE IF NOT EXISTS exchange_objects (
    id                  TEXT PRIMARY KEY,              -- 'obj_<ulid>'
    sha256              TEXT NOT NULL,
    driver              TEXT NOT NULL DEFAULT 'local', -- Phase 2 fixed 'local'
    storage_key         TEXT NOT NULL,                 -- CAS relative path 'aa/bb/<sha256>'
    project_id          TEXT NOT NULL DEFAULT '',
    task_id             TEXT NOT NULL DEFAULT '',
    uploader_node_id    TEXT NOT NULL DEFAULT '',
    uploader_role_id    TEXT NOT NULL DEFAULT '',
    filename            TEXT NOT NULL DEFAULT '',
    mime_type           TEXT NOT NULL DEFAULT 'application/octet-stream',
    size_bytes          INTEGER NOT NULL DEFAULT 0,
    scope               TEXT NOT NULL DEFAULT 'artifact', -- 'artifact' | 'seed' | 'debug_bundle' | 'pinned'
    pinned              INTEGER NOT NULL DEFAULT 0,
    expires_at          TEXT NOT NULL DEFAULT '',      -- RFC3339; empty when pinned=1
    created_at          TEXT NOT NULL,
    deleted_at          TEXT NOT NULL DEFAULT ''       -- 非空表示已逻辑删除待物理清扫
);
CREATE INDEX IF NOT EXISTS idx_exchange_sha256 ON exchange_objects(sha256) WHERE deleted_at = '';
CREATE INDEX IF NOT EXISTS idx_exchange_gc     ON exchange_objects(pinned, expires_at) WHERE deleted_at = '';
CREATE INDEX IF NOT EXISTS idx_exchange_proj   ON exchange_objects(project_id, created_at) WHERE deleted_at = '';
```

### 5.2 现有表结构迁移字段（`ensureColumnTx`）

| 表名 | 新增列及默认值 | 语义说明 |
| :--- | :--- | :--- |
| `roles` | `node_id TEXT NOT NULL DEFAULT 'node:local'` | 静态绑定宿主机（N Roles → 1 Node） |
| `roles` | `model_source TEXT NOT NULL DEFAULT 'node_local'` | `'node_local'` \| `'hub_dispatch'` |
| `roles` | `local_profile_name TEXT NOT NULL DEFAULT ''` | 远端/本机无密钥 Profile 名称 |
| `roles` | `hub_provider_id TEXT NOT NULL DEFAULT ''` | 当 `model_source='hub_dispatch'` 时引用的 API-Key Provider ID |
| `roles` | `binding_generation INTEGER NOT NULL DEFAULT 1` | 每次 Bot ↔ Role 绑定/重绑递增，用于 fence 旧单聊回执卡片与遗留流事件 |
| `projects` | `primary_workspace_node_id TEXT NOT NULL DEFAULT 'node:local'` | 纯远端权威仓所属节点 ID（支持项目主仓仅在远端某节点上） |
| `projects` | `git_relay_bare_dir TEXT NOT NULL DEFAULT ''` | Hub 侧 Bare Relay Git 仓库路径 |
| `projects` | `seed_object_id TEXT NOT NULL DEFAULT ''` | 非 Git 项目最近一份只读 Seed 压缩包 `exchange_objects.id` |
| `tasks` | `assigned_node_id TEXT NOT NULL DEFAULT 'node:local'` | 任务真实派发落地时的目标节点快照 |
| `tasks` | `blocked_reason TEXT NOT NULL DEFAULT ''` | 群聊 `waiting_node` 等候原因或远端同步阻塞原因 |
| `tasks` | `artifact_refs_json TEXT NOT NULL DEFAULT '[]'` | 本任务产出注册的 `exchange://` 对象清单 |
| `role_executions` | `node_id TEXT NOT NULL DEFAULT 'node:local'` | 实际执行节点，用于检测“Role 迁机后 session 失效” |

此外，Role DM 持久化结构 `roleDMSessionRecord`（位于 [internal/app/daemon/team_role_dm_state.go](../../internal/app/daemon/team_role_dm_state.go#L14)）必须新增 `NodeID string` 字段：当检测到 `record.NodeID != "" && record.NodeID != role.NodeID` 时，自动作废旧的 `WorkDir` 与 `NativeSessionID`，在该 Role 的新节点上按干净会话重开，防止将 Linux session ID / 路径发给 Windows `--resume`。

---

## 6. Bot 双身份严格互斥、切入切换合同与离线私聊策略

### 6.1 路由总览（[internal/app/daemon/app_ingress.go](../../internal/app/daemon/app_ingress.go)）

```
Inbound Feishu Event (gateway_id)
 ├── 查询 teamStore: gateway_id 是否绑定到有效 Role？
 │    ├── 未绑定（自由工作台 Bot）:
 │    │     ├── 仅支持 Hub node:local；保留传统单聊 orchestrator
 │    │     ├── 允许 /mode、/*profile 临时切 Harness/模型，禁止或忽略任何“切机器”指令
 │    │     └── 独立使用原单聊工作区与选型存储
 │    └── 已绑定（Role 同事 Bot）:
 │          ├── 群聊 → Team Group Ingress (Coordinator / Task / WaitingNode / Direct)
 │          └── 私聊 → Team Role DM Controller（即使 DirectChatEnabled=false 也只回提示卡，绝不退回自由单聊）
 │                ├── /mode, /*profile, /workspace(自由单聊式) → 返回禁止提示：“该机器人已绑定团队角色 [<RoleName>]，模型与机器由团队统一托管”
 │                └── 目标 Role 所在节点状态 == offline？
 │                      └── 是 → 立即返回红色/黄色“节点离线拒绝卡片”，不创建 Task、不入队、不自动补跑
```

### 6.2 自由单聊 Bot → 绑定为 Role 的切换合同（Cutover & Fencing）

当用户在 Admin UI 将一个**曾经在自由单聊模式运行过**的 Bot（`gateway_id`）绑定为团队某 `Role` 时：
1. **UI 显式确认门禁**：后端 `HandleAdminTeamRoleUpsert`（[internal/app/daemon/admin_team.go](../../internal/app/daemon/admin_team.go)）检查该 `gateway_id` 历史是否已有自由单聊绑定/活动会话记录；若有且请求未携带 `confirmResetSingleChat: true`，返回 HTTP 409 与冲突摘要（旧工作区路径、未归档会话数），前端弹出确认弹窗。
2. **物理磁盘保留原则**：确认后**保留**磁盘上原始 CLI 转录文件（`~/.codex/sessions`、`~/.claude/projects` 等）不删除，以便追溯或未来人工查阅。
3. **控制面状态清理与隔离**：
   - 清空该 `gateway_id` 在 `orchestrator` 中的当前选中工作区/模式覆盖状态、pending 交互队列与自由单聊 active run 指针；
   - 新建/更新 `Role` 时将 `binding_generation = binding_generation + 1`；
   - 任何来自该 Bot 旧单聊时代的异步卡片回调、定时追问或延迟回包若携带旧 `binding_generation`（或未带生成号），网关层直接丢弃或回复“会话已切换为团队角色，原交互按钮已失效”，实现严格 Fencing。

---

## 7. 5 后端跨机物化矩阵与模型/凭据隔离策略

### 7.1 双模式模型解析规则

1. **解析入口**：[internal/app/daemon/team_runtime_profiles.go](../../internal/app/daemon/team_runtime_profiles.go) 与 [internal/app/daemon/admin_model_discovery.go](../../internal/app/daemon/admin_model_discovery.go) 拆分：
   - **`node_local`**：由 Edge Node 心跳上报本机已配置的无密钥 Profile 名列表；运行前 Node 按本机 `~/.codex`、`~/.claude` 等原生方式拉起。Hub **只存储 Profile 名**，不读取也不下发远端密钥。
   - **`hub_dispatch`**：Admin UI 选择仅限用户在 [internal/config/model_providers.go](../../internal/config/model_providers.go) 手工录入 API-Key 的 Custom `ModelProvider`。
2. **OAuth 硬禁止（UI + 服务端 Fail-Closed）**：
   - Hub 侧通过 [app_mcp_oauth.go](../../internal/app/daemon/app_mcp_oauth.go) 及各状态包发现的本机 OAuth/订阅凭据（包括 Codex ChatGPT OAuth、Claude Code Subscription OAuth、Antigravity 本机 OAuth 账号池、OpenCode OAuth）**严禁出现在团队模型下发下拉列表**。
   - `RoleUpsert` 与 `PrepareRunContext` 服务端二次强校验：若 `model_source == "hub_dispatch"` 但目标 Provider 属于 OAuth/本机登录衍生类型或 `api_key == ""`，直接拒绝并返回明确错误码 `ERR_OAUTH_DISPATCH_FORBIDDEN`。

### 7.2 5 后端 Edge Node 侧运行态物化矩阵

在 `internal/app/node` 执行 `PrepareRunContext` + `EnsureSlotAndRun` 时，针对 5 种后端按以下矩阵物化运行配置：

| Backend | RoleHome 物理隔离方式 | `node_local` 启动方式 | `hub_dispatch` 下发方式（仅 API-Key） | Warm Pool & Reap |
| :--- | :--- | :--- | :--- | :--- |
| **`codex`** | Node 生成独立 `<roleHome>/codex-home` 并物化 `config.toml`、`auth.json`、`CODEX_HOME`（对照 [app_headless_codex_profile.go](../../internal/app/daemon/app_headless_codex_profile.go)） | 若选定本机 Profile，由 Node 解析本机 `codexstate` 生成只含选定 Profile 的隔离运行环境 | 在 `<roleHome>/codex-home` 下生成指向 `base_url` 与 `api_key` 的临时 `config.toml`/`auth.json`（只读 `0600`，不污染 Node 全局 `~/.codex`） | 仅在 Node 本机进程内复用/Reap（不再由 Hub 调本地 PID kill） |
| **`claude`** | 独立 `<roleHome>/claude-settings.json` 与独立 `CLAUDE_CONFIG_DIR`（对照 [app_headless_claude_profile.go](../../internal/app/daemon/app_headless_claude_profile.go)） | 使用 Node 本机 Claude 原生 CLI + 指定本机 Profile 名；StandingPrompt 通过 `--append-system-prompt-file` 注入 | 通过进程级 env（`ANTHROPIC_BASE_URL`、`ANTHROPIC_AUTH_TOKEN`、`ANTHROPIC_MODEL`）与独立 `settings.json` 传入 | Node 本地 `CarrierPool` 隔离 |
| **`opencode`** | 独立 `<roleHome>/opencode` (`XDG_DATA_HOME` / `XDG_CONFIG_HOME`) | 使用 Node 本机 `opencode` 默认或本机 Profile 模型（对照 [opencodestate](../../internal/opencodestate)） | 写入隔离目录 `opencode.jsonc` 自定义 Provider（含 `apiKey`、`baseURL`、`model`） | Node 本地 Slot |
| **`deepseek`** | 独立 `<roleHome>/deepseek`（对照 [team_runtime_deepseek.go](../../internal/app/daemon/team_runtime_deepseek.go)） | Node 本机已配 API Key + 模型 | 下发 DeepSeek-compatible API-Key/BaseURL/Model 到独立 env（无 OAuth 问题） | Node 本地进程管理 |
| **`antigravity`** | 独立 `<roleHome>/antigravity`（对照 [antigravitystate](../../internal/antigravitystate)） | **仅支持 `node_local`**（使用 Node 本机已登录 Antigravity/IDE 环境 + `team_antigravity_rules.go` 等规则同步） | **强制禁止 `hub_dispatch`**（Antigravity 依赖本地网关/OAuth，不通过网络下发凭据；UI 禁用 + 服务端拦截） | Node 本地桌面/无头会话隔离 |

> 注：所有远端 Role 的 `teamctl` 二进制及 [internal/app/wrapper/app_child_mcp.go](../../internal/app/wrapper/app_child_mcp.go) 注入的 MCP 配置，均由 Edge Node 本机在 `PrepareRunContext` 时自动物化到本地 `<roleHome>/bin/teamctl`（Windows 带 `.exe`）与角色专用 MCP 配置，URL 指向 `HubTeamAPIURL`（并自动附带 `X-Node-ID` 与 `TaskToken`/`RoleToken`）。

---

## 8. 可插拔文件交换区（Exchange）、CAS 并发保护与三层防膨胀

### 8.1 Phase 2 存储实现：`LocalCASStore`

- 物理路径：`<exchange.rootDir>/blobs/<sha256[0:2]>/<sha256[2:4]>/<sha256>`，写入先落 `<exchange.rootDir>/tmp/<ulid>`，流式校验 `sha256` 匹配后 `os.Rename` 原子提交。
- 去重逻辑：先查 `exchange_objects` 是否存在同 `sha256` 且未删除记录；若存在且磁盘 blob 完整，则复用同一 `storage_key`（CAS 引用计数由未软删 `exchange_objects` 行数决定）。

### 8.2 CAS 上传与 GC 并发竞态保护（关键不变量）

为了防止“Node A/B 并发上传同一 `sha256` 恰好撞上 GC 删除旧无引用文件”的数据丢失：
1. **写前占位事务**：收到上传请求（或秒传 `HEAD` 命中）时，**先在 `team.db` 单事务内插入 `exchange_objects` 行**（即便 blob 已存在也立即拥有一行活跃数据库引用）。
2. **GC 宽限期与两阶段删**：
   - **宽限期（5 分钟）**：GC 只扫描 `created_at < now - 300s` 且 `pinned = 0` 且 `expires_at <= now` 的记录。
   - **数据库标记软删**：在 `team.db` 事务中更新 `deleted_at = now`（仅当不存在其他 `deleted_at == ''` 且同 `sha256` 的行时，才把 `storage_key` 放入待删列表）。
   - **物理清理二次复核**：物理 `os.Remove` 之前再次按 `storage_key` 查询 `SELECT COUNT(*) FROM exchange_objects WHERE storage_key=? AND deleted_at=''`，归零方才删盘。

### 8.3 `teamctl exchange` 扩展命令与三层清理机制

在 [cmd/teamctl/main.go](../../cmd/teamctl/main.go) 与 [internal/app/team/tool_api.go](../../internal/app/team/tool_api.go) 新增：
- `teamctl exchange put <path> [--scope artifact|seed|pinned] [--ttl 168h]`：Edge Node 通过 Hub HTTP Data Plane 上传文件，返回 `exchange://obj_<ulid>` URI（附 `sha256`、`size_bytes`、`expires_at`）。
- `teamctl exchange get <exchange-uri> [--out <dir>]`：流式拉取到本地。
- `teamctl exchange ls [--project <id>]` / `teamctl exchange rm <exchange-uri>` / `teamctl exchange pin <exchange-uri>`。

**三层强制清理防膨胀**：
1. **默认 TTL 与后台 GC**：`artifact` 默认 7 天过期，`debug_bundle` 72 小时，`seed` 在被新版本替换 24 小时后过期，`pinned` 永久保留（需显式置位并计入配额）。后台 ticker 每 15 分钟扫盘。
2. **`storage-hygiene` 技能 + 检查点强制触发**：
   - 将仓库级轻量清理技能模板写入 Role Standing Prompt 默认工具契约；
   - Role 完成 Milestone / Turn 收尾或上传新版本同名产物时，必须清理个人临时中间包或将旧草案 `exchange rm`。
3. **配额阶梯告警与 HTTP 507 反压**：
   - 总用量达到 `quotaBytes * 80%`（默认 10GB 中的 8GB）时：Admin UI 亮黄灯提示、群聊通知卡片预警，并触发自动清扫所有已软删及超期对象；
   - 达到 `100%` 时：`PUT /api/node/v1/exchange/objects` 直接返回 **HTTP 507 Insufficient Storage**（不静默丢数据，阻断非关键新上传，仅允许删除和 `pinned` 解绑）。

---

## 9. 跨机 Git Relay 与非 Git Seed/产物协同

### 9.1 跨机 Git 工作流（纯远端权威仓 + Zero-Leak 鉴权）

彻底废弃 [internal/app/team/worktree.go](../../internal/app/team/worktree.go) 隐含的“所有人共享同一 `.git` 目录创建 worktree”假设，改造为 **Hub Bare Git Relay**：

1. **项目工作区绑定扩展（支持 `<node_id>:<path>`）**：
   - [admin_team.go](../../internal/app/daemon/admin_team.go) 与 [feishu_ingress.go](../../internal/app/team/feishu_ingress.go) 的 `/workspace` 命令扩展为同时识别本地绝对路径（归属 `node:local`）与 `<node_id>:<path>`（例如 `win-dev-01:D:\repos\client`）。
   - 验证逻辑路由到目标节点的 `NodeProvider.ValidateWorkspace`（不再在 Hub 盘上调用 `os.Stat`）。
2. **纯远端权威仓冷启动（#26）**：
   - 当 `projects.primary_workspace_node_id != 'node:local'`（仓库实体只在 Windows 或 Mac 某台机器，Hub 上原本无代码）时：
   - 绑定瞬间 Hub 在 `<teamDataDir>/git-relay/<projectID>.git` 初始化一个裸仓库（Bare Repo）；
   - 通过目标 Edge Node 将本地当前 clean HEAD（若 dirty 则拒绝绑定或按策略先提醒提交）推送到 Hub Bare Repo 的 `refs/team/base`；此后 Hub 成为团队跨机同步的中枢 `refs/team/*` 权威交换点。
3. **跨 OS `git-http-backend` 与零泄露 Auth（#29）**：
   - Hub 启动时通过 `git --exec-path` 动态定位当前系统上的 `git-http-backend`（或 Windows 下 `git-http-backend.exe`），利用 Go 标准库 `net/http/cgi` 在 `nodeListener` 的 `/api/node/v1/git/{projectID}.git/*` 路由中提供 Smart HTTP 服务（配合 per-project 读写锁防止多节点并发 `git push` / `git gc` 冲突）。
   - **鉴权严禁写入 `.git/config` URL**：Edge Node 执行任何 fetch/push 时均通过单次命令参数注入：
     ```
     git -c http.extraHeader="Authorization: Bearer <node_secret>" fetch origin refs/team/*:refs/team/*
     ```
     同时在子进程清理环境变量中的无关敏感头，确保 `.git/config` 中只保存无凭证的 `http://<hub>/api/node/v1/git/<projectID>.git`。
4. **节点本地 Worktree 创建与 Task 并发校验**：
   - 节点本地维护一个单项目共享镜像 clone（位于 `<node.workspaceRootDir>/<projectID>/mirror.git`），为本机跑在该项目上的每个 Role/Task 从 `mirror.git` 派生本地隔离的 `git worktree`；
   - [internal/app/team/task_concurrency.go](../../internal/app/team/task_concurrency.go) 在跨节点派发时记录 `project_node_workspaces.last_verified_sha`，不再在 Hub 上对远端目录做 `os.SameFile` 判定（#09）。
   - 节点切换或 Task 重派到新节点时（#28），若发现已有分支未推上 `refs/team/tasks/<task_id>`，新节点仅从 `refs/team/base` 起分支并显式上报 `blocked_reason`。

### 9.2 非 Git 工作区与目录共享边界

对于无 Git 的项目（例如美术资产、二进制构建输出、Windows 独立工程）：
- **Seed 同步**：项目绑定非 Git 主目录时，由主目录所在 Node 打包当前受 `.fsignore` / 默认过滤规则（排除 `node_modules`、`target`、`.git`、`*.tmp`）后的只读快照并上传 `LocalCASStore`（受 `gitRelay.maxSeedUploadBytes = 256MB` 限制，超大资产强制走按需 `exchange put` 引用）。
- **单向/增量交付**：每个角色在各自节点拥有独立 `<nodeWorkspace>/<projectID>/<roleID>` 目录工作；交付给其他同事或 Leader 的二进制、截图、报告等一律通过 `teamctl exchange put` 发布为 `exchange://` 引用，不搞双向透明文件夹同步（规避跨 OS 锁文件、大小写敏感及大体积同步灾难）。

---

## 10. 最终块预览（10MB / 内联图 / Turn Diff）与跨机调试闭环

### 10.1 Final Block Preview 与 Markdown 内联图片（#11, #12）

保留 [internal/adapter/feishu/preview/final_block_preview.go](../../internal/adapter/feishu/preview/final_block_preview.go) 与 [web_preview_render.go](../../internal/adapter/feishu/preview/web_preview_render.go) 现有的 **“两阶段 Plan / Publish”架构**，只改造 Step 1（资源嗅探与采集）使其支持跨节点：

1. **Hub 侧解析引用**：Edge Node 回传 Final Message 文本与 Turn Diff 原始改动列表后，Hub 运行现有的 Markdown AST/路径提取（`markdown_preview_rewrite.go` 等），识别：
   - 文末/正文中指向本地绝对或相对路径的文本、图片、视频产物；
   - Markdown 相对图片引用（如 `![架构图](./out/arch.png)`）；
   - Turn Diff 锚点所指向的变更文本/图片（`turn_diff_preview_anchor.go`）。
2. **批量回取 `node.preview.fetch_refs`（Step 1）**：
   - Hub 计算每个引用在节点上的逻辑路径（严禁路径穿越 WorkDir/允许白名单之外），打包发给目标节点 `node.preview.fetch_refs`（单个文件硬上限 **`10MB`**，整批上限 `25MB`）。
   - 对 **`<= 10MB`** 且可读的预览文件与 Markdown 内联图：Node 读取并回传字节（或超 1MB 自动走临时短生命周期 HTTP 拉取），Hub 落盘到临时 preview cache 后交由 Step 2 正常执行飞书图片/文件上传、Markdown 图片 `img_key` 重写或 Web Preview 静态包冻结与 `externalaccess` 展示。
   - 对 **`> 10MB`** 的大产物（如安装包、长视频、大型设计源文件）：Node 仅做 `stat` 并自动调用 Exchange 上传，返回 `exchange://obj_...`，Hub 在最终飞书卡片将其渲染为 **Exchange 下载签名链 / 卡片摘要**，**不在节点与 Hub 间强拉原始字节用于预览**。
3. **跨节点卡片操作降级定位**：[internal/app/team/feishu_card_preview.go](../../internal/app/team/feishu_card_preview.go) 若无法在 Hub 本地 `os.Stat` 到文件，按 `task.assigned_node_id` / `role.node_id` 自动转走 `exchange_objects` 或 `node.preview.fetch_refs`，不再因为 Hub 本机找不到盘而返回文件不存在。

### 10.2 跨机调试、排障与端侧端口预览（#22, #18）

| 能力 | 实现方案 | 安全与限流边界 |
| :--- | :--- | :--- |
| **一键跨机自检** | Admin UI 节点详情与飞书管理命令调用 `NodeProvider.Doctor` | 返回 OS/Harness 可用性、Git HTTP 连通测试、磁盘余量、代理捕获状态 |
| **实时日志查看** | Hub Admin UI 通过 WS `node.logs.tail` 拉取目标节点及特定 `run_id` 日志 | 默认最近 200 行、最大 256KB；按 `devtrace` 规范自动脱敏密钥 |
| **一键打包诊断包** | `node.run.bundle` 采集最近运行参数、stdout/stderr 尾部、Git 状态、`doctor` 输出为 zip 推入 Exchange（`scope=debug_bundle`，72h TTL） | 严禁把 `node_secret` 或注入的 API-Key 原文打入包内 |
| **远端 Web/UI 端口预览（#18）** | Edge Node 上本地启动了调试服务（如 `127.0.0.1:5173`）时，允许通过 `/ws/node` 开一条受限的 HTTP 字节代理流到 Hub [externalaccess](../../internal/externalaccess/service.go)，由 Hub 统一生成带鉴权的外部访问预览 URL | 仅限绑定到白名单端口且由当前运行 Task 声明的本地服务，禁用任意内网主机 SSRF |

---

## 11. 全仓 30 项单机耦合审计全表（Audit Index）

第 1-3 轮代码审计共定位出以下 30 处“隐含在本机执行”的耦合点及对应的最终改造归宿：

| # | 耦合点名称 | 源码位置 | 原单机假设 | 跨机解决方案 | 目标 Phase |
| :- | :--- | :--- | :--- | :--- | :--- |
| 01 | 团队工作区盘路径强校验 | [admin_team.go](../../internal/app/daemon/admin_team.go#L372), [feishu_ingress.go](../../internal/app/team/feishu_ingress.go#L549) | Hub 直接 `os.Stat` 判断项目根目录是否存在 | 解析 `<node_id>:<path>`，路由至 `NodeProvider.ValidateWorkspace` | P1 / P3 |
| 02 | 跨机 Git Worktree 共享假设 | [worktree.go](../../internal/app/team/worktree.go) | 假设所有角色从同一 Hub 本地仓库 `git worktree add` | Hub Bare Git Relay + Smart HTTP CGI + 各节点本地镜像派生 worktree | P2 / P3 |
| 03 | 角色本地隔离主目录（RoleHome） | [coordinator.go](../../internal/app/team/coordinator.go), [memory_home.go](../../internal/app/team/memory_home.go) | 在 Hub 本机直接创建 `RoleHome`、`RoleKit`、Memory 与 `StandingPrompt` | `PrepareRunRequest` 下发摘要与增量，由 Edge Node 本机物化 | P2 |
| 04 | `teamctl` 与 Token 文件落盘 | [cli_wrapper.go](../../internal/app/team/cli_wrapper.go), [coordinator.go](../../internal/app/team/coordinator.go) | 假设 `teamctl` 与 `127.0.0.1:9502` 同机直通且 token 写在本机盘 | Node 物化跨平台 `teamctl`（`.exe`），经 `nodeListener` 访问 `/api/team/v1/*` | P2 |
| 05 | Warm Carrier Pool 进程与目录复用 | [team_runtime_pool.go](../../internal/app/daemon/team_runtime_pool.go), [carrier_pool.go](../../internal/app/team/carrier_pool.go) | Hub 用 `os.SameFile` 判断 worktree 一致性并在本机复用进程 | Slot 与 `CarrierPool` 下沉至各 `NodeProvider` 实例内自治 | P2 |
| 06 | RoleDM 持久化目录与跨机恢复 | [team_role_dm.go](../../internal/app/daemon/team_role_dm.go), [team_role_dm_state.go](../../internal/app/daemon/team_role_dm_state.go#L14) | DM 会话状态不带 `node_id` 盲目 `--resume` 原 `WorkDir`/`NativeSessionID` | `roleDMSessionRecord` 加 `NodeID`；跨节点切换时自动清空旧 session 并重开 | P1 / P2 |
| 07 | MCP Bridge 与子进程工具路径 | [app_child_mcp.go](../../internal/app/wrapper/app_child_mcp.go), [tool_service.go](../../internal/app/daemon/tool_service.go) | 默认子进程连接本机 `127.0.0.1` MCP 与工具服务 | Node 为运行容器生成本机 loopback MCP bridge，远端业务回调转发 Hub | P2 |
| 08 | Standing Prompt 哈希刷新检查 | [standing_prompt.go](../../internal/app/team/standing_prompt.go), [standing_refresh.go](../../internal/app/team/standing_refresh.go) | Hub 直接读本机文件对比 prompt/memory 变化 | 折叠进入 `PrepareRunContext` RPC 增量下发与摘要校验 | P2 |
| 09 | Task 并发同目录判重锁 | [task_concurrency.go](../../internal/app/team/task_concurrency.go) | 使用本机文件路径规整与 `os.SameFile` 判断路径冲突 | 改为 `(node_id, canonical_path)` 二元组判重；跨机任务不共享物理锁 | P1 / P3 |
| 10 | Headless 进程清理（PID Reap） | [app_headless_reap.go](../../internal/app/daemon/app_headless_reap.go) | Hub 读取 PID 后在本机直接向系统发信号强杀 | PID 归属所在 `NodeProvider`；Hub 通过 `node.run.cancel` 下令由 Node 杀进程 | P2 |
| 11 | Final Block 产物识别与提取 | [final_block_preview.go](../../internal/adapter/feishu/preview/final_block_preview.go), [markdown_preview_rewrite.go](../../internal/adapter/feishu/preview/markdown_preview_rewrite.go) | Hub Step 1 直接对文本里的文件/图片路径执行本机 `os.ReadFile` | Hub 识别路径后经 `node.preview.fetch_refs`（`<=10MB`）回拉，再跑 Step 2 上传飞书 | P3 |
| 12 | Turn Diff 锚点与 Web Preview 冻结 | [turn_diff_preview_anchor.go](../../internal/adapter/feishu/preview/turn_diff_preview_anchor.go), [web_preview_render.go](../../internal/adapter/feishu/preview/web_preview_render.go) | Hub 读取本机 diff 目标文件构建 Web Preview 静态产物 | Diff 目标经 `fetch_refs` 拉取预览片段后仍在 Hub 统一渲染与托管 | P3 |
| 13 | 入站飞书附件落盘与发送校验 | [app_inbound_file.go](../../internal/app/daemon/app_inbound_file.go), [app_send_file.go](../../internal/app/daemon/app_send_file.go), [feishu_card_preview.go](../../internal/app/team/feishu_card_preview.go) | 用户发给 Bot 的文件只存 Hub 本机；回发时只认 Hub 本机路径 | Role 绑定远端节点时，入站文件入 Exchange 并随 `PrepareRun` 拉取；卡片预览走降级回源 | P2 / P3 |
| 14 | 非 Git 共享资料与云文档混合传递 | [doc_delivery.go](../../internal/app/team/doc_delivery.go), [feishu_outbox.go](../../internal/app/team/feishu_outbox.go) | 临时大文件和跨团队产物流转依赖 Hub 本机目录或直接塞飞书云盘 | 统一抽象 `exchange://`（Local CAS）承载大产物/中间件，云文档保持汇报交付 | P2 |
| 15 | 5 后端运行配置解析与隔离 | [team_runtime_profiles.go](../../internal/app/daemon/team_runtime_profiles.go), [codexprofile/runtime_resolver.go](../../internal/app/codexprofile/runtime_resolver.go) | 假设直接在 Hub `~/.codex` / `~/.claude` 等目录探测与拼接环境 | 解耦“Model 决定”与“Node 侧物化”，详见第 7 节 5 后端矩阵 | P2 |
| 16 | 模型发现与 OAuth 混用风险 | [admin_model_discovery.go](../../internal/app/daemon/admin_model_discovery.go), [admin_antigravity_models.go](../../internal/app/daemon/admin_antigravity_models.go), [app_mcp_oauth.go](../../internal/app/daemon/app_mcp_oauth.go) | 默认把本机所有 OAuth、订阅态及全局 Profile 一并列出并可执行 | UI 与后端严格剥离 OAuth；远端只许 `node_local`（无密钥名）或 API-Key `hub_dispatch` | P2 |
| 17 | 单聊历史面板与线程发现 | [app_thread_history.go](../../internal/app/daemon/app_thread_history.go), [persisted_thread_catalog.go](../../internal/app/daemon/persisted_thread_catalog.go), [desktop_session.go](../../internal/app/daemon/desktop_session.go) | 仅扫描 Hub 宿主机原生 session 文件与桌面会话 | Role 绑定 Bot 历史从 `team.db` (`role_executions`) 聚合，自由单聊仍只扫 Hub 本机 | P3 |
| 18 | 外部预览服务本地回环约束 | [web_preview.go](../../internal/app/daemon/web_preview.go), [externalaccess/service.go](../../internal/externalaccess/service.go) | 仅能代理 Hub 本机文件或 `127.0.0.1` 本地开发服务器 | 支持经 `/ws/node` 隧道受控反代 Node 声明的白名单端口回 Hub 暴露 | P4 |
| 19 | 视觉/视频工具路径假设 | [tool_vision.go](../../internal/app/daemon/tool_vision.go), [tool_service_video.go](../../internal/app/daemon/tool_service_video.go), [app_vision_assist_prompt.go](../../internal/app/daemon/app_vision_assist_prompt.go) | 假设待分析图片/视频必在 Hub 磁盘路径可读 | Edge Node 侧需传入 `exchange://` 或通过 `fetch_refs` 拉取后再送视觉工具 | P3 |
| 20 | 本机二进制与环境可用性探测 | [profile_native_availability.go](../../internal/app/daemon/profile_native_availability.go), [admin_runtime_requirements.go](../../internal/app/daemon/admin_runtime_requirements.go), [headless_env.go](../../internal/app/daemon/headless_env.go) | 只检查 Hub 本机有哪些 CLI 可执行及代理环境变量 | 探测逻辑迁入 Edge Node 上报 `NodeCapabilitySummary`；代理环境在各节点独立捕获恢复 | P1 / P2 |
| 21 | 后端 Harness 自升级控制 | [app_backend_upgrade.go](../../internal/app/daemon/app_backend_upgrade.go), [team_runtime_upgrade.go](../../internal/app/daemon/team_runtime_upgrade.go) | 只在本机执行 npm/brew/官方升级脚本 | 通过 `node.harness.upgrade` RPC 在指定远端节点空闲时升级 | P4 |
| 22 | 日志调试、清理器与诊断流 | [debuglog/raw.go](../../internal/debuglog/raw.go), [cleaner.go](../../internal/app/team/cleaner.go), [admin_storage_images.go](../../internal/app/daemon/admin_storage_images.go) | 只检查与清理 Hub 本机日志和缓存图片 | 增加 `node.doctor`、`node.logs.tail`、`node.procs`、`node.run.bundle` 远程诊断 | P4 |
| 23 | Hub Loopback 监听无鉴权隐患 | [entry.go](../../internal/app/daemon/entry.go), [admin.go](../../internal/app/daemon/admin.go) | 本地 `apiListener` / `toolListener` 对 `127.0.0.1` 默认免鉴权便利化 | **独立新增 `nodeListener`**（CIDR + Bearer + 可选 TLS），绝不开放原有 loopback 监听器到 `0.0.0.0` | P1 |
| 24 | 启动前多跳本地 I/O 链路 | [coordinator.go](../../internal/app/team/coordinator.go), [team_role_dm.go](../../internal/app/daemon/team_role_dm.go) | Launch 前顺序执行约 8 次零散盘读写与状态检查 | **合并为单次 `PrepareRunContext` WS RPC**，保障 LAN/Tailscale 派单首字延迟 | P2 |
| 25 | `team.db` 12 表强上限测试 | [store_schema.go](../../internal/app/team/store_schema.go), [store_test.go](../../internal/app/team/store_test.go#L62) | 单元测试硬断言数据库总表数 `<= 12` | 随着新增 `nodes` / `project_node_workspaces` / `exchange_objects` 调整上限为 `<= 15` | P1 |
| 26 | 纯远端权威仓库无法入库 | [admin_team.go](../../internal/app/daemon/admin_team.go), [workspace_guard.go](../../internal/app/team/workspace_guard.go), [app_git_workspace_import.go](../../internal/app/daemon/app_git_workspace_import.go) | Hub 上不存在该路径即无法创建团队项目 | 引入 `projects.primary_workspace_node_id`，支持由远端节点逆向推送初始化 Hub Bare Relay | P3 |
| 27 | 单聊工作区挑选器与上下文误用 | [service_path_picker.go](../../internal/core/orchestrator/service_path_picker.go), [workspace_surface_context.go](../../internal/app/daemon/workspace_surface_context.go) | 允许单聊工作台随地挑任意路径及切状态，与已绑定 Role Bot 混跑 | Bot 双身份严格互斥 + `binding_generation` 卡片 Fencing + `confirmResetSingleChat` | P1 |
| 28 | 跨节点迁移 Role/Task 后 Session 错配 | [models.go](../../internal/app/team/models.go), [team_role_dm_state.go](../../internal/app/daemon/team_role_dm_state.go) | 变更任务或 Role 所在节点后，仍尝试携带旧节点 `NativeSessionID` 和 `WorkDir` | 在 `role_executions` 与 `roleDMSessionRecord` 持久 `node_id`，跨机自动丢弃旧 session 开新会话 | P1 / P2 |
| 29 | 跨 OS Git CGI 与凭证落盘泄露 | [gitmeta.go](../../internal/core/gitmeta/gitmeta.go), [review_context.go](../../internal/core/gitmeta/review_context.go) | 未内置跨域受控 Git HTTP 服务；传统 remote URL 内嵌凭证易泄露 | `git --exec-path` 驱动 `git-http-backend` CGI + 每次命令临时传 `-c http.extraHeader` | P3 |
| 30 | 同机双开 Hub 与 Node 服务冲突 | [autostart.go](../../internal/app/install/autostart.go), [windows_service.go](../../internal/app/install/windows_service.go) | 默认所有部署均以同一 `codex-remote` 服务名及单一 config 目录自启 | Node 服务固定 `codex-remote-node` 与独立 `node-config.json` / `<nodeStateDir>` | P1 |

---

## 12. 安全、故障恢复、时钟与并发不变量

实施阶段必须把以下不变量作为红线写入单元测试与集成测试：

1. **凭据零扩散与 OAuth 零出站不变量**：
   - Hub 绝对禁止把任意 OAuth Refresh/Access Token、飞书 `AppSecret`、Cloudflare 隧道凭证下发至任何 Edge Node；
   - Edge Node 本机已登录 Profile 只允许向 Hub 上报 `ProfileName`（`string`），严禁读取回传 Secret 字段；
   - Git 凭证仅以短寿命进程参数 `-c http.extraHeader="Authorization: Bearer ..."` 注入单条子进程命令，禁止持久化进 `.git/config` 或命令行日志文件（[internal/debuglog/raw.go](../../internal/debuglog/raw.go) 必须对 `Bearer` 脱敏）。
2. **端口隔离不变量**：`nodeHub.enabled=false` 时不打开 `nodeListener`；即便开启，未经 CIDR + `Bearer <node_secret>` 双校验，不得触及任何 `/api/node/v1/*` 或 `/api/team/v1/*`。
3. **跨节点断网/重启状态恢复不变量**：
   - Edge Node 断线超过 45s 后 `nodes.status` 翻为 `offline`：
     - Role DM 立即返回拒绝卡（绝不静默排队）；
     - 群聊中 `running` 任务在心跳超时宽限后标为 `node_disconnected`（允许 Leader 重试/切角色或等重连续跑）；`waiting_node` 任务待节点重连发送 `node.register` 后由 Coordinator 按优先级逐个拉起。
   - **幂等派发**：`node.run.start` 携带全局唯一 `run_id`，Edge Node 在断线瞬时重连期间若收到重复同 `run_id` 请求直接返回已有进程句柄，不重复拉起两个相同任务。
4. **时钟偏移免疫不变量**：节点与 Hub 间禁止依据客户端系统时间戳比较谁更新；所有 `expires_at`、`last_heartbeat_at` 判定、`deleted_at` 及 CAS 5 分钟 GC 宽限期，**100% 采用 Hub 侧单调/UTC 服务端时间计算**。
5. **跨 OS 路径隔离不变量**：所有路径持久化到 Hub 数据库并按 `project_node_workspaces.node_id` 作用域解释；Hub 侧绝不对非 `node:local` 的路径调用 `filepath.Clean`（会错误把 Windows `\` 或盘符按 Linux 规则破坏）或 `os.Stat`。

---

## 13. 分阶段实施方案（Phase 1 – Phase 4 文件改造与验收门禁）

### Phase 1：基础骨架、`nodeListener`、节点自注册、DDL 与 Bot 双身份重构
- **重点范围**：
  - [internal/app/team/store_schema.go](../../internal/app/team/store_schema.go)、[store_migrate.go](../../internal/app/team/store_migrate.go)、[store_test.go](../../internal/app/team/store_test.go)：扩展到 15 表（`nodes`、`project_node_workspaces`、`exchange_objects`）及新列，默认初始化 `node:local` 行；
  - [internal/app/team/models.go](../../internal/app/team/models.go) + 新增 `node_provider.go`：定稿 `NodeProvider` 接口；
  - 新增 `internal/app/nodehub`（`listener.go`、`auth.go`、`registry.go`、`ws_server.go`）并接入 [internal/app/daemon/entry.go](../../internal/app/daemon/entry.go)（独立 `nodeListener`）；
  - 新增 `internal/app/node` 最小骨架 + [internal/app/launcher/role.go](../../internal/app/launcher/role.go) (`RoleNode`：`pair` / `run` / `status` / `install`) + [internal/app/install](../../internal/app/install/autostart.go) (`codex-remote-node`)；
  - [internal/app/daemon/app_ingress.go](../../internal/app/daemon/app_ingress.go)、[team_role_dm.go](../../internal/app/daemon/team_role_dm.go)、[team_role_dm_state.go](../../internal/app/daemon/team_role_dm_state.go)、[admin_team.go](../../internal/app/daemon/admin_team.go)、[web/src/routes/admin/TeamSection.tsx](../../web/src/routes/admin/TeamSection.tsx)：落地 Bot 双身份互斥、`binding_generation` fencing、`confirmResetSingleChat` 弹窗与“离线 Role DM 立即拒绝卡”。
- **Phase 1 验收门禁**：
  - `store_test.go` 迁移幂等与 15 表校验全过；
  - Loopback 无鉴权隔离测试：`nodeListener` 对 CIDR 外 IP 与缺 `Bearer` 请求 100% 返回 401/403，且原有 `toolListener` 未暴露到非环回；
  - 模拟单聊 Bot 绑定 Role 触发 409 → 确认重置保留盘文件、清理选型、旧卡片回调被拒；离线 Role 私聊实测返回拒绝卡且无任务入队；
  - `codex-remote node pair` + `run` + 心跳超时离线/重连单测通过。

### Phase 2：Remote `NodeProvider`、5 后端物化、Model OAuth 防线与 `LocalCASStore`
- **重点范围**：
  - `internal/app/node` 完整实现 `PrepareRunContext`（单次 RPC 替代 8 次盘访问）、5 后端隔离物化器、跨平台 `teamctl`（[cmd/teamctl/main.go](../../cmd/teamctl/main.go)）回调及进程/CarrierPool 管理（清理 [coordinator.go](../../internal/app/team/coordinator.go)、[team_runtime_pool.go](../../internal/app/daemon/team_runtime_pool.go)、[app_headless_reap.go](../../internal/app/daemon/app_headless_reap.go) 本机耦合）；
  - [internal/app/daemon/team_runtime_profiles.go](../../internal/app/daemon/team_runtime_profiles.go) & [admin_model_discovery.go](../../internal/app/daemon/admin_model_discovery.go)：实现 `node_local` / `hub_dispatch` 路由及全链 OAuth 拦截；
  - 新增 `internal/app/exchange`（`ObjectStore`、`LocalCASStore`、5 分钟宽限 GC、80%/100% HTTP 507 配额保护）与 `teamctl exchange` 子命令及 `storage-hygiene` 技能模板接入。
- **Phase 2 验收门禁**：
  - 模拟 Hub（Linux）→ Edge Node 跨机完整执行一次 Role DM 与一次群聊 Task（至少覆盖 `codex`、`claude`、`deepseek` 三种后端矩阵）；
  - 尝试对 Role 绑定/下发 OAuth Provider 均在 UI 与 `PrepareRunContext` 被拦截失败；
  - 并发上传相同 `sha256` 对象同时触发 GC 的竞态压力测试 zero data loss；写满配额验证准确返回 HTTP 507。

### Phase 3：Hub Git Relay CGI、纯远端权威仓、非 Git Seed 与 10MB 跨机预览
- **重点范围**：
  - `internal/app/nodehub/git_relay.go`（`git --exec-path` + `cgi.Handler` + 读写锁）与 [internal/app/team/worktree.go](../../internal/app/team/worktree.go) 改造（Node 本地 mirror + worktree + `-c http.extraHeader`）；
  - [admin_team.go](../../internal/app/daemon/admin_team.go) & [feishu_ingress.go](../../internal/app/team/feishu_ingress.go) 支持 `<node_id>:<path>` 绑定纯远端权威仓与非 Git Seed 打包分发；
  - [internal/adapter/feishu/preview/final_block_preview.go](../../internal/adapter/feishu/preview/final_block_preview.go)、[markdown_preview_rewrite.go](../../internal/adapter/feishu/preview/markdown_preview_rewrite.go)、[turn_diff_preview_anchor.go](../../internal/adapter/feishu/preview/turn_diff_preview_anchor.go)、[feishu_card_preview.go](../../internal/app/team/feishu_card_preview.go)、[app_inbound_file.go](../../internal/app/daemon/app_inbound_file.go)：接入 `node.preview.fetch_refs`（`<= 10MB` 预览 & 内联图，>`10MB` 自动转 Exchange 链接）与跨节点文件卡片降级定位。
- **Phase 3 验收门禁**：
  - 纯远端空仓项目（Hub 初始无代码）由远端节点推上 `refs/team/base` 后，第二台节点成功拉取并并发在独立分支提交、经 Hub 汇总验证通过；
  - 检查远端 `.git/config` 与日志全程无任何 `Bearer` 明文；
  - 远端任务输出含 `<= 10MB` 截图、Markdown `./relative.png` 与 `> 10MB` 模拟构建包：飞书侧截图正常直出、Markdown 内联图正常替换 `img_key`、大产物自动变为 Exchange 链接。

### Phase 4：跨机调试闭环、Web/UI 完善与远端硬件联调
- **重点范围**：
  - `node.doctor` / `node.logs.tail` / `node.procs` / `node.run.bundle` 完整联动 Admin UI；
  - 远端 Node Harness 远程升级 [app_backend_upgrade.go](../../internal/app/daemon/app_backend_upgrade.go) 与 [externalaccess/service.go](../../internal/externalaccess/service.go) 受控端侧端口预览隧道；
  - [web/src/routes/admin/TeamSection.tsx](../../web/src/routes/admin/TeamSection.tsx) 与 [TeamRoleKitPanel.tsx](../../web/src/routes/admin/TeamRoleKitPanel.tsx)：补全 Nodes 面板、Exchange 用量条/清理按钮、`node_local`/`hub_dispatch` 表单、离线节点状态角标。
- **Phase 4 验收门禁**：
  - 真机异构团队实测（Linux Hub + Windows/macOS Edge Node 至少一组完整团队协同，含飞书群聊派活 → 远端产出 → Exchange 传递 → Hub 汇总汇报 → 诊断日志拉取）；
  - 全仓 Go 单测、前端构建及 `scripts/check/pre-commit.sh`（含文件长度限制 `go-file-length.sh` 与本地路径检查）全绿通过。

---

## 14. 实施前快速决策核对表（Zero-Open-Question Check）

- [x] **无悬而未决的产品决策**：所有网络（LAN/Tailscale）、绑定（N Roles → 1 Node 静态）、Bot 身份（双身份严格互斥 + 二次确认 cutover）、离线私聊（直接拒跑）、模型（`node_local` / API-Key `hub_dispatch`，禁用 OAuth）、存储（Phase 2 `local` CAS + 3 层清理）、预览（`<=10MB` 拉回 Hub 上传）均已拍板。
- [x] **零单机隐含遗漏**：已覆盖 Hub 30 项实代码耦合点，尤其包含 `nodeListener` 隔离、纯远端权威仓冷启动、CAS GC 5 分钟宽限期、15 表 schema 测试放开、`PrepareRunContext` 合批、同机双开 service name 隔离及 `roleDMSessionRecord.NodeID` 迁机防串 session。
- [x] **代码规范对齐**：所有新子进程调用约定走 `internal/execlaunch`；提交前按 `pre-commit.sh` 控制单文件行数，分 Phase 渐进交付。
