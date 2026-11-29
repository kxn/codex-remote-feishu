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
  ModelCard,
  OpenCodeProfileReference,
  OpenCodeProfileReferencesResponse,
  OpenCodeProfileResponse,
  OpenCodeProfileSummary,
  OpenCodeProfileWriteRequest,
} from "../../lib/types";
import {
  ConfigBuiltInDetailCard,
  ConfigDeleteConfirmModal,
  ConfigFormDetailCard,
  ConfigSectionShell,
  type ConfigEditorSectionState,
  type EditorMode,
  useConfigEditorSection,
} from "./ConfigEditorShared";
import { ModelComboInput, type ModelOption } from "./ModelComboInput";
import { ProfileAdvancedSection } from "./ProfileAdvancedSection";
import {
  appendOrReplaceProfileItem,
  formatProfileReferenceLabel,
  removeProfileItem,
  requiredProfileFieldMessage,
} from "./ProfileEditorShared";
import {
  DiscoverModelsButton,
  ModelCardMatchHint,
  useModelDiscovery,
} from "./profileModelUtils";

type OpenCodeProfileDraft = {
  name: string;
  providerType: string;
  baseURL: string;
  apiKey: string;
  model: string;
  smallModel: string;
  subagentModel: string;
  reasoningEffort: string;
  visionSupported: boolean;
  contextMode: string;
  contextWindow: number;
  maxOutputTokens: number;
};

type OpenCodeProfileSectionProps = {
  profiles: OpenCodeProfileSummary[];
  loadError: string;
  setProfiles: Dispatch<SetStateAction<OpenCodeProfileSummary[]>>;
  onReload: () => Promise<void>;
  modelCards?: ModelCard[];
};

const newOpenCodeProfileID = "new-opencode-profile";
const openCodeProviderTypeOpenAICompatibleChat = "openai_compatible_chat";
const openCodeProviderTypeGoogleGemini = "google_gemini";

export function OpenCodeProfileSection(props: OpenCodeProfileSectionProps) {
  const {
    profiles,
    loadError,
    setProfiles,
    onReload,
    modelCards = defaultFallbackModelCards,
  } = props;
  const [deleteReferences, setDeleteReferences] = useState<OpenCodeProfileReference[]>(
    [],
  );
  const editor = useConfigEditorSection<OpenCodeProfileSummary, OpenCodeProfileDraft>({
    items: profiles,
    newItemID: newOpenCodeProfileID,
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
    const validationError = validateDraft(draft, editorMode);
    if (validationError) {
      setDetailNotice({ tone: "warn", message: validationError });
      return;
    }

    setActionBusy("save-opencode-profile");
    setDetailNotice(null);
    try {
      if (editorMode === "create") {
        const response = await sendJSON<OpenCodeProfileResponse>(
          "/api/admin/opencode/profiles",
          "POST",
          buildCreatePayload(draft),
        );
        setProfiles((current) => appendOrReplaceProfileItem(current, response.profile));
        selectPersistedItem(response.profile);
        setDetailNotice({ tone: "good", message: "OpenCode 配置已创建。" });
        return;
      }

      if (!activeProfile || activeProfile.readOnly) {
        setDetailNotice({
          tone: "danger",
          message: "这个配置不能直接修改，请重新选择后再试。",
        });
        return;
      }

      const response = await sendJSONWithHeaders<OpenCodeProfileResponse>(
        `/api/admin/opencode/profiles/${encodeURIComponent(activeProfile.id)}`,
        "PUT",
        buildUpdatePayload(draft),
        { "If-Match": activeProfile.etag ?? "" },
      );
      setProfiles((current) =>
        appendOrReplaceProfileItem(current, response.profile, activeProfile.id),
      );
      selectPersistedItem(response.profile);
      setDetailNotice({ tone: "good", message: "OpenCode 配置已保存。" });
    } catch (error) {
      setDetailNotice({
        tone: "danger",
        message: `保存没有完成：${describeOpenCodeProfileError(error)}`,
      });
    } finally {
      setActionBusy("");
    }
  }

  async function handleStartDelete(profileID: string | null) {
    if (!profileID) {
      return;
    }
    setActionBusy("load-opencode-profile-references");
    setDetailNotice(null);
    try {
      const response = await requestJSON<OpenCodeProfileReferencesResponse>(
        `/api/admin/opencode/profiles/${encodeURIComponent(profileID)}/references`,
      );
      setDeleteReferences(response.references || []);
      setDeleteTargetID(profileID);
    } catch (error) {
      setDetailNotice({
        tone: "danger",
        message: `当前还不能检查这个配置的引用关系：${describeOpenCodeProfileError(error)}`,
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
    if (!target || target.readOnly) {
      setDeleteTargetID(null);
      setDeleteReferences([]);
      return;
    }

    setActionBusy("delete-opencode-profile");
    setDetailNotice(null);
    try {
      await requestVoid(
        `/api/admin/opencode/profiles/${encodeURIComponent(target.id)}`,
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
      setDetailNotice({ tone: "good", message: "OpenCode 配置已删除。" });
    } catch (error) {
      setDetailNotice({
        tone: "danger",
        message: `删除没有完成：${describeOpenCodeProfileError(error)}`,
      });
    } finally {
      setActionBusy("");
    }
  }

  return (
    <>
      <ConfigSectionShell
        sectionTitle="OpenCode"
        sectionDescription="管理 OpenCode API 配置"
        emptyLoadErrorTitle="当前还不能读取 OpenCode 配置"
        loadError={loadError}
        onReload={onReload}
        items={profiles}
        activeItemID={activeItemID}
        newItemID={newOpenCodeProfileID}
        onItemSelect={handleItemSelect}
        onStartCreate={startCreateBlank}
        getItemTitle={profileTitle}
        getItemSummary={profileCardSummary}
        getItemTag={profileTag}
        newItemTitle="新增配置"
        newItemSummary="新建 API 配置"
        detailCard={renderOpenCodeProfileDetailCard({
          actionBusy,
          activeProfile,
          deleteTargetID,
          detailNotice,
          draft,
          editorMode,
          modelCards,
          discoveredOptions: discovery.discoveredOptions,
          discovering: discovery.discovering,
          discoverError: discovery.discoverError,
          discoverNotice: discovery.discoverNotice,
          onCancelCreate: cancelCreate,
          onDeleteTargetChange: (value) => void handleStartDelete(value),
          onDiscover: () =>
            void discovery.discover({
              backend: "opencode",
              providerType: normalizeOpenCodeProviderType(draft.providerType),
              baseURL: draft.baseURL,
              token: draft.apiKey,
              profileID: editorMode === "edit" ? activeProfile?.id : undefined,
            }),
          onDraftChange: setDraft,
          onSave: (event) => void handleSave(event),
          onStartCreate: startCreateBlank,
        })}
      />

      <ConfigDeleteConfirmModal
        targetID={deleteTargetID}
        items={profiles}
        dialogTitle="确认删除 OpenCode 配置"
        confirmDisabled={actionBusy === "delete-opencode-profile"}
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
}

type OpenCodeDetailCardProps = Pick<
  ConfigEditorSectionState<OpenCodeProfileSummary, OpenCodeProfileDraft>,
  "actionBusy" | "deleteTargetID" | "detailNotice" | "draft" | "editorMode"
> & {
  activeProfile: OpenCodeProfileSummary | null;
  modelCards: ModelCard[];
  discoveredOptions: ModelOption[];
  discovering: boolean;
  discoverError: string;
  discoverNotice: string;
  onCancelCreate: () => void;
  onDeleteTargetChange: (value: string | null) => void;
  onDiscover: () => void;
  onDraftChange: Dispatch<SetStateAction<OpenCodeProfileDraft>>;
  onSave: (event: FormEvent<HTMLFormElement>) => void;
  onStartCreate: () => void;
};

function renderOpenCodeProfileDetailCard(props: OpenCodeDetailCardProps) {
  const {
    actionBusy,
    activeProfile,
    deleteTargetID,
    detailNotice,
    draft,
    editorMode,
    modelCards,
    discoveredOptions,
    discovering,
    discoverError,
    discoverNotice,
    onCancelCreate,
    onDeleteTargetChange,
    onDiscover,
    onDraftChange,
    onSave,
    onStartCreate,
  } = props;

  if (editorMode === "built-in" || activeProfile?.readOnly) {
    return (
      <ConfigBuiltInDetailCard
        title={profileTitle(activeProfile)}
        description="系统默认的 OpenCode 连接"
        notice={detailNotice}
        heroTitle="系统默认配置"
        heroDescription="使用本机 OpenCode 当前配置。"
        startCreateLabel="新增 OpenCode 配置"
        onStartCreate={onStartCreate}
      />
    );
  }

  const title =
    editorMode === "create"
      ? draft.name.trim()
        ? `新增配置：${draft.name.trim()}`
        : "新增 OpenCode 配置"
      : profileTitle(activeProfile);
  const description = editorMode === "create" ? "填写 API 连接与主模型信息" : "";

  return (
    <ConfigFormDetailCard
      title={title}
      description={description}
      notice={detailNotice}
      onSave={onSave}
      submitLabel={editorMode === "create" ? "保存配置" : "保存修改"}
      submitDisabled={actionBusy === "save-opencode-profile"}
      secondaryAction={
        editorMode === "create" ? (
          <button
            className="ghost-button"
            disabled={actionBusy === "save-opencode-profile"}
            type="button"
            onClick={() => onCancelCreate()}
          >
            取消
          </button>
        ) : (
          <button
            className="danger-button"
            disabled={Boolean(deleteTargetID) || actionBusy !== ""}
            type="button"
            onClick={() => onDeleteTargetChange(activeProfile?.id ?? null)}
          >
            删除配置
          </button>
        )
      }
    >
      <div className="form-grid stack-top">
        <label className="field">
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

        <label className="field">
          <span>
            协议类型 <em className="field-required">*</em>
          </span>
          <select
            required
            aria-label="协议类型"
            value={normalizeOpenCodeProviderType(draft.providerType)}
            onChange={(event) =>
              onDraftChange((current) => ({
                ...current,
                providerType: event.target.value,
              }))
            }
          >
            <option value={openCodeProviderTypeOpenAICompatibleChat}>
              OpenAI 兼容
            </option>
            <option value={openCodeProviderTypeGoogleGemini}>Gemini</option>
          </select>
        </label>

        <label className="field">
          <span>
            端点地址{" "}
            {normalizeOpenCodeProviderType(draft.providerType) ===
            openCodeProviderTypeOpenAICompatibleChat ? (
              <em className="field-required">*</em>
            ) : null}
          </span>
          <input
            required={
              normalizeOpenCodeProviderType(draft.providerType) ===
              openCodeProviderTypeOpenAICompatibleChat
            }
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
            {editorMode === "create" ? <em className="field-required">*</em> : null}
          </span>
          <input
            autoComplete="new-password"
            placeholder="输入新的 API Key"
            required={editorMode === "create"}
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

        <div className="form-grid-span-2">
          <ModelComboInput
            action={
              <DiscoverModelsButton
                disabled={actionBusy === "save-opencode-profile"}
                loading={discovering}
                onClick={onDiscover}
              />
            }
            hint={
              <ModelCardMatchHint
                discoverError={discoverError}
                discoverNotice={discoverNotice}
                model={draft.model}
                modelCards={modelCards}
              />
            }
            id="opencode-main-model"
            label="主模型"
            modelCards={modelCards}
            options={discoveredOptions}
            placeholder="例如：kimi-k3.1-pro 或下拉选择/手填"
            required
            value={draft.model}
            onChange={(nextModel) =>
              onDraftChange((current) => {
                const sync = computeModelCardCapabilitySync(
                  "opencode",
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
          smallModel: draft.smallModel,
          subagentModel: draft.subagentModel,
        }}
        backend="opencode"
        contextMode={draft.contextMode}
        contextWindow={draft.contextWindow}
        discoveredOptions={discoveredOptions}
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
    </ConfigFormDetailCard>
  );
}

function createEmptyDraft(): OpenCodeProfileDraft {
  return {
    name: "",
    providerType: openCodeProviderTypeOpenAICompatibleChat,
    baseURL: "",
    apiKey: "",
    model: "",
    smallModel: "",
    subagentModel: "",
    reasoningEffort: "",
    visionSupported: false,
    contextMode: "default",
    contextWindow: 0,
    maxOutputTokens: 0,
  };
}

function createDraftFromProfile(profile: OpenCodeProfileSummary): OpenCodeProfileDraft {
  const rawWindow = profile.contextWindow ?? 0;
  return {
    name: profileTitle(profile),
    providerType: normalizeOpenCodeProviderType(profile.providerType),
    baseURL: profile.baseURL?.trim() || "",
    apiKey: "",
    model: profile.model?.trim() || "",
    smallModel: profile.smallModel?.trim() || "",
    subagentModel: profile.subagentModel?.trim() || "",
    reasoningEffort: normalizeOpenCodeReasoningEffort(profile.reasoningEffort),
    visionSupported: profile.visionSupported ?? false,
    contextMode: rawWindow > 0 ? "custom" : "default",
    contextWindow: rawWindow,
    maxOutputTokens: profile.maxOutputTokens ?? 0,
  };
}

function validateDraft(draft: OpenCodeProfileDraft, editorMode: EditorMode): string {
  if (editorMode === "built-in") {
    return "";
  }
  const nameError = requiredProfileFieldMessage(draft.name, "名称");
  if (nameError) {
    return nameError;
  }
  const baseURLError = requiredProfileFieldMessage(draft.baseURL, "端点地址");
  if (
    normalizeOpenCodeProviderType(draft.providerType) ===
      openCodeProviderTypeOpenAICompatibleChat &&
    baseURLError
  ) {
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
  if (draft.contextMode === "custom" && draft.contextWindow <= 0) {
    return "请填写有效的自定义上下文长度。";
  }
  return "";
}

function buildCreatePayload(draft: OpenCodeProfileDraft): OpenCodeProfileWriteRequest {
  return {
    name: draft.name.trim(),
    providerType: normalizeOpenCodeProviderType(draft.providerType),
    baseURL: draft.baseURL.trim(),
    apiKey: draft.apiKey,
    model: draft.model.trim(),
    smallModel: draft.smallModel.trim(),
    subagentModel: draft.subagentModel.trim(),
    reasoningEffort: normalizeOpenCodeReasoningEffort(draft.reasoningEffort),
    visionSupported: draft.visionSupported,
    contextWindow: draft.contextMode === "custom" ? draft.contextWindow : 0,
    maxOutputTokens: draft.maxOutputTokens || 0,
  };
}

function buildUpdatePayload(draft: OpenCodeProfileDraft): OpenCodeProfileWriteRequest {
  const payload: OpenCodeProfileWriteRequest = {
    name: draft.name.trim(),
    providerType: normalizeOpenCodeProviderType(draft.providerType),
    baseURL: draft.baseURL.trim(),
    model: draft.model.trim(),
    smallModel: draft.smallModel.trim(),
    subagentModel: draft.subagentModel.trim(),
    reasoningEffort: normalizeOpenCodeReasoningEffort(draft.reasoningEffort),
    visionSupported: draft.visionSupported,
    contextWindow: draft.contextMode === "custom" ? draft.contextWindow : 0,
    maxOutputTokens: draft.maxOutputTokens || 0,
  };
  const apiKey = optionalString(draft.apiKey);
  if (apiKey) {
    payload.apiKey = apiKey;
  }
  return payload;
}

function optionalString(value: string): string | undefined {
  const trimmed = value.trim();
  return trimmed ? trimmed : undefined;
}

function normalizeOpenCodeProviderType(value: string | undefined): string {
  switch (value?.trim()) {
    case openCodeProviderTypeGoogleGemini:
      return openCodeProviderTypeGoogleGemini;
    default:
      return openCodeProviderTypeOpenAICompatibleChat;
  }
}

function normalizeOpenCodeReasoningEffort(value: string | undefined): string {
  return value?.trim() ?? "";
}

function profileTitle(profile: OpenCodeProfileSummary | null): string {
  if (!profile) {
    return "当前配置";
  }
  return profile.name?.trim() || "未命名配置";
}

function profileCardSummary(profile: OpenCodeProfileSummary): string {
  if (profile.builtIn) {
    return "本机默认配置";
  }
  const parts = [
    profile.available ? "" : statusLabel(profile.statusCode),
    profile.baseURL?.trim() || openCodeProviderTypeLabel(profile.providerType),
    profile.model?.trim() ? `模型 ${profile.model.trim()}` : "",
    profile.smallModel?.trim() ? `轻量 ${profile.smallModel.trim()}` : "",
    profile.subagentModel?.trim() ? `子代理 ${profile.subagentModel.trim()}` : "",
    normalizeOpenCodeReasoningEffort(profile.reasoningEffort)
      ? `推理 ${normalizeOpenCodeReasoningEffort(profile.reasoningEffort)}`
      : "",
  ].filter(Boolean);
  return parts.join(" · ");
}

function profileTag(profile: OpenCodeProfileSummary): string {
  return profile.builtIn ? "默认" : "API";
}

function openCodeProviderTypeLabel(value: string | undefined): string {
  switch (normalizeOpenCodeProviderType(value)) {
    case openCodeProviderTypeGoogleGemini:
      return "Gemini";
    default:
      return "OpenAI 兼容";
  }
}

function statusLabel(statusCode?: string): string {
  switch (statusCode) {
    case "profile_definition_incomplete":
      return "配置未完整";
    case "profile_secret_missing":
      return "缺少 API Key";
    default:
      return statusCode ? "暂不可用" : "";
  }
}

function describeOpenCodeProfileError(error: unknown): string {
  if (error instanceof APIRequestError) {
    switch (error.code) {
      case "profile_revision_required":
        return "页面状态已过期，请重新读取后再保存。";
      case "profile_revision_conflict":
        return "这个配置已被其他窗口修改，请重新读取后再保存。";
      case "profile_not_found":
        return "当前配置已经不存在，请重新读取后再试。";
      case "opencode_profile_read_only":
        return "这个配置不能直接修改。";
      case "profile_in_use":
        return "这个配置仍在使用中，请先切换或结束相关会话。";
      case "duplicate_opencode_profile_name":
        return "这个名称已经存在，请换一个名字。";
      case "opencode_profile_limit_reached":
        return "OpenCode 配置数量已达上限，请先删除不需要的配置。";
      case "profile_catalog_degraded":
        return "当前 OpenCode 配置目录不可用，请检查配置状态后再试。";
      case "invalid_opencode_profile":
        return "请检查配置内容。";
      default:
        break;
    }
  }
  return formatError(error);
}

function safeReferenceLabel(reference: OpenCodeProfileReference): string {
  return formatProfileReferenceLabel(reference, false);
}
