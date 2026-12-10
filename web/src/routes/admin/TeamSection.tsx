import { useCallback, useEffect, useRef, useState, type FormEvent } from "react";
import {
  APIRequestError,
  formatError,
  requestJSON,
  requestVoid,
  sendJSON,
} from "../../lib/api";
import type {
  AntigravityProfileSummary,
  ClaudeProfileSummary,
  CodexProfileSummary,
  DeepSeekProfileSummary,
  FeishuAppSummary,
  ModelCard,
  ModelProviderSummary,
  OpenCodeProfileSummary,
  TeamArchetypePreset,
  TeamNodeSummary,
  TeamOverviewResponse,
  TeamProjectResponse,
  TeamProjectSummary,
  TeamRoleResponse,
  TeamRoleSummary,
} from "../../lib/types";
import { defaultFallbackModelCards } from "../../lib/modelCards";
import {
  ConfigDeleteConfirmModal,
  ConfigFormDetailCard,
  ConfigSectionShell,
  type DetailNotice,
  useConfigEditorSection,
} from "./ConfigEditorShared";
import {
  backendDisplayLabel,
  formatNodeWorkspaceSpec,
  getNodeBackendCapability,
  LOCAL_NODE_ID,
  nodeDisplayTitle,
  parseNodeWorkspaceSpec,
  withFallbackLocalNode,
} from "./NodeExecutionShared";
import { TeamRoleExecutionFields } from "./TeamRoleExecutionFields";
import { TeamRoleKitPanel } from "./TeamRoleKitPanel";

type TeamSectionProps = {
  apps: FeishuAppSummary[];
  codexProfiles: CodexProfileSummary[];
  claudeProfiles: ClaudeProfileSummary[];
  openCodeProfiles: OpenCodeProfileSummary[];
  deepSeekProfiles?: DeepSeekProfileSummary[];
  antigravityProfiles?: AntigravityProfileSummary[];
  modelProviders?: ModelProviderSummary[];
  modelCards?: ModelCard[];
  onRolesChanged?: () => void | Promise<void>;
};

type TeamSubTab = "roles" | "projects";

type WorkspaceDraft = {
  nodeId: string;
  path: string;
};

type RoleDraft = {
  name: string;
  archetype: string;
  isLeader: boolean;
  reviewerIsolation: boolean;
  planBeforeEdit: boolean;
  specialties: string;
  maxConcurrency: number;
  responsibilities: string;
  systemPrompt: string;
  directChatEnabled: boolean;
  backend: string;
  modelProfile: string;
  nodeId: string;
  modelSource: "node_local" | "hub_dispatch";
  localProfileName: string;
  hubProviderId: string;
  gatewayId: string;
};

type CutoverConfirmState = {
  mode: "create" | "edit" | "built-in";
  roleId?: string;
  payload: Record<string, unknown>;
  message: string;
};

const newRoleItemID = "new-team-role";

export function TeamSection(props: TeamSectionProps) {
  const {
    apps,
    codexProfiles,
    claudeProfiles,
    openCodeProfiles,
    deepSeekProfiles = [],
    antigravityProfiles = [],
    modelProviders = [],
    modelCards = defaultFallbackModelCards,
  } = props;
  const [subTab, setSubTab] = useState<TeamSubTab>("roles");
  const [roles, setRoles] = useState<TeamRoleSummary[]>([]);
  const [projects, setProjects] = useState<TeamProjectSummary[]>([]);
  const [nodes, setNodes] = useState<TeamNodeSummary[]>([]);
  const [archetypes, setArchetypes] = useState<TeamArchetypePreset[]>([]);
  const [cutoverConfirm, setCutoverConfirm] = useState<CutoverConfirmState | null>(null);
  const [workspaceDrafts, setWorkspaceDrafts] = useState<Record<string, WorkspaceDraft>>({});
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState("");
  const [projectNotice, setProjectNotice] = useState<DetailNotice | null>(null);
  const [projectBusy, setProjectBusy] = useState("");
  const [advancedOpen, setAdvancedOpen] = useState(false);
  const mountedRef = useRef(true);

  const createEmptyDraft = useCallback((): RoleDraft => ({
    name: "",
    archetype: "",
    isLeader: false,
    reviewerIsolation: false,
    planBeforeEdit: false,
    specialties: "",
    maxConcurrency: 1,
    responsibilities: "",
    systemPrompt: "",
    directChatEnabled: true,
    backend: "codex",
    modelProfile: "",
    nodeId: "node:local",
    modelSource: "node_local",
    localProfileName: "",
    hubProviderId: "",
    gatewayId: apps[0]?.id ?? "",
  }), [apps]);

  const createDraftFromRole = useCallback((role: TeamRoleSummary): RoleDraft => ({
    name: role.name ?? "",
    archetype: role.archetype ?? "",
    isLeader: Boolean(role.isLeader),
    reviewerIsolation: Boolean(role.reviewerIsolation),
    planBeforeEdit: Boolean(role.planBeforeEdit),
    specialties: role.specialties ?? "",
    maxConcurrency: Math.min(6, Math.max(1, role.maxConcurrency ?? 1)),
    responsibilities: role.responsibilities ?? "",
    systemPrompt: role.systemPrompt ?? "",
    directChatEnabled: Boolean(role.directChatEnabled),
    backend: role.backend || "codex",
    modelProfile: role.modelProfile ?? "",
    nodeId: role.nodeId?.trim() || "node:local",
    modelSource: role.modelSource === "hub_dispatch" ? "hub_dispatch" : "node_local",
    localProfileName: role.localProfileName ?? "",
    hubProviderId: role.hubProviderId ?? "",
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
      setNodes(data.nodes ?? []);
      if (data.archetypes && data.archetypes.length > 0) {
        setArchetypes(data.archetypes);
      }
      setWorkspaceDrafts((prev) => {
        const next: Record<string, WorkspaceDraft> = { ...prev };
        for (const p of nextProjects) {
          next[p.id] = workspaceDraftFromProject(p);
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
    setAdvancedOpen(false);
  }, [activeItemID]);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  async function submitRoleSave(
    mode: "create" | "edit" | "built-in",
    roleId: string | undefined,
    payload: Record<string, unknown>,
  ) {
    setActionBusy("save-team-role");
    setDetailNotice(null);
    try {
      if (mode === "create") {
        const res = await sendJSON<TeamRoleResponse>(
          "/api/admin/team/roles",
          "POST",
          payload,
        );
        setRoles((current) => [...current, res.role]);
        selectPersistedItem(res.role);
        setDetailNotice({ tone: "good", message: "AI 同事角色已创建。" });
        void props.onRolesChanged?.();
        return;
      }
      if (!roleId) {
        setDetailNotice({ tone: "danger", message: "未选中可编辑的团队角色。" });
        return;
      }
      const res = await sendJSON<TeamRoleResponse>(
        `/api/admin/team/roles/${encodeURIComponent(roleId)}`,
        "PUT",
        payload,
      );
      setRoles((current) =>
        current.map((item) => (item.id === res.role.id ? res.role : item)),
      );
      selectPersistedItem(res.role);
      setDetailNotice({ tone: "good", message: "AI 同事角色已保存。" });
      void props.onRolesChanged?.();
    } catch (error) {
      if (
        error instanceof APIRequestError &&
        error.status === 409 &&
        error.code === "confirm_reset_single_chat_required"
      ) {
        setCutoverConfirm({
          mode,
          roleId,
          payload,
          message:
            error.message ||
            "该机器人曾运行过自由单聊模式。切换至团队角色将重置原有飞书单聊绑定与选型（保留磁盘原始会话）。",
        });
        return;
      }
      setDetailNotice({ tone: "danger", message: formatError(error) });
    } finally {
      setActionBusy("");
    }
  }

  async function handleSaveRole(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!draft.name.trim()) {
      setDetailNotice({ tone: "warn", message: "请填写同事角色名称。" });
      return;
    }

    const normalizedNodeID = draft.nodeId.trim() || LOCAL_NODE_ID;
    const targetNode =
      withFallbackLocalNode(nodes).find((item) => item.id === normalizedNodeID) ?? null;
    const backendCap = getNodeBackendCapability(targetNode, draft.backend);
    if (backendCap.known && !backendCap.installed) {
      setDetailNotice({
        tone: "warn",
        message: `运行节点「${nodeDisplayTitle(targetNode, normalizedNodeID)}」未安装「${backendDisplayLabel(draft.backend)}」，请先切换为已安装的对话后端。`,
      });
      return;
    }

    const effectiveModelSource =
      normalizedNodeID === LOCAL_NODE_ID || draft.backend === "antigravity"
        ? "node_local"
        : draft.modelSource;
    if (
      normalizedNodeID !== LOCAL_NODE_ID &&
      effectiveModelSource === "hub_dispatch" &&
      !draft.hubProviderId.trim()
    ) {
      setDetailNotice({
        tone: "warn",
        message: "请选择已配置 API Key 的中心模型提供方。",
      });
      return;
    }
    const payload: Record<string, unknown> = {
      name: draft.name.trim(),
      archetype: draft.archetype.trim(),
      isLeader: draft.isLeader,
      reviewerIsolation: draft.reviewerIsolation,
      planBeforeEdit: draft.planBeforeEdit,
      specialties: draft.specialties.trim(),
      maxConcurrency: Math.min(6, Math.max(1, Math.trunc(Number(draft.maxConcurrency) || 1))),
      responsibilities: draft.responsibilities.trim(),
      systemPrompt: draft.systemPrompt.trim(),
      directChatEnabled: draft.directChatEnabled,
      backend: draft.backend,
      modelProfile: draft.modelProfile.trim(),
      nodeId: normalizedNodeID,
      gatewayId: draft.gatewayId.trim(),
      ...(normalizedNodeID !== "node:local"
        ? {
            modelSource: effectiveModelSource,
            localProfileName:
              effectiveModelSource === "node_local" ? draft.localProfileName.trim() : "",
            hubProviderId:
              effectiveModelSource === "hub_dispatch" ? draft.hubProviderId.trim() : "",
          }
        : {}),
    };
    await submitRoleSave(editorMode, activeRole?.id, payload);
  }

  async function handleConfirmSingleChatCutover() {
    if (!cutoverConfirm) {
      return;
    }
    const pending = cutoverConfirm;
    setCutoverConfirm(null);
    await submitRoleSave(pending.mode, pending.roleId, {
      ...pending.payload,
      confirmResetSingleChat: true,
    });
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
      void props.onRolesChanged?.();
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
    const currentDraft = workspaceDrafts[project.id] ?? {
      nodeId: LOCAL_NODE_ID,
      path: "",
    };
    const trimmedPath = currentDraft.path.trim();
    const targetNodeID = currentDraft.nodeId.trim() || LOCAL_NODE_ID;
    const payload =
      trimmedPath === ""
        ? { workspaceRoot: "" }
        : targetNodeID === LOCAL_NODE_ID
          ? { workspaceRoot: trimmedPath }
          : {
              workspaceRoot: formatNodeWorkspaceSpec(targetNodeID, trimmedPath),
              primaryWorkspaceNodeId: targetNodeID,
            };
    try {
      const res = await sendJSON<TeamProjectResponse>(
        `/api/admin/team/projects/${encodeURIComponent(project.id)}/workspace`,
        "PUT",
        payload,
      );
      setProjects((current) =>
        current.map((item) => (item.id === res.project.id ? res.project : item)),
      );
      setWorkspaceDrafts((prev) => ({
        ...prev,
        [project.id]: workspaceDraftFromProject(res.project),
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

                  <TeamRoleExecutionFields
                    antigravityProfiles={antigravityProfiles}
                    claudeProfiles={claudeProfiles}
                    codexProfiles={codexProfiles}
                    deepSeekProfiles={deepSeekProfiles}
                    disabled={actionBusy === "save-team-role"}
                    draft={{
                      nodeId: draft.nodeId,
                      backend: draft.backend,
                      modelProfile: draft.modelProfile,
                      modelSource: draft.modelSource,
                      localProfileName: draft.localProfileName,
                      hubProviderId: draft.hubProviderId,
                    }}
                    modelCards={modelCards}
                    modelProviders={modelProviders}
                    nodes={nodes}
                    openCodeProfiles={openCodeProfiles}
                    onPatchDraft={(patch) =>
                      setDraft((current) => ({ ...current, ...patch }))
                    }
                  />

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
                          planBeforeEdit: preset.defaultLeader ? false : current.planBeforeEdit,
                          directChatEnabled: true,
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

                  <label className="field">
                    <span>专长与适用场景</span>
                    <input
                      placeholder="例如：前端页面与样式还原，审美强；或：简单后端接口/单测，适合并发"
                      value={draft.specialties}
                      onChange={(event) =>
                        setDraft((current) => ({ ...current, specialties: event.target.value }))
                      }
                    />
                    <small className="field-hint">
                      总负责人派单时会完整读取这段专长说明，用来区分不同开发或验收模型。
                    </small>
                  </label>

                  <label className="field">
                    <span>同时处理任务数上限</span>
                    <input
                      max={6}
                      min={1}
                      step={1}
                      type="number"
                      value={draft.maxConcurrency}
                      onChange={(event) => {
                        const raw = Number.parseInt(event.target.value, 10);
                        const next = Number.isFinite(raw) ? Math.min(6, Math.max(1, raw)) : 1;
                        setDraft((current) => ({ ...current, maxConcurrency: next }));
                      }}
                    />
                    <small className="field-hint">
                      默认 1；普通开发或调研可调为 2–4 同时接多个独立任务，负责人保持 1。
                    </small>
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

                  <label className="checkbox-line form-grid-span-2">
                    <input
                      checked={draft.isLeader}
                      type="checkbox"
                      onChange={(event) =>
                        setDraft((current) => ({ ...current, isLeader: event.target.checked }))
                      }
                    />
                    <span>设为团队负责人（默认接收群内未 @ 具体同事的消息）</span>
                  </label>

                  {draft.isLeader && draft.archetype && draft.archetype !== "pa-coordinator" ? (
                    <small className="field-hint form-grid-span-2">
                      💡 建议将团队负责人的快捷角色模板切换为「统筹协调官（PA）(pa-coordinator)」，以便自动开启研发拆单与独立验收协调流程，而非单人包办执行。
                    </small>
                  ) : null}

                  <label className="checkbox-line form-grid-span-2">
                    <input
                      checked={draft.reviewerIsolation}
                      type="checkbox"
                      onChange={(event) =>
                        setDraft((current) => ({ ...current, reviewerIsolation: event.target.checked }))
                      }
                    />
                    <span>独立验收视角（验收时隔离实现者过程对话，依据事实独立判断）</span>
                  </label>

                  <label className="checkbox-line form-grid-span-2">
                    <input
                      checked={draft.planBeforeEdit}
                      type="checkbox"
                      onChange={(event) =>
                        setDraft((current) => ({ ...current, planBeforeEdit: event.target.checked }))
                      }
                    />
                    <span>改代码前先报方案（供负责人核对）</span>
                  </label>
                  <small className="field-hint form-grid-span-2">
                    开启后，该成员动写代码前须先在任务工作间提交不超过 10 行的简要方案，获负责人确认后再动手。
                  </small>

                  <label className="checkbox-line form-grid-span-2">
                    <input
                      checked={draft.directChatEnabled}
                      type="checkbox"
                      onChange={(event) =>
                        setDraft((current) => ({
                          ...current,
                          directChatEnabled: event.target.checked,
                        }))
                      }
                    />
                    <span>私聊固定为角色模式</span>
                  </label>
                  <small className="field-hint form-grid-span-2">
                    开启后，私聊该机器人即固定进入此「角色模式」，专门用于 1 对 1 养成该角色（调教习惯、安装专属技能与工具、沉淀记忆或单兵处理任务）；默认开启，关闭后私聊该机器人将仅提示前往群聊协作。
                  </small>

                  <div className="advanced-disclosure form-grid-span-2">
                    <button
                      aria-expanded={advancedOpen}
                      className="advanced-disclosure-toggle"
                      type="button"
                      onClick={() => setAdvancedOpen((prev) => !prev)}
                    >
                      <span className="advanced-disclosure-title">
                        {advancedOpen
                          ? "▾ 高级：系统提示词与专属技能/工具"
                          : "▸ 高级：系统提示词与专属技能/工具"}
                      </span>
                      <span className="advanced-disclosure-summary">
                        {draft.systemPrompt.trim() ? "已配置提示词" : "未配置提示词"}
                      </span>
                    </button>

                    {advancedOpen ? (
                      <div className="advanced-disclosure-body">
                        <div className="form-grid stack-top">
                          <label className="field form-grid-span-2">
                            <span>角色系统提示词（可选）</span>
                            <textarea
                              placeholder="定义这个角色的工作法则、专属工具用法或禁止项；仅注入给该角色自己，不占其他同事上下文。"
                              rows={5}
                              value={draft.systemPrompt}
                              onChange={(event) =>
                                setDraft((current) => ({
                                  ...current,
                                  systemPrompt: event.target.value,
                                }))
                              }
                            />
                          </label>

                          {editorMode === "edit" && activeRole ? (
                            <div className="form-grid-span-2">
                              <TeamRoleKitPanel expanded={advancedOpen} roleId={activeRole.id} />
                            </div>
                          ) : (
                            <small className="field-hint form-grid-span-2">
                              创建角色并开启「私聊固定为角色模式」后，可在这里查看和管理该角色的专属技能与工具。
                            </small>
                          )}
                        </div>
                      </div>
                    ) : null}
                  </div>
                </div>
              </ConfigFormDetailCard>
            }
            emptyLoadErrorTitle="无法读取 AI 团队配置"
            getItemSummary={(role) =>
              `${findBotDisplayName(role.gatewayId)} · ${backendDisplayLabel(role.backend)}${
                role.directChatEnabled ? " · 角色模式" : ""
              }${
                role.planBeforeEdit ? " · 先报方案" : ""
              }${
                role.specialties?.trim() ? ` · ${role.specialties.trim()}` : ""
              }`
            }
            getItemTag={(role) =>
              `${role.isLeader ? "负责人" : "成员"}${
                (role.maxConcurrency ?? 1) > 1 ? ` · 并发×${role.maxConcurrency}` : ""
              }`
            }
            getItemTitle={(role) => role.name}
            renderItemBadges={(role) => {
              const targetID = role.nodeId?.trim() || LOCAL_NODE_ID;
              const matchedNode =
                withFallbackLocalNode(nodes).find((item) => item.id === targetID) ?? null;
              const label = nodeDisplayTitle(matchedNode, targetID);
              const online = matchedNode ? matchedNode.online : false;
              return (
                <>
                  <span className="robot-tag">{label}</span>
                  <span className={`badge ${online ? "good" : "warn"}`}>
                    {online ? "在线" : "离线"}
                  </span>
                </>
              );
            }}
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

          {cutoverConfirm ? (
            <div className="modal-backdrop" role="presentation">
              <div
                className="modal-card"
                role="dialog"
                aria-modal="true"
                aria-labelledby="cutover-confirm-title"
              >
                <h3 id="cutover-confirm-title">确认切换机器人至团队角色</h3>
                <p className="modal-copy">{cutoverConfirm.message}</p>
                <div className="modal-actions">
                  <button
                    className="secondary-button"
                    type="button"
                    onClick={() => setCutoverConfirm(null)}
                  >
                    取消
                  </button>
                  <button
                    className="primary-button"
                    disabled={actionBusy === "save-team-role"}
                    type="button"
                    onClick={() => void handleConfirmSingleChatCutover()}
                  >
                    确认并切换
                  </button>
                </div>
              </div>
            </div>
          ) : null}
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
                      <label className="field">
                        <span>工作目录所在节点</span>
                        <select
                          aria-label="工作目录所在节点"
                          disabled={projectBusy !== ""}
                          value={workspaceDrafts[project.id]?.nodeId ?? LOCAL_NODE_ID}
                          onChange={(event) => {
                            const nextNodeID = event.target.value;
                            setWorkspaceDrafts((prev) => ({
                              ...prev,
                              [project.id]: {
                                nodeId: nextNodeID,
                                path: prev[project.id]?.path ?? "",
                              },
                            }));
                          }}
                        >
                          {withFallbackLocalNode(nodes).map((node) => (
                            <option key={node.id} value={node.id}>
                              {nodeDisplayTitle(node)}
                              {node.online ? "（在线）" : "（离线）"}
                            </option>
                          ))}
                        </select>
                      </label>

                      <label className="field">
                        <span>工作目录</span>
                        <div className="inline-status-row">
                          <input
                            aria-label="工作目录"
                            placeholder="例如：/var/workspaces/app 或 D:\repos\app（留空使用团队默认隔离目录）"
                            value={workspaceDrafts[project.id]?.path ?? ""}
                            onChange={(event) =>
                              setWorkspaceDrafts((prev) => ({
                                ...prev,
                                [project.id]: {
                                  nodeId: prev[project.id]?.nodeId ?? LOCAL_NODE_ID,
                                  path: event.target.value,
                                },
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

function workspaceDraftFromProject(project: TeamProjectSummary): WorkspaceDraft {
  const rawRoot = project.workspaceRoot ?? "";
  const parsed = parseNodeWorkspaceSpec(rawRoot);
  const hasExplicitPrefix =
    parsed.nodeId !== LOCAL_NODE_ID ||
    rawRoot.trim().startsWith(`${LOCAL_NODE_ID}:`);
  if (hasExplicitPrefix) {
    return parsed;
  }
  return {
    nodeId: project.primaryWorkspaceNodeId?.trim() || LOCAL_NODE_ID,
    path: rawRoot,
  };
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
