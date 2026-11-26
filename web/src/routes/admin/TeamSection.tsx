import { useCallback, useEffect, useRef, useState, type FormEvent } from "react";
import {
  formatError,
  requestJSON,
  requestVoid,
  sendJSON,
} from "../../lib/api";
import type {
  AntigravityModelOption,
  AntigravityModelsResponse,
  ClaudeProfileSummary,
  CodexProfileSummary,
  FeishuAppSummary,
  OpenCodeProfileSummary,
  TeamArchetypePreset,
  TeamOverviewResponse,
  TeamProjectResponse,
  TeamProjectSummary,
  TeamRoleResponse,
  TeamRoleSummary,
} from "../../lib/types";
import {
  ConfigDeleteConfirmModal,
  ConfigFormDetailCard,
  ConfigSectionShell,
  type DetailNotice,
  useConfigEditorSection,
} from "./ConfigEditorShared";

type TeamSectionProps = {
  apps: FeishuAppSummary[];
  codexProfiles: CodexProfileSummary[];
  claudeProfiles: ClaudeProfileSummary[];
  openCodeProfiles: OpenCodeProfileSummary[];
};

type TeamSubTab = "roles" | "projects";

type RoleDraft = {
  name: string;
  archetype: string;
  isLeader: boolean;
  reviewerIsolation: boolean;
  responsibilities: string;
  backend: string;
  modelProfile: string;
  gatewayId: string;
};

const newRoleItemID = "new-team-role";

const fallbackArchetypes: TeamArchetypePreset[] = [
  {
    id: "pa-coordinator",
    name: "统筹协调官（PA）",
    label: "主协调 / 默认负责人",
    summary: "统筹需求拆解、跨角色讨论组织与对人清晰汇报",
    defaultName: "统筹协调官",
    defaultLeader: true,
    reviewerIsolation: false,
    responsibilities:
      "负责项目统筹与路由：把具体实现与验证分配给合适同事，不自己包办全部细节；先讨论对齐再派活；向人汇报关键变化、结论与风险，始终维护一份带上下文的待人类拍板清单。",
  },
  {
    id: "operator",
    name: "端到端执行工程师",
    label: "开发 / 一线执行",
    summary: "负责功能实现、问题复现修复与交付可核查证据",
    defaultName: "开发工程师",
    defaultLeader: false,
    reviewerIsolation: false,
    responsibilities:
      "端到端负责功能实现与问题修复：动工前先明确范围并防范围悄悄膨胀；每次交付必须附带可核查的运行、测试或预览证据（改了什么、在哪核对、测了什么、未测什么与下一步），没有运行证明不算完成。",
  },
  {
    id: "verify-gate",
    name: "独立验收 / 审核门禁",
    label: "测试 / 独立盲审",
    summary: "独立对照需求与原始产物验收，不轻信实现者自述",
    defaultName: "测试验收",
    defaultLeader: false,
    reviewerIsolation: true,
    responsibilities:
      "负责独立验收与代码审查：所有结论必须对照真实代码、命令输出或实际界面核查，绝不轻信实现者的文字总结；只报告问题、复现步骤与核查依据，绝不自己动手改代码；测不到的部分诚实标明未验证。",
  },
  {
    id: "analyst",
    name: "调研与数据分析师",
    label: "调研 / 根因分析",
    summary: "面向决策输出事实依据、根因分析与方案权衡",
    defaultName: "调研分析",
    defaultLeader: false,
    reviewerIsolation: false,
    responsibilities:
      "负责调研与数据分析：输出面向决策的结论——发生了什么、为什么重要、建议怎么做，并附事实与查询来源；绝不凭记忆臆测数据，未现查内容标明未验证。",
  },
  {
    id: "designer",
    name: "界面与原型设计师",
    label: "设计 / 交互原型",
    summary: "负责信息架构、交互设计、接口边界与视觉方案",
    defaultName: "方案设计",
    defaultLeader: false,
    reviewerIsolation: false,
    responsibilities:
      "负责界面、架构与原型设计，交付可编辑的源稿与效果图：先锁定信息结构与接口边界再做视觉打磨；基于真实界面或现有规范设计；已锁定的文案逐字保留，放不下时提出问题而非偷偷删字。",
  },
  {
    id: "writer",
    name: "文档与文案起草员",
    label: "文档 / 文案整理",
    summary: "起草长文档、方案说明与对外沟通文本，确认前零发送",
    defaultName: "文档专员",
    defaultLeader: false,
    reviewerIsolation: false,
    responsibilities:
      "负责按团队风格起草文档和文案，最终由人确认发布：持续积累真实用词偏好与纠错清单并自检；对外部不可逆发布或发信严格遵循确认前零发送原则（sent=0）。",
  },
];

const backendOptions = [
  { value: "codex", label: "Codex" },
  { value: "claude", label: "Claude Code" },
  { value: "opencode", label: "OpenCode" },
  { value: "antigravity", label: "Antigravity (agy)" },
] as const;

export function TeamSection(props: TeamSectionProps) {
  const { apps, codexProfiles, claudeProfiles, openCodeProfiles } = props;
  const [subTab, setSubTab] = useState<TeamSubTab>("roles");
  const [roles, setRoles] = useState<TeamRoleSummary[]>([]);
  const [projects, setProjects] = useState<TeamProjectSummary[]>([]);
  const [archetypes, setArchetypes] = useState<TeamArchetypePreset[]>(fallbackArchetypes);
  const [workspaceDrafts, setWorkspaceDrafts] = useState<Record<string, string>>({});
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState("");
  const [projectNotice, setProjectNotice] = useState<DetailNotice | null>(null);
  const [projectBusy, setProjectBusy] = useState("");
  const [antigravityModelsState, setAntigravityModelsState] = useState<{
    loaded: boolean;
    loading: boolean;
    available: boolean;
    defaultModel: string;
    models: AntigravityModelOption[];
    error: string;
  }>({
    loaded: false,
    loading: false,
    available: false,
    defaultModel: "",
    models: [],
    error: "",
  });
  const antigravityFetchStartedRef = useRef(false);
  const mountedRef = useRef(true);

  const createEmptyDraft = useCallback((): RoleDraft => ({
    name: "",
    archetype: "",
    isLeader: false,
    reviewerIsolation: false,
    responsibilities: "",
    backend: "codex",
    modelProfile: "",
    gatewayId: apps[0]?.id ?? "",
  }), [apps]);

  const createDraftFromRole = useCallback((role: TeamRoleSummary): RoleDraft => ({
    name: role.name ?? "",
    archetype: role.archetype ?? "",
    isLeader: Boolean(role.isLeader),
    reviewerIsolation: Boolean(role.reviewerIsolation),
    responsibilities: role.responsibilities ?? "",
    backend: role.backend || "codex",
    modelProfile: role.modelProfile ?? "",
    gatewayId: role.gatewayId ?? "",
  }), []);

  const editor = useConfigEditorSection<TeamRoleSummary, RoleDraft>({
    items: roles,
    newItemID: newRoleItemID,
    createEmptyDraft,
    createDraftFromItem: createDraftFromRole,
  });

  const {
    activeItem: activeRole,
    activeItemID,
    actionBusy,
    applyNextItems,
    cancelCreate,
    deleteTargetID,
    detailNotice,
    draft,
    editorMode,
    handleItemSelect,
    selectPersistedItem,
    setActionBusy,
    setDeleteTargetID,
    setDetailNotice,
    setDraft,
    startCreateBlank,
  } = editor;

  const loadOverview = useCallback(async () => {
    setLoading(true);
    setLoadError("");
    try {
      const data = await requestJSON<TeamOverviewResponse>("/api/admin/team/overview");
      const nextRoles = data.roles ?? [];
      const nextProjects = data.projects ?? [];
      setRoles(nextRoles);
      setProjects(nextProjects);
      if (data.archetypes && data.archetypes.length > 0) {
        setArchetypes(data.archetypes);
      }
      setWorkspaceDrafts((prev) => {
        const next: Record<string, string> = { ...prev };
        for (const p of nextProjects) {
          next[p.id] = p.workspaceRoot ?? "";
        }
        return next;
      });
    } catch (error) {
      setLoadError(formatError(error));
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void loadOverview();
  }, [loadOverview]);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  useEffect(() => {
    if (draft.backend !== "antigravity" || antigravityFetchStartedRef.current) {
      return;
    }
    antigravityFetchStartedRef.current = true;
    setAntigravityModelsState((prev) => ({ ...prev, loading: true, error: "" }));
    void requestJSON<AntigravityModelsResponse>("/api/admin/antigravity/models")
      .then((data) => {
        if (!mountedRef.current) {
          return;
        }
        setAntigravityModelsState({
          loaded: true,
          loading: false,
          available: Boolean(data.available),
          defaultModel: data.defaultModel ?? "",
          models: Array.isArray(data.models) ? data.models : [],
          error: data.error ?? "",
        });
      })
      .catch((error) => {
        if (!mountedRef.current) {
          return;
        }
        setAntigravityModelsState({
          loaded: true,
          loading: false,
          available: false,
          defaultModel: "",
          models: [],
          error: formatError(error),
        });
      });
  }, [draft.backend]);

  async function handleSaveRole(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!draft.name.trim()) {
      setDetailNotice({ tone: "warn", message: "请填写同事角色名称。" });
      return;
    }

    setActionBusy("save-team-role");
    setDetailNotice(null);
    const payload = {
      name: draft.name.trim(),
      archetype: draft.archetype.trim(),
      isLeader: draft.isLeader,
      reviewerIsolation: draft.reviewerIsolation,
      responsibilities: draft.responsibilities.trim(),
      backend: draft.backend,
      modelProfile: draft.modelProfile.trim(),
      gatewayId: draft.gatewayId.trim(),
    };
    try {
      if (editorMode === "create") {
        const res = await sendJSON<TeamRoleResponse>(
          "/api/admin/team/roles",
          "POST",
          payload,
        );
        setRoles((current) => [...current, res.role]);
        selectPersistedItem(res.role);
        setDetailNotice({ tone: "good", message: "AI 同事角色已创建。" });
        return;
      }
      if (!activeRole) {
        setDetailNotice({ tone: "danger", message: "未选中可编辑的团队角色。" });
        return;
      }
      const res = await sendJSON<TeamRoleResponse>(
        `/api/admin/team/roles/${encodeURIComponent(activeRole.id)}`,
        "PUT",
        payload,
      );
      setRoles((current) =>
        current.map((item) => (item.id === res.role.id ? res.role : item)),
      );
      selectPersistedItem(res.role);
      setDetailNotice({ tone: "good", message: "AI 同事角色已保存。" });
    } catch (error) {
      setDetailNotice({ tone: "danger", message: formatError(error) });
    } finally {
      setActionBusy("");
    }
  }

  async function handleConfirmDeleteRole() {
    if (!deleteTargetID) {
      return;
    }
    const targetID = deleteTargetID;
    setActionBusy("delete-team-role");
    setDetailNotice(null);
    try {
      await requestVoid(`/api/admin/team/roles/${encodeURIComponent(targetID)}`, {
        method: "DELETE",
      });
      const next = roles.filter((item) => item.id !== targetID);
      setRoles(next);
      applyNextItems(next);
      setDeleteTargetID(null);
      setDetailNotice({ tone: "good", message: "团队角色已删除。" });
    } catch (error) {
      setDeleteTargetID(null);
      setDetailNotice({ tone: "danger", message: formatError(error) });
    } finally {
      setActionBusy("");
    }
  }

  async function handleToggleProjectStatus(project: TeamProjectSummary) {
    const action = project.status === "paused" ? "resume" : "pause";
    setProjectBusy(`${action}:${project.id}`);
    setProjectNotice(null);
    try {
      const res = await sendJSON<TeamProjectResponse>(
        `/api/admin/team/projects/${encodeURIComponent(project.id)}/${action}`,
        "POST",
      );
      setProjects((current) =>
        current.map((item) => (item.id === res.project.id ? res.project : item)),
      );
      setProjectNotice({
        tone: "good",
        message: action === "pause" ? "项目已暂停。" : "项目已恢复运行。",
      });
    } catch (error) {
      setProjectNotice({ tone: "danger", message: formatError(error) });
    } finally {
      setProjectBusy("");
    }
  }

  async function handleSaveProjectWorkspace(project: TeamProjectSummary) {
    setProjectBusy(`workspace:${project.id}`);
    setProjectNotice(null);
    try {
      const res = await sendJSON<TeamProjectResponse>(
        `/api/admin/team/projects/${encodeURIComponent(project.id)}/workspace`,
        "PUT",
        { workspaceRoot: (workspaceDrafts[project.id] ?? "").trim() },
      );
      setProjects((current) =>
        current.map((item) => (item.id === res.project.id ? res.project : item)),
      );
      setWorkspaceDrafts((prev) => ({
        ...prev,
        [project.id]: res.project.workspaceRoot ?? "",
      }));
      setProjectNotice({ tone: "good", message: "项目工作目录已更新。" });
    } catch (error) {
      setProjectNotice({ tone: "danger", message: formatError(error) });
    } finally {
      setProjectBusy("");
    }
  }

  function findBotDisplayName(gatewayID: string): string {
    if (!gatewayID) {
      return "未绑定机器人";
    }
    const app = apps.find((item) => item.id === gatewayID);
    return app?.name?.trim() || app?.appId || "已配置机器人";
  }

  function findRoleName(roleID: string): string {
    if (!roleID) {
      return "未指定";
    }
    const role = roles.find((item) => item.id === roleID);
    return role?.name || "负责人";
  }

  const availableModelProfiles = profilesForBackend(
    draft.backend,
    codexProfiles,
    claudeProfiles,
    openCodeProfiles,
    antigravityModelsState.models,
    draft.modelProfile,
  );

  const detailTitle =
    editorMode === "create"
      ? draft.name.trim()
        ? `新增同事：${draft.name.trim()}`
        : "新增 AI 同事"
      : activeRole?.name || "AI 同事设置";

  return (
    <>
      <h1 className="area-title">AI 团队</h1>
      <div className="tab-bar">
        <button
          className={subTab === "roles" ? "on" : ""}
          type="button"
          onClick={() => setSubTab("roles")}
        >
          AI 同事 ({roles.length})
        </button>
        <button
          className={subTab === "projects" ? "on" : ""}
          type="button"
          onClick={() => setSubTab("projects")}
        >
          群协作项目 ({projects.length})
        </button>
      </div>

      {loading && roles.length === 0 && projects.length === 0 ? (
        <section className="card">
          <div className="loading-line">
            <span className="spinner" />
            正在读取团队配置…
          </div>
        </section>
      ) : subTab === "roles" ? (
        <>
          <ConfigSectionShell
            activeItemID={activeItemID}
            detailCard={
              <ConfigFormDetailCard
                description="设置角色名称、职责、绑定的飞书机器人与对话模型"
                notice={detailNotice}
                secondaryAction={
                  editorMode === "create" ? (
                    <button
                      className="ghost-button"
                      disabled={actionBusy === "save-team-role"}
                      type="button"
                      onClick={() => cancelCreate()}
                    >
                      取消
                    </button>
                  ) : activeRole ? (
                    <button
                      className="danger-button"
                      disabled={Boolean(deleteTargetID) || actionBusy === "delete-team-role"}
                      type="button"
                      onClick={() => setDeleteTargetID(activeRole.id)}
                    >
                      删除角色
                    </button>
                  ) : null
                }
                submitDisabled={actionBusy === "save-team-role"}
                submitLabel={editorMode === "create" ? "创建角色" : "保存修改"}
                title={detailTitle}
                onSave={handleSaveRole}
              >
                <div className="form-grid stack-top">
                  <label className="field">
                    <span>
                      角色名称 <em className="field-required">*</em>
                    </span>
                    <input
                      placeholder="例如：TechLead / 后端开发 / 测试工程师"
                      required
                      value={draft.name}
                      onChange={(event) =>
                        setDraft((current) => ({ ...current, name: event.target.value }))
                      }
                    />
                  </label>

                  <label className="field">
                    <span>绑定飞书机器人</span>
                    <select
                      value={draft.gatewayId}
                      onChange={(event) =>
                        setDraft((current) => ({ ...current, gatewayId: event.target.value }))
                      }
                    >
                      <option value="">暂不绑定机器人</option>
                      {apps.map((app) => (
                        <option key={app.id} value={app.id}>
                          {app.name?.trim() || app.appId || "飞书机器人"}
                        </option>
                      ))}
                    </select>
                  </label>

                  <label className="field">
                    <span>对话后端</span>
                    <select
                      value={draft.backend}
                      onChange={(event) =>
                        setDraft((current) => ({
                          ...current,
                          backend: event.target.value,
                          modelProfile: "",
                        }))
                      }
                    >
                      {backendOptions.map((item) => (
                        <option key={item.value} value={item.value}>
                          {item.label}
                        </option>
                      ))}
                    </select>
                  </label>

                  <label className="field">
                    <span>模型配置</span>
                    <select
                      value={draft.modelProfile}
                      onChange={(event) =>
                        setDraft((current) => ({ ...current, modelProfile: event.target.value }))
                      }
                    >
                      <option value="">
                        {draft.backend === "antigravity"
                          ? antigravityModelsState.defaultModel
                            ? `默认模型（${antigravityModelsState.defaultModel}）`
                            : "默认模型（宿主机 agy 登录账号）"
                          : "默认配置"}
                      </option>
                      {availableModelProfiles.map((profile) => (
                        <option key={profile.id} value={profile.id}>
                          {profile.name}
                        </option>
                      ))}
                    </select>
                  </label>

                  {draft.backend === "antigravity" &&
                  (antigravityModelsState.loading ||
                    !antigravityModelsState.available ||
                    antigravityModelsState.models.length === 0) ? (
                    <label className="field form-grid-span-2">
                      <span>Antigravity 自定义模型 ID</span>
                      <input
                        placeholder="留空用默认，或手动输入模型 ID（如 gemini-4-neon）"
                        value={draft.modelProfile}
                        onChange={(event) =>
                          setDraft((current) => ({ ...current, modelProfile: event.target.value }))
                        }
                      />
                      {antigravityModelsState.loading ? (
                        <small className="field-hint">正在探测宿主机 agy 可用模型列表…</small>
                      ) : antigravityModelsState.error ? (
                        <small className="field-hint">
                          未自动获取到模型列表（{antigravityModelsState.error}），可直接输入模型 ID 或留空使用默认。
                        </small>
                      ) : null}
                    </label>
                  ) : null}

                  <label className="field form-grid-span-2">
                    <span>快捷角色模板</span>
                    <select
                      value={draft.archetype}
                      onChange={(event) => {
                        const selectedId = event.target.value;
                        const preset = archetypes.find((item) => item.id === selectedId);
                        if (!preset) {
                          setDraft((current) => ({ ...current, archetype: selectedId }));
                          return;
                        }
                        setDraft((current) => ({
                          ...current,
                          archetype: preset.id,
                          name: current.name.trim() ? current.name : preset.defaultName,
                          isLeader: preset.defaultLeader,
                          reviewerIsolation: preset.reviewerIsolation,
                          responsibilities: preset.responsibilities,
                        }));
                      }}
                    >
                      <option value="">自定义填写</option>
                      {archetypes.map((preset) => (
                        <option key={preset.id} value={preset.id}>
                          {preset.name}（{preset.label}）
                        </option>
                      ))}
                    </select>
                  </label>

                  <label className="field form-grid-span-2">
                    <span>职责说明</span>
                    <textarea
                      placeholder="描述这个角色在团队中负责什么工作，例如：需求拆解、代码审核、自动化测试等"
                      rows={3}
                      value={draft.responsibilities}
                      onChange={(event) =>
                        setDraft((current) => ({
                          ...current,
                          responsibilities: event.target.value,
                        }))
                      }
                    />
                  </label>

                  <label className="checkbox-field form-grid-span-2">
                    <input
                      checked={draft.isLeader}
                      type="checkbox"
                      onChange={(event) =>
                        setDraft((current) => ({ ...current, isLeader: event.target.checked }))
                      }
                    />
                    <span>设为团队负责人（默认接收群内未 @ 具体同事的消息）</span>
                  </label>

                  <label className="checkbox-field form-grid-span-2">
                    <input
                      checked={draft.reviewerIsolation}
                      type="checkbox"
                      onChange={(event) =>
                        setDraft((current) => ({ ...current, reviewerIsolation: event.target.checked }))
                      }
                    />
                    <span>独立验收视角（验收时隔离实现者过程对话，依据事实独立判断）</span>
                  </label>
                </div>
              </ConfigFormDetailCard>
            }
            emptyLoadErrorTitle="无法读取 AI 团队配置"
            getItemSummary={(role) =>
              `${findBotDisplayName(role.gatewayId)} · ${backendLabel(role.backend)}`
            }
            getItemTag={(role) => (role.isLeader ? "负责人" : "成员")}
            getItemTitle={(role) => role.name}
            items={roles}
            loadError={loadError}
            newItemID={newRoleItemID}
            newItemSummary="添加新的团队成员并绑定飞书机器人"
            newItemTitle="新增 AI 同事"
            sectionDescription="配置参与飞书群协作的 AI 同事角色"
            sectionTitle="AI 同事"
            onItemSelect={handleItemSelect}
            onReload={loadOverview}
            onStartCreate={startCreateBlank}
          />

          <ConfigDeleteConfirmModal
            confirmDisabled={actionBusy === "delete-team-role"}
            dialogTitle="删除团队角色"
            getItemTitle={(role) => role?.name ?? "未命名角色"}
            items={roles}
            targetID={deleteTargetID}
            onCancel={() => setDeleteTargetID(null)}
            onConfirm={() => void handleConfirmDeleteRole()}
          />
        </>
      ) : (
        <section className="card" aria-label="群协作项目">
          <div className="card-head">
            <div>
              <h3>群协作项目</h3>
              <p className="card-sub">查看已在飞书群中建立的团队协作项目，并调整目录或运行状态。</p>
            </div>
            <div className="card-actions">
              <button
                className="secondary-button"
                type="button"
                onClick={() => void loadOverview()}
              >
                刷新列表
              </button>
            </div>
          </div>

          {projectNotice ? (
            <div className={`notice-banner ${projectNotice.tone}`}>{projectNotice.message}</div>
          ) : null}
          {loadError ? <div className="notice-banner warn">{loadError}</div> : null}

          {projects.length === 0 ? (
            <div className="empty-state">
              还没有群协作项目。把配置好的 AI 团队机器人拉进飞书群后会自动创建。
            </div>
          ) : (
            <div className="detail-stack">
              {projects.map((project) => {
                const isPaused = project.status === "paused";
                return (
                  <article key={project.id} className="card">
                    <div className="card-head">
                      <div>
                        <h3>{project.name}</h3>
                        <p className="card-sub">
                          负责人：{findRoleName(project.leaderRoleId)} · 成员 {project.membersCount} · 运行中{" "}
                          {project.activeRuns} · 未完成任务 {project.openTasks} · 待确认决策{" "}
                          {project.pendingDecisions}
                        </p>
                      </div>
                      <div className="card-actions">
                        <span className={`badge ${projectStatusTone(project.status)}`}>
                          {projectStatusLabel(project.status)}
                        </span>
                        <button
                          className={isPaused ? "primary-button" : "secondary-button"}
                          disabled={projectBusy !== ""}
                          type="button"
                          onClick={() => void handleToggleProjectStatus(project)}
                        >
                          {isPaused ? "恢复协作" : "暂停协作"}
                        </button>
                      </div>
                    </div>

                    <div className="form-grid stack-top">
                      <label className="field form-grid-span-2">
                        <span>工作目录</span>
                        <div className="inline-status-row">
                          <input
                            placeholder="留空则使用默认团队隔离目录"
                            value={workspaceDrafts[project.id] ?? ""}
                            onChange={(event) =>
                              setWorkspaceDrafts((prev) => ({
                                ...prev,
                                [project.id]: event.target.value,
                              }))
                            }
                          />
                          <button
                            className="secondary-button"
                            disabled={projectBusy !== ""}
                            type="button"
                            onClick={() => void handleSaveProjectWorkspace(project)}
                          >
                            保存目录
                          </button>
                        </div>
                      </label>
                    </div>
                  </article>
                );
              })}
            </div>
          )}
        </section>
      )}
    </>
  );
}

function profilesForBackend(
  backend: string,
  codexProfiles: CodexProfileSummary[],
  claudeProfiles: ClaudeProfileSummary[],
  openCodeProfiles: OpenCodeProfileSummary[],
  antigravityModels: AntigravityModelOption[],
  currentModelProfile: string,
): Array<{ id: string; name: string }> {
  switch (backend) {
    case "claude":
      return claudeProfiles.map((item) => ({ id: item.id, name: item.name || item.id }));
    case "opencode":
      return openCodeProfiles.map((item) => ({ id: item.id, name: item.name || item.id }));
    case "antigravity": {
      const items = antigravityModels.map((item) => ({
        id: item.id,
        name: item.name && item.name !== item.id ? `${item.name} (${item.id})` : item.id,
      }));
      const trimmed = currentModelProfile.trim();
      if (trimmed && !items.some((item) => item.id === trimmed)) {
        items.unshift({ id: trimmed, name: trimmed });
      }
      return items;
    }
    default:
      return codexProfiles.map((item) => ({ id: item.id, name: item.name || item.id }));
  }
}

function backendLabel(backend: string): string {
  switch (backend) {
    case "claude":
      return "Claude Code";
    case "opencode":
      return "OpenCode";
    case "antigravity":
      return "Antigravity (agy)";
    default:
      return "Codex";
  }
}

function projectStatusLabel(status: string): string {
  switch (status) {
    case "paused":
      return "已暂停";
    case "archived":
      return "已归档";
    default:
      return "进行中";
  }
}

function projectStatusTone(status: string): "good" | "warn" | "neutral" {
  switch (status) {
    case "paused":
      return "warn";
    case "archived":
      return "neutral";
    default:
      return "good";
  }
}
