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
  DeepSeekProfileSummary,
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
import { TeamRoleKitPanel } from "./TeamRoleKitPanel";

type TeamSectionProps = {
  apps: FeishuAppSummary[];
  codexProfiles: CodexProfileSummary[];
  claudeProfiles: ClaudeProfileSummary[];
  openCodeProfiles: OpenCodeProfileSummary[];
  deepSeekProfiles?: DeepSeekProfileSummary[];
};

type TeamSubTab = "roles" | "projects";

type RoleDraft = {
  name: string;
  archetype: string;
  isLeader: boolean;
  reviewerIsolation: boolean;
  specialties: string;
  maxConcurrency: number;
  responsibilities: string;
  systemPrompt: string;
  directChatEnabled: boolean;
  backend: string;
  modelProfile: string;
  gatewayId: string;
};

const newRoleItemID = "new-team-role";

const backendOptions = [
  { value: "codex", label: "Codex" },
  { value: "claude", label: "Claude Code" },
  { value: "opencode", label: "OpenCode" },
  { value: "antigravity", label: "Antigravity (agy)" },
  { value: "deepseek", label: "DeepSeek Harness" },
] as const;

export function TeamSection(props: TeamSectionProps) {
  const {
    apps,
    codexProfiles,
    claudeProfiles,
    openCodeProfiles,
    deepSeekProfiles = [],
  } = props;
  const [subTab, setSubTab] = useState<TeamSubTab>("roles");
  const [roles, setRoles] = useState<TeamRoleSummary[]>([]);
  const [projects, setProjects] = useState<TeamProjectSummary[]>([]);
  const [archetypes, setArchetypes] = useState<TeamArchetypePreset[]>([]);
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
  const [advancedOpen, setAdvancedOpen] = useState(false);
  const antigravityFetchStartedRef = useRef(false);
  const mountedRef = useRef(true);

  const createEmptyDraft = useCallback((): RoleDraft => ({
    name: "",
    archetype: "",
    isLeader: false,
    reviewerIsolation: false,
    specialties: "",
    maxConcurrency: 1,
    responsibilities: "",
    systemPrompt: "",
    directChatEnabled: true,
    backend: "codex",
    modelProfile: "",
    gatewayId: apps[0]?.id ?? "",
  }), [apps]);

  const createDraftFromRole = useCallback((role: TeamRoleSummary): RoleDraft => ({
    name: role.name ?? "",
    archetype: role.archetype ?? "",
    isLeader: Boolean(role.isLeader),
    reviewerIsolation: Boolean(role.reviewerIsolation),
    specialties: role.specialties ?? "",
    maxConcurrency: Math.min(6, Math.max(1, role.maxConcurrency ?? 1)),
    responsibilities: role.responsibilities ?? "",
    systemPrompt: role.systemPrompt ?? "",
    directChatEnabled: Boolean(role.directChatEnabled),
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
    setAdvancedOpen(false);
  }, [activeItemID]);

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
      specialties: draft.specialties.trim(),
      maxConcurrency: Math.min(6, Math.max(1, Math.trunc(Number(draft.maxConcurrency) || 1))),
      responsibilities: draft.responsibilities.trim(),
      systemPrompt: draft.systemPrompt.trim(),
      directChatEnabled: draft.directChatEnabled,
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
    deepSeekProfiles,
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
                          directChatEnabled: !preset.defaultLeader,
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

                  {draft.isLeader && draft.archetype && draft.archetype !== "pa-coordinator" ? (
                    <small className="field-hint form-grid-span-2">
                      💡 建议将团队负责人的快捷角色模板切换为「统筹协调官（PA）(pa-coordinator)」，以便自动开启研发拆单与独立验收协调流程，而非单人包办执行。
                    </small>
                  ) : null}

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

                  <label className="checkbox-field form-grid-span-2">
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
                    开启后，直接私聊该机器人即与该角色 1 对 1 对话（可用于装技能、配工具或单兵干活）；兼职通用编程助手的主力机器人请保持关闭。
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
                          ? "▾ 高级：系统提示词与专属技能工具箱"
                          : "▸ 高级：系统提示词与专属技能工具箱"}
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
              `${findBotDisplayName(role.gatewayId)} · ${backendLabel(role.backend)}${
                role.directChatEnabled ? " · 角色私聊" : ""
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
  deepSeekProfiles: DeepSeekProfileSummary[],
  antigravityModels: AntigravityModelOption[],
  currentModelProfile: string,
): Array<{ id: string; name: string }> {
  switch (backend) {
    case "claude":
      return claudeProfiles.map((item) => ({ id: item.id, name: item.name || item.id }));
    case "opencode":
      return openCodeProfiles.map((item) => ({ id: item.id, name: item.name || item.id }));
    case "deepseek":
      return deepSeekProfiles.map((item) => ({ id: item.id, name: item.name || item.id }));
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
    case "deepseek":
      return "DeepSeek Harness";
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
