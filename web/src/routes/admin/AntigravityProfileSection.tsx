import {
  useCallback,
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
} from "../../lib/api";
import type {
  AntigravityModelOption,
  AntigravityModelsResponse,
  AntigravityProfileResponse,
  AntigravityProfileSummary,
  AntigravityProfileWriteRequest,
  ProfileReference,
  ProfileReferencesResponse,
} from "../../lib/types";
import {
  ConfigBuiltInDetailCard,
  ConfigDeleteConfirmModal,
  ConfigFormDetailCard,
  ConfigSectionShell,
  type ConfigEditorSectionState,
  useConfigEditorSection,
} from "./ConfigEditorShared";
import { ModelComboInput } from "./ModelComboInput";
import {
  appendOrReplaceProfileItem,
  formatProfileReferenceLabel,
  maxProfileTextLengthMessage,
  removeProfileItem,
  requiredProfileFieldMessage,
} from "./ProfileEditorShared";

type AntigravityProfileDraft = {
  name: string;
  model: string;
  reasoningEffort: string;
  instruction: string;
};

type AntigravityProfileSectionProps = {
  profiles: AntigravityProfileSummary[];
  loadError: string;
  setProfiles: Dispatch<SetStateAction<AntigravityProfileSummary[]>>;
  onReload: () => Promise<void>;
};

const newAntigravityProfileID = "new-antigravity-profile";
const defaultEffortOptions = ["low", "medium", "high", "xhigh", "max"];

export function AntigravityProfileSection(
  props: AntigravityProfileSectionProps,
) {
  const { profiles, loadError, setProfiles, onReload } = props;
  const [deleteReferences, setDeleteReferences] = useState<ProfileReference[]>(
    [],
  );
  const [modelsLoading, setModelsLoading] = useState(false);
  const [modelsAvailable, setModelsAvailable] = useState(false);
  const [defaultModel, setDefaultModel] = useState("");
  const [modelOptions, setModelOptions] = useState<AntigravityModelOption[]>(
    [],
  );
  const [modelsError, setModelsError] = useState("");

  const editor = useConfigEditorSection<
    AntigravityProfileSummary,
    AntigravityProfileDraft
  >({
    items: profiles,
    newItemID: newAntigravityProfileID,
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

  const loadModels = useCallback(async (forceRefresh = false) => {
    setModelsLoading(true);
    setModelsError("");
    try {
      const res = await requestJSON<AntigravityModelsResponse>(
        forceRefresh
          ? "/api/admin/antigravity/models?refresh=1"
          : "/api/admin/antigravity/models",
      );
      setModelsAvailable(Boolean(res.available));
      setDefaultModel(res.defaultModel?.trim() || "");
      setModelOptions(Array.isArray(res.models) ? res.models : []);
      if (res.error) {
        setModelsError(res.error);
      }
    } catch (error) {
      setModelsAvailable(false);
      setDefaultModel("");
      setModelOptions([]);
      setModelsError(formatError(error));
    } finally {
      setModelsLoading(false);
    }
  }, []);

  useEffect(() => {
    void loadModels(false);
  }, [loadModels]);

  async function handleSave(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const validationError = validateDraft(draft, editorMode);
    if (validationError) {
      setDetailNotice({ tone: "warn", message: validationError });
      return;
    }

    setActionBusy("save-antigravity-profile");
    setDetailNotice(null);
    const payload = buildWritePayload(draft);
    try {
      if (editorMode === "create") {
        const res = await sendJSON<AntigravityProfileResponse>(
          "/api/admin/antigravity/profiles",
          "POST",
          payload,
        );
        setProfiles((current) =>
          appendOrReplaceProfileItem(current, res.profile),
        );
        selectPersistedItem(res.profile);
        setDetailNotice({ tone: "good", message: "Antigravity 配置已创建。" });
        return;
      }

      if (!activeProfile || activeProfile.builtIn) {
        setDetailNotice({
          tone: "danger",
          message: "系统默认配置不能直接修改。",
        });
        return;
      }

      const res = await sendJSON<AntigravityProfileResponse>(
        `/api/admin/antigravity/profiles/${encodeURIComponent(activeProfile.id)}`,
        "PUT",
        payload,
      );
      setProfiles((current) =>
        appendOrReplaceProfileItem(current, res.profile, activeProfile.id),
      );
      selectPersistedItem(res.profile);
      setDetailNotice({ tone: "good", message: "Antigravity 配置已保存。" });
    } catch (error) {
      setDetailNotice({
        tone: "danger",
        message: `保存没有完成：${describeAntigravityProfileError(error)}`,
      });
    } finally {
      setActionBusy("");
    }
  }

  async function handleStartDelete(profileID: string | null) {
    if (!profileID) {
      return;
    }
    setActionBusy("load-antigravity-profile-references");
    setDetailNotice(null);
    try {
      const res = await requestJSON<ProfileReferencesResponse>(
        `/api/admin/antigravity/profiles/${encodeURIComponent(profileID)}/references`,
      );
      setDeleteReferences(res.references ?? []);
      setDeleteTargetID(profileID);
    } catch (error) {
      setDetailNotice({
        tone: "danger",
        message: `当前还不能检查这个配置的引用关系：${describeAntigravityProfileError(error)}`,
      });
    } finally {
      setActionBusy("");
    }
  }

  async function handleDelete() {
    if (!deleteTargetID) {
      return;
    }
    const target = profiles.find((item) => item.id === deleteTargetID) ?? null;
    if (!target || target.builtIn) {
      setDeleteTargetID(null);
      setDeleteReferences([]);
      return;
    }

    setActionBusy("delete-antigravity-profile");
    setDetailNotice(null);
    try {
      await requestVoid(
        `/api/admin/antigravity/profiles/${encodeURIComponent(deleteTargetID)}`,
        { method: "DELETE" },
      );
      const next = removeProfileItem(profiles, deleteTargetID);
      setProfiles(next);
      setDeleteTargetID(null);
      setDeleteReferences([]);
      applyNextItems(next);
      setDetailNotice({ tone: "good", message: "Antigravity 配置已删除。" });
    } catch (error) {
      setDeleteTargetID(null);
      setDeleteReferences([]);
      setDetailNotice({
        tone: "danger",
        message: `删除没有完成：${describeAntigravityProfileError(error)}`,
      });
    } finally {
      setActionBusy("");
    }
  }

  return (
    <>
      <ConfigSectionShell
        sectionTitle="Antigravity 模型配置"
        sectionDescription="基于宿主机 agy 登录状态，为不同单聊或团队角色预设模型、思考强度与附加系统提示词"
        emptyLoadErrorTitle="当前还不能读取 Antigravity 模型配置"
        loadError={loadError}
        onReload={onReload}
        items={profiles}
        activeItemID={activeItemID}
        newItemID={newAntigravityProfileID}
        onItemSelect={handleItemSelect}
        onStartCreate={startCreateBlank}
        getItemTitle={profileTitle}
        getItemSummary={profileCardSummary}
        getItemTag={(item) => (item.builtIn ? "默认" : "本机衍生")}
        newItemTitle="新增配置"
        newItemSummary="基于本机 agy 账号预设固定模型与思考参数"
        detailCard={renderAntigravityProfileDetailCard({
          actionBusy,
          activeProfile,
          defaultModel,
          deleteTargetID,
          detailNotice,
          draft,
          editorMode,
          modelOptions,
          modelsAvailable,
          modelsError,
          modelsLoading,
          onCancelCreate: cancelCreate,
          onDeleteTargetChange: (id) => void handleStartDelete(id),
          onDraftChange: setDraft,
          onReloadModels: () => void loadModels(true),
          onSave: (event) => void handleSave(event),
          onStartCreate: startCreateBlank,
        })}
      />

      <ConfigDeleteConfirmModal
        targetID={deleteTargetID}
        items={profiles}
        dialogTitle="确认删除 Antigravity 配置"
        confirmDisabled={actionBusy === "delete-antigravity-profile"}
        getItemTitle={profileTitle}
        onCancel={() => {
          setDeleteTargetID(null);
          setDeleteReferences([]);
        }}
        onConfirm={() => void handleDelete()}
      >
        {deleteReferences.length > 0 ? (
          <div className="notice-banner warn">
            <strong>当前仍有以下使用中的会话或角色：</strong>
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

type AntigravityDetailCardProps = Pick<
  ConfigEditorSectionState<AntigravityProfileSummary, AntigravityProfileDraft>,
  "actionBusy" | "deleteTargetID" | "detailNotice" | "draft" | "editorMode"
> & {
  activeProfile: AntigravityProfileSummary | null;
  defaultModel: string;
  modelsAvailable: boolean;
  modelsLoading: boolean;
  modelsError: string;
  modelOptions: AntigravityModelOption[];
  onCancelCreate: () => void;
  onDeleteTargetChange: (value: string | null) => void;
  onDraftChange: Dispatch<SetStateAction<AntigravityProfileDraft>>;
  onReloadModels: () => void;
  onSave: (event: FormEvent<HTMLFormElement>) => void;
  onStartCreate: () => void;
};

function renderAntigravityProfileDetailCard(props: AntigravityDetailCardProps) {
  const {
    actionBusy,
    activeProfile,
    defaultModel,
    deleteTargetID,
    detailNotice,
    draft,
    editorMode,
    modelOptions,
    modelsAvailable,
    modelsError,
    modelsLoading,
    onCancelCreate,
    onDeleteTargetChange,
    onDraftChange,
    onReloadModels,
    onSave,
    onStartCreate,
  } = props;

  if (editorMode === "built-in" || activeProfile?.builtIn) {
    const heroDescription = defaultModel
      ? `沿用宿主机 agy 当前登录账号（默认模型：${defaultModel}）。Antigravity 仅使用本机登录态，不接入外部模型提供方；如需固定不同模型或思考强度，可新增自定义配置。`
      : "沿用宿主机 agy 当前登录账号与默认模型。Antigravity 仅使用本机登录态，不接入外部模型提供方；如需固定不同模型或思考强度，可新增自定义配置。";
    return (
      <ConfigBuiltInDetailCard
        title={profileTitle(activeProfile)}
        description="系统默认的 Antigravity 连接"
        notice={detailNotice}
        heroTitle="宿主机 agy 默认配置"
        heroDescription={heroDescription}
        startCreateLabel="新增 Antigravity 配置"
        onStartCreate={onStartCreate}
      />
    );
  }

  const matchedModel =
    modelOptions.find((item) => item.id === draft.model.trim()) ?? null;
  const effortChoices = buildEffortChoices(
    matchedModel?.efforts,
    draft.reasoningEffort,
  );
  const title =
    editorMode === "create"
      ? draft.name.trim()
        ? `新增配置：${draft.name.trim()}`
        : "新增 Antigravity 配置"
      : profileTitle(activeProfile);

  return (
    <ConfigFormDetailCard
      title={title}
      description={
        editorMode === "create"
          ? "仅沿用宿主机 agy 登录态，可预设固定模型、思考强度与附加提示词"
          : ""
      }
      notice={detailNotice}
      onSave={onSave}
      submitLabel={editorMode === "create" ? "保存配置" : "保存修改"}
      submitDisabled={actionBusy === "save-antigravity-profile"}
      secondaryAction={
        editorMode === "create" ? (
          <button
            className="ghost-button"
            disabled={actionBusy === "save-antigravity-profile"}
            type="button"
            onClick={() => onCancelCreate()}
          >
            取消
          </button>
        ) : activeProfile && !activeProfile.builtIn ? (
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
      <div className="hero-card stack-top">
        <h3>宿主机 agy 登录态</h3>
        <p>
          此配置直接使用本机已登录的 agy 账号，不支持绑定外部模型提供方或自定义端点。
        </p>
      </div>

      <div className="form-grid stack-top">
        <label className="field">
          <span>
            名称 <em className="field-required">*</em>
          </span>
          <input
            required
            placeholder="例如：Antigravity 深度推理"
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
          <span>思考强度</span>
          <select
            aria-label="思考强度"
            value={draft.reasoningEffort}
            onChange={(event) =>
              onDraftChange((current) => ({
                ...current,
                reasoningEffort: event.target.value,
              }))
            }
          >
            <option value="">默认 / 不指定</option>
            {effortChoices.map((effort) => (
              <option key={effort} value={effort}>
                {effort}
              </option>
            ))}
          </select>
        </label>

        <div className="form-grid-span-2">
          <ModelComboInput
            action={
              <button
                className="secondary-button"
                disabled={modelsLoading}
                type="button"
                onClick={() => onReloadModels()}
              >
                {modelsLoading ? "探测中..." : "↻ 刷新可用模型"}
              </button>
            }
            hint={
              modelsLoading ? (
                <small className="field-hint">正在探测本机 agy 可用模型…</small>
              ) : modelsError ? (
                <small className="field-hint">
                  暂未获取到模型列表（{modelsError}），可直接手动输入模型 ID 或留空使用默认。
                </small>
              ) : modelsAvailable && modelOptions.length > 0 ? (
                <small className="field-hint">
                  已从本机 agy 探测到 {modelOptions.length} 个可用模型
                  {defaultModel ? `（当前默认：${defaultModel}）` : ""}；留空表示沿用默认模型。
                </small>
              ) : (
                <small className="field-hint">
                  留空表示沿用本机 agy 默认模型，也可手动输入模型 ID。
                </small>
              )
            }
            id="antigravity-main-model"
            label="主模型"
            modelCards={[]}
            options={modelOptions.map((item) => ({ id: item.id }))}
            placeholder={
              defaultModel
                ? `留空跟随默认（${defaultModel}），或下拉选择/手填`
                : "留空跟随本机 agy 默认模型，或下拉选择/手填"
            }
            value={draft.model}
            onChange={(nextModel) =>
              onDraftChange((current) => ({
                ...current,
                model: nextModel,
              }))
            }
          />
        </div>

        <label className="field form-grid-span-2">
          <span>附加系统提示词</span>
          <textarea
            placeholder="可选，附加到使用此配置的会话系统提示词末尾"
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
    </ConfigFormDetailCard>
  );
}

function buildEffortChoices(
  modelEfforts: string[] | undefined,
  currentEffort: string,
): string[] {
  const base =
    modelEfforts && modelEfforts.length > 0
      ? modelEfforts
      : defaultEffortOptions;
  const seen = new Set<string>();
  const out: string[] = [];
  for (const item of [...base, currentEffort]) {
    const norm = item?.trim().toLowerCase();
    if (norm && !seen.has(norm)) {
      seen.add(norm);
      out.push(norm);
    }
  }
  return out;
}

function createEmptyDraft(): AntigravityProfileDraft {
  return {
    name: "",
    model: "",
    reasoningEffort: "",
    instruction: "",
  };
}

function createDraftFromProfile(
  profile: AntigravityProfileSummary,
): AntigravityProfileDraft {
  return {
    name: profileTitle(profile),
    model: profile.model?.trim() || "",
    reasoningEffort: profile.reasoningEffort?.trim().toLowerCase() || "",
    instruction: profile.instruction?.trim() || "",
  };
}

function validateDraft(
  draft: AntigravityProfileDraft,
  editorMode: string,
): string {
  if (editorMode === "built-in") {
    return "";
  }
  const nameErr = requiredProfileFieldMessage(draft.name, "名称");
  if (nameErr) {
    return nameErr;
  }
  const instructionErr = maxProfileTextLengthMessage(
    draft.instruction.trim(),
    4000,
    "附加系统提示词",
  );
  if (instructionErr) {
    return instructionErr;
  }
  return "";
}

function buildWritePayload(
  draft: AntigravityProfileDraft,
): AntigravityProfileWriteRequest {
  return {
    name: draft.name.trim(),
    model: draft.model.trim(),
    reasoningEffort: draft.reasoningEffort.trim().toLowerCase(),
    instruction: draft.instruction.trim(),
  };
}

function profileTitle(profile: AntigravityProfileSummary | null): string {
  if (!profile) {
    return "Antigravity 配置";
  }
  if (profile.builtIn || profile.id === "default") {
    return profile.name?.trim() || "本机默认";
  }
  return profile.name?.trim() || profile.id;
}

function profileCardSummary(profile: AntigravityProfileSummary): string {
  if (profile.builtIn) {
    return "沿用宿主机 agy 默认账号与模型";
  }
  const parts = [
    profile.model?.trim() ? `模型 ${profile.model.trim()}` : "跟随默认模型",
    profile.reasoningEffort?.trim()
      ? `推理 ${profile.reasoningEffort.trim()}`
      : "",
    profile.available ? "" : "暂不可用",
  ].filter(Boolean);
  return parts.join(" · ");
}

function describeAntigravityProfileError(error: unknown): string {
  if (error instanceof APIRequestError) {
    switch (error.code) {
      case "duplicate_antigravity_profile_name":
        return "已有同名 Antigravity 配置，请换个名称。";
      case "profile_in_use":
        return "当前仍有使用中的会话或 AI 团队角色，请先切换后再删除。";
      case "antigravity_profile_read_only":
        return "系统默认配置不能修改或删除。";
      default:
        break;
    }
  }
  return formatError(error);
}
