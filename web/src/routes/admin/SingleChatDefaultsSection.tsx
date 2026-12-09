import { useEffect, useState, type FormEvent } from "react";
import {
  formatError,
  getSingleChatDefaults,
  updateSingleChatDefaults,
} from "../../lib/api";
import type { SingleChatDefaultsSettings } from "../../lib/types";
import type { DetailNotice } from "./ConfigEditorShared";
import {
  SINGLE_CHAT_ACCESS_MODES,
  SINGLE_CHAT_REASONING_EFFORTS,
} from "./NodeExecutionShared";

type SingleChatDefaultsSectionProps = {
  initialDefaults?: SingleChatDefaultsSettings | null;
  onUpdated?: (next: SingleChatDefaultsSettings) => void;
};

export function SingleChatDefaultsSection({
  initialDefaults,
  onUpdated,
}: SingleChatDefaultsSectionProps) {
  const [defaultAccessMode, setDefaultAccessMode] = useState(
    initialDefaults?.defaultAccessMode ?? "",
  );
  const [defaultReasoningEffort, setDefaultReasoningEffort] = useState(
    initialDefaults?.defaultReasoningEffort ?? "",
  );
  const [loading, setLoading] = useState(initialDefaults === undefined);
  const [saving, setSaving] = useState(false);
  const [notice, setNotice] = useState<DetailNotice | null>(null);

  useEffect(() => {
    if (initialDefaults) {
      setDefaultAccessMode(initialDefaults.defaultAccessMode ?? "");
      setDefaultReasoningEffort(initialDefaults.defaultReasoningEffort ?? "");
      setLoading(false);
      return;
    }
    let cancelled = false;
    setLoading(true);
    void getSingleChatDefaults()
      .then((res) => {
        if (cancelled) {
          return;
        }
        setDefaultAccessMode(res.defaultAccessMode ?? "");
        setDefaultReasoningEffort(res.defaultReasoningEffort ?? "");
      })
      .catch((error) => {
        if (!cancelled) {
          setNotice({ tone: "warn", message: formatError(error) });
        }
      })
      .finally(() => {
        if (!cancelled) {
          setLoading(false);
        }
      });
    return () => {
      cancelled = true;
    };
  }, [initialDefaults]);

  async function handleSave(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setSaving(true);
    setNotice(null);
    try {
      const saved = await updateSingleChatDefaults({
        defaultAccessMode,
        defaultReasoningEffort,
      });
      setDefaultAccessMode(saved.defaultAccessMode ?? "");
      setDefaultReasoningEffort(saved.defaultReasoningEffort ?? "");
      setNotice({ tone: "good", message: "全局单聊默认设置已保存。" });
      onUpdated?.(saved);
    } catch (error) {
      setNotice({ tone: "danger", message: formatError(error) });
    } finally {
      setSaving(false);
    }
  }

  return (
    <section className="card" aria-label="全局单聊默认设置">
      <div className="card-head">
        <div>
          <h3>全局单聊默认偏好</h3>
          <p className="card-sub">
            为未单独覆写的通用单聊机器人提供默认权限模式与推理强度。切换对话后端或模型时，系统会自动匹配最接近的支持档位，不弹阻塞提示，同时保留您的原始偏好。
          </p>
        </div>
      </div>

      {notice ? (
        <div className={`notice-banner ${notice.tone} stack-top`} role="status">
          {notice.message}
        </div>
      ) : null}

      {loading ? (
        <div className="loading-line">
          <span className="spinner" />
          正在读取单聊默认设置…
        </div>
      ) : (
        <form noValidate onSubmit={(e) => void handleSave(e)}>
          <div className="form-grid stack-top">
            <label className="field">
              <span>默认权限与审批模式</span>
              <select
                aria-label="全局默认权限与审批模式"
                disabled={saving}
                value={defaultAccessMode}
                onChange={(event) => setDefaultAccessMode(event.target.value)}
              >
                <option value="">跟随各后端默认</option>
                {SINGLE_CHAT_ACCESS_MODES.map((opt) => (
                  <option key={opt.value} value={opt.value}>
                    {opt.label}
                  </option>
                ))}
              </select>
            </label>

            <label className="field">
              <span>默认推理强度</span>
              <select
                aria-label="全局默认推理强度"
                disabled={saving}
                value={defaultReasoningEffort}
                onChange={(event) => setDefaultReasoningEffort(event.target.value)}
              >
                <option value="">跟随模型默认</option>
                {SINGLE_CHAT_REASONING_EFFORTS.map((opt) => (
                  <option key={opt.value} value={opt.value}>
                    {opt.label}
                  </option>
                ))}
              </select>
            </label>
          </div>
          <div className="button-row">
            <button className="primary-button" disabled={saving} type="submit">
              {saving ? "保存中…" : "保存默认偏好"}
            </button>
          </div>
        </form>
      )}
    </section>
  );
}
