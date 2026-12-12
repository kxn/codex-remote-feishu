# Documentation Index

> Type: `general`
> Updated: `2026-12-12`
> Summary: 新增运行时、节点和团队消息状态归属与旧实现清理索引。

## 1. 适用范围

本规范强制适用于 `docs/README.md` 与以下 lifecycle 目录中的 Markdown 文档：

- `docs/draft/**/*.md`
- `docs/inprogress/**/*.md`
- `docs/implemented/**/*.md`
- `docs/general/**/*.md`
- `docs/obsoleted/**/*.md`

这些文档承载的是：

- 设计草案
- 实施中方案
- 已落地功能说明
- 长期有效的架构/协议/流程文档
- 已废弃但仍需保留的历史设计

显式不纳入 lifecycle metadata 规则：

- `docs/superpowers/**`
  - 这是执行工作流产物，保留 spec/plan 自身格式，不强行套用 `Type: general|draft|inprogress|implemented|obsoleted`。
- 像 `README.md`、`QUICKSTART.md`、`deploy/**/README.md` 这类与目录强绑定的共位说明文件
  - 继续保留在原目录，不纳入 lifecycle 归档目录；后续如有重写，可按需要补齐同样的元信息头。

## 2. 目录结构

`docs/` 根目录只保留索引或共享模板，具体文档按生命周期进入子目录：

- `docs/draft/`
  - 还在讨论，边界和结论都可能继续变化
- `docs/inprogress/`
  - 方案已基本定稿，但尚未全部实现，或实现到一半
- `docs/implemented/`
  - 功能已经落地，文档主要记录当前已实现行为和设计边界
- `docs/general/`
  - 长期有效的架构、协议、流程、测试、部署类文档
- `docs/obsoleted/`
  - 已不再作为当前实现依据，仅保留历史背景或设计理由

## 3. 必填头信息

每个 `docs/**/*.md` 文件都必须在标题下方紧跟一个可见元信息块：

```md
# 文档标题

> Type: `draft`
> Updated: `2026-04-06`
> Summary: 一句话说明本次更新了什么。
```

要求：

- `Type` 必须与所在目录一致
- `Updated` 使用 `YYYY-MM-DD`
- `Summary` 只写最近一次有效改动，不写长 changelog

对 `obsoleted` 文档，必须额外补一行：

```md
> Superseded By: `docs/general/xxx.md`
```

## 4. 分类标准

### 4.1 `draft`

放这里的典型信号：

- 还在和需求方讨论交互或边界
- 关键抽象还可能重命名
- 尚未承诺进入实现

### 4.2 `inprogress`

放这里的典型信号：

- 方案已经决定做
- 已经开始编码，或已实现一部分
- 仍然存在明显未完成部分

### 4.3 `implemented`

放这里的典型信号：

- 功能已经进入当前代码
- 文档描述的是现有行为、取舍和已知边界
- 它不是全局架构文档，但值得长期保留

`implemented` 文档可以保留实现期的历史设计理由，但必须避免读起来像第二份当前规范：

- 当前仍有效的行为放在 `当前事实`、`当前边界` 或同等含义的小节中
- 已经落地前的方案论证放在 `历史背景`、`设计依据` 或同等含义的小节中
- 若当前行为的 canonical source 在 `docs/general/**` 或其他文档，必须显式链接
- 历史段落中的“当前 / 目标 / 建议”如果指的是设计期语境，应改成“当时 / 设计期 / 历史方案”

### 4.4 `general`

放这里的典型信号：

- 当前和未来一段时间都会持续有效
- 是团队默认应遵循的架构/协议/流程基线
- 不绑定单一 feature 的短期设计阶段

### 4.5 `obsoleted`

放这里的典型信号：

- 当前实现已经不再按本文执行
- 但历史决策背景仍有保留价值
- 如果继续阅读，必须明确知道新的 source of truth 在哪里

## 5. 命名与移动规则

- 文件名继续使用英文 kebab-case，避免中文文件名和空格
- 文档状态变更时，直接移动到对应目录，不保留旧副本
- 目录迁移后，必须同步修正 README 和其他文档中的相对链接
- 新增文档时，优先先判断它属于哪种生命周期，再决定放到哪个目录

## 6. 当前索引

### 6.1 `general`

- [adding-new-ai-backend.md](./general/adding-new-ai-backend.md)
- [architecture.md](./general/architecture.md)
- [backend-integration-evaluation-playbook.md](./general/backend-integration-evaluation-playbook.md)
- [codex-mcp-app-server-protocol.md](./general/codex-mcp-app-server-protocol.md)
- [config-state-storage-guidelines.md](./general/config-state-storage-guidelines.md)
- [dev-conversation-trace.md](./general/dev-conversation-trace.md)
- [feishu-api-timeout-discipline.md](./general/feishu-api-timeout-discipline.md)
- [feishu-business-card-interaction-principles.md](./general/feishu-business-card-interaction-principles.md)
- [feishu-card-api-constraints.md](./general/feishu-card-api-constraints.md)
- [feishu-card-interaction-model.md](./general/feishu-card-interaction-model.md)
- [feishu-menu-card-usage-guidelines.md](./general/feishu-menu-card-usage-guidelines.md)
- [feishu-card-content-context-guidelines.md](./general/feishu-card-content-context-guidelines.md)
- [feishu-product-design.md](./general/feishu-product-design.md)
- [feishu-im-message-research.md](./general/feishu-im-message-research.md)
- [feishu-card-ui-state-machine.md](./general/feishu-card-ui-state-machine.md)
- [go-test-strategy.md](./general/go-test-strategy.md)
- [install-deploy-design.md](./general/install-deploy-design.md)
- [issue-orchestration-workflow.md](./general/issue-orchestration-workflow.md)
- [local-self-upgrade-flow.md](./general/local-self-upgrade-flow.md)
- [mode-terminology-guidelines.md](./general/mode-terminology-guidelines.md)
- [page-mock-guidelines.md](./general/page-mock-guidelines.md)
- [release-roadmap-workflow.md](./general/release-roadmap-workflow.md)
- [remote-surface-state-machine.md](./general/remote-surface-state-machine.md)
- [relay-error-reporting-protocol.md](./general/relay-error-reporting-protocol.md)
- [relay-protocol-spec.md](./general/relay-protocol-spec.md)
- [user-guide.md](./general/user-guide.md)
- [team-node-runtime-contracts.md](./general/team-node-runtime-contracts.md)
- [web-design-guidelines.md](./general/web-design-guidelines.md)
- [windows-repo-operations.md](./general/windows-repo-operations.md)

### 6.2 `implemented`

- [runtime-ssot-and-retirement.md](./implemented/runtime-ssot-and-retirement.md) — 实例轮换、节点校验、团队交付及旧入口清理的实施与验收。
- [antigravity-acp-backend-design.md](./implemented/antigravity-acp-backend-design.md) — Antigravity CLI (`agy acp`) 单聊与 AI 团队协作全能力接入设计（只读 SQLite 离线目录、原生系统提示词追加、角色级模型指定、只读 `/review` 与分阶段路线）。
- [full-repo-ssot-cleanup-plan.md](./implemented/full-repo-ssot-cleanup-plan.md) — 全仓 SSOT 一致性、重复抽象、废弃代码与测试提速审计结论及六阶段实施记录。
- [cron-bitable-scheduler-design.md](./implemented/cron-bitable-scheduler-design.md)
- [feishu-md-preview-design.md](./implemented/feishu-md-preview-design.md)
- [feishu-request-approval-design.md](./implemented/feishu-request-approval-design.md)
- [headless-pool-workspace-thread-selection-fix.md](./implemented/headless-pool-workspace-thread-selection-fix.md)
- [managed-headless-pool-design.md](./implemented/managed-headless-pool-design.md)
- [feishu-queued-message-applause-shell-command-design.md](./implemented/feishu-queued-message-applause-shell-command-design.md)
- [new-thread-command-design.md](./implemented/new-thread-command-design.md)
- [non-linux-user-autostart-design.md](./implemented/non-linux-user-autostart-design.md)
- [relay-backpressure-hardening-design.md](./implemented/relay-backpressure-hardening-design.md)
- [shared-exploration-progress-card-design.md](./implemented/shared-exploration-progress-card-design.md)
- [authenticated-external-access-foundation-design.md](./implemented/authenticated-external-access-foundation-design.md)
- [cross-layer-event-contract-redesign.md](./implemented/cross-layer-event-contract-redesign.md)
- [thread-description-unification-plan.md](./implemented/thread-description-unification-plan.md)
- [turn-diff-frozen-preview-design.md](./implemented/turn-diff-frozen-preview-design.md)
- [unified-binary-design.md](./implemented/unified-binary-design.md)
- [web-admin-ui-redesign.md](./implemented/web-admin-ui-redesign.md)

### 6.3 `inprogress`


- [team-collaboration-redesign-and-raft-audit.md](./inprogress/team-collaboration-redesign-and-raft-audit.md) — 飞书 AI 团队协作抽象重构（六条收敛轨道）与 Raft 全套原则对标审计方案。
- [clean-private-and-teams-design.md](./inprogress/clean-private-and-teams-design.md) — 单聊直连基线与 Raft 风格 10 表群团队极简架构设计及四阶段实施路线。
- [feishu-mobile-team-visibility-design.md](./inprogress/feishu-mobile-team-visibility-design.md) — 飞书手机端 AI 团队可见性与默认协作升级设计（接单即亮 reaction、群置顶实时状态总控卡、决策卡自包含与 `@人`、文档挂 Tab 与协调者默认 SOP）。
- [raft-aligned-feishu-team-design.md](./inprogress/raft-aligned-feishu-team-design.md) — 飞书 AI 团队协作内核向 Raft.Build 对齐的 15 项机制依赖、三后端能力对比、飞书映射与 R1–R4 路线图。
- [claude-backend-integration-plan.md](./inprogress/claude-backend-integration-plan.md)
- [claude-plan-confirmation-permission-panel-design.md](./inprogress/claude-plan-confirmation-permission-panel-design.md)
- [claude-live-projection-semantics-design.md](./inprogress/claude-live-projection-semantics-design.md)
- [codex-app-server-state-machine-audit.md](./inprogress/codex-app-server-state-machine-audit.md)
- [codex-claude-subagent-model-design.md](./inprogress/codex-claude-subagent-model-design.md)
- [codex-claude-profile-instruction-design.md](./inprogress/codex-claude-profile-instruction-design.md)
- [deepseek-acp-backend-design.md](./inprogress/deepseek-acp-backend-design.md) — DeepSeek Harness (`dsh --profile acp`) 多 Profile + 本机默认后端接入设计、真机探针事实与副作用防护。
- [final-message-feidex-audit.md](./inprogress/final-message-feidex-audit.md)
- [opencode-acp-backend-implementation-design.md](./inprogress/opencode-acp-backend-implementation-design.md)
- [relay-daemon-autostart-design.md](./inprogress/relay-daemon-autostart-design.md)
- [vision-assist-tool-design.md](./inprogress/vision-assist-tool-design.md)

### 6.4 `draft`

- [multi-machine-edge-node-design.md](./draft/multi-machine-edge-node-design.md) — 异构多机 AI 团队（Hub + Edge Node）实施级详尽规格：双通道线协议、SQLite DDL、Go 接口、5 后端物化矩阵、Bot 双身份切换合同、全仓 30 项单机耦合审计及 Phase 1–4 文件落点与验收门禁。
- [acp-claude-integration-design.md](./draft/acp-claude-integration-design.md)
- [backend-aware-command-catalog-design.md](./draft/backend-aware-command-catalog-design.md)
- [app-server-third-batch-product-directions.md](./draft/app-server-third-batch-product-directions.md)
- [autopilot-workspace-automation-design.md](./draft/autopilot-workspace-automation-design.md)
- [claude-cli-blackbox-findings-2026-04-28.md](./draft/claude-cli-blackbox-findings-2026-04-28.md)
- [codex-session-patcher-research-2026-04.md](./draft/codex-session-patcher-research-2026-04.md)
- [codex-profile-oauth-isolation-design.md](./draft/codex-profile-oauth-isolation-design.md)
- [claude-cli-blackbox-test-plan.md](./draft/claude-cli-blackbox-test-plan.md)
- [current-thread-patch-v1-prd.md](./draft/current-thread-patch-v1-prd.md)
- [current-thread-patch-v1-tech-plan.md](./draft/current-thread-patch-v1-tech-plan.md)
- [daemon-package-refactor-plan.md](./draft/daemon-package-refactor-plan.md)
- [feishu-agent-team-product-overview.md](./draft/feishu-agent-team-product-overview.md) — 产品阅读入口：从建立项目到协作、交付和日常管理，连贯说明使用体验。
- [feishu-agent-team-product-design.md](./draft/feishu-agent-team-product-design.md) — 面向研发的产品实施规格：用户故事、交互细节与验收场景。
- [feishu-agent-team-technical-design.md](./draft/feishu-agent-team-technical-design.md) — 技术主文档：T01—T12 工作包、所有权、事务、迁移与验收映射。
- [feishu-agent-team-runtime-contracts.md](./draft/feishu-agent-team-runtime-contracts.md) — 后端专项：Codex／Claude 的真实会话、注入和恢复差异。
- [feishu-agent-team-execution-design.md](./draft/feishu-agent-team-execution-design.md) — 专项依据，按两份主文档统一实施。
- [feishu-agent-team-materials-design.md](./draft/feishu-agent-team-materials-design.md) — 专项依据，按两份主文档统一实施。
- [feishu-agent-team-human-delivery-design.md](./draft/feishu-agent-team-human-delivery-design.md) — 专项依据，按两份主文档统一实施。
- [feishu-agent-codebase-reuse-assessment.md](./draft/feishu-agent-codebase-reuse-assessment.md) — 专项依据，按两份主文档统一实施。
- [feishu-group-context-multi-bot-design.md](./draft/feishu-group-context-multi-bot-design.md)
- [feishu-group-on-demand-resume-design.md](./draft/feishu-group-on-demand-resume-design.md)
- [feishu-call-broker-design.md](./draft/feishu-call-broker-design.md)
- [feishu-card-render-format-audit.md](./draft/feishu-card-render-format-audit.md)
- [feishu-card-render-risk-map.md](./draft/feishu-card-render-risk-map.md)
- [feishu-command-card-workflow-audit-2026-04.md](./draft/feishu-command-card-workflow-audit-2026-04.md)
- [feishu-menu-frontstage-architecture-redesign.md](./draft/feishu-menu-frontstage-architecture-redesign.md)
- [file-length-split-audit-2026-04.md](./draft/file-length-split-audit-2026-04.md)
- [feishu-owner-card-bypass-prompt-audit-2026-04.md](./draft/feishu-owner-card-bypass-prompt-audit-2026-04.md)
- [feishu-request-delivery-reliability-design.md](./draft/feishu-request-delivery-reliability-design.md)
- [acp-backend-profile-integration-design.md](./draft/acp-backend-profile-integration-design.md)
- [opencode-backend-integration-evaluation.md](./draft/opencode-backend-integration-evaluation.md)
- [opencode-backend-risk-discussion.md](./draft/opencode-backend-risk-discussion.md)
- [feishu-setup-auto-configuration-design.md](./draft/feishu-setup-auto-configuration-design.md)
- [feishu-slash-menu-owner-card-audit-2026-04.md](./draft/feishu-slash-menu-owner-card-audit-2026-04.md)
- [feishu-inline-card-update-design.md](./draft/feishu-inline-card-update-design.md)
- [feishu-file-preview-handler-design.md](./draft/feishu-file-preview-handler-design.md)
- [feishu-system-markdown-boundary-design.md](./draft/feishu-system-markdown-boundary-design.md)
- [feishu-workspace-new-dir-subdirectory-design.md](./draft/feishu-workspace-new-dir-subdirectory-design.md)
- [feishu-text-pipeline-governance.md](./draft/feishu-text-pipeline-governance.md)
- [multi-feishu-app-design.md](./draft/multi-feishu-app-design.md)
- [plan-mode-feishu-support-design.md](./draft/plan-mode-feishu-support-design.md)
- [repository-review-2026-04.md](./draft/repository-review-2026-04.md)
- [turn-diff-frozen-preview-mock.html](./draft/turn-diff-frozen-preview-mock.html)
- [upstream-retryable-turn-autocontinue-design.md](./draft/upstream-retryable-turn-autocontinue-design.md)
- [web-preview-snapshot-design.md](./draft/web-preview-snapshot-design.md)
- [web-preview-renderer-architecture-redesign.md](./draft/web-preview-renderer-architecture-redesign.md)
- [web-ui-redesign-spec.md](./draft/web-ui-redesign-spec.md)
- [web-setup-redesign-mock.html](./draft/web-setup-redesign-mock.html)
- [web-admin-redesign-mock.html](./draft/web-admin-redesign-mock.html)
- [workspace-mode-redesign.md](./draft/workspace-mode-redesign.md)

### 6.5 `obsoleted`

- [app-server-redesign.md](./obsoleted/app-server-redesign.md)
- [claude-feidex-reassessment.md](./obsoleted/claude-feidex-reassessment.md)
- [claude-normal-mode-poc-design.md](./obsoleted/claude-normal-mode-poc-design.md)
- [claude-provider-protocol-mapping.md](./obsoleted/claude-provider-protocol-mapping.md)
- [feishu-headless-instance-design.md](./obsoleted/feishu-headless-instance-design.md)
- [web-admin-redesign-mock.html](./obsoleted/web-admin-redesign-mock.html)
- [web-admin-setup-redesign-plan.md](./obsoleted/web-admin-setup-redesign-plan.md)
- [web-admin-user-mock.html](./obsoleted/web-admin-user-mock.html)
- [web-install-admin-prerequisites-design.md](./obsoleted/web-install-admin-prerequisites-design.md)
- [web-install-admin-ui-design.md](./obsoleted/web-install-admin-ui-design.md)
- [web-codex-provider-management-design.md](./obsoleted/web-codex-provider-management-design.md)
- [web-onboarding-admin-user-view.md](./obsoleted/web-onboarding-admin-user-view.md)
- [web-onboarding-admin-workflow-prd.md](./obsoleted/web-onboarding-admin-workflow-prd.md)
- [web-setup-flow-v2.md](./obsoleted/web-setup-flow-v2.md)
- [web-setup-redesign-mock.html](./obsoleted/web-setup-redesign-mock.html)
- [web-setup-user-mock.html](./obsoleted/web-setup-user-mock.html)
- [web-setup-wizard-redesign.md](./obsoleted/web-setup-wizard-redesign.md)
