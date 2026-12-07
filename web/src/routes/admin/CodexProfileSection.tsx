import {
  type Dispatch,
  type FormEvent,
  type SetStateAction,
  useState,
} from "react";
import {
  APIRequestError,
  formatError,
  requestJSON,
  requestVoid,
  sendJSON,
  sendJSONWithHeaders,
} from "../../lib/api";
import {
  computeModelCardCapabilitySync,
  defaultFallbackModelCards,
} from "../../lib/modelCards";
import type {
  CodexContextPreferenceResponse,
  CodexProfileReference,
  CodexProfileReferencesResponse,
  CodexProfileResponse,
  CodexProfileSummary,
  CodexProfileWriteRequest,
  ModelCard,
  ModelProviderSummary,
} from "../../lib/types";
import {
  ConfigDeleteConfirmModal,
  ConfigFormDetailCard,
  ConfigSectionShell,
  type ConfigEditorSectionState,
  type EditorMode,
  useConfigEditorSection,
} from "./ConfigEditorShared";
import { ModelComboInput, type ModelOption } from "./ModelComboInput";
import { ProfileAdvancedSection } from "./ProfileAdvancedSection";
import { ProfileSourceSelector } from "./ProfileSourceSelector";
import {
  appendOrReplaceProfileItem,
  describeCommonProfileError,
  formatProfileReferenceLabel,
  modelProviderProtocolLabel,
  removeProfileItem,
  requiredProfileFieldMessage,
} from "./ProfileEditorShared";
import {
  DiscoverModelsButton,
  mergeModelOptions,
  ModelCardMatchHint,
  useModelDiscovery,
} from "./profileModelUtils";

type CodexProfileDraft = {
  sourceMode: string;
  providerId: string;
  name: string;
  baseURL: string;
  apiKey: string;
  model: string;
  reviewModel: string;
  subagentModel: string;
  reasoningEffort: string;
  visionSupported: boolean;
  contextMode: string;
  contextWindow: number;
  maxOutputTokens: number;
};

type CodexProfileSectionProps = {
  profiles: CodexProfileSummary[];
  loadError: string;
  setProfiles: Dispatch<SetStateAction<CodexProfileSummary[]>>;
  onReload: () => Promise<void>;
  modelCards?: ModelCard[];
  modelProviders?: ModelProviderSummary[];
  onNavigateToProviders?: () => void;
};

const newCodexProfileID = "new-codex-profile";
const codexContextModeDefault = "codex_default";

export function CodexProfileSection(props: CodexProfileSectionProps) {
  const {
    profiles,
    loadError,
    setProfiles,
    onReload,
    modelCards = defaultFallbackModelCards,
    modelProviders = [],
    onNavigateToProviders,
  } = props;
  const [deleteReferences, setDeleteReferences] = useState<CodexProfileReference[]>([]);
  const editor = useConfigEditorSection<CodexProfileSummary, CodexProfileDraft>({
    items: profiles,
    newItemID: newCodexProfileID,
    createEmptyDraft,
    createDraftFromItem: createDraftFromProfile,
  });
  const {
    activeItem: activeProfile,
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

  const discovery = useModelDiscovery(activeItemID);

  async function handleSave(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const validationError = validateDraft(draft, editorMode, activeProfile);
    if (validationError) {
      setDetailNotice({ tone: "warn", message: validationError });
      return;
    }

    setActionBusy("save-codex-profile");
    setDetailNotice(null);
    const desiredPrefMode =
      draft.contextMode === "custom" ? codexContextModeDefault : draft.contextMode;
    try {
      if (editorMode === "create") {
        const response = await sendJSON<CodexProfileResponse>(
          "/api/admin/codex/profiles",
          "POST",
          buildCreatePayload(draft),
        );
        let nextProfile = response.profile;
        setProfiles((current) => appendOrReplaceProfileItem(current, nextProfile));
        selectPersistedItem(nextProfile);
        if (desiredPrefMode !== codexContextModeDefault) {
          nextProfile = await saveContextPreference(nextProfile, desiredPrefMode);
          setProfiles((current) => appendOrReplaceProfileItem(current, nextProfile));
          selectPersistedItem(nextProfile);
        }
        setDetailNotice({ tone: "good", message: "Codex 配置已创建。" });
        return;
      }

      if (!activeProfile) {
        setDetailNotice({
          tone: "danger",
          message: "当前配置不存在，请重新选择后再试。",
        });
        return;
      }

      let nextProfile = activeProfile;
      const connectionEditable = Boolean(activeProfile.editable);
      if (connectionEditable) {
        nextProfile = (
          await sendJSONWithHeaders<CodexProfileResponse>(
            `/api/admin/codex/profiles/${encodeURIComponent(activeProfile.id)}`,
            "PUT",
            buildUpdatePayload(draft),
            { "If-Match": activeProfile.etag ?? "" },
          )
        ).profile;
        setProfiles((current) =>
          appendOrReplaceProfileItem(current, nextProfile, activeProfile.id),
        );
        selectPersistedItem(nextProfile);
      }
      if (activeProfile.contextEditable && desiredPrefMode !== contextMode(activeProfile)) {
        nextProfile = await saveContextPreference(nextProfile, desiredPrefMode);
        setProfiles((current) =>
          appendOrReplaceProfileItem(current, nextProfile, activeProfile.id),
        );
        selectPersistedItem(nextProfile);
      }
      setDetailNotice({
        tone: "good",
        message: connectionEditable ? "Codex 配置已保存。" : "上下文偏好已保存。",
      });
    } catch (error) {
      if (error instanceof APIRequestError && error.status === 412) {
        const latest = (error.details as { profile?: CodexProfileSummary } | undefined)?.profile;
        if (latest?.id) {
          setProfiles((current) =>
            appendOrReplaceProfileItem(current, latest, activeProfile?.id ?? latest.id),
          );
          selectPersistedItem(latest);
        } else {
          await onReload();
        }
      }
      setDetailNotice({
        tone: "danger",
        message: `保存没有完成：${describeCodexProfileError(error)}`,
      });
    } finally {
      setActionBusy("");
    }
  }

  async function handleStartDelete(profileID: string | null) {
    if (!profileID) {
      return;
    }
    setActionBusy("load-codex-profile-references");
    setDetailNotice(null);
    try {
      const response = await requestJSON<CodexProfileReferencesResponse>(
        `/api/admin/codex/profiles/${encodeURIComponent(profileID)}/references`,
      );
      setDeleteReferences(response.references || []);
      setDeleteTargetID(profileID);
    } catch (error) {
      setDetailNotice({
        tone: "danger",
        message: `当前还不能检查这个配置的引用关系：${describeCodexProfileError(error)}`,
      });
    } finally {
      setActionBusy("");
    }
  }

  async function handleDelete() {
    if (!deleteTargetID) {
      return;
    }
    const target = profiles.find((profile) => profile.id === deleteTargetID) ?? null;
    if (!target || !target.deletable) {
      setDeleteTargetID(null);
      setDeleteReferences([]);
      return;
    }

    setActionBusy("delete-codex-profile");
    setDetailNotice(null);
    try {
      await requestVoid(
        `/api/admin/codex/profiles/${encodeURIComponent(target.id)}`,
        {
          method: "DELETE",
          headers: {
            "If-Match": target.etag ?? "",
          },
        },
      );
      const nextProfiles = removeProfileItem(profiles, target.id);
      setProfiles(nextProfiles);
      setDeleteTargetID(null);
      setDeleteReferences([]);
      applyNextItems(nextProfiles);
      setDetailNotice({ tone: "good", message: "Codex 配置已删除。" });
    } catch (error) {
      setDeleteTargetID(null);
      setDeleteReferences([]);
      if (error instanceof APIRequestError && error.status === 412) {
        await onReload();
      }
      setDetailNotice({
        tone: "danger",
        message: `删除没有完成：${describeCodexProfileError(error)}`,
      });
    } finally {
      setActionBusy("");
    }
  }

  return (
    <>
      <ConfigSectionShell
        sectionTitle="Codex"
        sectionDescription="管理 Codex 连接与上下文偏好"
        emptyLoadErrorTitle="当前还不能读取 Codex 配置"
        loadError={loadError}
        onReload={onReload}
        items={profiles}
        activeItemID={activeItemID}
        newItemID={newCodexProfileID}
        onItemSelect={handleItemSelect}
        onStartCreate={startCreateBlank}
        getItemTitle={profileTitle}
        getItemSummary={profileCardSummary}
        getItemTag={profileKindLabel}
        newItemTitle="新增配置"
        newItemSummary="新建 Codex 配置（模型提供方 / 本机登录衍生）"
        detailCard={renderCodexProfileDetailCard({
          actionBusy,
          activeProfile,
          deleteTargetID,
          detailNotice,
          draft,
          editorMode,
          modelCards,
          modelProviders,
          onNavigateToProviders,
          discoveredOptions: discovery.discoveredOptions,
          discovering: discovery.discovering,
          discoverError: discovery.discoverError,
          discoverNotice: discovery.discoverNotice,
          onCancelCreate: cancelCreate,
          onDeleteTargetChange: (value) => void handleStartDelete(value),
          onDiscover: () => {
            if (draft.sourceMode === "provider") {
              const providerId = draft.providerId.trim();
              if (!providerId) {
                discovery.fail("请先选择模型提供方");
                return;
              }
              void discovery.discover({
                backend: "codex",
                providerId,
              });
              return;
            }
            void discovery.discover({
              backend: "codex",
              baseURL: draft.sourceMode === "api" ? draft.baseURL : "",
              token: draft.sourceMode === "api" ? draft.apiKey : "",
              profileID: editorMode === "edit" ? activeProfile?.id : undefined,
            });
          },
          onDraftChange: setDraft,
          onSave: (event) => void handleSave(event),
        })}
      />

      <ConfigDeleteConfirmModal
        targetID={deleteTargetID}
        items={profiles}
        dialogTitle="确认删除 Codex 配置"
        confirmDisabled={actionBusy === "delete-codex-profile"}
        getItemTitle={profileTitle}
        onCancel={() => {
          setDeleteTargetID(null);
          setDeleteReferences([]);
        }}
        onConfirm={() => void handleDelete()}
      >
        {deleteReferences.length > 0 ? (
          <div className="notice-banner warn">
            <strong>当前仍有使用中的会话。</strong>
            <ul>
              {deleteReferences.map((reference, index) => (
                <li key={`${reference.kind}-${index}`}>
                  {safeReferenceLabel(reference)}
                </li>
              ))}
            </ul>
          </div>
        ) : null}
      </ConfigDeleteConfirmModal>
    </>
  );

  async function saveContextPreference(
    profile: CodexProfileSummary,
    mode: string,
  ): Promise<CodexProfileSummary> {
    const preference = profile.contextPreference;
    const response = await sendJSONWithHeaders<CodexContextPreferenceResponse>(
      `/api/admin/codex/profiles/${encodeURIComponent(profile.id)}/context-preference`,
      "PUT",
      { mode },
      { "If-Match": preference.etag },
    );
    return {
      ...profile,
      contextPreference: response.contextPreference,
    };
  }
}

type CodexDetailCardProps = Pick<
  ConfigEditorSectionState<CodexProfileSummary, CodexProfileDraft>,
  "actionBusy" | "deleteTargetID" | "detailNotice" | "draft" | "editorMode"
> & {
  activeProfile: CodexProfileSummary | null;
  modelCards: ModelCard[];
  modelProviders: ModelProviderSummary[];
  onNavigateToProviders?: () => void;
  discoveredOptions: ModelOption[];
  discovering: boolean;
  discoverError: string;
  discoverNotice: string;
  onCancelCreate: () => void;
  onDeleteTargetChange: (value: string | null) => void;
  onDiscover: () => void;
  onDraftChange: Dispatch<SetStateAction<CodexProfileDraft>>;
  onSave: (event: FormEvent<HTMLFormElement>) => void;
};

function renderCodexProfileDetailCard(props: CodexDetailCardProps) {
  const {
    actionBusy,
    activeProfile,
    deleteTargetID,
    detailNotice,
    draft,
    editorMode,
    modelCards,
    modelProviders,
    onNavigateToProviders,
    discoveredOptions,
    discovering,
    discoverError,
    discoverNotice,
    onCancelCreate,
    onDeleteTargetChange,
    onDiscover,
    onDraftChange,
    onSave,
  } = props;

  const isConnectionEditable =
    editorMode === "create" || Boolean(activeProfile?.editable);
  const canSave = isConnectionEditable || Boolean(activeProfile?.contextEditable);
  const title =
    editorMode === "create"
      ? draft.name.trim()
        ? `新增配置：${draft.name.trim()}`
        : "新增 Codex 配置"
      : profileTitle(activeProfile);
  const description = editorMode === "create" ? "选择来源方式，并设置主模型与推理参数" : "";
  const isProviderMode = draft.sourceMode === "provider";
  const selectedProvider = isProviderMode
    ? modelProviders.find((item) => item.id === draft.providerId)
    : undefined;
  const modelOptions = mergeModelOptions(
    discoveredOptions,
    selectedProvider?.extraModels,
  );
  const isLegacyInlineMode = draft.sourceMode === "api";
  const isDerivedHostMode =
    draft.sourceMode === "native" || draft.sourceMode === "oauth";
  const codexSourceOptions = [
    {
      value: "provider",
      label: "模型提供方（OpenAI Responses）",
      description: "复用在「模型提供方」配置的端点与 API Key",
    },
    {
      value: "native",
      label: "本机 Codex 登录衍生",
      description: "沿用宿主机 Codex 登录态，固定此配置的主模型与思考强度",
    },
    {
      value: "oauth",
      label: "ChatGPT OAuth 登录衍生",
      description: "沿用 ChatGPT OAuth 登录态，固定此配置的主模型与思考强度",
    },
    ...(editorMode === "edit" &&
    (isLegacyInlineMode ||
      Boolean(
        activeProfile &&
          activeProfile.kind === "api" &&
          !activeProfile.providerId?.trim(),
      ))
      ? [
          {
            value: "api",
            label: "旧版内联端点（兼容）",
            description: "保留内联端点与 Key，或改选模型提供方集中管理",
          },
        ]
      : []),
  ];

  return (
    <ConfigFormDetailCard
      title={title}
      description={description}
      notice={detailNotice}
      onSave={onSave}
      submitLabel={
        isConnectionEditable
          ? editorMode === "create"
            ? "保存配置"
            : "保存修改"
          : "保存上下文偏好"
      }
      submitDisabled={actionBusy === "save-codex-profile" || !canSave}
      secondaryAction={
        editorMode === "create" ? (
          <button
            className="ghost-button"
            disabled={actionBusy === "save-codex-profile"}
            type="button"
            onClick={() => onCancelCreate()}
          >
            取消
          </button>
        ) : activeProfile?.deletable ? (
          <button
            className="danger-button"
            disabled={Boolean(deleteTargetID) || actionBusy !== ""}
            type="button"
            onClick={() => onDeleteTargetChange(activeProfile.id)}
          >
            删除配置
          </button>
        ) : null
      }
    >
      {isConnectionEditable ? (
        <>
          <div className="form-grid stack-top">
            <label className="field form-grid-span-2">
              <span>
                名称 <em className="field-required">*</em>
              </span>
              <input
                required
                value={draft.name}
                placeholder="例如：研发代理"
                onChange={(event) =>
                  onDraftChange((current) => ({
                    ...current,
                    name: event.target.value,
                  }))
                }
              />
            </label>

            <ProfileSourceSelector
              backend="codex"
              disabled={actionBusy === "save-codex-profile"}
              modeOptions={codexSourceOptions}
              providerId={draft.providerId}
              providers={modelProviders}
              sourceMode={draft.sourceMode}
              onNavigateToProviders={onNavigateToProviders}
              onProviderIdChange={(providerId) =>
                onDraftChange((current) => ({ ...current, providerId }))
              }
              onSourceModeChange={(sourceMode) =>
                onDraftChange((current) => ({
                  ...current,
                  sourceMode,
                  providerId: sourceMode === "provider" ? current.providerId : "",
                }))
              }
            />

            {isLegacyInlineMode ? (
              <>
                <label className="field">
                  <span>
                    端点地址 <em className="field-required">*</em>
                  </span>
                  <input
                    required
                    value={draft.baseURL}
                    placeholder="例如：https://api.example.com/v1"
                    onChange={(event) =>
                      onDraftChange((current) => ({
                        ...current,
                        baseURL: event.target.value,
                      }))
                    }
                  />
                </label>

                <label className="field">
                  <span>
                    API Key{" "}
                    {editorMode === "create" ? (
                      <em className="field-required">*</em>
                    ) : null}
                  </span>
                  <input
                    autoComplete="new-password"
                    placeholder="输入新的 API Key"
                    type="password"
                    value={draft.apiKey}
                    onChange={(event) =>
                      onDraftChange((current) => ({
                        ...current,
                        apiKey: event.target.value,
                      }))
                    }
                  />
                </label>
              </>
            ) : null}

            <div className="form-grid-span-2">
              <ModelComboInput
                action={
                  isProviderMode || isLegacyInlineMode ? (
                    <DiscoverModelsButton
                      disabled={actionBusy === "save-codex-profile"}
                      loading={discovering}
                      onClick={onDiscover}
                    />
                  ) : undefined
                }
                hint={
                  <ModelCardMatchHint
                    discoverError={discoverError}
                    discoverNotice={discoverNotice}
                    model={draft.model}
                    modelCards={modelCards}
                  />
                }
                id="codex-main-model"
                label="主模型"
                modelCards={modelCards}
                options={modelOptions}
                placeholder={
                  isDerivedHostMode
                    ? "可留空沿用登录默认模型，或指定固定模型"
                    : "例如：gpt-5.6-luna 或下拉选择/手填"
                }
                required={!isDerivedHostMode}
                value={draft.model}
                onChange={(nextModel) =>
                  onDraftChange((current) => {
                    const sync = computeModelCardCapabilitySync(
                      "codex",
                      modelCards,
                      nextModel,
                      current.model,
                    );
                    if (!sync) {
                      return { ...current, model: nextModel };
                    }
                    return {
                      ...current,
                      model: nextModel,
                      ...sync,
                    };
                  })
                }
              />
            </div>
          </div>

          <ProfileAdvancedSection
            key={activeProfile?.id ?? "new"}
            auxFields={{
              reviewModel: draft.reviewModel,
              subagentModel: draft.subagentModel,
            }}
            backend="codex"
            contextFooterNote={contextStatusDescription(draft.contextMode, activeProfile)}
            contextMode={draft.contextMode}
            contextWindow={draft.contextWindow}
            discoveredOptions={modelOptions}
            maxOutputTokens={draft.maxOutputTokens}
            modelCards={modelCards}
            primaryModel={draft.model}
            reasoningEffort={draft.reasoningEffort}
            visionSupported={draft.visionSupported}
            onAuxChange={(patch) =>
              onDraftChange((current) => ({ ...current, ...patch }))
            }
            onContextChange={(next) =>
              onDraftChange((current) => ({ ...current, ...next }))
            }
            onMaxOutputChange={(maxOutputTokens) =>
              onDraftChange((current) => ({ ...current, maxOutputTokens }))
            }
            onReasoningChange={(reasoningEffort) =>
              onDraftChange((current) => ({ ...current, reasoningEffort }))
            }
            onVisionChange={(visionSupported) =>
              onDraftChange((current) => ({ ...current, visionSupported }))
            }
          />
        </>
      ) : (
        <>
          <div className="hero-card">
            <h3>{profileKindLabel(activeProfile)}</h3>
            <p>{readOnlyProfileDescription(activeProfile)}</p>
          </div>
          <label className="field form-grid-span-2 stack-top">
            <span className="sr-only">上下文大小</span>
            <select
              aria-label="上下文大小"
              disabled={!activeProfile?.contextEditable}
              value={draft.contextMode}
              onChange={(event) =>
                onDraftChange((current) => ({
                  ...current,
                  contextMode: event.target.value,
                }))
              }
            >
              <option value="codex_default">跟随 Codex</option>
              <option value="price_guard_272k">272K（费用优先）</option>
              <option value="extended_1m">1M（长上下文）</option>
            </select>
            <span className="field-hint">
              {contextStatusDescription(draft.contextMode, activeProfile)}
            </span>
          </label>
        </>
      )}
    </ConfigFormDetailCard>
  );
}

function createEmptyDraft(): CodexProfileDraft {
  return {
    sourceMode: "provider",
    providerId: "",
    name: "",
    baseURL: "",
    apiKey: "",
    model: "",
    reviewModel: "",
    subagentModel: "",
    reasoningEffort: "",
    visionSupported: false,
    contextMode: codexContextModeDefault,
    contextWindow: 0,
    maxOutputTokens: 0,
  };
}

function createDraftFromProfile(profile: CodexProfileSummary): CodexProfileDraft {
  const rawWindow = profile.contextWindow ?? 0;
  const providerID = profile.providerId?.trim() || "";
  const sourceMode =
    profile.kind === "native" || profile.kind === "oauth"
      ? profile.kind
      : providerID
        ? "provider"
        : "api";
  return {
    sourceMode,
    providerId: providerID,
    name: profileTitle(profile),
    baseURL: profile.baseURL?.trim() || "",
    apiKey: "",
    model: profile.model?.trim() || "",
    reviewModel: profile.reviewModel?.trim() || "",
    subagentModel: profile.subagentModel?.trim() || "",
    reasoningEffort: normalizeCodexReasoningEffort(profile.reasoningEffort),
    visionSupported: profile.visionSupported ?? false,
    contextMode: rawWindow > 0 ? "custom" : contextMode(profile),
    contextWindow: rawWindow,
    maxOutputTokens: profile.maxOutputTokens ?? 0,
  };
}

function validateDraft(
  draft: CodexProfileDraft,
  editorMode: EditorMode,
  activeProfile: CodexProfileSummary | null,
): string {
  if (editorMode !== "create" && activeProfile && !activeProfile.editable) {
    return "";
  }
  const nameError = requiredProfileFieldMessage(draft.name, "名称");
  if (nameError) {
    return nameError;
  }
  if (draft.sourceMode === "provider") {
    const providerErr = requiredProfileFieldMessage(draft.providerId, "模型提供方");
    if (providerErr) {
      return providerErr;
    }
    const modelError = requiredProfileFieldMessage(draft.model, "主模型");
    if (modelError) {
      return modelError;
    }
  } else if (draft.sourceMode === "api") {
    const baseURLError = requiredProfileFieldMessage(draft.baseURL, "端点地址");
    if (baseURLError) {
      return baseURLError;
    }
    const apiKeyError =
      editorMode === "create" ? requiredProfileFieldMessage(draft.apiKey, "API Key") : "";
    if (apiKeyError) {
      return apiKeyError;
    }
    const modelError = requiredProfileFieldMessage(draft.model, "主模型");
    if (modelError) {
      return modelError;
    }
  }
  if (draft.contextMode === "custom" && draft.contextWindow <= 0) {
    return "请填写有效的自定义上下文长度。";
  }
  return "";
}

function buildCreatePayload(draft: CodexProfileDraft): CodexProfileWriteRequest {
  const isDerived = draft.sourceMode === "native" || draft.sourceMode === "oauth";
  const isProvider = draft.sourceMode === "provider";
  return {
    kind: isDerived ? draft.sourceMode : "api",
    providerId: isProvider ? draft.providerId.trim() : "",
    name: draft.name.trim(),
    baseURL: isDerived || isProvider ? "" : draft.baseURL.trim(),
    apiKey: isDerived || isProvider ? "" : draft.apiKey,
    model: draft.model.trim(),
    reviewModel: draft.reviewModel.trim(),
    subagentModel: draft.subagentModel.trim(),
    reasoningEffort: normalizeCodexReasoningEffort(draft.reasoningEffort),
    visionSupported: draft.visionSupported,
    contextWindow: draft.contextMode === "custom" ? draft.contextWindow : 0,
    maxOutputTokens: draft.maxOutputTokens || 0,
  };
}

function buildUpdatePayload(draft: CodexProfileDraft): CodexProfileWriteRequest {
  const isDerived = draft.sourceMode === "native" || draft.sourceMode === "oauth";
  const isProvider = draft.sourceMode === "provider";
  const payload: CodexProfileWriteRequest = {
    kind: isDerived ? draft.sourceMode : "api",
    providerId: isProvider ? draft.providerId.trim() : "",
    name: draft.name.trim(),
    baseURL: isDerived || isProvider ? "" : draft.baseURL.trim(),
    model: draft.model.trim(),
    reviewModel: draft.reviewModel.trim(),
    subagentModel: draft.subagentModel.trim(),
    reasoningEffort: normalizeCodexReasoningEffort(draft.reasoningEffort),
    visionSupported: draft.visionSupported,
    contextWindow: draft.contextMode === "custom" ? draft.contextWindow : 0,
    maxOutputTokens: draft.maxOutputTokens || 0,
  };
  if (draft.sourceMode === "api" && draft.apiKey) {
    payload.apiKey = draft.apiKey;
  }
  return payload;
}

function profileTitle(profile: CodexProfileSummary | null): string {
  if (!profile) {
    return "当前配置";
  }
  return profile.name?.trim() || "未命名配置";
}

function profileCardSummary(profile: CodexProfileSummary): string {
  const parts = [
    profileKindLabel(profile),
    profile.available ? "" : statusLabel(profile.statusCode),
    profile.providerName?.trim()
      ? `${profile.providerName.trim()}${profile.providerProtocol ? ` (${modelProviderProtocolLabel(profile.providerProtocol)})` : ""}`
      : profile.baseURL?.trim() || "",
    profile.model?.trim() ? `模型 ${profile.model.trim()}` : "",
    normalizeCodexReasoningEffort(profile.reasoningEffort)
      ? `推理 ${normalizeCodexReasoningEffort(profile.reasoningEffort)}`
      : "",
    profile.contextWindow
      ? formatContextWindow(profile.contextWindow)
      : contextLabel(contextMode(profile)),
  ].filter(Boolean);
  return parts.join(" · ");
}

function profileKindLabel(profile: CodexProfileSummary | null): string {
  if (profile && !profile.builtIn && profile.editable && profile.kind === "native") {
    return "本机衍生";
  }
  if (profile && !profile.builtIn && profile.editable && profile.kind === "oauth") {
    return "OAuth 衍生";
  }
  if (profile?.providerId?.trim()) {
    return "提供方";
  }
  switch (profile?.kind) {
    case "native":
      return "本机默认";
    case "oauth":
      return "ChatGPT 登录";
    case "api":
      return "API";
    default:
      return "配置";
  }
}

function readOnlyProfileDescription(profile: CodexProfileSummary | null): string {
  if (profile?.kind === "oauth") {
    return "连接身份由 Codex 登录管理。";
  }
  return "连接身份由本机 Codex 管理。";
}

function statusLabel(statusCode?: string): string {
  switch (statusCode) {
    case "oauth_missing":
      return "未检测到登录";
    case "oauth_probe_unknown":
      return "登录状态暂未确认";
    case "oauth_deployment_unsupported":
      return "当前登录部署暂不支持";
    case "codex_capability_unsupported":
      return "当前 Codex 版本暂不支持";
    case "profile_catalog_degraded":
      return "配置暂不可用";
    default:
      return statusCode ? "暂不可用" : "";
  }
}

function contextLabel(mode: string): string {
  switch (mode) {
    case "price_guard_272k":
      return "272K";
    case "extended_1m":
      return "1M";
    default:
      return "跟随 Codex";
  }
}

function contextMode(profile: CodexProfileSummary): string {
  return profile.contextPreference?.mode || codexContextModeDefault;
}

function contextStatusDescription(
  mode: string,
  profile: CodexProfileSummary | null,
): string {
  if (mode === "custom") {
    return "按指定自定义上下文上限覆盖模型默认值。";
  }
  if (mode === "codex_default") {
    return "用满模型上限（跟随 Codex / 模型卡）。";
  }
  if (mode === "price_guard_272k") {
    return "按费用优先请求 272K；这不是单次请求费用硬上限。";
  }
  if (profile?.contextStatus === "context_preference_clamped") {
    return profile.effectiveContextWindow
      ? `目标模型限制为约 ${formatContextWindow(profile.effectiveContextWindow)}。`
      : "目标模型限制了可用上下文。";
  }
  if (profile?.effectiveContextWindow) {
    return `已观察到约 ${formatContextWindow(profile.effectiveContextWindow)} 可用上下文。`;
  }
  return "新会话开始后确认实际生效值；可能受模型上限影响。";
}

function formatContextWindow(value: number): string {
  if (!Number.isFinite(value) || value <= 0) {
    return "";
  }
  if (value >= 1000000) {
    return `${(value / 1000000).toFixed(value % 1000000 === 0 ? 0 : 1)}M`;
  }
  return `${Math.round(value / 1000)}K`;
}

function describeCodexProfileError(error: unknown): string {
  const common = describeCommonProfileError(error);
  if (common) {
    return common;
  }
  if (error instanceof APIRequestError) {
    switch (error.code) {
      case "codex_profile_name_required":
        return "请填写名称。";
      case "codex_profile_base_url_required":
        return "请填写端点地址。";
      case "codex_profile_api_key_required":
        return "请填写 API Key。";
      case "codex_profile_reasoning_effort_invalid":
        return "推理强度不可用，请重新选择。";
      case "codex_profile_reserved_name":
        return "这个名称不能使用，请换一个名字。";
      case "duplicate_codex_profile_name":
        return "这个名称已经存在，请换一个名字。";
      case "codex_profile_limit_reached":
        return "Codex 配置数量已达上限，请先删除不需要的配置。";
      case "codex_profile_read_only":
        return "这个配置的连接身份不能直接修改。";
      case "codex_profile_not_found":
        return "当前配置已经不存在，请重新读取后再试。";
      case "profile_revision_required":
      case "profile_preference_revision_required":
        return "页面状态已过期，请重新读取后再保存。";
      case "profile_revision_conflict":
      case "profile_preference_revision_conflict":
        return "这个配置已被其他窗口修改，请重新读取后再保存。";
      case "codex_profile_in_use":
        return "这个配置仍在使用中，请先切换或结束相关会话。";
      default:
        break;
    }
  }
  return formatError(error);
}

function safeReferenceLabel(reference: CodexProfileReference): string {
  return formatProfileReferenceLabel(reference, true);
}

function normalizeCodexReasoningEffort(value: string | undefined): string {
  return value?.trim() ?? "";
}
