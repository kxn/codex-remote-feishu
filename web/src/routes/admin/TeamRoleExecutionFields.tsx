import type {
  AntigravityProfileSummary,
  ClaudeProfileSummary,
  CodexProfileSummary,
  DeepSeekProfileSummary,
  ModelCard,
  ModelProviderSummary,
  OpenCodeProfileSummary,
  TeamNodeSummary,
} from "../../lib/types";
import { defaultFallbackModelCards } from "../../lib/modelCards";
import { ModelComboInput } from "./ModelComboInput";
import {
  backendDisplayLabel,
  compatibilityBadgeInfo,
  EXECUTION_BACKENDS,
  firstInstalledBackendForNode,
  getNodeBackendCapability,
  getRemoteNodeLocalProfiles,
  isProviderHubDispatchEligible,
  LOCAL_NODE_ID,
  localProfilesForBackend,
  nodeDisplayTitle,
  withFallbackLocalNode,
} from "./NodeExecutionShared";
import { modelProviderProtocolLabel } from "./ProfileEditorShared";
import { mergeModelOptions, ModelCardMatchHint } from "./profileModelUtils";

export type TeamRoleExecutionDraft = {
  nodeId: string;
  backend: string;
  modelProfile: string;
  modelSource: "node_local" | "hub_dispatch";
  localProfileName: string;
  hubProviderId: string;
};

type TeamRoleExecutionFieldsProps = {
  nodes: TeamNodeSummary[];
  draft: TeamRoleExecutionDraft;
  onPatchDraft: (patch: Partial<TeamRoleExecutionDraft>) => void;
  codexProfiles: CodexProfileSummary[];
  claudeProfiles: ClaudeProfileSummary[];
  openCodeProfiles: OpenCodeProfileSummary[];
  deepSeekProfiles: DeepSeekProfileSummary[];
  antigravityProfiles: AntigravityProfileSummary[];
  modelProviders: ModelProviderSummary[];
  modelCards?: ModelCard[];
  disabled?: boolean;
};

export function TeamRoleExecutionFields({
  nodes,
  draft,
  onPatchDraft,
  codexProfiles,
  claudeProfiles,
  openCodeProfiles,
  deepSeekProfiles,
  antigravityProfiles,
  modelProviders,
  modelCards = defaultFallbackModelCards,
  disabled = false,
}: TeamRoleExecutionFieldsProps) {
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

  const effectiveRemoteModelSource: "node_local" | "hub_dispatch" =
    draft.backend === "antigravity" ? "node_local" : draft.modelSource;

  const remoteLocalProfiles = getRemoteNodeLocalProfiles(
    selectedNode,
    draft.backend,
  );
  const hasDanglingLocalProfile =
    isRemoteNode &&
    effectiveRemoteModelSource === "node_local" &&
    Boolean(draft.localProfileName.trim()) &&
    !remoteLocalProfiles.some(
      (p) =>
        p.id === draft.localProfileName.trim() ||
        p.name === draft.localProfileName.trim(),
    );

  const eligibleHubProviders = modelProviders.filter((p) =>
    isProviderHubDispatchEligible(p, draft.backend),
  );
  const selectedHubProvider =
    eligibleHubProviders.find((p) => p.id === draft.hubProviderId.trim()) ?? null;
  const rawMatchedHubProvider =
    modelProviders.find((p) => p.id === draft.hubProviderId.trim()) ?? null;
  const isDanglingOrIneligibleProvider =
    isRemoteNode &&
    effectiveRemoteModelSource === "hub_dispatch" &&
    Boolean(draft.hubProviderId.trim()) &&
    !selectedHubProvider;

  const availableLocalProfiles = localProfilesForBackend(
    draft.backend,
    {
      codexProfiles,
      claudeProfiles,
      openCodeProfiles,
      deepSeekProfiles,
      antigravityProfiles,
    },
    draft.modelProfile,
  );
  const isLegacyAntigravityRawModel =
    draft.backend === "antigravity" &&
    Boolean(draft.modelProfile.trim()) &&
    draft.modelProfile.trim() !== "default" &&
    !draft.modelProfile.trim().startsWith("agp_") &&
    !antigravityProfiles.some((item) => item.id === draft.modelProfile.trim());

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
    onPatchDraft({
      nodeId: nextNodeID,
      backend: nextBackend,
      modelSource:
        nextIsLocal || nextBackend === "antigravity"
          ? "node_local"
          : draft.modelSource,
      localProfileName: "",
      ...(nextIsLocal || backendChanged
        ? { modelProfile: "", hubProviderId: "" }
        : {}),
    });
  }

  function handleBackendChange(nextBackend: string) {
    onPatchDraft({
      backend: nextBackend,
      modelProfile: "",
      localProfileName: "",
      hubProviderId: "",
      modelSource:
        nextBackend === "antigravity" ? "node_local" : draft.modelSource,
    });
  }

  return (
    <>
      <label className="field">
        <span>运行节点</span>
        <div className="inline-status-row">
          <select
            aria-label="运行节点"
            disabled={disabled}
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
          {compat && compat.tone !== "good" ? (
            <span className={`badge ${compat.tone}`}>{compat.label}</span>
          ) : null}
        </div>
        {isMissingNode ? (
          <small className="field-hint error-text">
            原绑定节点（{normalizedNodeID}）已不存在，请重新选择可用运行节点。
          </small>
        ) : selectedNode && selectedNode.compatibility === "incompatible" ? (
          <small className="field-hint error-text">
            该节点版本与中心服务不兼容，暂不可稳定派发任务，请先前往「执行节点」执行 OTA 升级。
          </small>
        ) : selectedNode && !selectedNode.online ? (
          <small className="field-hint">
            该节点当前离线，任务将等待节点恢复在线后继续派发。
          </small>
        ) : null}
      </label>

      <label className="field">
        <span>对话后端</span>
        <select
          aria-label="对话后端"
          disabled={disabled}
          value={draft.backend}
          onChange={(event) => handleBackendChange(event.target.value)}
        >
          {EXECUTION_BACKENDS.map((item) => {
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
        {selectedBackendCap.known && selectedBackendCap.installed && selectedBackendCap.version ? (
          <small className="field-hint">
            节点已安装版本：{selectedBackendCap.version}
          </small>
        ) : null}
      </label>

      {isLegacyUninstalledBackend ? (
        <div className="notice-banner warn form-grid-span-2" role="alert">
          当前角色配置的对话后端「{backendDisplayLabel(draft.backend)}」在节点「
          {nodeDisplayTitle(selectedNode, normalizedNodeID)}」上未安装
          {selectedBackendCap.reason ? `（${selectedBackendCap.reason}）` : ""}
          。请切换为该节点已安装的对话后端，或在目标节点安装后点击「重新探测」。
        </div>
      ) : null}

      {isRemoteNode ? (
        <>
          <label className="field">
            <span>模型来源</span>
            <select
              aria-label="模型来源"
              disabled={disabled || draft.backend === "antigravity"}
              value={effectiveRemoteModelSource}
              onChange={(event) =>
                onPatchDraft({
                  modelSource:
                    event.target.value === "hub_dispatch"
                      ? "hub_dispatch"
                      : "node_local",
                  modelProfile: "",
                  localProfileName: "",
                  hubProviderId: "",
                })
              }
            >
              <option value="node_local">使用节点本地配置 (node_local)</option>
              {draft.backend !== "antigravity" ? (
                <option value="hub_dispatch">Hub API-Key 跨机下发 (hub_dispatch)</option>
              ) : null}
            </select>
            {draft.backend === "antigravity" ? (
              <small className="field-hint">
                Antigravity 仅支持节点本机登录，不可跨节点下发凭据。
              </small>
            ) : null}
          </label>

          {effectiveRemoteModelSource === "node_local" ? (
            <label className="field">
              <span>远端节点配置名</span>
              <select
                aria-label="远端节点配置名"
                disabled={disabled}
                value={draft.localProfileName}
                onChange={(event) =>
                  onPatchDraft({ localProfileName: event.target.value })
                }
              >
                <option value="">使用节点默认配置</option>
                {hasDanglingLocalProfile ? (
                  <option value={draft.localProfileName}>
                    {draft.localProfileName}（节点未上报该配置）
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
          ) : (
            <>
              <label className="field">
                <span>中心 API 模型源</span>
                <select
                  aria-label="中心 API 模型源"
                  disabled={disabled}
                  value={draft.hubProviderId}
                  onChange={(event) =>
                    onPatchDraft({ hubProviderId: event.target.value })
                  }
                >
                  <option value="">请选择已配置 API Key 的模型源</option>
                  {isDanglingOrIneligibleProvider ? (
                    <option disabled value={draft.hubProviderId}>
                      {rawMatchedHubProvider
                        ? `${rawMatchedHubProvider.name}（不可跨机下发或协议不兼容）`
                        : `已删除的提供方（${draft.hubProviderId}）`}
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
                    暂无支持 {backendDisplayLabel(draft.backend)} 且配置了 API Key 的模型提供方（OAuth 凭据仅限本机使用，禁止跨机下发）。
                  </small>
                ) : (
                  <small className="field-hint">
                    仅列出已保存 API Key 且兼容当前后端的模型提供方（OAuth 账号禁止跨机下发）。
                  </small>
                )}
              </label>

              <div className="field">
                <ModelComboInput
                  disabled={disabled}
                  hint={
                    <ModelCardMatchHint
                      model={draft.modelProfile}
                      modelCards={modelCards}
                    />
                  }
                  label="下发模型"
                  modelCards={modelCards}
                  options={hubModelOptions}
                  placeholder="选择或输入模型 ID（留空则使用提供方首个候选模型）"
                  value={draft.modelProfile}
                  onChange={(nextModel) => onPatchDraft({ modelProfile: nextModel })}
                />
              </div>
            </>
          )}
        </>
      ) : (
        <label className="field">
          <span>模型配置</span>
          <select
            aria-label="模型配置"
            disabled={disabled}
            value={draft.modelProfile}
            onChange={(event) =>
              onPatchDraft({ modelProfile: event.target.value })
            }
          >
            <option value="">
              {draft.backend === "antigravity"
                ? "默认配置（宿主机 agy 登录账号）"
                : "默认配置"}
            </option>
            {availableLocalProfiles.map((profile) => (
              <option key={profile.id} value={profile.id}>
                {profile.name}
              </option>
            ))}
          </select>
          {isLegacyAntigravityRawModel ? (
            <small className="field-hint">
              当前使用历史模型 ID 兼容配置，推荐在「对话后端 → Antigravity」新建具名配置后切换。
            </small>
          ) : null}
        </label>
      )}
    </>
  );
}
