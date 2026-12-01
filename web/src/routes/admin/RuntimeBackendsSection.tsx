import { useEffect, useRef, useState } from "react";
import { APIRequestError, requestJSON, sendJSON, userFacingError } from "../../lib/api";
import type {
  BackendRuntimeInfo,
  BackendUpgradePreflightResponse,
  BackendUpgradeStatusResponse,
  RuntimeRequirementsDetectResponse,
} from "../../lib/types";

const DEFAULT_BACKENDS: Array<{ backend: string; displayName: string }> = [
  { backend: "codex", displayName: "Codex" },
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
    default:
      return "跟随 Shell";
  }
}

function stageLabel(stage?: string): string {
  switch (stage) {
    case "pending":
      return "准备中";
    case "stopping_idle":
      return "正在停止空闲托管进程";
    case "killing_external":
      return "正在结束外部进程";
    case "upgrading":
      return "正在执行 CLI 升级";
    case "restarting":
      return "正在刷新与重启实例";
    case "succeeded":
      return "升级完成";
    case "failed":
      return "升级失败";
    default:
      return "处理中";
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

  const [editingBackend, setEditingBackend] = useState<string | null>(null);
  const [draftPath, setDraftPath] = useState("");
  const [savingBackend, setSavingBackend] = useState<string | null>(null);
  const [actionNotice, setActionNotice] = useState<{ tone: "good" | "warn"; text: string } | null>(null);

  const [preflightBackend, setPreflightBackend] = useState<string | null>(null);
  const [preflightLoading, setPreflightLoading] = useState(false);
  const [preflightError, setPreflightError] = useState("");
  const [preflight, setPreflight] = useState<BackendUpgradePreflightResponse | null>(null);
  const [killExternal, setKillExternal] = useState(false);
  const [startingUpgrade, setStartingUpgrade] = useState(false);

  const [upgradeStatus, setUpgradeStatus] = useState<BackendUpgradeStatusResponse | null>(null);
  const hadActiveRef = useRef(false);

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

  async function loadUpgradeStatus() {
    try {
      const status = await requestJSON<BackendUpgradeStatusResponse>("/api/admin/backends/upgrade/status");
      const hasActive = Boolean(status.active);
      if (hadActiveRef.current && !hasActive) {
        void loadDetect(true);
        onBackendUpdated?.(status.last?.backend || "all");
      }
      hadActiveRef.current = hasActive;
      setUpgradeStatus(status);
    } catch {
      // Status polling failures do not block manual retry or environment panel use.
    }
  }

  useEffect(() => {
    void loadDetect(false);
    void loadUpgradeStatus();
  }, []);

  const hasActiveUpgrade = Boolean(upgradeStatus?.active);
  useEffect(() => {
    if (!hasActiveUpgrade) {
      return;
    }
    const timer = window.setInterval(() => {
      void loadUpgradeStatus();
    }, 1200);
    return () => {
      window.clearInterval(timer);
    };
  }, [hasActiveUpgrade]);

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
      if (preflightBackend === backend) {
        void runPreflight(backend);
      }
    } catch (error) {
      setActionNotice({
        tone: "warn",
        text: readableSectionError(error, "更新二进制路径失败，请确认路径存在且可执行。"),
      });
    } finally {
      setSavingBackend(null);
    }
  }

  async function runPreflight(backend: string) {
    setPreflightBackend(backend);
    setPreflightLoading(true);
    setPreflightError("");
    setKillExternal(false);
    setActionNotice(null);
    try {
      const res = await sendJSON<BackendUpgradePreflightResponse>(
        `/api/admin/backends/${encodeURIComponent(backend)}/upgrade/preflight`,
        "POST",
        {},
      );
      setPreflight(res);
    } catch (error) {
      setPreflight(null);
      setPreflightError(readableSectionError(error, "检查升级条件失败，请稍后重试。"));
    } finally {
      setPreflightLoading(false);
    }
  }

  async function startUpgrade() {
    if (!preflight || !preflight.canUpgrade || hasActiveUpgrade) {
      return;
    }
    setStartingUpgrade(true);
    setPreflightError("");
    setActionNotice(null);
    try {
      const targets =
        killExternal && preflight.externalProcesses
          ? preflight.externalProcesses.map((proc) => ({
              pid: proc.pid,
              startTime: proc.startTime,
            }))
          : [];
      const res = await sendJSON<{
        ok: boolean;
        transaction: BackendUpgradeStatusResponse["active"];
      }>(`/api/admin/backends/${encodeURIComponent(preflight.backend)}/upgrade/start`, "POST", {
        killExternal,
        externalTargets: targets,
        expectedVersion: preflight.targetVersion || preflight.latestVersion || undefined,
      });
      hadActiveRef.current = true;
      setUpgradeStatus((prev) => ({
        active: res.transaction ?? null,
        last: prev?.last ?? null,
      }));
    } catch (error) {
      setPreflightError(readableSectionError(error, "无法启动升级，请重新检查当前会话状态。"));
      void runPreflight(preflight.backend);
    } finally {
      setStartingUpgrade(false);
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

  const activeTx = upgradeStatus?.active;
  const lastTx = upgradeStatus?.last;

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
        <h3 style={{ margin: 0 }}>运行环境与 CLI 升级</h3>
        <button
          className="secondary-button"
          type="button"
          disabled={detectLoading || refreshing}
          onClick={() => void loadDetect(true)}
        >
          {refreshing ? "刷新中…" : "刷新环境"}
        </button>
      </div>

      {detectError ? <div className="notice-banner warn">{detectError}</div> : null}
      {actionNotice ? (
        <div className={`notice-banner ${actionNotice.tone === "good" ? "good" : "warn"}`}>
          {actionNotice.text}
        </div>
      ) : null}

      {activeTx ? (
        <div className="notice-banner warn" style={{ marginBottom: "12px" }}>
          <strong>
            正在升级 {activeTx.backend} · {stageLabel(activeTx.stage)}
          </strong>
          {activeTx.message ? <div>{activeTx.message}</div> : null}
        </div>
      ) : null}

      {!activeTx && lastTx ? (
        <div
          className={`notice-banner ${lastTx.stage === "succeeded" ? "good" : "warn"}`}
          style={{ marginBottom: "12px" }}
        >
          <div>
            <strong>
              最近一次升级（{lastTx.backend}）：{stageLabel(lastTx.stage)}
            </strong>
            {lastTx.stage === "succeeded" && lastTx.changed === false ? (
              <span>
                {" "}
                · 当前已是最新版本{lastTx.beforeVersion ? ` ${lastTx.beforeVersion}` : ""}（未发生版本变更）
              </span>
            ) : lastTx.beforeVersion || lastTx.afterVersion ? (
              <span>
                {" "}
                · {lastTx.beforeVersion || "未知"} → {lastTx.afterVersion || lastTx.targetVersion || "最新"}
              </span>
            ) : null}
          </div>
          {lastTx.stoppedManagedCount > 0 || lastTx.stoppedTeamCount > 0 || lastTx.killedExternalCount > 0 ? (
            <div>
              已清理托管实例 {lastTx.stoppedManagedCount} 个 · 团队预热进程 {lastTx.stoppedTeamCount} 个 · 外部进程{" "}
              {lastTx.killedExternalCount} 个
            </div>
          ) : null}
          {lastTx.error ? <div>{lastTx.error}</div> : null}
          {lastTx.outputTail ? (
            <details style={{ marginTop: "6px" }}>
              <summary>查看升级日志摘要</summary>
              <pre style={{ whiteSpace: "pre-wrap", overflowWrap: "anywhere", fontSize: "12px", marginTop: "6px" }}>
                {lastTx.outputTail}
              </pre>
            </details>
          ) : null}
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
            const isEditing = editingBackend === item.backend;
            const isPreflightingThis = preflightBackend === item.backend;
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
                      {item.version ? <span className="detail">版本 {item.version}</span> : null}
                    </div>
                    {item.resolvedPath ? (
                      <div className="detail" style={{ overflowWrap: "anywhere", marginTop: "4px" }}>
                        解析路径：<code>{item.resolvedPath}</code>
                        {item.realPath && item.realPath !== item.resolvedPath ? (
                          <span>
                            {" "}
                            → <code>{item.realPath}</code>
                          </span>
                        ) : null}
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
                    <button
                      className="secondary-button"
                      type="button"
                      disabled={preflightLoading && isPreflightingThis}
                      onClick={() => void runPreflight(item.backend)}
                    >
                      {preflightLoading && isPreflightingThis ? "检查中…" : "检查更新 / 升级"}
                    </button>
                  </div>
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

                {isPreflightingThis ? (
                  <div
                    style={{
                      marginTop: "10px",
                      padding: "12px",
                      borderRadius: "8px",
                      border: "1px solid var(--border)",
                    }}
                  >
                    {preflightLoading ? (
                      <div className="empty-state">
                        <div className="loading-dot" />
                        <span>正在检查版本、活动会话与外部进程</span>
                      </div>
                    ) : preflightError ? (
                      <div className="notice-banner warn">{preflightError}</div>
                    ) : preflight ? (
                      <>
                        <div style={{ marginBottom: "8px" }}>
                          <strong>{preflight.displayName} 升级预检</strong>
                          <div className="detail" style={{ marginTop: "4px" }}>
                            当前版本：{preflight.currentVersion || "未知"}
                            {preflight.latestVersion ? ` · 最新版本：${preflight.latestVersion}` : ""}
                            {preflight.commandSummary ? ` · 执行命令：${preflight.commandSummary}` : ""}
                          </div>
                        </div>

                        {!preflight.upgradeable && preflight.problem ? (
                          <div className="notice-banner warn">{preflight.problem}</div>
                        ) : null}

                        {preflight.upgradeable && !preflight.hasUpdate && !preflight.problem ? (
                          <div className="notice-banner good">当前已是最新版本，无需升级。</div>
                        ) : null}

                        {preflight.blockedReasons && preflight.blockedReasons.length > 0 ? (
                          <div className="notice-banner warn">
                            <strong>存在正在运行的会话，暂不可升级：</strong>
                            <ul style={{ margin: "6px 0 0 18px", padding: 0 }}>
                              {preflight.blockedReasons.map((reason) => (
                                <li key={reason}>{reason}</li>
                              ))}
                            </ul>
                          </div>
                        ) : null}

                        {preflight.managedIdleCount > 0 || preflight.teamIdleCount > 0 ? (
                          <div className="detail" style={{ marginBottom: "8px" }}>
                            升级前将先停止 {preflight.managedIdleCount} 个空闲托管实例、{preflight.teamIdleCount}{" "}
                            个 AI Team 预热进程。
                          </div>
                        ) : null}

                        {preflight.externalProcesses && preflight.externalProcesses.length > 0 ? (
                          <div className="notice-banner warn" style={{ marginBottom: "8px" }}>
                            <div>
                              <strong>
                                检测到 {preflight.externalProcesses.length} 个同用户外部进程（确认无人使用后再操作）：
                              </strong>
                            </div>
                            <ul style={{ margin: "6px 0", paddingLeft: "18px" }}>
                              {preflight.externalProcesses.map((proc) => (
                                <li key={`${proc.pid}-${proc.startTime}`} style={{ overflowWrap: "anywhere" }}>
                                  <code>PID {proc.pid}</code>
                                  {proc.cwd ? ` · ${proc.cwd}` : ""}
                                  {proc.cmdLine ? ` · ${proc.cmdLine}` : ""}
                                </li>
                              ))}
                            </ul>
                            <label
                              style={{
                                display: "flex",
                                alignItems: "center",
                                gap: "8px",
                                cursor: "pointer",
                                marginTop: "6px",
                              }}
                            >
                              <input
                                type="checkbox"
                                checked={killExternal}
                                onChange={(event) => setKillExternal(event.target.checked)}
                              />
                              <span>同时结束以上外部进程（确认这些会话不再需要）</span>
                            </label>
                          </div>
                        ) : null}

                        <div className="button-row">
                          <button
                            className="primary-button"
                            type="button"
                            disabled={startingUpgrade || !preflight.canUpgrade || hasActiveUpgrade}
                            onClick={() => void startUpgrade()}
                          >
                            {startingUpgrade ? "正在启动…" : "开始升级"}
                          </button>
                          <button
                            className="secondary-button"
                            type="button"
                            onClick={() => void runPreflight(item.backend)}
                          >
                            重新检查
                          </button>
                          <button
                            className="secondary-button"
                            type="button"
                            onClick={() => {
                              setPreflightBackend(null);
                              setPreflight(null);
                            }}
                          >
                            关闭
                          </button>
                        </div>
                      </>
                    ) : null}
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
