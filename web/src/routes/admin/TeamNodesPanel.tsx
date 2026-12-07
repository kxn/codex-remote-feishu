import { useCallback, useEffect, useRef, useState } from "react";
import {
  formatError,
  requestJSON,
  requestVoid,
  sendJSON,
} from "../../lib/api";
import type {
  AdminNodesListResponse,
  ExchangeGCResponse,
  ExchangeStatsResponse,
  NodeDoctorReport,
  NodePairingTokenResponse,
  TeamNodeSummary,
} from "../../lib/types";
import type { DetailNotice } from "./ConfigEditorShared";

type TeamNodesPanelProps = {
  onNodesChanged?: () => void | Promise<void>;
};

type NodeDebugState = {
  kind: "doctor" | "logs" | "bundle";
  doctor?: NodeDoctorReport;
  logs?: string[];
  bundleURI?: string;
  error?: string;
};

export function TeamNodesPanel({ onNodesChanged }: TeamNodesPanelProps) {
  const [nodes, setNodes] = useState<TeamNodeSummary[]>([]);
  const [nodeHubEnabled, setNodeHubEnabled] = useState(false);
  const [hubBaseURL, setHubBaseURL] = useState("");
  const [exchangeStats, setExchangeStats] = useState<ExchangeStatsResponse | null>(null);
  const [loading, setLoading] = useState(true);
  const [notice, setNotice] = useState<DetailNotice | null>(null);
  const [busy, setBusy] = useState("");

  const [pairOpen, setPairOpen] = useState(false);
  const [hintNodeId, setHintNodeId] = useState("");
  const [pairingCmd, setPairingCmd] = useState<NodePairingTokenResponse | null>(null);

  const [expandedNodeID, setExpandedNodeID] = useState<string>("");
  const [debugByNode, setDebugByNode] = useState<Record<string, NodeDebugState>>({});

  const [actionBusy, setActionBusy] = useState("");
  const onNodesChangedRef = useRef(onNodesChanged);
  onNodesChangedRef.current = onNodesChanged;

  const loadAll = useCallback(async (notifyParent = false) => {
    setLoading(true);
    try {
      const [nodesRes, statsRes] = await Promise.all([
        requestJSON<AdminNodesListResponse>("/api/admin/nodes"),
        requestJSON<ExchangeStatsResponse>("/api/admin/exchange/stats").catch(() => null),
      ]);
      setNodes(nodesRes.nodes ?? []);
      setNodeHubEnabled(Boolean(nodesRes.nodeHubEnabled));
      setHubBaseURL(nodesRes.baseURL ?? "");
      if (statsRes) {
        setExchangeStats(statsRes);
      }
      if (notifyParent) {
        await onNodesChangedRef.current?.();
      }
    } catch (error) {
      setNotice({ tone: "danger", message: formatError(error) });
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void loadAll(false);
  }, [loadAll]);

  async function handleGeneratePairingToken() {
    setBusy("pairing");
    setNotice(null);
    try {
      const res = await sendJSON<NodePairingTokenResponse>(
        "/api/admin/nodes/pairing-token",
        "POST",
        { hintNodeId: hintNodeId.trim() },
      );
      setPairingCmd(res);
      setPairOpen(true);
    } catch (error) {
      setNotice({ tone: "danger", message: formatError(error) });
    } finally {
      setBusy("");
    }
  }

  async function handleRunDoctor(nodeID: string) {
    setBusy(`doctor:${nodeID}`);
    setExpandedNodeID(nodeID);
    try {
      const res = await requestJSON<{ report: NodeDoctorReport }>(
        `/api/admin/nodes/${encodeURIComponent(nodeID)}/doctor`,
      );
      setDebugByNode((prev) => ({
        ...prev,
        [nodeID]: { kind: "doctor", doctor: res.report },
      }));
    } catch (error) {
      setDebugByNode((prev) => ({
        ...prev,
        [nodeID]: { kind: "doctor", error: formatError(error) },
      }));
    } finally {
      setBusy("");
    }
  }

  async function handleViewLogs(nodeID: string) {
    setBusy(`logs:${nodeID}`);
    setExpandedNodeID(nodeID);
    try {
      const res = await requestJSON<{ lines: string[] }>(
        `/api/admin/nodes/${encodeURIComponent(nodeID)}/logs?lines=80`,
      );
      setDebugByNode((prev) => ({
        ...prev,
        [nodeID]: { kind: "logs", logs: res.lines ?? [] },
      }));
    } catch (error) {
      setDebugByNode((prev) => ({
        ...prev,
        [nodeID]: { kind: "logs", error: formatError(error) },
      }));
    } finally {
      setBusy("");
    }
  }

  async function handleExportBundle(nodeID: string) {
    setBusy(`bundle:${nodeID}`);
    setExpandedNodeID(nodeID);
    try {
      const res = await sendJSON<{ bundle: { uri?: string } }>(
        `/api/admin/nodes/${encodeURIComponent(nodeID)}/bundle`,
        "POST",
        {},
      );
      setDebugByNode((prev) => ({
        ...prev,
        [nodeID]: { kind: "bundle", bundleURI: res.bundle?.uri ?? "" },
      }));
    } catch (error) {
      setDebugByNode((prev) => ({
        ...prev,
        [nodeID]: { kind: "bundle", error: formatError(error) },
      }));
    } finally {
      setBusy("");
    }
  }

  async function handleDeleteNode(nodeID: string) {
    setBusy(`delete:${nodeID}`);
    setNotice(null);
    try {
      await requestVoid(`/api/admin/nodes/${encodeURIComponent(nodeID)}`, {
        method: "DELETE",
      });
      await loadAll();
      await onNodesChanged?.();
      setNotice({ tone: "good", message: `已移除节点 ${nodeID}。` });
    } catch (error) {
      setNotice({ tone: "danger", message: formatError(error) });
    } finally {
      setBusy("");
    }
  }

  async function handleExchangeGC() {
    setBusy("exchange-gc");
    setNotice(null);
    try {
      const res = await sendJSON<ExchangeGCResponse>("/api/admin/exchange/gc", "POST", {});
      await loadAll();
      setNotice({
        tone: "good",
        message: `已清理 ${res.deletedObjects} 个过期文件（释放 ${formatBytes(res.freedBytes)}）。`,
      });
    } catch (error) {
      setNotice({ tone: "danger", message: formatError(error) });
    } finally {
      setBusy("");
    }
  }

  return (
    <div className="detail-stack">
      <section className="card" aria-label="执行节点">
        <div className="card-head">
          <div>
            <h3>执行节点</h3>
            <p className="card-sub">
              {nodeHubEnabled
                ? `已开启多机接入${hubBaseURL ? `（${hubBaseURL}）` : ""}，可在团队角色中选择运行机器。`
                : "当前仅本机运行；如需跨机器部署 AI 同事，请先在配置中开启多机节点接入。"}
            </p>
          </div>
          <div className="card-actions">
            <button
              className="secondary-button"
              disabled={busy !== ""}
              type="button"
              onClick={() => void loadAll(true)}
            >
              刷新
            </button>
            <button
              className="primary-button"
              disabled={!nodeHubEnabled || busy !== ""}
              type="button"
              onClick={() => setPairOpen((prev) => !prev)}
            >
              添加远端节点
            </button>
          </div>
        </div>

        {notice ? <div className={`notice-banner ${notice.tone}`}>{notice.message}</div> : null}

        {pairOpen ? (
          <div className="advanced-disclosure-body stack-top">
            <div className="form-grid">
              <label className="field">
                <span>节点名称标识（可选）</span>
                <input
                  placeholder="例如：win-dev-01 或 mac-design"
                  value={hintNodeId}
                  onChange={(event) => setHintNodeId(event.target.value)}
                />
              </label>
              <div className="field">
                <span>&nbsp;</span>
                <button
                  className="primary-button"
                  disabled={busy === "pairing"}
                  type="button"
                  onClick={() => void handleGeneratePairingToken()}
                >
                  生成一次性配对命令
                </button>
              </div>
            </div>
            {pairingCmd ? (
              <div className="notice-banner good">
                请在目标机器上执行以下命令完成配对接入（15 分钟内有效）：
                <pre style={{ whiteSpace: "pre-wrap", marginTop: "6px" }}>{pairingCmd.command}</pre>
              </div>
            ) : null}
          </div>
        ) : null}

        {loading && nodes.length === 0 ? (
          <div className="loading-line">
            <span className="spinner" />
            正在读取节点状态…
          </div>
        ) : (
          <div className="detail-stack stack-top">
            {nodes.map((node) => {
              const dbg = debugByNode[node.id];
              const isExpanded = expandedNodeID === node.id && Boolean(dbg);
              return (
                <article key={node.id} className="card">
                  <div className="card-head">
                    <div>
                      <h4>{node.displayName?.trim() || node.id}</h4>
                      <p className="card-sub">
                        {node.isLocal ? "本机中心节点" : "远端边缘节点"}
                        {node.os ? ` · ${node.os}/${node.arch ?? ""}` : ""}
                        {node.backends && node.backends.length > 0
                          ? ` · 工具：${node.backends.join(", ")}`
                          : ""}
                      </p>
                    </div>
                    <div className="card-actions">
                      <span className={`badge ${node.online ? "good" : "warn"}`}>
                        {node.online ? "在线" : "离线"}
                      </span>
                      <button
                        className="secondary-button"
                        disabled={busy !== ""}
                        type="button"
                        onClick={() => void handleRunDoctor(node.id)}
                      >
                        自检
                      </button>
                      <button
                        className="secondary-button"
                        disabled={busy !== ""}
                        type="button"
                        onClick={() => void handleViewLogs(node.id)}
                      >
                        日志
                      </button>
                      <button
                        className="secondary-button"
                        disabled={busy !== ""}
                        type="button"
                        onClick={() => void handleExportBundle(node.id)}
                      >
                        诊断包
                      </button>
                      {!node.isLocal ? (
                        <button
                          className="danger-button"
                          disabled={busy !== ""}
                          type="button"
                          onClick={() => void handleDeleteNode(node.id)}
                        >
                          删除
                        </button>
                      ) : null}
                    </div>
                  </div>

                  {isExpanded && dbg ? (
                    <div className="advanced-disclosure-body stack-top">
                      {dbg.error ? (
                        <div className="notice-banner danger">{dbg.error}</div>
                      ) : dbg.kind === "doctor" && dbg.doctor ? (
                        <div className="card-sub">
                          系统：{dbg.doctor.os}/{dbg.doctor.arch} · Git：{dbg.doctor.git_version || "未检测到"} · 状态目录可写：{dbg.doctor.state_writable ? "是" : "否"}
                        </div>
                      ) : dbg.kind === "logs" ? (
                        <pre style={{ maxHeight: "220px", overflow: "auto", whiteSpace: "pre-wrap" }}>
                          {dbg.logs && dbg.logs.length > 0 ? dbg.logs.join("\n") : "（暂无最近日志）"}
                        </pre>
                      ) : dbg.kind === "bundle" ? (
                        <div className="notice-banner good">
                          已生成脱敏诊断包，交换地址：<code>{dbg.bundleURI}</code>
                        </div>
                      ) : null}
                    </div>
                  ) : null}
                </article>
              );
            })}
          </div>
        )}
      </section>

      <section className="card" aria-label="跨机文件交换区">
        <div className="card-head">
          <div>
            <h3>跨机文件交换区</h3>
            <p className="card-sub">
              用于跨机器传递任务附件、构建产物与非 Git 工作区快照；支持自动过期清理。
            </p>
          </div>
          <div className="card-actions">
            {exchangeStats?.warning ? (
              <span className="badge warn">容量已达 {exchangeStats.percent_used.toFixed(0)}%</span>
            ) : null}
            <button
              className="secondary-button"
              disabled={!exchangeStats || busy === "exchange-gc"}
              type="button"
              onClick={() => void handleExchangeGC()}
            >
              清理过期对象
            </button>
          </div>
        </div>
        {exchangeStats ? (
          <p className="card-sub stack-top">
            已用容量：{formatBytes(exchangeStats.used_bytes)} / {formatBytes(exchangeStats.quota_bytes)}（共 {exchangeStats.object_count} 个文件，物理占用 {formatBytes(exchangeStats.physical_bytes)}）
          </p>
        ) : (
          <p className="card-sub stack-top">暂未启用或无法读取交换区状态。</p>
        )}
      </section>
    </div>
  );
}

function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) {
    return "0 B";
  }
  const units = ["B", "KB", "MB", "GB"];
  let val = bytes;
  let idx = 0;
  while (val >= 1024 && idx < units.length - 1) {
    val /= 1024;
    idx += 1;
  }
  return `${idx === 0 ? Math.round(val) : val.toFixed(1)} ${units[idx]}`;
}
