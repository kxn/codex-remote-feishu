# 团队本地与跨机器运行合同

> Type: `general`
> Updated: `2026-12-09`
> Summary: 记录 Hub/Edge Node Protocol v2、单聊跨机交互与数据面（`node.session.*` / `node.catalog.*` / `node.fs.*` / `node.git.*` / `node.file.*`）、节点向导分发与 OTA 自升级，以及共享原生执行与恢复合同。

## 1. 当前边界

Hub 持有飞书身份、项目/任务事实、单聊机器人设置与工具 API；执行节点（`node:local` 与配对的 Edge Node）升级为全平台一等资源，同时服务 AI 团队角色与传统单聊机器人（单聊通过 `BotCapabilitySettingsRecord.NodeID`、`NodeLockMode`=`flexible|pinned` 与工作区键 `node:<nodeID>|<remotePath>` 绑定节点）。`node_local` 使用目标节点原生登录态与具名配置（`LocalProfilesDetail`），`hub_dispatch` 仅允许具备 API Key 且协议兼容的 `ModelProvider` 注入临时运行配置；飞书凭据与 Hub OAuth（如 Antigravity）严禁跨节点下发（`ERR_OAUTH_DISPATCH_FORBIDDEN`）。

Node Protocol v2（`nodehub.ProtocolVersion = 2`）在 `RegisterPayload` / `HeartbeatPayload` 中统一上报 `boot_id`、`build_fingerprint`、`protocol_version`、`default_workspace_root`、`install_mode`、`executable_path`、`backends_detail` 与 `local_profiles_detail`；协议版本不匹配或低于兼容下限的节点进入 `maintenance_upgrade_only`（阻断新运行、会话及数据面 RPC，仅放行健康检查与 OTA 自升级）。Node 进程 `boot_id` 发生变化重连时触发 `NodeRestartEvent`，Hub 向当前指向该节点的活跃单聊会话投递一条重连/更新提示；空闲远端会话断连保持静默（`SuppressOfflineNotice: true`），仅当活跃 turn 被打断时发断连提示并附 `/node local` 快捷切换（`flexible` 下）。

[多机架构草案](../draft/multi-machine-edge-node-design.md)保留设计期背景；本文件记录本轮落实的运行合同。产品入口及卡片语义分别以 [remote surface 状态机](./remote-surface-state-machine.md)和[卡片 UI 状态机](./feishu-card-ui-state-machine.md)为准。

## 2. 状态归属与隔离

| 范围 | 内容 | 生命周期 |
| --- | --- | --- |
| 角色 | Skill、工具、角色记忆、原生后端会话目录 | 跨项目保留；依赖宿主 OS 的二进制与环境在执行节点安装 |
| 项目与角色 | `CODEX_REMOTE_TEAM_HOME`、项目笔记 | 项目隔离，不把 Hub 路径当成远端可读路径 |
| 运行 | 常驻提示快照、令牌、临时配置、`teamctl` 启动器 | 按 `run_id` 隔离；进程退出后清理短期运行文件 |
| 会话 | 已成功注入的常驻提示 hash | 按节点、项目、执行工作区作用域、后端与 session 隔离；失败不提前提交 |
| 入站附件 | 工作区 `.team-attachments/<run_id>` | 不互相覆盖；保留供续聊和最终预览读取 |

旧 Hub 丢弃新增准备字段时，Node 使用既有 `TokenFilePath` 找到受节点/项目/角色/任务归属与运行 claim 保护的 nonce 上下文，恢复独占提示和项目目录；不会退回角色共享提示文件，也不会误删其他运行。

角色改变节点或后端时，数据库在保存角色的同一事务中清理旧会话。真实项目源切换也清理旧会话，普通资料快照刷新保留上下文。旧运行完成回写会话还要核对当前角色节点、后端、任务所有者及项目源身份；DM 使用会话代次防止旧完成覆盖新会话。

### 2.1 默认工作区与旧目录迁移

本地和远端使用相同作用域规则：串行角色的不同任务复用本项目/角色工作区，保留未提交成果；需要并发隔离的任务各有独立目录。`TaskIsolated` 未出现的旧 Hub 请求保留旧节点任务作用域，避免升级后盲目改变已有目录。DM 保留角色个人目录。

新项目的远端默认目录按项目隔离，不继承旧角色共享目录。已有项目仅在历史运行证明其使用过该旧目录时迁移：按照用户确认，将旧目录的完整内容复制到每个项目的独立 base，保留旧目录；隔离任务再从本项目 base 初始化，不透明复制其他任务的成果。迁移与默认工作区复制使用独立字节副本、跳过可再生依赖/编译缓存（`node_modules`、`.venv`、`venv`、`__pycache__`、`.cache`、`target/debug`、`target/release`）、受 2 GiB 复制预算约束并拒绝非常规文件，完成标记原子落盘且仅执行一次。Git metadata 也必须独立，不能让新副本的 `.git` 继续指向旧工作树。工作目录改变时保留历史与文件，在新目录启动新的原生会话，串行角色目录迁移采用 CAS 清理旧准备会话，防止旧绝对路径或旧准备上下文继续写回旧目录。

已有验证过的同任务目录（含已就绪的 `task-recovery/<taskToken>`）可以在同步失败时继续使用；并发任务不能退回共用 base 来伪装隔离成功。未得到完整独立输入时保留全部源文件并明确初始化失败原因，修复依赖后可以重试。串行角色复制失败时可继续已知旧目录并提示重试迁移。

## 3. 合理任务的恢复优先

合理任务遇到同步问题时，应保留已有工作并提供可执行的恢复信息。不能把“没有破坏数据”当成“业务已完成”，也不能把暂时同步失败伪装成最新成果。

### 3.1 Git

Hub 与 Edge 共用 `gitworkspace.TeamWorktree`：优先恢复中继已有角色/任务分支，保留本地未推送提交。客户端拉取将 `--prune` 严格限定在 `+refs/team/*:refs/team/*`，再独立拉取 `+refs/team/team/*:refs/remotes/origin/team/*`，不得删除真实上游 `refs/remotes/origin/*`；中继接收包检查也在项目锁内重检 `HEAD` 并在 gzip/pkt-line 解码失败时快速失败。未提交修改不构成无条件启动禁令；可安全快进或合并时推进，真实冲突时恢复可运行工作树，并保留传入分支与处理报告，由本轮角色继续整合。更换源仓库时保留旧成果，使用新源专属目录；没有共同历史的旧团队 refs 归档到 `refs/team/archive/`，旧源迟到发布也归档，不能覆盖新源的活动分支。源绑定与启动准备按项目串行；远端启动准备在调用远端 `PrepareRunContext` RPC 前先释放本地源与工具箱锁，避免长期持锁阻塞同项目并发。远端 Git 引导先写本次请求独占的临时中继，不能让已取消 RPC 的迟到 push 修改活动 base。本地/远端最后发布固定提交与保存绑定共用收尾路径：发布前检查请求取消，开始发布后使用有界不可取消窗口完成绑定，避免中继源与数据库源因调用者取消而分叉。旧临时中继按自身 lane 清理，不占住活动项目的源锁等待旧上传。排队请求的源身份已失效时，保留 inbox 并自动按新事实重新准备，避免把旧提示与新代码混用；不将合理任务直接标失败。

成果 push 使用普通更新，避免迟到旧运行强制覆盖新成果；短暂传输失败做有界重试。最终未送达须明确报告，保留成果供恢复，不能只写日志后声称成功。

### 3.2 非 Git 资料

Hub 与 Edge 共用 `workspaceseed.Materialize`，Hub 通过 Exchange 注入加载器。基线记录源文件和目录；新快照按“两阶段删除后清理空目录”移除失效源内容，同时保留角色产物和本地编辑。真实冲突保留当前目录，将新快照放到可见 incoming 目录并反馈给角色。解包强制 1 GiB 上限与路径校验。下载或解包失败且已有验证过的资料时，继续旧工作区并明确旧版本与重试信息；首次没有可用输入且已配置种子解析器时明确返回不可用错误，绝不把权威源原目录（`cleanRoot`）交给本地运行直接写入。

本地非 Git 权威源也通过同一 Seed 物化器为角色/隔离任务建立副本，不能直接让多个角色写入权威原目录。所有项目（含暂停项目）的当前 Seed 引用保护对象及其 blob；最后一个引用解除或替换后重新起算 24 小时回收期。系统生成的 Seed 不再永久 pin，用户显式 pin 仍保留。历史系统自动 pin 与用户显式 pin 无法可靠区分，保留原有 pin，不猜测清理。

已缺失的历史 Seed 在权威源在线可读时自动重新打包并更新绑定，恢复本地及远端冷启动；判断实际 `Open`，不能只读 metadata。恢复失败时仍允许验证过的缓存继续执行，不能先于缓存检查把整个项目挡住。

同步恢复报告通过 `workspacestatus.Read` 注入本地和远端的本轮提示，不只留在日志。自动报告不进入 Git 提交或下一轮资料快照。此外，每轮唤醒提示与常驻提示必须按项目实际工作区模式（Git 跨机中继 / 非 Git Seed 快照 / 默认隔离目录）下发准确的跨机交接指令，不得在非 Git 模式下误导远端节点依赖 `teamctl git sync/push`；`teamctl git sync|push` 在未启用 Git 中继时先于 `.git` 检查即明确返回 `skipped: true` 与 `teamctl exchange` 替代指引。

Exchange 对象存储服务端按扩展名与文件头采样规范化 `filename`、`display_name`、`source_path` 与权威 `mime_type`（并对历史 `application/octet-stream` 记录懒惰补全 MIME），下载统一输出 RFC 5987 `Content-Disposition` 与 `X-Content-Type-Options: nosniff`；出站飞书卡片统一将可访问的 `exchange://` 引用按 MIME/体积三路分流（`.md` 自动入 Drive 含 Web 兜底、可预览文本/图片/PDF 走 WebPreview、二进制/大归档走零拷贝流式下载页）并将同名紧邻前缀合并为可读文件名链接，同时保持纯文本消息、代码块与命令行内原样 `exchange://` 不被改写。

### 3.3 角色工具箱

共享工具箱合同包含 `skills/`、`bin/` 和 `tools/` 依赖及执行权限。同步跟踪 Hub 托管内容；不会删除节点自行安装的资产。预期内的环境/大文件排除（`venv`、`node_modules`、>8MB 文件）不将同步标记为 `partial` 也不阻断 Hub 删除托管项；冲突时继续使用现有工具箱，把新版本放入 `.hub-kit-pending` 并仍应用其余无冲突条目，冲突解决后清理过期的 `.hub-kit-pending`。大文件、外部链接和原生环境不能直接复制时，明确提示在节点安装或用 Exchange 传递，保留当前可用资产。

管理页和角色 `/status` 查询实际执行节点；删除（含 `tools/`）先删 Hub 模板再清理远端节点资产，避免下轮重装已删除模板。节点离线时显示无法读取，不把 Hub 镜像冒充实际安装状态。

## 4. 执行与生命周期

五个后端的本地 wrapper 与 Node 共用 `wrapper.NativeSession`，统一原生进程泵、命令派发、会话/审批/终态处理、退出通道广播对齐和重启代次 fencing。输出观察与重启准备共用代次门禁；每代 child 使用自己的写队列，旧 child 的残留帧不能写入新 child，投影警告级事件容忍非阻断，空 `TurnID`/秘密信息分别做门禁与脱敏。重启准备拒绝时保留当前代次及可用进程，合理输入在重启完成后继续派发。Codex 使用同一 app-server initialize、config/read、thread 与 turn 协议，不再把常驻提示重复塞入 Codex/Claude 的每轮用户提示正文；Claude 使用同一原生会话与审批回执门禁；OpenCode、DeepSeek 和 Antigravity 使用既有 ACP Translator 和配置编译器。子进程环境按实例复制与显式 `RemoveEnv` 清除已移除凭据，Claude 会话历史也按实际 `CLAUDE_CONFIG_DIR` 读取，不使用进程全局环境替换角色配置。环境差量按宿主键语义比较（`envutil.*Platform`）：Windows 忽略变量名大小写，避免 `Path` 改为 `PATH` 时旧键的清空项覆盖新路径或认证值。审批按协议实际选项类型选择真实 ID（`always` 显式排除 `reject`/`deny` 选项），不能猜测 `once`。模型提供方兼容性使用共享检查，并选择对应协议编译器；无法互通的配置明确报错，不静默更换角色后端或模型。

首轮与续聊都应使用当前角色指令；续聊仅在会话未记录或指令 hash 变化时更新。协议明确失败或进程缺少真实 turn 终态不标成功；assistant 消息完成和 exit 0 都不能代替 turn 完成。保留文本、原生会话（中断记录不递增会话轮次）和业务工作树；对明确的 `runtime_exit_before_turn_completed` 协议错误，群协作按同 inbox 持久预算最多自动续接两次（无任务的普通群聊若已产生对外消息/回执则禁止自动重入队），并提示先核对已产出及外部动作回执，只做未完部分。用户停止、任务已转交或终态、预算耗尽时不再自动重试，并明确反馈。

节点断线与连接替换按旧连接已经派发的 `run_id` 快照收敛。已结束或启动失败的运行从快照移除；旧连接迟到消息不能作用于新连接。离线持久化与连接替换按节点独立锁与 SQLite 串行，不在 `Registry.mu` 锁内持锁写库，避免旧 offline 覆盖新 online。生命周期回调在 Registry 锁外执行。

后端升级与新运行共用节点原子准入门禁；升级过程中，群派发与 DM 沿用延期重入队。升级 RPC 使用独立、有上限的执行窗口并尊重调用者取消，不使用普通控制 RPC 的短默认超时。

本地与远端 assistant final 共用反静默记录入口：角色没有正确回群时，静默保护仍能保留正文用于兜底，不让用户只得到“运行结束”而没有结果。

## 5. 应共享与应保留的差异

| 应共享 | 需要保留的宿主差异 |
| --- | --- |
| 原生执行会话、协议翻译、配置兼容检查、审批选项与终态判定 | 子进程宿主、二进制解析、原生凭据来源与 OS 路径 |
| 工作区同步、资料物化、工具箱和会话归属 | 本地文件加载与受鉴权的网络加载 |
| 诊断返回结构、ZIP 编码、脱敏和日志限量 | Hub 的实际日志布局/进程注册表与 Node 的运行日志/进程表 |
| 完成结果、反静默、连接与运行 ID fencing | 本机持久载体与远端 RPC/进程生命周期 |

不能仅因两个入口现在不同就认为应永久维护两套实现；也不能为了合并代码而共享一份可变进程环境、跨机器原生会话目录或飞书凭据。

### 6.1 单聊跨机交互面、数据面与节点向导 OTA（2026-12-09 新增）

1. **单聊远端执行与数据面**：Hub `daemon` 通过 `node/session_manager.go` 与 `wrapper.StartNativeSession` 在 Edge 托管单聊交互会话；远端会话在 Hub 强制标记 `PID = 0`，不写入 local `relayConnections` 与 `managedHeadlessRuntime.Processes`，不调用 Hub 本地 `stopProcess` 或写入 Hub OS 文件/git exclude（`workspace_surface_context.go`）。所有来自 `/ws/node` 读协程的 `node.session.*` 上行帧通过独立 `remoteSessionIngress` FIFO 队列序列化投递给 `App`，避免同连接同步 RPC 死锁。Hub 在 `a.mu` 锁外通过 `prepareRemoteSingleChatActionBeforeLock` + `remoteSingleChatDataCache` 预热 `node.catalog.workspaces`、`node.catalog.threads`、`node.fs.list`，并通过独立 `appExchangeObjectStore` + `node.file.stage` / `node.file.export` 完成单聊入站文件/图片与 `/sendfile` 中转；Git 导入与 worktree 创建通过 `node.git.import` / `node.git.worktree_create` 在 `a.mu` 外执行并返回 `node:<nodeID>|<remotePath>`。
2. **节点接入向导、三层二进制分发与 Edge OTA**：Admin Web 与 `nodehub` 支持单次消费 onboarding 令牌（24 小时 TTL、`nodehub/onboarding.go`）、平台安装脚本渲染、Hub 同构平台复用 / 受信任同平台缓存目录 / 同版本校验下载（`binary_serve.go` -> `nodehub`），以及 `POST /api/admin/nodes/{id}/upgrade` 触发的 `node.upgrade`（SHA256 校验、Unix 原子替换重启、`windows-node.exe` 自重启置换脚本）。

## 7. 验证入口

回归覆盖真实子进程 stdin/stdout 后端合同、首轮/续聊、审批、协议错误、取消、并行项目隔离、工作区成果恢复、同步冲突后的继续执行、旧离线回调与新运行隔离、角色变更后的迟到会话写入，以及管理页实际节点资产。

`SetExecutor` 的 Hub/Node 集成测试继续用于调度和数据面；它不能替代真实 CLI 合同，也不能证明三台机器上的真实模型已经完成整个项目。真实项目验收仍需检查指定 commit、文件内容、跨机评审与飞书最终交付。
