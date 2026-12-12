import { useEffect, useState } from "react";
import { APIRequestError, requestJSON, sendJSON, userFacingError } from "../../lib/api";
import type {
  BackendRuntimeInfo,
  RuntimeRequirementsDetectResponse,
  RuntimeRequirementsReloadResponse,
} from "../../lib/types";

const DEFAULT_BACKENDS: Array<{ backend: string; displayName: string }> = [
  { backend: "codex", displayName: "Codex" },
  { backend: "codex-live", displayName: "Codex Live" },
  { backend: "claude", displayName: "Claude Code" },
  { backend: "opencode", displayName: "OpenCode" },
  { backend: "antigravity", displayName: "Antigravity (agy)" },
  { backend: "deepseek", displayName: "DeepSeek Harness" },
];

function readableSectionError(error: unknown, fallback: string): string {
  if (error instanceof APIRequestError && error.status >= 400 && error.status < 500 && error.status !== 401 && error.status !== 410) {
    const msg = error.message.trim();
    if (msg && !msg.startsWith("request failed with status")) {
      return msg;
    }
  }
  return userFacingError(error, fallback);
}

function modeLabel(mode?: string): string {
  switch (mode) {
    case "follow_shell":
      return "跟随 Shell";
    case "manual_config":
      return "自定义路径";
    case "env_override":
      return "环境变量覆盖";
    case "shared_daemon":
      return "共享 Daemon";
    default:
      return "跟随 Shell";
  }
}

function sourceLabel(source?: string): string | null {
  switch (source) {
    case "managed_daemon":
      return "Codex 自动更新托管包";
    case "codex_daemon":
      return "本地 Codex Daemon";
    default:
      return null;
  }
}

export function RuntimeBackendsSection({
  onBackendUpdated,
}: {
  onBackendUpdated?: (backend: string) => void;
} = {}) {
  const [detectData, setDetectData] = useState<RuntimeRequirementsDetectResponse | null>(null);
  const [detectLoading, setDetectLoading] = useState(true);
  const [detectError, setDetectError] = useState("");
  const [refreshing, setRefreshing] = useState(false);
  const [reloadingIdle, setReloadingIdle] = useState(false);

  const [editingBackend, setEditingBackend] = useState<string | null>(null);
  const [draftPath, setDraftPath] = useState("");
  const [savingBackend, setSavingBackend] = useState<string | null>(null);
  const [actionNotice, setActionNotice] = useState<{ tone: "good" | "warn"; text: string } | null>(null);

  async function loadDetect(refresh: boolean) {
    if (refresh) {
      setRefreshing(true);
    } else {
      setDetectLoading(true);
    }
    setDetectError("");
    try {
      const path = refresh
        ? "/api/admin/runtime-requirements/detect?refresh=1"
        : "/api/admin/runtime-requirements/detect";
      const data = await requestJSON<RuntimeRequirementsDetectResponse>(path);
      setDetectData(data);
    } catch (error) {
      setDetectError(readableSectionError(error, "暂时无法读取运行环境状态，请稍后重试。"));
    } finally {
      setDetectLoading(false);
      setRefreshing(false);
    }
  }

  useEffect(() => {
    void loadDetect(false);
  }, []);

  async function reloadIdleInstances() {
    setReloadingIdle(true);
    setActionNotice(null);
    setDetectError("");
    try {
      const res = await sendJSON<RuntimeRequirementsReloadResponse>(
        "/api/admin/runtime-requirements/reload",
        "POST",
        {},
      );
      if (res.detect) {
        setDetectData(res.detect);
      }
      const totalReloaded = (res.reload?.reloadedManagedCount || 0) + (res.reload?.reloadedTeamCount || 0);
      const deferredBusy = res.reload?.deferredBusyCount || 0;
      if (totalReloaded > 0 && deferredBusy > 0) {
        setActionNotice({
          tone: "warn",
          text: `已重载 ${totalReloaded} 个空闲实例，另有 ${deferredBusy} 个繁忙实例待空闲后切换。`,
        });
      } else if (totalReloaded > 0) {
        setActionNotice({
          tone: "good",
          text: `已重载 ${totalReloaded} 个空闲实例。`,
        });
      } else if (deferredBusy > 0) {
        setActionNotice({
          tone: "warn",
          text: `当前无空闲旧版实例可切换，${deferredBusy} 个繁忙实例待空闲后切换。`,
        });
      } else {
        setActionNotice({
          tone: "good",
          text: "当前没有需要轮换的空闲实例。",
        });
      }
      onBackendUpdated?.("all");
    } catch (error) {
      setActionNotice({
        tone: "warn",
        text: readableSectionError(error, "重载空闲实例失败，请稍后重试。"),
      });
    } finally {
      setReloadingIdle(false);
    }
  }

  async function updateBackendPath(backend: string, binaryPath: string) {
    setSavingBackend(backend);
    setActionNotice(null);
    try {
      const updated = await sendJSON<RuntimeRequirementsDetectResponse>(
        `/api/admin/runtime-requirements/backends/${encodeURIComponent(backend)}`,
        "PUT",
        { binaryPath },
      );
      setDetectData(updated);
      onBackendUpdated?.(backend);
      setEditingBackend(null);
      setActionNotice({
        tone: "good",
        text: binaryPath.trim() ? "已更新二进制路径并重新检测。" : "已恢复跟随当前 Shell 环境。",
      });
    } catch (error) {
      setActionNotice({
        tone: "warn",
        text: readableSectionError(error, "更新二进制路径失败，请确认路径存在且可执行。"),
      });
    } finally {
      setSavingBackend(null);
    }
  }

  const backends: BackendRuntimeInfo[] =
    detectData?.backends && detectData.backends.length > 0
      ? detectData.backends
      : DEFAULT_BACKENDS.map((item) => ({
          backend: item.backend,
          displayName: item.displayName,
          available: false,
          mode: "follow_shell",
        }));

  return (
    <section className="card">
      <div
        style={{
          display: "flex",
          justifyContent: "space-between",
          alignItems: "center",
          gap: "12px",
          flexWrap: "wrap",
          marginBottom: "8px",
        }}
      >
        <h3 style={{ margin: 0 }}>运行环境与 CLI 版本</h3>
        <div className="button-row" style={{ margin: 0 }}>
          <button
            className="secondary-button"
            type="button"
            disabled={detectLoading || reloadingIdle}
            onClick={() => void reloadIdleInstances()}
          >
            {reloadingIdle ? "重载中…" : "重载空闲实例"}
          </button>
          <button
            className="secondary-button"
            type="button"
            disabled={detectLoading || refreshing}
            onClick={() => void loadDetect(true)}
          >
            {refreshing ? "刷新中…" : "刷新检测"}
          </button>
        </div>
      </div>

      {detectError ? <div className="notice-banner warn">{detectError}</div> : null}
      {actionNotice ? (
        <div className={`notice-banner ${actionNotice.tone === "good" ? "good" : "warn"}`} style={{ marginBottom: "12px" }}>
          {actionNotice.text}
        </div>
      ) : null}

      {detectLoading && !detectData ? (
        <div className="empty-state">
          <div className="loading-dot" />
          <span>正在检测后端 CLI 环境</span>
        </div>
      ) : (
        <div className="req-group">
          {backends.map((item) => {
            const isCodexLive = item.backend === "codex-live";
            const isEditing = !isCodexLive && editingBackend === item.backend;
            const resolvedSource = sourceLabel(item.source);
            return (
              <div key={item.backend} className="req-item" style={{ flexDirection: "column", alignItems: "stretch" }}>
                <div
                  style={{
                    display: "flex",
                    justifyContent: "space-between",
                    alignItems: "flex-start",
                    gap: "12px",
                    flexWrap: "wrap",
                  }}
                >
                  <div style={{ minWidth: 0, flex: "1 1 240px" }}>
                    <div className="status-line" style={{ gap: "8px", flexWrap: "wrap" }}>
                      <span className={`dot ${item.available ? "good" : "warn"}`} />
                      <strong className="label" style={{ flex: "none" }}>
                        {item.displayName}
                      </strong>
                      <span className={`badge ${item.available ? "good" : "warn"}`}>
                        {item.available ? "可用" : "未检测到"}
                      </span>
                      <span className="badge neutral">
                        {modeLabel(item.mode)}
                        {item.mode === "env_override" && item.envKey ? ` (${item.envKey})` : ""}
                      </span>
                      {resolvedSource ? <span className="badge good">{resolvedSource}</span> : null}
                      {item.version ? <span className="detail">版本 {item.version}</span> : null}
                      {(item.staleIdleCount || 0) > 0 ? (
                        <span className="badge warn">待轮换空闲实例 {item.staleIdleCount}</span>
                      ) : null}
                      {(item.staleBusyCount || 0) > 0 ? (
                        <span className="badge warn">繁忙暂缓实例 {item.staleBusyCount}</span>
                      ) : null}
                      {(item.runningManagedCount || 0) > 0 && !(item.staleIdleCount || 0) && !(item.staleBusyCount || 0) ? (
                        <span className="detail">运行中 {item.runningManagedCount}</span>
                      ) : null}
                    </div>
                    {item.resolvedPath ? (
                      <div className="detail" style={{ overflowWrap: "anywhere", marginTop: "4px" }}>
                        {isCodexLive ? "Socket 路径：" : "解析路径："}<code>{item.resolvedPath}</code>
                        {item.realPath && item.realPath !== item.resolvedPath ? (
                          <span>
                            {" "}
                            → <code>{item.realPath}</code>
                          </span>
                        ) : null}
                      </div>
                    ) : null}
                    {item.updateHint ? (
                      <div className="detail" style={{ marginTop: "4px" }}>
                        {item.updateHint}
                      </div>
                    ) : null}
                    {!item.available && item.error ? (
                      <div className="detail" style={{ marginTop: "4px" }}>
                        原因：{item.error}
                      </div>
                    ) : null}
                    {item.warning || item.staleConfiguredPath ? (
                      <div className="notice-banner warn" style={{ marginTop: "8px" }}>
                        <div style={{ overflowWrap: "anywhere" }}>
                          {item.warning ||
                            `配置的手动路径（${item.staleConfiguredPath}）已失效，已自动回退到当前可用版本。`}
                        </div>
                        <div className="button-row" style={{ marginTop: "8px" }}>
                          <button
                            className="secondary-button"
                            type="button"
                            disabled={savingBackend === item.backend}
                            onClick={() => void updateBackendPath(item.backend, "")}
                          >
                            清除失效路径并恢复跟随 Shell
                          </button>
                        </div>
                      </div>
                    ) : null}
                  </div>
                  {!isCodexLive ? (
                    <div className="button-row" style={{ margin: 0, flexWrap: "wrap" }}>
                      {item.mode === "manual_config" ? (
                        <button
                          className="secondary-button"
                          type="button"
                          disabled={savingBackend === item.backend}
                          onClick={() => void updateBackendPath(item.backend, "")}
                        >
                          恢复跟随 Shell
                        </button>
                      ) : null}
                      <button
                        className="secondary-button"
                        type="button"
                        disabled={savingBackend === item.backend}
                        onClick={() => {
                          if (isEditing) {
                            setEditingBackend(null);
                          } else {
                            setEditingBackend(item.backend);
                            setDraftPath(item.configuredPath || "");
                          }
                        }}
                      >
                        自定义路径
                      </button>
                    </div>
                  ) : null}
                </div>

                {isEditing ? (
                  <div
                    style={{
                      display: "flex",
                      gap: "8px",
                      alignItems: "center",
                      flexWrap: "wrap",
                      marginTop: "8px",
                    }}
                  >
                    <input
                      aria-label={`${item.displayName} 可执行文件路径`}
                      placeholder="留空保存即恢复跟随 Shell"
                      value={draftPath}
                      onChange={(event) => setDraftPath(event.target.value)}
                      style={{ flex: "1 1 260px", minWidth: 0 }}
                    />
                    <button
                      className="primary-button"
                      type="button"
                      disabled={savingBackend === item.backend}
                      onClick={() => void updateBackendPath(item.backend, draftPath.trim())}
                    >
                      {savingBackend === item.backend ? "保存中…" : "保存"}
                    </button>
                    <button
                      className="secondary-button"
                      type="button"
                      onClick={() => setEditingBackend(null)}
                    >
                      取消
                    </button>
                  </div>
                ) : null}
              </div>
            );
          })}
        </div>
      )}
    </section>
  );
}
