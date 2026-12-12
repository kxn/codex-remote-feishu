import { useEffect, useState, type FormEvent } from "react";
import {
  APIRequestError,
  formatError,
  getFeishuAppSingleChatConfig,
  updateFeishuAppSingleChatConfig,
} from "../../lib/api";
import { defaultFallbackModelCards } from "../../lib/modelCards";
import type {
  AntigravityProfileSummary,
  ClaudeProfileSummary,
  CodexProfileSummary,
  DeepSeekProfileSummary,
  FeishuAppSingleChatConfig,
  FeishuAppSingleChatConfigWriteRequest,
  FeishuAppSummary,
  ModelCard,
  ModelProviderSummary,
  OpenCodeProfileSummary,
  SingleChatDefaultsSettings,
  TeamNodeSummary,
} from "../../lib/types";
import type { DetailNotice } from "./ConfigEditorShared";
import { ModelComboInput } from "./ModelComboInput";
import {
  backendDisplayLabel,
  compatibilityBadgeInfo,
  firstInstalledBackendForNode,
  formatSingleChatAccessModeLabel,
  formatSingleChatReasoningLabel,
  getNodeBackendCapability,
  getRemoteNodeLocalProfiles,
  isProviderHubDispatchEligible,
  LOCAL_NODE_ID,
  localProfilesForBackend,
  nodeDisplayTitle,
  SINGLE_CHAT_ACCESS_MODES,
  SINGLE_CHAT_EXECUTION_BACKENDS,
  SINGLE_CHAT_REASONING_EFFORTS,
  withFallbackLocalNode,
} from "./NodeExecutionShared";
import { modelProviderProtocolLabel } from "./ProfileEditorShared";
import { mergeModelOptions, ModelCardMatchHint } from "./profileModelUtils";

type BotSingleChatSettingsCardProps = {
  app: FeishuAppSummary;
  nodes: TeamNodeSummary[];
  codexProfiles: CodexProfileSummary[];
  claudeProfiles: ClaudeProfileSummary[];
  openCodeProfiles: OpenCodeProfileSummary[];
  deepSeekProfiles: DeepSeekProfileSummary[];
  antigravityProfiles: AntigravityProfileSummary[];
  modelProviders: ModelProviderSummary[];
  modelCards?: ModelCard[];
  globalDefaults?: SingleChatDefaultsSettings | null;
  onNavigateToGlobalDefaults?: () => void;
  onConfigSaved?: (appId: string, config: FeishuAppSingleChatConfig) => void;
};

function createDraftFromSingleChatConfig(
  cfg?: FeishuAppSingleChatConfig,
): FeishuAppSingleChatConfig {
  return {
    gatewayId: cfg?.gatewayId,
    nodeId: cfg?.nodeId?.trim() || LOCAL_NODE_ID,
    nodeLockMode: cfg?.nodeLockMode === "pinned" ? "pinned" : "flexible",
    backend: cfg?.backend?.trim() || "codex",
    codexProfileId: cfg?.codexProfileId ?? "",
    claudeProfileId: cfg?.claudeProfileId ?? "",
    openCodeProfileId: cfg?.openCodeProfileId ?? "",
    antigravityProfileId: cfg?.antigravityProfileId ?? "",
    deepSeekProfileId: cfg?.deepSeekProfileId ?? "",
    remoteModelSource:
      cfg?.remoteModelSource === "hub_dispatch" ? "hub_dispatch" : "node_local",
    remoteLocalProfileName: cfg?.remoteLocalProfileName ?? "",
    remoteHubProviderId: cfg?.remoteHubProviderId ?? "",
    remoteHubModel: cfg?.remoteHubModel ?? "",
    desiredAccessMode: cfg?.desiredAccessMode ?? "",
    desiredReasoningEffort: cfg?.desiredReasoningEffort ?? "",
    effectiveAccessMode: cfg?.effectiveAccessMode,
    effectivePlanMode: cfg?.effectivePlanMode,
    accessMappingNote: cfg?.accessMappingNote,
    effectiveReasoningEffort: cfg?.effectiveReasoningEffort,
    reasoningMappingNote: cfg?.reasoningMappingNote,
  };
}

function activeLocalProfileIdForBackend(
  cfg: FeishuAppSingleChatConfig,
  backend: string,
): string {
  switch (backend) {
    case "claude":
      return cfg.claudeProfileId ?? "";
    case "opencode":
      return cfg.openCodeProfileId ?? "";
    case "antigravity":
      return cfg.antigravityProfileId ?? "";
    case "deepseek":
      return cfg.deepSeekProfileId ?? "";
    default:
      return cfg.codexProfileId ?? "";
  }
}

function patchLocalProfileIdForBackend(
  backend: string,
  profileId: string,
): Partial<FeishuAppSingleChatConfig> {
  switch (backend) {
    case "claude":
      return { claudeProfileId: profileId };
    case "opencode":
      return { openCodeProfileId: profileId };
    case "antigravity":
      return { antigravityProfileId: profileId };
    case "deepseek":
      return { deepSeekProfileId: profileId };
    default:
      return { codexProfileId: profileId };
  }
}

export function BotSingleChatSettingsCard({
  app,
  nodes,
  codexProfiles,
  claudeProfiles,
  openCodeProfiles,
  deepSeekProfiles,
  antigravityProfiles,
  modelProviders,
  modelCards = defaultFallbackModelCards,
  globalDefaults,
  onNavigateToGlobalDefaults,
  onConfigSaved,
}: BotSingleChatSettingsCardProps) {
  const [draft, setDraft] = useState<FeishuAppSingleChatConfig>(() =>
    createDraftFromSingleChatConfig(app.singleChatConfig),
  );
  const [notes, setNotes] = useState<string[]>([]);
  const [loading, setLoading] = useState(false);
  const [saving, setSaving] = useState(false);
  const [notice, setNotice] = useState<DetailNotice | null>(null);

  useEffect(() => {
    setDraft(createDraftFromSingleChatConfig(app.singleChatConfig));
    setNotes([]);
    setNotice(null);

    let cancelled = false;
    setLoading(true);
    void getFeishuAppSingleChatConfig(app.id)
      .then((res) => {
        if (cancelled) {
          return;
        }
        if (res.config) {
          setDraft(createDraftFromSingleChatConfig(res.config));
        }
        setNotes(res.notes ?? []);
      })
      .catch(() => {
        // Keep hydrated summary config / defaults if endpoint is unavailable in isolated tests.
      })
      .finally(() => {
        if (!cancelled) {
          setLoading(false);
        }
      });

    return () => {
      cancelled = true;
    };
  }, [app.id]);

  const nodeOptions = withFallbackLocalNode(nodes);
  const normalizedNodeID = draft.nodeId.trim() || LOCAL_NODE_ID;
  const selectedNode =
    nodeOptions.find((item) => item.id === normalizedNodeID) ?? null;
  const isMissingNode = Boolean(normalizedNodeID && !selectedNode);
  const isRemoteNode = normalizedNodeID !== LOCAL_NODE_ID;
  const compat = compatibilityBadgeInfo(selectedNode?.compatibility);

  const selectedBackendCap = getNodeBackendCapability(selectedNode, draft.backend);
  const isLegacyUninstalledBackend =
    selectedBackendCap.known && !selectedBackendCap.installed;

  const isCodexLive = draft.backend === "codex-live";
  const isNodeLocalOnlyBackend =
    draft.backend === "antigravity" || isCodexLive;

  const effectiveRemoteModelSource: "node_local" | "hub_dispatch" =
    isNodeLocalOnlyBackend
      ? "node_local"
      : draft.remoteModelSource === "hub_dispatch"
        ? "hub_dispatch"
        : "node_local";

  const localProfileId = activeLocalProfileIdForBackend(draft, draft.backend);
  const localProfileOptions = localProfilesForBackend(
    draft.backend,
    {
      codexProfiles,
      claudeProfiles,
      openCodeProfiles,
      deepSeekProfiles,
      antigravityProfiles,
    },
    localProfileId,
  );

  const remoteLocalProfiles = getRemoteNodeLocalProfiles(
    selectedNode,
    draft.backend,
  );
  const hasDanglingRemoteProfile =
    isRemoteNode &&
    effectiveRemoteModelSource === "node_local" &&
    Boolean(draft.remoteLocalProfileName?.trim()) &&
    !remoteLocalProfiles.some(
      (p) =>
        p.id === draft.remoteLocalProfileName?.trim() ||
        p.name === draft.remoteLocalProfileName?.trim(),
    );

  const eligibleHubProviders = modelProviders.filter((p) =>
    isProviderHubDispatchEligible(p, draft.backend),
  );
  const selectedHubProvider =
    eligibleHubProviders.find(
      (p) => p.id === (draft.remoteHubProviderId ?? "").trim(),
    ) ?? null;
  const rawMatchedHubProvider =
    modelProviders.find(
      (p) => p.id === (draft.remoteHubProviderId ?? "").trim(),
    ) ?? null;
  const isDanglingOrIneligibleProvider =
    isRemoteNode &&
    effectiveRemoteModelSource === "hub_dispatch" &&
    Boolean((draft.remoteHubProviderId ?? "").trim()) &&
    !selectedHubProvider;

  const hubModelOptions = mergeModelOptions([], selectedHubProvider?.extraModels);

  function handleNodeChange(nextNodeID: string) {
    const nextNode = nodeOptions.find((item) => item.id === nextNodeID) ?? null;
    const currentCap = getNodeBackendCapability(nextNode, draft.backend);
    let nextBackend = draft.backend;
    let backendChanged = false;
    if (currentCap.known && !currentCap.installed) {
      const firstInstalled = firstInstalledBackendForNode(nextNode);
      if (firstInstalled) {
        nextBackend = firstInstalled;
        backendChanged = firstInstalled !== draft.backend;
      }
    }
    const nextIsLocal = nextNodeID === LOCAL_NODE_ID;
    setDraft((prev) => ({
      ...prev,
      nodeId: nextNodeID,
      backend: nextBackend,
      remoteModelSource:
        nextIsLocal ||
        nextBackend === "antigravity" ||
        nextBackend === "codex-live"
          ? "node_local"
          : prev.remoteModelSource,
      remoteLocalProfileName: "",
      ...(backendChanged || nextBackend === "codex-live"
        ? { remoteHubProviderId: "", remoteHubModel: "" }
        : {}),
    }));
  }

  function handleBackendChange(nextBackend: string) {
    setDraft((prev) => ({
      ...prev,
      backend: nextBackend,
      remoteLocalProfileName: "",
      remoteHubProviderId: "",
      remoteHubModel: "",
      remoteModelSource:
        nextBackend === "antigravity" || nextBackend === "codex-live"
          ? "node_local"
          : prev.remoteModelSource,
    }));
  }

  async function handleSave(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setNotice(null);

    if (isLegacyUninstalledBackend) {
      setNotice({
        tone: "warn",
        message: `节点「${nodeDisplayTitle(selectedNode, normalizedNodeID)}」未安装「${backendDisplayLabel(draft.backend)}」，请先切换为已安装的对话后端。`,
      });
      return;
    }

    if (
      isRemoteNode &&
      effectiveRemoteModelSource === "hub_dispatch" &&
      !(draft.remoteHubProviderId ?? "").trim()
    ) {
      setNotice({
        tone: "warn",
        message: "请选择已配置 API Key 的模型提供方用于跨机下发。",
      });
      return;
    }

    setSaving(true);
    try {
      const payload: FeishuAppSingleChatConfigWriteRequest = {
        nodeId: normalizedNodeID,
        nodeLockMode: draft.nodeLockMode === "pinned" ? "pinned" : "flexible",
        backend: draft.backend,
        codexProfileId: draft.codexProfileId || "",
        claudeProfileId: draft.claudeProfileId || "",
        openCodeProfileId: draft.openCodeProfileId || "",
        antigravityProfileId: draft.antigravityProfileId || "",
        deepSeekProfileId: draft.deepSeekProfileId || "",
        remoteModelSource: isRemoteNode ? effectiveRemoteModelSource : "node_local",
        remoteLocalProfileName:
          isRemoteNode && effectiveRemoteModelSource === "node_local"
            ? (draft.remoteLocalProfileName ?? "").trim()
            : "",
        remoteHubProviderId:
          isRemoteNode && effectiveRemoteModelSource === "hub_dispatch"
            ? (draft.remoteHubProviderId ?? "").trim()
            : "",
        remoteHubModel:
          isRemoteNode && effectiveRemoteModelSource === "hub_dispatch"
            ? (draft.remoteHubModel ?? "").trim()
            : "",
        desiredAccessMode: draft.desiredAccessMode || "",
        desiredReasoningEffort: draft.desiredReasoningEffort || "",
      };

      const res = await updateFeishuAppSingleChatConfig(app.id, payload);
      const savedConfig = createDraftFromSingleChatConfig(res.config);
      setDraft(savedConfig);
      setNotes(res.notes ?? []);
      setNotice({ tone: "good", message: "单聊执行配置已保存。" });
      onConfigSaved?.(app.id, res.config);
    } catch (error) {
      if (
        error instanceof APIRequestError &&
        (error.status === 409 || error.code === "bot_busy")
      ) {
        setNotice({
          tone: "warn",
          message:
            error.message?.trim() ||
            "当前机器人有正在运行的单聊对话，请等待本轮回复结束后再修改执行节点或后端。",
        });
      } else {
        setNotice({ tone: "danger", message: formatError(error) });
      }
    } finally {
      setSaving(false);
    }
  }

  return (
    <section className="card" aria-label="单聊执行配置">
      <div className="card-head">
        <div>
          <h3>单聊执行配置</h3>
          <p className="card-sub">
            为通用单聊机器人指定运行机器、对话后端、模型来源与默认偏好。
          </p>
        </div>
        {onNavigateToGlobalDefaults ? (
          <button
            className="ghost-button"
            type="button"
            onClick={onNavigateToGlobalDefaults}
          >
            调整全局默认
          </button>
        ) : null}
      </div>

      {notice ? (
        <div className={`notice-banner ${notice.tone} stack-top`} role="status">
          {notice.message}
        </div>
      ) : null}

      {loading && !app.singleChatConfig ? (
        <div className="loading-line">
          <span className="spinner" />
          正在读取单聊执行配置…
        </div>
      ) : (
        <form noValidate onSubmit={(e) => void handleSave(e)}>
          <div className="form-grid stack-top">
            <label className="field">
              <span>执行节点</span>
              <div className="inline-status-row">
                <select
                  aria-label="执行节点"
                  disabled={saving}
                  value={normalizedNodeID}
                  onChange={(event) => handleNodeChange(event.target.value)}
                >
                  {isMissingNode ? (
                    <option disabled value={normalizedNodeID}>
                      已失效节点（{normalizedNodeID}）
                    </option>
                  ) : null}
                  {nodeOptions.map((node) => (
                    <option key={node.id} value={node.id}>
                      {nodeDisplayTitle(node)}
                      {node.online ? "（在线）" : "（离线）"}
                    </option>
                  ))}
                </select>
                {selectedNode ? (
                  <span className={`badge ${selectedNode.online ? "good" : "warn"}`}>
                    {selectedNode.online ? "在线" : "离线"}
                  </span>
                ) : null}
              </div>
              {isMissingNode ? (
                <small className="field-hint error-text">
                  原绑定节点（{normalizedNodeID}）已不存在，请重新选择可用执行节点。
                </small>
              ) : compat && compat.tone === "danger" ? (
                <small className="field-hint error-text">
                  节点版本不兼容，请先前往「执行节点」升级后再使用。
                </small>
              ) : selectedNode && !selectedNode.online ? (
                <small className="field-hint">
                  当前所选节点离线，需节点恢复在线后才能发起新会话。
                </small>
              ) : null}
            </label>

            <label className="field">
              <span>节点锁定模式</span>
              <select
                aria-label="节点锁定模式"
                disabled={saving}
                value={draft.nodeLockMode}
                onChange={(event) =>
                  setDraft((prev) => ({
                    ...prev,
                    nodeLockMode:
                      event.target.value === "pinned" ? "pinned" : "flexible",
                  }))
                }
              >
                <option value="flexible">允许飞书内 /node 切换 (flexible)</option>
                <option value="pinned">锁定节点 (pinned)</option>
              </select>
            </label>

            <label className="field">
              <span>对话后端</span>
              <select
                aria-label="单聊对话后端"
                disabled={saving}
                value={draft.backend}
                onChange={(event) => handleBackendChange(event.target.value)}
              >
                {SINGLE_CHAT_EXECUTION_BACKENDS.map((item) => {
                  const cap = getNodeBackendCapability(selectedNode, item.value);
                  const uninstalled = cap.known && !cap.installed;
                  return (
                    <option
                      key={item.value}
                      disabled={uninstalled}
                      value={item.value}
                    >
                      {item.label}
                      {uninstalled ? "（该节点未安装）" : ""}
                    </option>
                  );
                })}
              </select>
              {selectedBackendCap.known &&
              selectedBackendCap.installed &&
              selectedBackendCap.version ? (
                <small className="field-hint">
                  已检测到版本：{selectedBackendCap.version}
                </small>
              ) : null}
            </label>

            {isLegacyUninstalledBackend ? (
              <div className="notice-banner warn form-grid-span-2" role="alert">
                当前保存的对话后端「{backendDisplayLabel(draft.backend)}」在节点「
                {nodeDisplayTitle(selectedNode, normalizedNodeID)}」上未安装，请切换为该节点已安装的对话后端后再保存。
              </div>
            ) : null}

            {isRemoteNode ? (
              <>
                <label className="field">
                  <span>模型来源</span>
                  <select
                    aria-label="单聊模型来源"
                    disabled={saving || isNodeLocalOnlyBackend}
                    value={effectiveRemoteModelSource}
                    onChange={(event) =>
                      setDraft((prev) => ({
                        ...prev,
                        remoteModelSource:
                          event.target.value === "hub_dispatch"
                            ? "hub_dispatch"
                            : "node_local",
                        remoteLocalProfileName: "",
                        remoteHubProviderId: "",
                        remoteHubModel: "",
                      }))
                    }
                  >
                    <option value="node_local">使用节点本地配置 (node_local)</option>
                    {!isNodeLocalOnlyBackend ? (
                      <option value="hub_dispatch">
                        Hub API-Key 跨机下发 (hub_dispatch)
                      </option>
                    ) : null}
                  </select>
                  {draft.backend === "antigravity" ? (
                    <small className="field-hint">
                      Antigravity 仅支持节点本机登录，禁止跨机下发凭据。
                    </small>
                  ) : null}
                  {isCodexLive ? (
                    <small className="field-hint">
                      Codex Live 直连节点共享 Codex Daemon（~/.codex），仅支持节点本地环境，不支持 Hub 跨机下发。
                    </small>
                  ) : null}
                </label>

                {effectiveRemoteModelSource === "node_local" ? (
                  isCodexLive ? (
                    <div className="field">
                      <span>节点本地配置</span>
                      <div className="detail">跟随节点 ~/.codex 共享 Daemon</div>
                      <small className="field-hint">
                        Codex Live 直接接入节点正在运行的共享 Codex Daemon，无需也不支持选择独立 Profile。
                      </small>
                    </div>
                  ) : (
                    <label className="field">
                      <span>节点本地配置</span>
                      <select
                        aria-label="节点本地配置"
                        disabled={saving}
                        value={draft.remoteLocalProfileName ?? ""}
                        onChange={(event) =>
                          setDraft((prev) => ({
                            ...prev,
                            remoteLocalProfileName: event.target.value,
                          }))
                        }
                      >
                        <option value="">使用节点默认配置</option>
                        {hasDanglingRemoteProfile ? (
                          <option value={draft.remoteLocalProfileName}>
                            {draft.remoteLocalProfileName}（节点未上报该配置）
                          </option>
                        ) : null}
                        {remoteLocalProfiles.map((prof) => {
                          const value = prof.id || prof.name;
                          const label = prof.model?.trim()
                            ? `${prof.name}（${prof.model.trim()}）`
                            : prof.name;
                          return (
                            <option
                              key={value}
                              disabled={prof.available === false}
                              value={value}
                            >
                              {label}
                              {prof.available === false ? "（不可用）" : ""}
                            </option>
                          );
                        })}
                      </select>
                    </label>
                  )
                ) : (
                  <>
                    <label className="field">
                      <span>Hub API-Key 模型提供方</span>
                      <select
                        aria-label="Hub API-Key 模型提供方"
                        disabled={saving}
                        value={draft.remoteHubProviderId ?? ""}
                        onChange={(event) =>
                          setDraft((prev) => ({
                            ...prev,
                            remoteHubProviderId: event.target.value,
                          }))
                        }
                      >
                        <option value="">请选择已配置 API Key 的模型提供方</option>
                        {isDanglingOrIneligibleProvider ? (
                          <option disabled value={draft.remoteHubProviderId}>
                            {rawMatchedHubProvider
                              ? `${rawMatchedHubProvider.name}（不可跨机下发或协议不兼容）`
                              : `已删除的提供方（${draft.remoteHubProviderId}）`}
                          </option>
                        ) : null}
                        {eligibleHubProviders.map((prov) => (
                          <option key={prov.id} value={prov.id}>
                            {prov.name} ({modelProviderProtocolLabel(prov.protocol)})
                          </option>
                        ))}
                      </select>
                      {eligibleHubProviders.length === 0 ? (
                        <small className="field-hint">
                          暂无支持 {backendDisplayLabel(draft.backend)} 且配置了 API Key 的模型提供方（OAuth 凭据仅限本机，不可跨机下发）。
                        </small>
                      ) : (
                        <small className="field-hint">
                          仅允许已配置 API Key 且兼容当前后端的提供方；OAuth 登录凭据仅限本机。
                        </small>
                      )}
                    </label>

                    <div className="field">
                      <ModelComboInput
                        disabled={saving}
                        hint={
                          <ModelCardMatchHint
                            model={draft.remoteHubModel ?? ""}
                            modelCards={modelCards}
                          />
                        }
                        label="下发模型"
                        modelCards={modelCards}
                        options={hubModelOptions}
                        placeholder="选择或输入模型 ID"
                        value={draft.remoteHubModel ?? ""}
                        onChange={(nextModel) =>
                          setDraft((prev) => ({ ...prev, remoteHubModel: nextModel }))
                        }
                      />
                    </div>
                  </>
                )}
              </>
            ) : isCodexLive ? (
              <div className="field">
                <span>本地模型配置</span>
                <div className="detail">跟随宿主机 ~/.codex 共享 Daemon</div>
                <small className="field-hint">
                  Codex Live 直接接入本机共享 Codex Daemon，跟随宿主机 `~/.codex` 环境，不支持切换独立 Profile。
                </small>
              </div>
            ) : (
              <label className="field">
                <span>本地模型配置</span>
                <select
                  aria-label="本地模型配置"
                  disabled={saving}
                  value={localProfileId}
                  onChange={(event) =>
                    setDraft((prev) => ({
                      ...prev,
                      ...patchLocalProfileIdForBackend(
                        draft.backend,
                        event.target.value,
                      ),
                    }))
                  }
                >
                  <option value="">默认配置</option>
                  {localProfileOptions.map((item) => (
                    <option key={item.id} value={item.id}>
                      {item.name}
                    </option>
                  ))}
                </select>
              </label>
            )}

            <label className="field">
              <span>权限与审批模式</span>
              <select
                aria-label="单聊权限与审批模式"
                disabled={saving}
                value={draft.desiredAccessMode ?? ""}
                onChange={(event) =>
                  setDraft((prev) => ({
                    ...prev,
                    desiredAccessMode: event.target.value,
                  }))
                }
              >
                <option value="">
                  跟随全局默认（
                  {formatSingleChatAccessModeLabel(globalDefaults?.defaultAccessMode)}）
                </option>
                {SINGLE_CHAT_ACCESS_MODES.map((opt) => (
                  <option key={opt.value} value={opt.value}>
                    {opt.label}
                  </option>
                ))}
              </select>
              {draft.effectiveAccessMode || draft.accessMappingNote ? (
                <small className="field-hint">
                  {draft.effectiveAccessMode
                    ? `当前生效：${formatSingleChatAccessModeLabel(draft.effectiveAccessMode)}`
                    : ""}
                  {draft.accessMappingNote ? ` · ${draft.accessMappingNote}` : ""}
                </small>
              ) : null}
            </label>

            <label className="field">
              <span>推理强度</span>
              <select
                aria-label="单聊推理强度"
                disabled={saving}
                value={draft.desiredReasoningEffort ?? ""}
                onChange={(event) =>
                  setDraft((prev) => ({
                    ...prev,
                    desiredReasoningEffort: event.target.value,
                  }))
                }
              >
                <option value="">
                  跟随全局默认（
                  {formatSingleChatReasoningLabel(
                    globalDefaults?.defaultReasoningEffort,
                  )}
                  ）
                </option>
                {SINGLE_CHAT_REASONING_EFFORTS.map((opt) => (
                  <option key={opt.value} value={opt.value}>
                    {opt.label}
                  </option>
                ))}
              </select>
              {draft.effectiveReasoningEffort || draft.reasoningMappingNote ? (
                <small className="field-hint">
                  {draft.effectiveReasoningEffort
                    ? `当前生效：${formatSingleChatReasoningLabel(draft.effectiveReasoningEffort)}`
                    : ""}
                  {draft.reasoningMappingNote ? ` · ${draft.reasoningMappingNote}` : ""}
                </small>
              ) : null}
            </label>
          </div>

          {notes.length > 0 ? (
            <div className="notice-banner warn stack-top">
              {notes.map((item, idx) => (
                <div key={idx}>{item}</div>
              ))}
            </div>
          ) : null}

          <div className="button-row">
            <button className="primary-button" disabled={saving} type="submit">
              {saving ? "保存中…" : "保存单聊配置"}
            </button>
          </div>
        </form>
      )}
    </section>
  );
}
