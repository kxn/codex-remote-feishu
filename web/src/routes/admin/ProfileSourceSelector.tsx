import type { ModelProviderSummary } from "../../lib/types";
import {
  filterCompatibleModelProviders,
  modelProviderProtocolLabel,
} from "./ProfileEditorShared";

export type ProfileSourceModeOption = {
  value: string;
  label: string;
  description?: string;
};

type ProfileSourceSelectorProps = {
  modeOptions: ProfileSourceModeOption[];
  sourceMode: string;
  onSourceModeChange: (value: string) => void;
  backend: "codex" | "claude" | "opencode" | "deepseek";
  providers: ModelProviderSummary[];
  providerId: string;
  onProviderIdChange: (value: string) => void;
  onNavigateToProviders?: () => void;
  disabled?: boolean;
};

export function ProfileSourceSelector(props: ProfileSourceSelectorProps) {
  const {
    modeOptions,
    sourceMode,
    onSourceModeChange,
    backend,
    providers,
    providerId,
    onProviderIdChange,
    onNavigateToProviders,
    disabled = false,
  } = props;

  const compatibleProviders = filterCompatibleModelProviders(providers, backend);
  const selectedMode = modeOptions.find((item) => item.value === sourceMode);
  const trimmedProviderID = providerId.trim();
  const matchedProvider =
    providers.find((item) => item.id === trimmedProviderID) ?? null;
  const isCompatibleSelection = matchedProvider
    ? compatibleProviders.some((item) => item.id === matchedProvider.id)
    : false;
  const isDanglingProvider = Boolean(trimmedProviderID && !matchedProvider);
  const isIncompatibleProvider = Boolean(
    matchedProvider && !isCompatibleSelection,
  );

  return (
    <>
      <label className="field">
        <span>
          来源方式 <em className="field-required">*</em>
        </span>
        <select
          aria-label="来源方式"
          disabled={disabled}
          value={sourceMode}
          onChange={(event) => onSourceModeChange(event.target.value)}
        >
          {modeOptions.map((option) => (
            <option key={option.value} value={option.value}>
              {option.label}
            </option>
          ))}
        </select>
        {selectedMode?.description ? (
          <small className="field-hint">{selectedMode.description}</small>
        ) : null}
      </label>

      {sourceMode === "provider" ? (
        <label className="field">
          <span>
            模型提供方 <em className="field-required">*</em>
          </span>
          <div className="inline-status-row">
            <select
              aria-label="模型提供方"
              disabled={disabled}
              value={trimmedProviderID}
              onChange={(event) => onProviderIdChange(event.target.value)}
            >
              <option value="">
                {compatibleProviders.length > 0
                  ? "请选择模型提供方"
                  : "暂无可用模型提供方"}
              </option>
              {isDanglingProvider ? (
                <option value={trimmedProviderID}>
                  已删除的提供方 ({trimmedProviderID})
                </option>
              ) : null}
              {isIncompatibleProvider && matchedProvider ? (
                <option value={matchedProvider.id}>
                  {matchedProvider.name}（协议不兼容：
                  {modelProviderProtocolLabel(matchedProvider.protocol)}）
                </option>
              ) : null}
              {compatibleProviders.map((provider) => (
                <option key={provider.id} value={provider.id}>
                  {provider.name}（{modelProviderProtocolLabel(provider.protocol)}）
                </option>
              ))}
            </select>
            {onNavigateToProviders ? (
              <button
                className="ghost-button"
                disabled={disabled}
                type="button"
                onClick={() => onNavigateToProviders()}
              >
                去管理模型提供方
              </button>
            ) : null}
          </div>
          {isDanglingProvider ? (
            <small className="field-hint">
              原模型提供方已不存在，请重新选择或前往「模型提供方」重建。
            </small>
          ) : isIncompatibleProvider ? (
            <small className="field-hint">
              当前模型提供方协议与该后端不兼容，请切换为受支持的提供方。
            </small>
          ) : matchedProvider ? (
            <small className="field-hint">
              {[
                modelProviderProtocolLabel(matchedProvider.protocol),
                matchedProvider.baseURL?.trim() || "默认官方端点",
                matchedProvider.hasAPIKey ? "已配置 API Key" : "未设置 API Key",
              ].join(" · ")}
            </small>
          ) : compatibleProviders.length === 0 ? (
            <small className="field-hint">
              当前还没有支持此后端的模型提供方，可点击右侧「去管理模型提供方」新增。
            </small>
          ) : null}
        </label>
      ) : null}
    </>
  );
}
