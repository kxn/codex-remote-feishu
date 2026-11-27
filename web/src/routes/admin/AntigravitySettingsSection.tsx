import { useEffect, useState } from "react";
import type {
  AntigravityPromptInjectionMode,
  AntigravitySettingsResponse,
} from "../../lib/types";

type AntigravitySettingsSectionProps = {
  settings: AntigravitySettingsResponse | null;
  loadError: string;
  loading: boolean;
  saving: boolean;
  onReload: () => void;
  onSave: (mode: AntigravityPromptInjectionMode) => void;
};

function normalizeMode(
  mode?: AntigravityPromptInjectionMode | string,
): AntigravityPromptInjectionMode {
  return mode === "system_prompt_append" ? "system_prompt_append" : "rule_file";
}

function modeLabel(mode?: AntigravityPromptInjectionMode | string): string {
  return normalizeMode(mode) === "system_prompt_append"
    ? "ACP 系统提示词追加"
    : "官方规则文件（推荐，默认）";
}

function modeDescription(mode: AntigravityPromptInjectionMode): string {
  if (mode === "system_prompt_append") {
    return "通过 ACP 协议追加系统提示词，不额外生成规则文件；依赖客户端协议扩展，请留意账号政策风险。";
  }
  return "通过官方规则目录为团队成员提供角色守则，保留完整读写与命令工具，不发送未公开系统提示词扩展字段。";
}

export function AntigravitySettingsSection({
  settings,
  loadError,
  loading,
  saving,
  onReload,
  onSave,
}: AntigravitySettingsSectionProps) {
  const [draftMode, setDraftMode] = useState<AntigravityPromptInjectionMode>(() =>
    normalizeMode(settings?.settings?.promptInjectionMode),
  );

  useEffect(() => {
    setDraftMode(normalizeMode(settings?.settings?.promptInjectionMode));
  }, [settings?.settings?.promptInjectionMode]);

  if (loadError) {
    return (
      <section className="card">
        <h3>Antigravity (agy)</h3>
        <div className="notice-banner warn">{loadError}</div>
        <div className="button-row">
          <button className="primary-button" type="button" onClick={onReload}>
            重新加载
          </button>
        </div>
      </section>
    );
  }

  if (loading && !settings) {
    return (
      <section className="card">
        <h3>Antigravity (agy)</h3>
        <div className="empty-state">
          <div className="loading-dot" />
          <span>正在读取设置</span>
        </div>
      </section>
    );
  }

  if (!settings) {
    return (
      <section className="card">
        <h3>Antigravity (agy)</h3>
        <div className="button-row">
          <button className="primary-button" type="button" onClick={onReload}>
            加载配置
          </button>
        </div>
      </section>
    );
  }

  return (
    <section className="card">
      <h3>Antigravity (agy)</h3>
      <div className="status-line">
        <span className={`dot ${settings.binaryAvailable ? "good" : "warn"}`} />
        <span>{settings.binaryAvailable ? "本机 agy 可用" : "未检测到 agy 命令"}</span>
      </div>
      {settings.envOverridePromptInjectionMode ? (
        <div className="notice-banner warn">
          当前已由运行环境强制使用「{modeLabel(settings.effectivePromptInjectionMode)}」，界面修改会在移除环境变量后生效。
        </div>
      ) : null}
      <div className="form-grid stack-top">
        <label className="field form-grid-span-2">
          <span>角色守则注入方式</span>
          <select
            aria-label="角色守则注入方式"
            value={draftMode}
            onChange={(event) => setDraftMode(normalizeMode(event.target.value))}
          >
            <option value="rule_file">官方规则文件（推荐，默认）</option>
            <option value="system_prompt_append">ACP 系统提示词追加</option>
          </select>
          <span className="card-sub">{modeDescription(draftMode)}</span>
        </label>
      </div>
      <div className="button-row">
        <button
          className="primary-button"
          disabled={saving}
          type="button"
          onClick={() => onSave(draftMode)}
        >
          {saving ? "保存中…" : "保存设置"}
        </button>
      </div>
    </section>
  );
}
