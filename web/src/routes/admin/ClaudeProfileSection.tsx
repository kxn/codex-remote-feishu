import {
  type Dispatch,
  type FormEvent,
  type SetStateAction,
} from "react";
import {
  APIRequestError,
  formatError,
  requestVoid,
  sendJSON,
  sendJSONWithHeaders,
} from "../../lib/api";
import {
  computeModelCardCapabilitySync,
  defaultFallbackModelCards,
} from "../../lib/modelCards";
import type {
  ClaudeProfileResponse,
  ClaudeProfileSummary,
  ClaudeProfileWriteRequest,
  CodexContextPreferenceResponse,
  ModelCard,
} from "../../lib/types";
import {
  ConfigDeleteConfirmModal,
  ConfigFormDetailCard,
  ConfigSectionShell,
  type ConfigEditorSectionState,
  useConfigEditorSection,
} from "./ConfigEditorShared";
import { ModelComboInput, type ModelOption } from "./ModelComboInput";
import { ProfileAdvancedSection } from "./ProfileAdvancedSection";
import {
  appendOrReplaceProfileItem,
  removeProfileItem,
  requiredProfileFieldMessage,
} from "./ProfileEditorShared";
import {
  DiscoverModelsButton,
  ModelCardMatchHint,
  useModelDiscovery,
} from "./profileModelUtils";

type ClaudeProfileDraft = {
  name: string;
  baseURL: string;
  authToken: string;
  model: string;
  smallModel: string;
  subagentModel: string;
  reasoningEffort: string;
  visionSupported: boolean;
  contextMode: string;
  contextWindow: number;
  maxOutputTokens: number;
};

type ClaudeProfileSectionProps = {
  profiles: ClaudeProfileSummary[];
  loadError: string;
  setProfiles: Dispatch<SetStateAction<ClaudeProfileSummary[]>>;
  onReload: () => Promise<void>;
  modelCards?: ModelCard[];
};

const newClaudeProfileID = "new-claude-profile";
const claudeContextModeDefault = "default";
const claudeContextModeExtended = "extended_1m";

export function ClaudeProfileSection(props: ClaudeProfileSectionProps) {
  const {
    profiles,
    loadError,
    setProfiles,
    onReload,
    modelCards = defaultFallbackModelCards,
  } = props;
  const editor = useConfigEditorSection<ClaudeProfileSummary, ClaudeProfileDraft>({
    items: profiles,
    newItemID: newClaudeProfileID,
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

    setActionBusy("save-claude-profile");
    setDetailNotice(null);
    const desiredPrefMode = desiredClaudePreferenceMode(draft);
    try {
      if (editorMode === "create") {
        let nextProfile = (
          await sendJSON<ClaudeProfileResponse>(
            "/api/admin/claude/profiles",
            "POST",
            buildCreatePayload(draft),
          )
        ).profile;
        if (desiredPrefMode !== contextMode(nextProfile)) {
          nextProfile = await saveContextPreference(nextProfile, desiredPrefMode);
        }
        setProfiles((current) => appendOrReplaceProfileItem(current, nextProfile));
        selectPersistedItem(nextProfile);
        setDetailNotice({ tone: "good", message: "Claude 配置已创建。" });
        return;
      }

      if (!activeProfile) {
        setDetailNotice({
          tone: "danger",
          message: "当前配置不能直接编辑，请重新选择后再试。",
        });
        return;
      }

      let nextProfile = activeProfile;
      if (!activeProfile.builtIn) {
        const response = await sendJSON<ClaudeProfileResponse>(
          `/api/admin/claude/profiles/${encodeURIComponent(activeProfile.id)}`,
          "PUT",
          buildUpdatePayload(draft),
        );
        nextProfile = response.profile;
      }
      if (desiredPrefMode !== contextMode(nextProfile)) {
        nextProfile = await saveContextPreference(nextProfile, desiredPrefMode);
      }
      setProfiles((current) =>
        appendOrReplaceProfileItem(current, nextProfile, activeProfile.id),
      );
      selectPersistedItem(nextProfile);
      setDetailNotice({
        tone: "good",
        message: activeProfile.builtIn ? "上下文偏好已保存。" : "Claude 配置已保存。",
      });
    } catch (error) {
      setDetailNotice({
        tone: "danger",
        message: `保存没有完成：${describeClaudeProfileError(error)}`,
      });
    } finally {
      setActionBusy("");
    }
  }

  async function handleDelete() {
    if (!deleteTargetID) {
      return;
    }

    const profile = profiles.find((item) => item.id === deleteTargetID) ?? null;
    if (!profile || profile.builtIn) {
      setDeleteTargetID(null);
      setDetailNotice({
        tone: "warn",
        message: "系统默认配置不能删除。",
      });
      return;
    }

    setActionBusy("delete-claude-profile");
    setDetailNotice(null);
    try {
      await requestVoid(
        `/api/admin/claude/profiles/${encodeURIComponent(deleteTargetID)}`,
        { method: "DELETE" },
      );
      const nextProfiles = removeProfileItem(profiles, deleteTargetID);
      setProfiles(nextProfiles);
      setDeleteTargetID(null);
      applyNextItems(nextProfiles);
      setDetailNotice({ tone: "good", message: "Claude 配置已删除。" });
    } catch (error) {
      setDetailNotice({
        tone: "danger",
        message: `删除没有完成：${describeClaudeProfileError(error)}`,
      });
    } finally {
      setActionBusy("");
    }
  }

  return (
    <>
      <ConfigSectionShell
        sectionTitle="Claude"
        sectionDescription="管理 Claude 连接与上下文偏好"
        emptyLoadErrorTitle="当前还不能读取 Claude 配置"
        loadError={loadError}
        onReload={onReload}
        items={profiles}
        activeItemID={activeItemID}
        newItemID={newClaudeProfileID}
        onItemSelect={handleItemSelect}
        onStartCreate={startCreateBlank}
        getItemTitle={profileTitle}
        getItemSummary={profileCardSummary}
        newItemTitle="新增配置"
        newItemSummary="新建 Claude 配置"
        detailCard={renderClaudeProfileDetailCard({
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
          onDeleteTargetChange: setDeleteTargetID,
          onDiscover: () =>
            void discovery.discover({
              backend: "claude",
              baseURL: draft.baseURL,
              token: draft.authToken,
              profileID: editorMode === "edit" ? activeProfile?.id : undefined,
            }),
          onDraftChange: setDraft,
          onSave: (event) => void handleSave(event),
        })}
      />

      <ConfigDeleteConfirmModal
        targetID={deleteTargetID}
        items={profiles}
        dialogTitle="确认删除 Claude 配置"
        confirmDisabled={actionBusy === "delete-claude-profile"}
        getItemTitle={profileTitle}
        onCancel={() => setDeleteTargetID(null)}
        onConfirm={() => void handleDelete()}
      />
    </>
  );

  async function saveContextPreference(
    profile: ClaudeProfileSummary,
    mode: string,
  ): Promise<ClaudeProfileSummary> {
    const preference = profile.contextPreference;
    if (!preference) {
      throw new APIRequestError(
        428,
        "If-Match is required",
        "profile_preference_revision_required",
      );
    }
    const response = await sendJSONWithHeaders<CodexContextPreferenceResponse>(
      `/api/admin/claude/profiles/${encodeURIComponent(profile.id)}/context-preference`,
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

type ClaudeDetailCardProps = Pick<
  ConfigEditorSectionState<ClaudeProfileSummary, ClaudeProfileDraft>,
  "actionBusy" | "deleteTargetID" | "detailNotice" | "draft" | "editorMode"
> & {
  activeProfile: ClaudeProfileSummary | null;
  modelCards: ModelCard[];
  discoveredOptions: ModelOption[];
  discovering: boolean;
  discoverError: string;
  discoverNotice: string;
  onCancelCreate: () => void;
  onDeleteTargetChange: (value: string | null) => void;
  onDiscover: () => void;
  onDraftChange: Dispatch<SetStateAction<ClaudeProfileDraft>>;
  onSave: (event: FormEvent<HTMLFormElement>) => void;
};

function renderClaudeProfileDetailCard(props: ClaudeDetailCardProps) {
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
  } = props;

  const title =
    editorMode === "create"
      ? draft.name.trim()
        ? `新增配置：${draft.name.trim()}`
        : "新增 Claude 配置"
      : profileTitle(activeProfile);
  const isBuiltIn = editorMode === "built-in";

  return (
    <ConfigFormDetailCard
      title={title}
      description={
        isBuiltIn
          ? "系统默认的 Claude 连接"
          : editorMode === "create"
            ? "填写连接与主模型信息"
            : ""
      }
      notice={detailNotice}
      onSave={onSave}
      submitLabel={
        isBuiltIn
          ? "保存上下文偏好"
          : editorMode === "create"
            ? "保存配置"
            : "保存修改"
      }
      submitDisabled={actionBusy === "save-claude-profile"}
      secondaryAction={
        editorMode === "create" ? (
          <button
            className="ghost-button"
            disabled={actionBusy === "save-claude-profile"}
            type="button"
            onClick={() => onCancelCreate()}
          >
            取消
          </button>
        ) : !isBuiltIn ? (
          <button
            className="danger-button"
            disabled={Boolean(deleteTargetID) || actionBusy === "delete-claude-profile"}
            type="button"
            onClick={() => onDeleteTargetChange(activeProfile?.id ?? null)}
          >
            删除配置
          </button>
        ) : null
      }
    >
      {isBuiltIn ? (
        <>
          <div className="hero-card">
            <h3>系统默认配置</h3>
            <p>内建默认开启后使用 Sonnet 1M。</p>
          </div>
          <label className="field form-grid-span-2 stack-top">
            <span className="sr-only">上下文大小</span>
            <span className="checkbox-line">
              <input
                aria-label="使用 1M 上下文"
                checked={draft.contextMode === claudeContextModeExtended}
                type="checkbox"
                onChange={(event) =>
                  onDraftChange((current) => ({
                    ...current,
                    contextMode: event.target.checked
                      ? claudeContextModeExtended
                      : claudeContextModeDefault,
                    contextWindow: event.target.checked ? 1000000 : 0,
                  }))
                }
              />
              <span>使用 1M 上下文</span>
            </span>
          </label>
        </>
      ) : (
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

            <label className="field">
              <span>端点地址</span>
              <input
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
              <span>认证 Token</span>
              <input
                autoComplete="new-password"
                placeholder="输入认证 Token"
                type="password"
                value={draft.authToken}
                onChange={(event) =>
                  onDraftChange((current) => ({
                    ...current,
                    authToken: event.target.value,
                  }))
                }
              />
            </label>

            <div className="form-grid-span-2">
              <ModelComboInput
                action={
                  <DiscoverModelsButton
                    disabled={actionBusy === "save-claude-profile"}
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
                id="claude-main-model"
                label="主模型"
                modelCards={modelCards}
                options={discoveredOptions}
                placeholder="留空时跟随 Claude 默认，或下拉选择/手填"
                value={draft.model}
                onChange={(nextModel) =>
                  onDraftChange((current) => {
                    const sync = computeModelCardCapabilitySync(
                      "claude",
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
            backend="claude"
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
        </>
      )}
    </ConfigFormDetailCard>
  );
}

function createEmptyDraft(): ClaudeProfileDraft {
  return {
    name: "",
    baseURL: "",
    authToken: "",
    model: "",
    smallModel: "",
    subagentModel: "",
    reasoningEffort: "",
    visionSupported: false,
    contextMode: claudeContextModeDefault,
    contextWindow: 0,
    maxOutputTokens: 0,
  };
}

function createDraftFromProfile(profile: ClaudeProfileSummary): ClaudeProfileDraft {
  const mode = contextMode(profile);
  const rawWindow = profile.contextWindow ?? 0;
  let draftMode = claudeContextModeDefault;
  let draftWindow = 0;
  if (rawWindow > 0 && !(rawWindow === 1000000 && mode === claudeContextModeExtended)) {
    draftMode = "custom";
    draftWindow = rawWindow;
  } else if (mode === claudeContextModeExtended) {
    draftMode = claudeContextModeExtended;
    draftWindow = 1000000;
  }
  return {
    name: profileTitle(profile),
    baseURL: profile.baseURL?.trim() || "",
    authToken: "",
    model: profile.model?.trim() || "",
    smallModel: profile.smallModel?.trim() || "",
    subagentModel: profile.subagentModel?.trim() || "",
    reasoningEffort: profile.reasoningEffort?.trim().toLowerCase() ?? "",
    visionSupported: profile.visionSupported ?? false,
    contextMode: draftMode,
    contextWindow: draftWindow,
    maxOutputTokens: profile.maxOutputTokens ?? 0,
  };
}

function validateDraft(draft: ClaudeProfileDraft, editorMode: string): string {
  if (editorMode === "built-in") {
    return "";
  }
  const nameError = requiredProfileFieldMessage(draft.name, "名称");
  if (nameError) {
    return nameError;
  }
  if (draft.contextMode === "custom" && draft.contextWindow <= 0) {
    return "请填写有效的自定义上下文长度。";
  }
  return "";
}

function desiredClaudePreferenceMode(draft: ClaudeProfileDraft): string {
  if (
    draft.contextMode === claudeContextModeExtended ||
    (draft.contextMode === "custom" && draft.contextWindow >= 1000000)
  ) {
    return claudeContextModeExtended;
  }
  return claudeContextModeDefault;
}

function buildCreatePayload(draft: ClaudeProfileDraft): ClaudeProfileWriteRequest {
  return {
    name: draft.name.trim(),
    baseURL: draft.baseURL.trim(),
    authToken: optionalString(draft.authToken),
    model: draft.model.trim(),
    smallModel: draft.smallModel.trim(),
    subagentModel: draft.subagentModel.trim(),
    reasoningEffort: draft.reasoningEffort.trim().toLowerCase(),
    visionSupported: draft.visionSupported,
    contextWindow:
      draft.contextMode === "custom"
        ? draft.contextWindow
        : draft.contextMode === claudeContextModeExtended
          ? 1000000
          : 0,
    maxOutputTokens: draft.maxOutputTokens || 0,
  };
}

function buildUpdatePayload(draft: ClaudeProfileDraft): ClaudeProfileWriteRequest {
  const payload: ClaudeProfileWriteRequest = {
    name: draft.name.trim(),
    baseURL: draft.baseURL.trim(),
    model: draft.model.trim(),
    smallModel: draft.smallModel.trim(),
    subagentModel: draft.subagentModel.trim(),
    reasoningEffort: draft.reasoningEffort.trim().toLowerCase(),
    visionSupported: draft.visionSupported,
    contextWindow:
      draft.contextMode === "custom"
        ? draft.contextWindow
        : draft.contextMode === claudeContextModeExtended
          ? 1000000
          : 0,
    maxOutputTokens: draft.maxOutputTokens || 0,
  };
  const authToken = optionalString(draft.authToken);
  if (authToken) {
    payload.authToken = authToken;
  }
  return payload;
}

function optionalString(value: string): string | undefined {
  const trimmed = value.trim();
  return trimmed ? trimmed : undefined;
}

function contextMode(profile: ClaudeProfileSummary): string {
  return profile.contextPreference?.mode || claudeContextModeDefault;
}

function profileTitle(profile: ClaudeProfileSummary | null): string {
  if (!profile) {
    return "当前配置";
  }
  const name = profile.name?.trim();
  if (name) {
    return name;
  }
  if (profile.builtIn || profile.id === "default") {
    return "默认";
  }
  return "未命名配置";
}

function profileCardSummary(profile: ClaudeProfileSummary): string {
  if (profile.builtIn) {
    return contextMode(profile) === claudeContextModeExtended
      ? "本机默认配置 · 1M"
      : "本机默认配置";
  }
  return [
    profile.baseURL?.trim() || "自定义连接配置",
    profile.model?.trim() ? `模型 ${profile.model.trim()}` : "",
    contextMode(profile) === claudeContextModeExtended ? "1M" : "",
  ]
    .filter(Boolean)
    .join(" · ");
}

function describeClaudeProfileError(error: unknown): string {
  if (error instanceof APIRequestError) {
    switch (error.code) {
      case "claude_profile_in_use":
        return "这个配置仍被 AI 团队角色使用，请先切换相关角色的模型配置。";
      case "profile_preference_revision_required":
        return "页面状态已过期，请重新读取后再保存。";
      case "profile_preference_revision_conflict":
        return "上下文偏好已被其他窗口修改，请重新读取后再保存。";
      default:
        break;
    }
  }
  return formatError(error);
}
