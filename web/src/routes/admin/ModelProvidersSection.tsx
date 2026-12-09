import {
  useEffect,
  useState,
  type Dispatch,
  type FormEvent,
  type SetStateAction,
} from "react";
import {
  APIRequestError,
  formatError,
  requestJSON,
  requestVoid,
  sendJSON,
  sendJSONWithHeaders,
} from "../../lib/api";
import type {
  ModelDiscoverResponse,
  ModelProviderDiscoverRequest,
  ModelProviderResponse,
  ModelProviderSummary,
  ModelProviderWriteRequest,
  ProfileReference,
  ProfileReferencesResponse,
} from "../../lib/types";
import {
  ConfigDeleteConfirmModal,
  ConfigFormDetailCard,
  ConfigSectionShell,
  type ConfigEditorSectionState,
  type EditorMode,
  useConfigEditorSection,
} from "./ConfigEditorShared";
import {
  SELECTABLE_MODEL_PROVIDER_PROTOCOLS,
  appendOrReplaceProfileItem,
  formatProfileReferenceLabel,
  modelProviderProtocolLabel,
  removeProfileItem,
  requiredProfileFieldMessage,
} from "./ProfileEditorShared";

type ModelProviderDraft = {
  name: string;
  protocol: string;
  baseURL: string;
  apiKey: string;
  clearAPIKey: boolean;
  extraModelsText: string;
};

type ModelProvidersSectionProps = {
  providers: ModelProviderSummary[];
  loadError: string;
  setProviders: Dispatch<SetStateAction<ModelProviderSummary[]>>;
  onReload: () => Promise<void>;
  onProvidersChanged?: () => Promise<void> | void;
};

const newModelProviderID = "new-model-provider";

export function ModelProvidersSection(props: ModelProvidersSectionProps) {
  const {
    providers,
    loadError,
    setProviders,
    onReload,
    onProvidersChanged,
  } = props;
  const [deleteReferences, setDeleteReferences] = useState<ProfileReference[]>(
    [],
  );
  const [references, setReferences] = useState<ProfileReference[]>([]);
  const [conflictReferences, setConflictReferences] = useState<
    ProfileReference[]
  >([]);
  const [discovering, setDiscovering] = useState(false);
  const [discoverError, setDiscoverError] = useState("");
  const [discoverNotice, setDiscoverNotice] = useState("");
  const [discoveredModels, setDiscoveredModels] = useState<string[]>([]);

  const editor = useConfigEditorSection<
    ModelProviderSummary,
    ModelProviderDraft
  >({
    items: providers,
    newItemID: newModelProviderID,
    createEmptyDraft,
    createDraftFromItem: createDraftFromProvider,
  });

  const {
    activeItem: activeProvider,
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

  useEffect(() => {
    setConflictReferences([]);
    setDiscovering(false);
    setDiscoverError("");
    setDiscoverNotice("");
    setDiscoveredModels([]);
  }, [activeItemID]);

  useEffect(() => {
    if (editorMode !== "edit" || !activeProvider) {
      setReferences([]);
      return;
    }
    let cancelled = false;
    void requestJSON<ProfileReferencesResponse>(
      `/api/admin/model-providers/${encodeURIComponent(activeProvider.id)}/references`,
    )
      .then((res) => {
        if (!cancelled) {
          setReferences(res.references ?? []);
        }
      })
      .catch(() => {
        if (!cancelled) {
          setReferences([]);
        }
      });
    return () => {
      cancelled = true;
    };
  }, [activeProvider?.id, activeProvider?.revision, editorMode]);

  async function handleDiscoverModels() {
    setDiscovering(true);
    setDiscoverError("");
    setDiscoverNotice("");
    try {
      const payload: ModelProviderDiscoverRequest = {
        protocol: draft.protocol.trim(),
        baseURL: draft.baseURL.trim() || undefined,
        apiKey: draft.apiKey.trim() || undefined,
      };
      if (
        editorMode === "edit" &&
        activeProvider &&
        !(draft.clearAPIKey && !draft.apiKey.trim())
      ) {
        payload.providerId = activeProvider.id;
      }
      const res = await sendJSON<ModelDiscoverResponse>(
        "/api/admin/model-providers/discover-models",
        "POST",
        payload,
      );
      const ids = (res.models ?? [])
        .map((item) => item.id?.trim())
        .filter((id): id is string => Boolean(id));
      setDiscoveredModels(ids);
      setDiscoverNotice(
        ids.length > 0
          ? `已拉取 ${ids.length} 个模型，点击下方标签可加入候选列表`
          : "端点连接成功，但未返回模型列表，可手动补充候选模型",
      );
    } catch (error) {
      setDiscoverError(formatError(error));
    } finally {
      setDiscovering(false);
    }
  }

  async function handleSave(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const validationError = validateDraft(draft, editorMode);
    if (validationError) {
      setDetailNotice({ tone: "warn", message: validationError });
      return;
    }

    setActionBusy("save-model-provider");
    setDetailNotice(null);
    setConflictReferences([]);
    try {
      if (editorMode === "create") {
        const res = await sendJSON<ModelProviderResponse>(
          "/api/admin/model-providers",
          "POST",
          buildCreatePayload(draft),
        );
        setProviders((current) =>
          appendOrReplaceProfileItem(current, res.provider),
        );
        selectPersistedItem(res.provider);
        setDetailNotice({ tone: "good", message: "模型提供方已创建。" });
        await onProvidersChanged?.();
        return;
      }

      if (!activeProvider) {
        setDetailNotice({
          tone: "danger",
          message: "当前模型提供方不存在，请重新选择后再试。",
        });
        return;
      }

      const res = await sendJSONWithHeaders<ModelProviderResponse>(
        `/api/admin/model-providers/${encodeURIComponent(activeProvider.id)}`,
        "PUT",
        buildUpdatePayload(draft),
        { "If-Match": activeProvider.etag ?? "" },
      );
      setProviders((current) =>
        appendOrReplaceProfileItem(current, res.provider, activeProvider.id),
      );
      selectPersistedItem(res.provider);
      setDetailNotice({ tone: "good", message: "模型提供方已保存。" });
      await onProvidersChanged?.();
    } catch (error) {
      setConflictReferences(extractConflictReferences(error));
      if (error instanceof APIRequestError && error.status === 412) {
        const latest = (error.details as { provider?: ModelProviderSummary } | undefined)?.provider;
        if (latest?.id) {
          setProviders((current) =>
            appendOrReplaceProfileItem(current, latest, activeProvider?.id ?? latest.id),
          );
          selectPersistedItem(latest);
        } else {
          await onReload();
        }
      }
      setDetailNotice({
        tone: "danger",
        message: `保存没有完成：${describeModelProviderError(error)}`,
      });
    } finally {
      setActionBusy("");
    }
  }

  async function handleStartDelete(providerID: string | null) {
    if (!providerID) {
      return;
    }
    setActionBusy("load-model-provider-references");
    setDetailNotice(null);
    try {
      const res = await requestJSON<ProfileReferencesResponse>(
        `/api/admin/model-providers/${encodeURIComponent(providerID)}/references`,
      );
      setDeleteReferences(res.references ?? []);
      setDeleteTargetID(providerID);
    } catch (error) {
      setDetailNotice({
        tone: "danger",
        message: `当前还不能检查这个提供方的关联关系：${describeModelProviderError(error)}`,
      });
    } finally {
      setActionBusy("");
    }
  }

  async function handleDelete() {
    if (!deleteTargetID) {
      return;
    }
    const target =
      providers.find((item) => item.id === deleteTargetID) ?? null;
    if (!target) {
      setDeleteTargetID(null);
      setDeleteReferences([]);
      return;
    }

    setActionBusy("delete-model-provider");
    setDetailNotice(null);
    try {
      await requestVoid(
        `/api/admin/model-providers/${encodeURIComponent(deleteTargetID)}`,
        {
          method: "DELETE",
          headers: { "If-Match": target.etag ?? "" },
        },
      );
      const next = removeProfileItem(providers, deleteTargetID);
      setProviders(next);
      setDeleteTargetID(null);
      setDeleteReferences([]);
      applyNextItems(next);
      setDetailNotice({ tone: "good", message: "模型提供方已删除。" });
      await onProvidersChanged?.();
    } catch (error) {
      setDeleteTargetID(null);
      setDeleteReferences([]);
      if (error instanceof APIRequestError && error.status === 412) {
        await onReload();
      }
      setDetailNotice({
        tone: "danger",
        message: `删除没有完成：${describeModelProviderError(error)}`,
      });
    } finally {
      setActionBusy("");
    }
  }

  return (
    <>
      <ConfigSectionShell
        sectionTitle="模型提供方"
        sectionDescription="集中管理外部协议端点、API Key 与候选模型，供各对话后端与视觉辅助复用"
        emptyLoadErrorTitle="当前还不能读取模型提供方"
        loadError={loadError}
        onReload={onReload}
        items={providers}
        activeItemID={activeItemID}
        newItemID={newModelProviderID}
        onItemSelect={handleItemSelect}
        onStartCreate={startCreateBlank}
        getItemTitle={providerTitle}
        getItemSummary={providerCardSummary}
        getItemTag={providerTag}
        renderItemBadges={(provider) =>
          provider.hasAPIKey ? (
            <span className="badge good">支持跨机下发</span>
          ) : (
            <span className="badge neutral">仅本机可用</span>
          )
        }
        newItemTitle="新增提供方"
        newItemSummary="添加可复用的外部模型端点与凭据"
        detailCard={renderModelProviderDetailCard({
          actionBusy,
          activeProvider,
          conflictReferences,
          deleteTargetID,
          detailNotice,
          discoverError,
          discoverNotice,
          discoveredModels,
          discovering,
          draft,
          editorMode,
          references,
          onAppendExtraModel: (model) =>
            setDraft((current) => ({
              ...current,
              extraModelsText: appendExtraModel(current.extraModelsText, model),
            })),
          onCancelCreate: cancelCreate,
          onDeleteTargetChange: (id) => void handleStartDelete(id),
          onDiscover: () => void handleDiscoverModels(),
          onDraftChange: setDraft,
          onSave: (event) => void handleSave(event),
        })}
      />

      <ConfigDeleteConfirmModal
        targetID={deleteTargetID}
        items={providers}
        dialogTitle="确认删除模型提供方"
        confirmDisabled={actionBusy === "delete-model-provider"}
        getItemTitle={providerTitle}
        onCancel={() => {
          setDeleteTargetID(null);
          setDeleteReferences([]);
        }}
        onConfirm={() => void handleDelete()}
      >
        {deleteReferences.length > 0 ? (
          <div className="notice-banner warn">
            <strong>当前仍有以下配置正在引用该提供方，删除前请先解绑：</strong>
            <ul>
              {deleteReferences.map((reference, index) => (
                <li key={`${reference.kind}-${index}`}>
                  {formatProfileReferenceLabel(reference, true)}
                </li>
              ))}
            </ul>
          </div>
        ) : null}
      </ConfigDeleteConfirmModal>
    </>
  );
}

type ModelProviderDetailCardProps = Pick<
  ConfigEditorSectionState<ModelProviderSummary, ModelProviderDraft>,
  "actionBusy" | "deleteTargetID" | "detailNotice" | "draft" | "editorMode"
> & {
  activeProvider: ModelProviderSummary | null;
  references: ProfileReference[];
  conflictReferences: ProfileReference[];
  discoveredModels: string[];
  discovering: boolean;
  discoverError: string;
  discoverNotice: string;
  onAppendExtraModel: (model: string) => void;
  onCancelCreate: () => void;
  onDeleteTargetChange: (value: string | null) => void;
  onDiscover: () => void;
  onDraftChange: Dispatch<SetStateAction<ModelProviderDraft>>;
  onSave: (event: FormEvent<HTMLFormElement>) => void;
};

function renderModelProviderDetailCard(props: ModelProviderDetailCardProps) {
  const {
    actionBusy,
    activeProvider,
    conflictReferences,
    deleteTargetID,
    detailNotice,
    discoverError,
    discoverNotice,
    discoveredModels,
    discovering,
    draft,
    editorMode,
    references,
    onAppendExtraModel,
    onCancelCreate,
    onDeleteTargetChange,
    onDiscover,
    onDraftChange,
    onSave,
  } = props;

  const isLegacyProtocol =
    draft.protocol === "deepseek_official" ||
    Boolean(activeProvider?.legacyProtocol && draft.protocol === "deepseek_official");
  const baseURLRequired = protocolRequiresBaseURL(draft.protocol);
  const title =
    editorMode === "create"
      ? draft.name.trim()
        ? `新增提供方：${draft.name.trim()}`
        : "新增模型提供方"
      : providerTitle(activeProvider);
  const description =
    editorMode === "create"
      ? "每个模型提供方绑定唯一协议、端点与凭据，可跨多个后端配置复用"
      : "";
  const supportedBackends = supportedBackendsForProtocol(draft.protocol);

  return (
    <ConfigFormDetailCard
      title={title}
      description={description}
      notice={detailNotice}
      onSave={onSave}
      submitLabel={editorMode === "create" ? "保存提供方" : "保存修改"}
      submitDisabled={actionBusy === "save-model-provider"}
      secondaryAction={
        editorMode === "create" ? (
          <button
            className="ghost-button"
            disabled={actionBusy === "save-model-provider"}
            type="button"
            onClick={() => onCancelCreate()}
          >
            取消
          </button>
        ) : activeProvider ? (
          <button
            className="danger-button"
            disabled={Boolean(deleteTargetID) || actionBusy !== ""}
            type="button"
            onClick={() => onDeleteTargetChange(activeProvider.id)}
          >
            删除提供方
          </button>
        ) : null
      }
    >
      {conflictReferences.length > 0 ? (
        <div className="notice-banner warn stack-top">
          <strong>当前协议与以下已引用配置不兼容，请先调整或解绑后再切换协议：</strong>
          <ul>
            {conflictReferences.map((reference, index) => (
              <li key={`${reference.kind}-${index}`}>
                {formatProfileReferenceLabel(reference, true)}
              </li>
            ))}
          </ul>
        </div>
      ) : null}

      {isLegacyProtocol ? (
        <div className="notice-banner warn stack-top">
          该提供方当前使用历史兼容协议（DeepSeek Official）。建议按需改选为「OpenAI Chat」或「Anthropic Messages」等开放协议；不可新建此协议类型。
        </div>
      ) : null}

      <div className="inline-status-row stack-top">
        {activeProvider?.hasAPIKey && !draft.clearAPIKey ? (
          <>
            <span className="badge good">支持跨机下发</span>
            <span className="card-sub">
              已配置 API Key，可用于远端节点「Hub API-Key 跨机下发」模式（OAuth 登录账号仅本机可用，不可跨机下发）。
            </span>
          </>
        ) : (
          <>
            <span className="badge neutral">仅本机可用</span>
            <span className="card-sub">
              未配置 API Key 的端点及各后端 OAuth 登录凭据均仅限本机可用，不可用于远端节点跨机下发。
            </span>
          </>
        )}
      </div>

      <div className="form-grid stack-top">
        <label className="field">
          <span>
            名称 <em className="field-required">*</em>
          </span>
          <input
            required
            placeholder="例如：OpenAI 官方 / DeepSeek Chat / Gemini"
            value={draft.name}
            onChange={(event) =>
              onDraftChange((current) => ({
                ...current,
                name: event.target.value,
              }))
            }
          />
        </label>

        <label className="field">
          <span>
            协议类型 <em className="field-required">*</em>
          </span>
          <select
            aria-label="协议类型"
            value={draft.protocol}
            onChange={(event) =>
              onDraftChange((current) => ({
                ...current,
                protocol: event.target.value,
              }))
            }
          >
            {draft.protocol === "deepseek_official" ? (
              <option disabled value="deepseek_official">
                DeepSeek Official（历史兼容，不可新建）
              </option>
            ) : null}
            {SELECTABLE_MODEL_PROVIDER_PROTOCOLS.map((item) => (
              <option key={item.value} value={item.value}>
                {item.label}
              </option>
            ))}
          </select>
          <small className="field-hint">
            适用后端：
            {supportedBackends.length > 0
              ? supportedBackends.map(backendDisplayLabel).join("、")
              : "历史兼容"}
          </small>
        </label>

        <label className="field">
          <span>
            端点地址{" "}
            {baseURLRequired ? <em className="field-required">*</em> : null}
          </span>
          <input
            placeholder={
              draft.protocol === "google_gemini"
                ? "可留空（默认 https://generativelanguage.googleapis.com/v1beta）"
                : "例如：https://api.example.com/v1"
            }
            required={baseURLRequired}
            value={draft.baseURL}
            onChange={(event) =>
              onDraftChange((current) => ({
                ...current,
                baseURL: event.target.value,
              }))
            }
          />
          {draft.protocol === "google_gemini" ? (
            <small className="field-hint">
              Google Gemini 可留空以使用官方默认端点，或填写自定义兼容网关地址。
            </small>
          ) : null}
        </label>

        <label className="field">
          <span>API Key</span>
          <input
            autoComplete="new-password"
            placeholder={
              editorMode === "edit" && activeProvider?.hasAPIKey
                ? "已保存，留空表示保持不变"
                : "输入 API Key（本地免鉴权端点可留空）"
            }
            type="password"
            value={draft.apiKey}
            onChange={(event) =>
              onDraftChange((current) => ({
                ...current,
                apiKey: event.target.value,
                clearAPIKey: event.target.value ? false : current.clearAPIKey,
              }))
            }
          />
          {editorMode === "edit" && activeProvider?.hasAPIKey ? (
            <label className="checkbox-line">
              <input
                checked={draft.clearAPIKey}
                type="checkbox"
                onChange={(event) =>
                  onDraftChange((current) => ({
                    ...current,
                    clearAPIKey: event.target.checked,
                    apiKey: event.target.checked ? "" : current.apiKey,
                  }))
                }
              />
              <span>清除已保存的 API Key</span>
            </label>
          ) : (
            <small className="field-hint">
              Ollama、vLLM 等本地端点如无需鉴权，API Key 可留空。
            </small>
          )}
        </label>

        <label className="field form-grid-span-2">
          <span>候选模型列表</span>
          <div className="inline-status-row">
            <input
              placeholder="多个模型用逗号分隔，例如：gpt-5.4, gpt-5.4-mini"
              value={draft.extraModelsText}
              onChange={(event) =>
                onDraftChange((current) => ({
                  ...current,
                  extraModelsText: event.target.value,
                }))
              }
            />
            <button
              className="secondary-button"
              disabled={discovering || actionBusy === "save-model-provider"}
              type="button"
              onClick={() => onDiscover()}
            >
              {discovering ? "拉取中..." : "↻ 拉取模型"}
            </button>
          </div>
          {discoverError ? (
            <small className="field-hint">{discoverError}</small>
          ) : discoverNotice ? (
            <small className="field-hint">{discoverNotice}</small>
          ) : (
            <small className="field-hint">
              可填写该提供方支持的常用模型列表，并支持点击「↻ 拉取模型」从端点探测可用模型。
            </small>
          )}
        </label>

        {discoveredModels.length > 0 ? (
          <div className="form-grid-span-2">
            <div className="button-row">
              {discoveredModels.slice(0, 24).map((model) => (
                <button
                  key={model}
                  className="ghost-button"
                  type="button"
                  onClick={() => onAppendExtraModel(model)}
                >
                  + {model}
                </button>
              ))}
            </div>
          </div>
        ) : null}

        {editorMode === "edit" && references.length > 0 ? (
          <div className="form-grid-span-2">
            <div className="hero-card">
              <h3>当前引用关系（{references.length}）</h3>
              <ul>
                {references.map((reference, index) => (
                  <li key={`${reference.kind}-${index}`}>
                    {formatProfileReferenceLabel(reference, true)}
                  </li>
                ))}
              </ul>
            </div>
          </div>
        ) : null}
      </div>
    </ConfigFormDetailCard>
  );
}

function createEmptyDraft(): ModelProviderDraft {
  return {
    name: "",
    protocol: "openai_chat",
    baseURL: "",
    apiKey: "",
    clearAPIKey: false,
    extraModelsText: "",
  };
}

function createDraftFromProvider(
  provider: ModelProviderSummary,
): ModelProviderDraft {
  return {
    name: provider.name?.trim() || "",
    protocol: provider.protocol?.trim() || "openai_chat",
    baseURL: provider.baseURL?.trim() || "",
    apiKey: "",
    clearAPIKey: false,
    extraModelsText: (provider.extraModels ?? []).join(", "),
  };
}

function validateDraft(
  draft: ModelProviderDraft,
  _editorMode: EditorMode,
): string {
  const nameErr = requiredProfileFieldMessage(draft.name, "名称");
  if (nameErr) {
    return nameErr;
  }
  if (!draft.protocol.trim()) {
    return "请选择协议类型。";
  }
  if (protocolRequiresBaseURL(draft.protocol)) {
    const baseErr = requiredProfileFieldMessage(draft.baseURL, "端点地址");
    if (baseErr) {
      return baseErr;
    }
  }
  return "";
}

function parseExtraModels(raw: string): string[] {
  const seen = new Set<string>();
  const result: string[] = [];
  for (const part of raw.split(/[,\n]/)) {
    const trimmed = part.trim();
    if (trimmed && !seen.has(trimmed)) {
      seen.add(trimmed);
      result.push(trimmed);
    }
  }
  return result;
}

function appendExtraModel(raw: string, model: string): string {
  const trimmed = model.trim();
  if (!trimmed) {
    return raw;
  }
  const existing = parseExtraModels(raw);
  if (existing.includes(trimmed)) {
    return existing.join(", ");
  }
  return [...existing, trimmed].join(", ");
}

function buildCreatePayload(
  draft: ModelProviderDraft,
): ModelProviderWriteRequest {
  return {
    name: draft.name.trim(),
    protocol: draft.protocol.trim(),
    baseURL: draft.baseURL.trim(),
    apiKey: draft.apiKey.trim() || undefined,
    extraModels: parseExtraModels(draft.extraModelsText),
  };
}

function buildUpdatePayload(
  draft: ModelProviderDraft,
): ModelProviderWriteRequest {
  const payload: ModelProviderWriteRequest = {
    name: draft.name.trim(),
    baseURL: draft.baseURL.trim(),
    extraModels: parseExtraModels(draft.extraModelsText),
  };
  if (draft.protocol.trim() && draft.protocol.trim() !== "deepseek_official") {
    payload.protocol = draft.protocol.trim();
  }
  if (draft.clearAPIKey) {
    payload.clearAPIKey = true;
  } else if (draft.apiKey.trim()) {
    payload.apiKey = draft.apiKey.trim();
  }
  return payload;
}

function protocolRequiresBaseURL(protocol: string): boolean {
  switch (protocol.trim()) {
    case "google_gemini":
    case "deepseek_official":
      return false;
    default:
      return true;
  }
}

function supportedBackendsForProtocol(protocol: string): string[] {
  switch (protocol.trim()) {
    case "openai_responses":
      return ["codex", "vision"];
    case "openai_chat":
      return ["opencode", "deepseek", "vision"];
    case "anthropic_messages":
      return ["claude", "deepseek", "vision"];
    case "google_gemini":
      return ["opencode", "vision"];
    case "deepseek_official":
      return ["deepseek"];
    default:
      return [];
  }
}

function backendDisplayLabel(backend: string): string {
  switch (backend) {
    case "codex":
      return "Codex";
    case "claude":
      return "Claude Code";
    case "opencode":
      return "OpenCode";
    case "deepseek":
      return "DeepSeek Harness";
    case "vision":
      return "视觉辅助";
    default:
      return backend;
  }
}

function providerTitle(provider: ModelProviderSummary | null): string {
  if (!provider) {
    return "模型提供方";
  }
  return provider.name?.trim() || provider.id;
}

function providerTag(provider: ModelProviderSummary): string {
  if (provider.legacyProtocol || provider.protocol === "deepseek_official") {
    return "兼容旧版";
  }
  return modelProviderProtocolLabel(provider.protocol);
}

function providerCardSummary(provider: ModelProviderSummary): string {
  return [
    provider.baseURL?.trim() || "默认官方端点",
    provider.hasAPIKey ? "已保存 API Key" : "无 API Key",
    provider.referenceCount > 0 ? `${provider.referenceCount} 处引用` : "未被引用",
  ].join(" · ");
}

function extractConflictReferences(error: unknown): ProfileReference[] {
  if (!(error instanceof APIRequestError)) {
    return [];
  }
  if (error.code !== "model_provider_protocol_conflict") {
    return [];
  }
  const details = error.details as
    | { references?: ProfileReference[] }
    | ProfileReference[]
    | undefined;
  if (Array.isArray(details)) {
    return details;
  }
  if (details && Array.isArray(details.references)) {
    return details.references;
  }
  return [];
}

function describeModelProviderError(error: unknown): string {
  if (error instanceof APIRequestError) {
    switch (error.code) {
      case "duplicate_model_provider_name":
        return "已有同名模型提供方，请换一个名称。";
      case "model_provider_in_use":
        return "仍有配置引用该提供方，请先解绑后再删除。";
      case "model_provider_protocol_conflict":
        return "新协议与当前已引用该提供方的配置不兼容，请先调整相关配置后再切换协议。";
      case "model_provider_revision_conflict":
        return "该提供方已被其他窗口修改，请重新读取后再保存。";
      case "invalid_model_provider_protocol":
        return "当前协议不可选择或不受支持。";
      case "model_provider_not_found":
        return "该模型提供方已不存在，请刷新列表后再试。";
      default:
        break;
    }
  }
  return formatError(error);
}
