import {
  type Dispatch,
  type FormEvent,
  type SetStateAction,
  useEffect,
  useState,
} from "react";
import {
  APIRequestError,
  formatError,
  requestJSON,
  requestVoid,
  sendJSON,
} from "../../lib/api";
import {
  computeModelCardCapabilitySync,
  defaultFallbackModelCards,
  parseTokenCountInput,
} from "../../lib/modelCards";
import type {
  DeepSeekProfileReference,
  DeepSeekProfileReferencesResponse,
  DeepSeekProfileResponse,
  DeepSeekProfileSummary,
  DeepSeekProfileWriteRequest,
  DeepSeekSettingsResponse,
  ModelCard,
  ModelProviderSummary,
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

type DeepSeekProfileDraft = {
  sourceMode: string;
  providerId: string;
  name: string;
  providerType: string;
  baseURL: string;
  apiKey: string;
  clearAPIKey: boolean;
  model: string;
  extraModelsText: string;
  thinkingFormat: string;
  instruction: string;
  reasoningEffort: string;
  visionSupported: boolean;
  contextWindowText: string;
  maxOutputTokensText: string;
};

type DeepSeekProfileSectionProps = {
  profiles: DeepSeekProfileSummary[];
  loadError: string;
  setProfiles: Dispatch<SetStateAction<DeepSeekProfileSummary[]>>;
  onReload: () => Promise<void>;
  settings: DeepSeekSettingsResponse | null;
  settingsLoading: boolean;
  settingsError: string;
  settingsSaving: boolean;
  onReloadSettings: () => void;
  onSaveSettings: (patch: { homeDir?: string }) => void;
  modelCards?: ModelCard[];
  modelProviders?: ModelProviderSummary[];
  onNavigateToProviders?: () => void;
};

const newDeepSeekProfileID = "new-deepseek-profile";
const deepSeekProviderOfficial = "deepseek_official";
const deepSeekProviderOpenAICompat = "openai_compatible";
const deepSeekProviderAnthropicCompat = "anthropic_compatible";

export function DeepSeekProfileSection(props: DeepSeekProfileSectionProps) {
  const {
    profiles,
    loadError,
    setProfiles,
    onReload,
    settings,
    settingsLoading,
    settingsError,
    settingsSaving,
    onReloadSettings,
    onSaveSettings,
    modelCards = defaultFallbackModelCards,
    modelProviders = [],
    onNavigateToProviders,
  } = props;

  const [draftHomeDir, setDraftHomeDir] = useState(
    () => settings?.settings?.homeDir ?? "",
  );
  const [envOpen, setEnvOpen] = useState(false);
  const [advancedOpen, setAdvancedOpen] = useState(false);
  const [deleteReferences, setDeleteReferences] = useState<
    DeepSeekProfileReference[]
  >([]);

  useEffect(() => {
    setDraftHomeDir(settings?.settings?.homeDir ?? "");
  }, [settings?.settings?.homeDir]);

  const editor = useConfigEditorSection<
    DeepSeekProfileSummary,
    DeepSeekProfileDraft
  >({
    items: profiles,
    newItemID: newDeepSeekProfileID,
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

  useEffect(() => {
    setAdvancedOpen(false);
  }, [activeItemID]);

  async function handleSave(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const validationError = validateDraft(draft, editorMode);
    if (validationError) {
      setDetailNotice({ tone: "warn", message: validationError });
      return;
    }

    setActionBusy("save-deepseek-profile");
    setDetailNotice(null);
    try {
      if (editorMode === "create") {
        const response = await sendJSON<DeepSeekProfileResponse>(
          "/api/admin/deepseek/profiles",
          "POST",
          buildCreatePayload(draft),
        );
        setProfiles((current) =>
          appendOrReplaceProfileItem(current, response.profile),
        );
        selectPersistedItem(response.profile);
        setDetailNotice({ tone: "good", message: "DeepSeek 配置已创建。" });
        return;
      }

      if (!activeProfile || activeProfile.readOnly) {
        setDetailNotice({
          tone: "danger",
          message: "这个配置不能直接修改，请重新选择后再试。",
        });
        return;
      }

      const response = await sendJSON<DeepSeekProfileResponse>(
        `/api/admin/deepseek/profiles/${encodeURIComponent(activeProfile.id)}`,
        "PUT",
        buildUpdatePayload(draft),
      );
      setProfiles((current) =>
        appendOrReplaceProfileItem(
          current,
          response.profile,
          activeProfile.id,
        ),
      );
      selectPersistedItem(response.profile);
      setDetailNotice({ tone: "good", message: "DeepSeek 配置已保存。" });
    } catch (error) {
      if (error instanceof APIRequestError && error.status === 412) {
        await onReload();
      }
      setDetailNotice({
        tone: "danger",
        message: `保存没有完成：${describeDeepSeekProfileError(error)}`,
      });
    } finally {
      setActionBusy("");
    }
  }

  async function handleStartDelete(profileID: string | null) {
    if (!profileID) {
      return;
    }
    setActionBusy("load-deepseek-profile-references");
    setDetailNotice(null);
    try {
      const response = await requestJSON<DeepSeekProfileReferencesResponse>(
        `/api/admin/deepseek/profiles/${encodeURIComponent(profileID)}/references`,
      );
      setDeleteReferences(response.references || []);
      setDeleteTargetID(profileID);
    } catch (error) {
      setDetailNotice({
        tone: "danger",
        message: `当前还不能检查这个配置的引用关系：${describeDeepSeekProfileError(error)}`,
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
      profiles.find((profile) => profile.id === deleteTargetID) ?? null;
    if (!target || target.readOnly) {
      setDeleteTargetID(null);
      setDeleteReferences([]);
      return;
    }

    setActionBusy("delete-deepseek-profile");
    setDetailNotice(null);
    try {
      await requestVoid(
        `/api/admin/deepseek/profiles/${encodeURIComponent(target.id)}`,
        { method: "DELETE" },
      );
      const nextProfiles = removeProfileItem(profiles, target.id);
      setProfiles(nextProfiles);
      setDeleteTargetID(null);
      setDeleteReferences([]);
      applyNextItems(nextProfiles);
      setDetailNotice({ tone: "good", message: "DeepSeek 配置已删除。" });
    } catch (error) {
      setDeleteTargetID(null);
      setDeleteReferences([]);
      if (error instanceof APIRequestError && error.status === 412) {
        await onReload();
      }
      setDetailNotice({
        tone: "danger",
        message: `删除没有完成：${describeDeepSeekProfileError(error)}`,
      });
    } finally {
      setActionBusy("");
    }
  }

  return (
    <>
      <section className="card">
        <div
          style={{
            display: "flex",
            justifyContent: "space-between",
            alignItems: "center",
            gap: "12px",
            marginBottom: "8px",
          }}
        >
          <h3 style={{ margin: 0 }}>DeepSeek Harness (dsh)</h3>
          {settings && !settingsError ? (
            <button
              className="secondary-button"
              type="button"
              disabled={settingsLoading}
              onClick={onReloadSettings}
            >
              {settingsLoading ? "检查中…" : "重新检查"}
            </button>
          ) : null}
        </div>
        {settingsError ? (
          <>
            <div className="notice-banner warn">{settingsError}</div>
            <div className="button-row">
              <button
                className="secondary-button"
                type="button"
                onClick={onReloadSettings}
              >
                重新检查
              </button>
            </div>
          </>
        ) : settingsLoading && !settings ? (
          <div className="empty-state">
            <div className="loading-dot" />
            <span>正在检查运行环境</span>
          </div>
        ) : settings ? (
          <>
            <div className="status-line">
              <span
                className={`dot ${settings.binaryAvailable && settings.nodeSupported ? "good" : "warn"}`}
              />
              <span>
                {settings.binaryAvailable ? "本机 dsh 可用" : "未检测到 dsh 命令"}
              </span>
            </div>
            {!settings.nodeSupported ? (
              <div className="notice-banner warn">
                DeepSeek Harness 需要 Node.js &gt;={" "}
                {settings.minimumNodeVersion}（当前：
                {settings.nodeVersion || "未检测到"}）。
              </div>
            ) : null}
            <div className="advanced-disclosure stack-top">
              <button
                aria-expanded={envOpen}
                className="advanced-disclosure-toggle"
                type="button"
                onClick={() => setEnvOpen((prev) => !prev)}
              >
                <span className="advanced-disclosure-title">
                  {envOpen ? "▾ 高级环境设置" : "▸ 高级环境设置"}
                </span>
                <span className="advanced-disclosure-summary">
                  {settings.settings.homeDir
                    ? `自定义配置目录：${settings.settings.homeDir}`
                    : "跟随本机默认目录"}
                </span>
              </button>
              {envOpen ? (
                <div className="advanced-disclosure-body">
                  <label className="field">
                    <span>配置目录（DSH_HOME，留空使用默认）</span>
                    <div className="inline-status-row">
                      <input
                        placeholder="留空则使用本机默认目录"
                        value={draftHomeDir}
                        onChange={(event) => setDraftHomeDir(event.target.value)}
                      />
                      <button
                        className="primary-button"
                        disabled={settingsSaving}
                        type="button"
                        onClick={() =>
                          onSaveSettings({ homeDir: draftHomeDir.trim() })
                        }
                      >
                        {settingsSaving ? "保存中…" : "保存目录"}
                      </button>
                    </div>
                  </label>
                </div>
              ) : null}
            </div>
          </>
        ) : (
          <div className="button-row">
            <button
              className="secondary-button"
              type="button"
              onClick={onReloadSettings}
            >
              检查运行环境
            </button>
          </div>
        )}
      </section>

      <ConfigSectionShell
        sectionTitle="DeepSeek Harness"
        sectionDescription="管理 DeepSeek Harness API 配置"
        emptyLoadErrorTitle="当前还不能读取 DeepSeek 配置"
        loadError={loadError}
        onReload={onReload}
        items={profiles}
        activeItemID={activeItemID}
        newItemID={newDeepSeekProfileID}
        onItemSelect={handleItemSelect}
        onStartCreate={startCreateBlank}
        getItemTitle={profileTitle}
        getItemSummary={profileCardSummary}
        getItemTag={profileTag}
        newItemTitle="新增配置"
        newItemSummary="新建 DeepSeek 配置（模型提供方 / 本机登录衍生）"
        detailCard={renderDeepSeekProfileDetailCard({
          actionBusy,
          activeProfile,
          advancedOpen,
          deleteTargetID,
          detailNotice,
          draft,
          editorMode,
          modelCards,
          modelProviders,
          onNavigateToProviders,
          nativeConfigured: Boolean(settings?.nativeConfigured),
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
                backend: "deepseek",
                providerId,
              });
              return;
            }
            void discovery.discover({
              backend: "deepseek",
              providerType: normalizeProviderType(draft.providerType),
              baseURL: draft.baseURL,
              token: draft.apiKey,
              profileID:
                editorMode === "edit" &&
                !(draft.clearAPIKey && !draft.apiKey.trim())
                  ? activeProfile?.id
                  : undefined,
            });
          },
          onDraftChange: setDraft,
          onSave: (event) => void handleSave(event),
          onStartCreate: startCreateBlank,
          onToggleAdvanced: () => setAdvancedOpen((prev) => !prev),
        })}
      />

      <ConfigDeleteConfirmModal
        targetID={deleteTargetID}
        items={profiles}
        dialogTitle="确认删除 DeepSeek 配置"
        confirmDisabled={actionBusy === "delete-deepseek-profile"}
        getItemTitle={profileTitle}
        onCancel={() => {
          setDeleteTargetID(null);
          setDeleteReferences([]);
        }}
        onConfirm={() => void handleDelete()}
      >
        {deleteReferences.length > 0 ? (
          <div className="notice-banner warn">
            <strong>当前仍有使用中的会话或角色。</strong>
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

type DeepSeekDetailCardProps = Pick<
  ConfigEditorSectionState<DeepSeekProfileSummary, DeepSeekProfileDraft>,
  "actionBusy" | "deleteTargetID" | "detailNotice" | "draft" | "editorMode"
> & {
  activeProfile: DeepSeekProfileSummary | null;
  advancedOpen: boolean;
  modelCards: ModelCard[];
  modelProviders: ModelProviderSummary[];
  onNavigateToProviders?: () => void;
  nativeConfigured: boolean;
  discoveredOptions: ModelOption[];
  discovering: boolean;
  discoverError: string;
  discoverNotice: string;
  onCancelCreate: () => void;
  onDeleteTargetChange: (value: string | null) => void;
  onDiscover: () => void;
  onDraftChange: Dispatch<SetStateAction<DeepSeekProfileDraft>>;
  onSave: (event: FormEvent<HTMLFormElement>) => void;
  onStartCreate: () => void;
  onToggleAdvanced: () => void;
};

function renderDeepSeekProfileDetailCard(props: DeepSeekDetailCardProps) {
  const {
    actionBusy,
    activeProfile,
    advancedOpen,
    deleteTargetID,
    detailNotice,
    draft,
    editorMode,
    modelCards,
    modelProviders,
    onNavigateToProviders,
    nativeConfigured,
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
    onToggleAdvanced,
  } = props;

  if (editorMode === "built-in" || activeProfile?.readOnly) {
    return (
      <ConfigBuiltInDetailCard
        title={profileTitle(activeProfile)}
        description="系统默认的 DeepSeek Harness 连接"
        notice={detailNotice}
        heroTitle="系统默认配置"
        heroDescription={
          nativeConfigured
            ? "已检测到本机配置，将直接沿用本机 DeepSeek Harness 登录态与默认模型。"
            : "尚未检测到本机凭据或配置，请先在本机完成 dsh 登录或新建 API 配置。"
        }
        startCreateLabel="新增 DeepSeek 配置"
        onStartCreate={onStartCreate}
      />
    );
  }

  const isProviderMode = draft.sourceMode === "provider";
  const selectedProvider = isProviderMode
    ? modelProviders.find((item) => item.id === draft.providerId)
    : undefined;
  const modelOptions = mergeModelOptions(
    discoveredOptions,
    selectedProvider?.extraModels,
  );
  const isNativeDerivedMode = draft.sourceMode === "native";
  const isLegacyInlineMode = draft.sourceMode === "inline";
  const providerType = normalizeProviderType(draft.providerType);
  const requiresCustomEndpoint =
    isLegacyInlineMode &&
    (providerType === deepSeekProviderOpenAICompat ||
      providerType === deepSeekProviderAnthropicCompat);
  const isLegacyDeepSeekOfficial =
    isLegacyInlineMode && providerType === deepSeekProviderOfficial;
  const title =
    editorMode === "create"
      ? draft.name.trim()
        ? `新增配置：${draft.name.trim()}`
        : "新增 DeepSeek 配置"
      : profileTitle(activeProfile);
  const description = editorMode === "create" ? "选择来源方式、模型与思考参数" : "";
  const deepSeekSourceOptions = [
    {
      value: "provider",
      label: "模型提供方（OpenAI Chat / Anthropic Messages）",
      description: "复用在「模型提供方」配置的端点与 API Key",
    },
    {
      value: "native",
      label: "本机 dsh 登录衍生",
      description: "沿用宿主机 dsh 登录态，可独立配置模型、推理强度与系统提示词",
    },
    ...(editorMode === "edit" &&
    (isLegacyInlineMode ||
      Boolean(
        activeProfile &&
          !activeProfile.builtIn &&
          !activeProfile.providerId?.trim() &&
          activeProfile.sourceKind !== "native",
      ))
      ? [
          {
            value: "inline",
            label: "旧版内联端点（兼容）",
            description: "保留内联连接参数，或改选模型提供方集中管理",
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
      submitLabel={editorMode === "create" ? "保存配置" : "保存修改"}
      submitDisabled={actionBusy === "save-deepseek-profile"}
      secondaryAction={
        editorMode === "create" ? (
          <button
            className="ghost-button"
            disabled={actionBusy === "save-deepseek-profile"}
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
        <label className="field form-grid-span-2">
          <span>
            名称 <em className="field-required">*</em>
          </span>
          <input
            required
            value={draft.name}
            placeholder="例如：DeepSeek 研发"
            onChange={(event) =>
              onDraftChange((current) => ({
                ...current,
                name: event.target.value,
              }))
            }
          />
        </label>

        <ProfileSourceSelector
          backend="deepseek"
          disabled={actionBusy === "save-deepseek-profile"}
          modeOptions={deepSeekSourceOptions}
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
                接入方式 <em className="field-required">*</em>
              </span>
              <select
                aria-label="接入方式"
                value={providerType}
                onChange={(event) =>
                  onDraftChange((current) => ({
                    ...current,
                    providerType: event.target.value,
                  }))
                }
              >
                {providerType === deepSeekProviderOfficial ? (
                  <option disabled value={deepSeekProviderOfficial}>
                    DeepSeek 官方（旧版兼容，不可新建）
                  </option>
                ) : null}
                <option value={deepSeekProviderOpenAICompat}>OpenAI 兼容接口</option>
                <option value={deepSeekProviderAnthropicCompat}>
                  Anthropic 兼容接口
                </option>
              </select>
            </label>

            <label className="field">
              <span>
                端点地址{" "}
                {requiresCustomEndpoint ? <em className="field-required">*</em> : null}
              </span>
              <input
                placeholder="https://api.example.com/v1"
                required={isProviderMode || requiresCustomEndpoint}
                value={draft.baseURL}
                onChange={(event) =>
                  onDraftChange((current) => ({
                    ...current,
                    baseURL: event.target.value,
                  }))
                }
              />
            </label>

            <label className="field">
              <span>API Key</span>
              <input
                autoComplete="new-password"
                placeholder={
                  editorMode === "edit" && activeProfile?.hasAPIKey
                    ? "已保存，留空表示保持不变"
                    : "输入 API Key"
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
              {editorMode === "edit" && activeProfile?.hasAPIKey ? (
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
              ) : null}
            </label>
          </>
        ) : null}

        <div className="form-grid-span-2">
          <ModelComboInput
            action={
              isProviderMode || isLegacyInlineMode ? (
                <DiscoverModelsButton
                  disabled={actionBusy === "save-deepseek-profile"}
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
            id="deepseek-main-model"
            label="主模型"
            modelCards={modelCards}
            options={modelOptions}
            placeholder={
              isNativeDerivedMode
                ? "可留空沿用 dsh 默认模型，或指定固定模型"
                : "例如：deepseek-v4-flash 或下拉选择/手填"
            }
            required={isProviderMode || requiresCustomEndpoint}
            value={draft.model}
            onChange={(nextModel) =>
              onDraftChange((current) => {
                const sync = computeModelCardCapabilitySync(
                  "deepseek",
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
                  visionSupported: sync.visionSupported,
                  reasoningEffort: sync.reasoningEffort,
                };
              })
            }
          />
        </div>
      </div>

      <div className="advanced-disclosure stack-top">
        <button
          aria-expanded={advancedOpen}
          className="advanced-disclosure-toggle"
          type="button"
          onClick={onToggleAdvanced}
        >
          <span className="advanced-disclosure-title">
            {advancedOpen ? "▾ 高级设置" : "▸ 高级设置"}
          </span>
          <span className="advanced-disclosure-summary">
            {[
              draft.reasoningEffort ? `推理 ${draft.reasoningEffort}` : "",
              draft.visionSupported ? "视觉开启" : "纯文本",
            ]
              .filter(Boolean)
              .join(" · ")}
          </span>
        </button>
        {advancedOpen ? (
          <div className="advanced-disclosure-body">
            <div className="form-grid">
              <label className="field">
                <span>推理强度</span>
                <select
                  aria-label="推理强度"
                  value={draft.reasoningEffort}
                  onChange={(event) =>
                    onDraftChange((current) => ({
                      ...current,
                      reasoningEffort: event.target.value,
                    }))
                  }
                >
                  <option value="">默认 / 不指定</option>
                  <option value="off">关闭思考 (off)</option>
                  <option value="low">low</option>
                  {!isLegacyDeepSeekOfficial ? (
                    <option value="medium">medium</option>
                  ) : null}
                  <option value="high">high</option>
                  {!isLegacyDeepSeekOfficial ? (
                    <option value="xhigh">xhigh</option>
                  ) : null}
                  <option value="max">max</option>
                </select>
              </label>

              <label className="field">
                <span>视觉能力</span>
                <span className="checkbox-line checkbox-line-card">
                  <input
                    checked={draft.visionSupported}
                    type="checkbox"
                    onChange={(event) =>
                      onDraftChange((current) => ({
                        ...current,
                        visionSupported: event.target.checked,
                      }))
                    }
                  />
                  <span>支持视觉输入</span>
                </span>
              </label>

              <label className="field">
                <span>思考格式</span>
                <select
                  aria-label="思考格式"
                  value={draft.thinkingFormat}
                  onChange={(event) =>
                    onDraftChange((current) => ({
                      ...current,
                      thinkingFormat: event.target.value,
                    }))
                  }
                >
                  <option value="">自动</option>
                  <option value="deepseek">deepseek</option>
                  <option value="openai">openai</option>
                  <option value="qwen">qwen</option>
                </select>
              </label>

              <label className="field">
                <span>候选模型列表</span>
                <input
                  placeholder="多个模型用逗号分隔"
                  value={draft.extraModelsText}
                  onChange={(event) =>
                    onDraftChange((current) => ({
                      ...current,
                      extraModelsText: event.target.value,
                    }))
                  }
                />
              </label>

              <label className="field">
                <span>上下文窗口</span>
                <input
                  inputMode="numeric"
                  placeholder="留空使用模型默认"
                  value={draft.contextWindowText}
                  onChange={(event) =>
                    onDraftChange((current) => ({
                      ...current,
                      contextWindowText: event.target.value,
                    }))
                  }
                />
              </label>

              <label className="field">
                <span>最大输出 Token</span>
                <input
                  inputMode="numeric"
                  placeholder="留空使用模型默认"
                  value={draft.maxOutputTokensText}
                  onChange={(event) =>
                    onDraftChange((current) => ({
                      ...current,
                      maxOutputTokensText: event.target.value,
                    }))
                  }
                />
              </label>

              <label className="field form-grid-span-2">
                <span>附加系统提示词</span>
                <textarea
                  placeholder="可选，附加到会话系统提示词末尾"
                  rows={3}
                  value={draft.instruction}
                  onChange={(event) =>
                    onDraftChange((current) => ({
                      ...current,
                      instruction: event.target.value,
                    }))
                  }
                />
              </label>
            </div>
          </div>
        ) : null}
      </div>
    </ConfigFormDetailCard>
  );
}

function createEmptyDraft(): DeepSeekProfileDraft {
  return {
    sourceMode: "provider",
    providerId: "",
    name: "",
    providerType: deepSeekProviderOpenAICompat,
    baseURL: "",
    apiKey: "",
    clearAPIKey: false,
    model: "",
    extraModelsText: "",
    thinkingFormat: "",
    instruction: "",
    reasoningEffort: "",
    visionSupported: false,
    contextWindowText: "",
    maxOutputTokensText: "",
  };
}

function createDraftFromProfile(
  profile: DeepSeekProfileSummary,
): DeepSeekProfileDraft {
  const providerID = profile.providerId?.trim() || "";
  const sourceKind = profile.sourceKind?.trim() || "";
  const sourceMode =
    sourceKind === "native"
      ? "native"
      : providerID
        ? "provider"
        : "inline";
  return {
    sourceMode,
    providerId: providerID,
    name: profileTitle(profile),
    providerType: normalizeProviderType(profile.providerType),
    baseURL: profile.baseURL?.trim() || "",
    apiKey: "",
    clearAPIKey: false,
    model: profile.model?.trim() || "",
    extraModelsText: (profile.extraModels ?? []).join(", "),
    thinkingFormat: profile.thinkingFormat?.trim() || "",
    instruction: profile.instruction?.trim() || "",
    reasoningEffort: profile.reasoningEffort?.trim() || "",
    visionSupported: Boolean(profile.visionSupported),
    contextWindowText:
      profile.contextWindow && profile.contextWindow > 0
        ? String(profile.contextWindow)
        : "",
    maxOutputTokensText:
      profile.maxOutputTokens && profile.maxOutputTokens > 0
        ? String(profile.maxOutputTokens)
        : "",
  };
}

function normalizeProviderType(value?: string): string {
  switch (value?.trim()) {
    case deepSeekProviderOpenAICompat:
    case deepSeekProviderAnthropicCompat:
    case deepSeekProviderOfficial:
      return value.trim();
    default:
      return deepSeekProviderOpenAICompat;
  }
}

function validateDraft(
  draft: DeepSeekProfileDraft,
  editorMode: EditorMode,
): string {
  if (editorMode === "built-in") {
    return "";
  }
  const nameErr = requiredProfileFieldMessage(draft.name, "名称");
  if (nameErr) {
    return nameErr;
  }
  if (draft.sourceMode === "provider") {
    const providerErr = requiredProfileFieldMessage(
      draft.providerId,
      "模型提供方",
    );
    if (providerErr) {
      return providerErr;
    }
    const modelErr = requiredProfileFieldMessage(draft.model, "主模型");
    if (modelErr) {
      return modelErr;
    }
  } else if (draft.sourceMode === "inline") {
    const pt = normalizeProviderType(draft.providerType);
    if (pt === deepSeekProviderOpenAICompat || pt === deepSeekProviderAnthropicCompat) {
      const baseErr = requiredProfileFieldMessage(draft.baseURL, "端点地址");
      if (baseErr) {
        return baseErr;
      }
      const modelErr = requiredProfileFieldMessage(draft.model, "主模型");
      if (modelErr) {
        return modelErr;
      }
    }
  }
  return "";
}

function parseExtraModels(raw: string): string[] {
  return raw
    .split(/[,\n]/)
    .map((item) => item.trim())
    .filter(Boolean);
}

function parseOptionalInt(raw: string): number {
  const num = parseTokenCountInput(raw.trim());
  return num !== null && num > 0 ? num : 0;
}

function buildCreatePayload(
  draft: DeepSeekProfileDraft,
): DeepSeekProfileWriteRequest {
  const isNative = draft.sourceMode === "native";
  const isProvider = draft.sourceMode === "provider";
  const payload: DeepSeekProfileWriteRequest = {
    name: draft.name.trim(),
    sourceKind: isNative ? "native" : "provider",
    providerId: isProvider ? draft.providerId.trim() : "",
    providerType:
      isNative || isProvider ? undefined : normalizeProviderType(draft.providerType),
    baseURL: isNative || isProvider ? "" : draft.baseURL.trim(),
    apiKey: isNative || isProvider ? undefined : draft.apiKey.trim() || undefined,
    model: draft.model.trim(),
    extraModels: parseExtraModels(draft.extraModelsText),
    thinkingFormat: draft.thinkingFormat.trim(),
    instruction: draft.instruction.trim(),
    reasoningEffort: draft.reasoningEffort.trim(),
    visionSupported: draft.visionSupported,
    contextWindow: parseOptionalInt(draft.contextWindowText),
    maxOutputTokens: parseOptionalInt(draft.maxOutputTokensText),
  };
  return payload;
}

function buildUpdatePayload(
  draft: DeepSeekProfileDraft,
): DeepSeekProfileWriteRequest {
  const isNative = draft.sourceMode === "native";
  const isProvider = draft.sourceMode === "provider";
  const payload: DeepSeekProfileWriteRequest = {
    name: draft.name.trim(),
    sourceKind: isNative ? "native" : "provider",
    providerId: isProvider ? draft.providerId.trim() : "",
    providerType:
      isNative || isProvider ? undefined : normalizeProviderType(draft.providerType),
    baseURL: isNative || isProvider ? "" : draft.baseURL.trim(),
    model: draft.model.trim(),
    extraModels: parseExtraModels(draft.extraModelsText),
    thinkingFormat: draft.thinkingFormat.trim(),
    instruction: draft.instruction.trim(),
    reasoningEffort: draft.reasoningEffort.trim(),
    visionSupported: draft.visionSupported,
    contextWindow: parseOptionalInt(draft.contextWindowText),
    maxOutputTokens: parseOptionalInt(draft.maxOutputTokensText),
  };
  if (draft.sourceMode === "inline") {
    if (draft.clearAPIKey) {
      payload.clearAPIKey = true;
    } else if (draft.apiKey.trim()) {
      payload.apiKey = draft.apiKey.trim();
    }
  }
  return payload;
}

function profileTitle(profile: DeepSeekProfileSummary | null): string {
  if (!profile) {
    return "DeepSeek 配置";
  }
  return profile.name?.trim() || (profile.builtIn ? "本机默认" : profile.id);
}

function profileCardSummary(profile: DeepSeekProfileSummary): string {
  if (profile.builtIn) {
    return "使用本机默认 dsh 配置";
  }
  const source =
    profile.sourceKind === "native"
      ? "本机登录衍生"
      : profile.providerName?.trim()
        ? `${profile.providerName.trim()}${profile.providerProtocol ? ` (${modelProviderProtocolLabel(profile.providerProtocol)})` : ""}`
        : profile.baseURL?.trim() || "DeepSeek API 配置";
  return [source, profile.model?.trim() ? `模型 ${profile.model.trim()}` : ""]
    .filter(Boolean)
    .join(" · ");
}

function profileTag(profile: DeepSeekProfileSummary): string {
  if (profile.builtIn) {
    return "默认";
  }
  if (profile.sourceKind === "native") {
    return "本机衍生";
  }
  return profile.providerId?.trim() ? "提供方" : "自定义";
}

function describeDeepSeekProfileError(error: unknown): string {
  const common = describeCommonProfileError(error);
  if (common) {
    return common;
  }
  if (error instanceof APIRequestError) {
    switch (error.code) {
      case "duplicate_deepseek_profile_name":
        return "已有同名配置，请换个名称。";
      case "deepseek_profile_limit_reached":
        return "DeepSeek 配置数量已达上限，请先删除不需要的配置。";
      case "profile_in_use":
        return "当前仍有会话或角色正在使用此配置，请先切换后再删除。";
      case "deepseek_profile_read_only":
        return "系统默认配置不能修改或删除。";
      case "profile_not_found":
        return "当前配置已不存在，请刷新页面后再试。";
    }
  }
  return formatError(error);
}
