# 模式术语基线

> Type: `general`
> Updated: `2026-12-12`
> Summary: 明确 VS Code 模式与 `/follow` 退场后的全 headless 架构、6 个单聊后端可见 mode（含共享 Codex Daemon 的 `codex-live`）、兼容 alias 及独立的一等“执行节点”轴。

## 1. 文档定位

这份文档是当前仓库关于 mode / backend / headless / node 的 canonical 术语基线。

后续文档、菜单、状态机、help copy、代码注释如果涉及这些概念，默认都应该以本文为准。

## 2. 一级划分：运行形态与执行节点

当前单聊产品形态已**全面收敛为 `headless`（不留过渡态）**：

- `headless`（唯一一等运行形态）
  - 统一由 Hub daemon 或选定 Edge Node 托管 `codex` / `claude` / `opencode` / `antigravity` / `deepseek` 独立子进程，或通过 `codex-live` 直连目标节点正在运行的共享 Codex Daemon。
  - 在内部状态层仍使用 `ProductModeNormal` 持久化（历史上曾被称作 `normal`）。
- `vscode` 模式（**已下线**）
  - 菜单、help、Profile 目录与新会话路由均不再暴露 `vscode` 模式或 `/follow`；`ProductModeVSCode` 与旧 `/mode vscode` / `/follow` 命令仅保留 fail-closed 退场提示（不改写当前绑定与路由），被动底层 IDE shim 进程（`cmd/shim`、`internal/shim`、`internal/app/vscodeshim`）保持冻结不扩展。

**执行节点（Execution Node）** 是与 mode 正交的一等概念：

- `node:local`：Hub 本机执行节点。
- 远端 Edge Node（如 `win-01`、`mac-studio`）：通过 Node Protocol v2 连入 Hub `/ws/node`，托管独立目录与单聊交互式会话（WorkspaceKey 形如 `node:<nodeID>|<remotePath>`）。
- 切换 `/node` 或 `/mode` 均遵循**按目标节点已安装后端过滤 + 保留全局/机器人级 `DesiredAccessMode` 与 `DesiredReasoningEffort`（最接近匹配）**规则。

## 3. 二级划分：用户可见 mode

当前用户可见的 mode 名（按目标执行节点实际探测到的可用后端动态过滤）：

- `codex`（`headless + codex backend`，独立子进程与 Profile）
- `codex-live`（`headless + codex-live backend`，别名 `codex_live` / `codexlive` / `live`，直连目标节点共享 Codex Daemon，仅限单聊，不开放给 AI Team）
- `claude`（`headless + claude backend`）
- `opencode`（`headless + opencode backend`）
- `antigravity`（`headless + antigravity backend`）
- `deepseek`（`headless + deepseek backend`）

## 4. `normal` 的定义

`normal` 不是一个独立的一等 mode 名。

当前只允许把它理解成下面两件事：

- slash 兼容 alias
  - `/mode normal` 兼容等价于 `/mode codex`
- 内部兼容 token
  - `state.ProductModeNormal` 代表 headless 运行态

## 5. 代码层表达要求

涉及模式/节点/后端判断时，统一遵循以下顺序：

1. 先看目标执行节点（`node:local` 或远端 `nodeID`）及该节点当前实际可用的后端集合
2. 再看具体 backend（`codex` / `codex-live` / `claude` / `opencode` / `antigravity` / `deepseek`；AI Team 仅允许前 5 个独立后端）
3. `ProductModeVSCode` 与 `/follow` 只做 fail-closed 下线拒绝，不再新增或扩展 VS Code 交互分支

## 6. 文档与文案要求

面向用户的文档和提示文案统一使用：

- 执行节点：`本机 (node:local)` / 远端节点展示名
- 模式名：`codex` / `codex-live` / `claude` / `opencode` / `antigravity` / `deepseek`
- 不再向用户宣称支持“接管 VS Code 当前焦点”或 `/follow`。
