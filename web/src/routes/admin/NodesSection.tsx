import { useCallback, useEffect, useRef, useState, type FormEvent } from "react";
import {
  formatError,
  getNodeHubConfig,
  probeNode,
  requestJSON,
  requestVoid,
  sendJSON,
  updateNodeHubConfig,
} from "../../lib/api";
import type {
  AdminNodesListResponse,
  NodeDoctorReport,
  NodeHubConfigResponse,
  TeamNodeSummary,
} from "../../lib/types";
import type { DetailNotice } from "./ConfigEditorShared";
import {
  backendDisplayLabel,
  compatibilityBadgeInfo,
  getRemoteNodeLocalProfiles,
  nodeDisplayTitle,
} from "./NodeExecutionShared";
import { NodeOnboardingPanel } from "./NodeOnboardingPanel";
import { NodeUpgradeCard } from "./NodeUpgradeCard";

type NodesSectionProps = {
  onNodesChanged?: () => void | Promise<void>;
};

type NodeDebugState = {
  kind: "doctor" | "logs" | "bundle";
  doctor?: NodeDoctorReport;
  logs?: string[];
  bundleURI?: string;
  error?: string;
};

type HubSettingsDraft = {
  enabled: boolean;
  listenAddr: string;
  publicBaseURL: string;
  tlsEnabled: boolean;
  tlsCertFile: string;
  tlsKeyFile: string;
  allowedCIDRs: string[];
};

export function NodesSection({ onNodesChanged }: NodesSectionProps) {
  const [nodes, setNodes] = useState<TeamNodeSummary[]>([]);
  const [nodeHubEnabled, setNodeHubEnabled] = useState(false);
  const [hubVersion, setHubVersion] = useState("");
  const [hubBaseURL, setHubBaseURL] = useState("");
  const [hubSettings, setHubSettings] = useState<HubSettingsDraft>({
    enabled: false,
    listenAddr: "127.0.0.1:9580",
    publicBaseURL: "",
    tlsEnabled: false,
    tlsCertFile: "",
    tlsKeyFile: "",
    allowedCIDRs: [],
  });
  const [hubSaving, setHubSaving] = useState(false);
  const [hubNotice, setHubNotice] = useState<DetailNotice | null>(null);
  const [hubSettingsOpen, setHubSettingsOpen] = useState(true);

  const [loading, setLoading] = useState(true);
  const [notice, setNotice] = useState<DetailNotice | null>(null);
  const [busy, setBusy] = useState("");
  const [onboardingOpen, setOnboardingOpen] = useState(false);
  const [upgradeNodeID, setUpgradeNodeID] = useState<string | null>(null);
  const [expandedDebugNodeID, setExpandedDebugNodeID] = useState("");
  const [debugByNode, setDebugByNode] = useState<Record<string, NodeDebugState>>({});

  const onNodesChangedRef = useRef(onNodesChanged);
  onNodesChangedRef.current = onNodesChanged;

  const applyHubConfigResponse = useCallback((cfg: NodeHubConfigResponse) => {
    const s = cfg.settings;
    const derivedListenAddr =
      s.listenAddr?.trim() ||
      cfg.listenAddr?.trim() ||
      (s.bindHost ? `${s.bindHost}:${s.port || 9580}` : "127.0.0.1:9580");
    const derivedBaseURL =
      s.publicBaseURL?.trim() || cfg.publicBaseURL?.trim() || cfg.baseURL?.trim() || "";
    setNodeHubEnabled(Boolean(s.enabled));
    setHubBaseURL(derivedBaseURL);
    setHubSettings({
      enabled: Boolean(s.enabled),
      listenAddr: derivedListenAddr,
      publicBaseURL: derivedBaseURL,
      tlsEnabled: Boolean(s.tls?.enabled),
      tlsCertFile: s.tls?.certFile ?? "",
      tlsKeyFile: s.tls?.keyFile ?? "",
      allowedCIDRs: s.allowedCIDRs ?? [],
    });
  }, []);

  const loadAll = useCallback(
    async (notifyParent = false) => {
      setLoading(true);
      try {
        const [nodesRes, hubConfigRes] = await Promise.all([
          requestJSON<AdminNodesListResponse>("/api/admin/nodes"),
          getNodeHubConfig().catch(() => null),
        ]);
        setNodes(nodesRes.nodes ?? []);
        setHubVersion(nodesRes.hubVersion ?? "");
        if (hubConfigRes) {
          applyHubConfigResponse(hubConfigRes);
        } else {
          setNodeHubEnabled(Boolean(nodesRes.nodeHubEnabled));
          setHubBaseURL(nodesRes.baseURL ?? "");
          setHubSettings((prev) => ({
            ...prev,
            enabled: Boolean(nodesRes.nodeHubEnabled),
            listenAddr: nodesRes.listenAddr?.trim() || prev.listenAddr,
            publicBaseURL: nodesRes.baseURL?.trim() || prev.publicBaseURL,
          }));
        }
        if (notifyParent) {
          await onNodesChangedRef.current?.();
        }
      } catch (error) {
        setNotice({ tone: "danger", message: formatError(error) });
      } finally {
        setLoading(false);
      }
    },
    [applyHubConfigResponse],
  );

  useEffect(() => {
    void loadAll(false);
  }, [loadAll]);

  async function handleSaveHubConfig(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setHubNotice(null);

    const parsedAddr = parseListenAddress(hubSettings.listenAddr);
    if (hubSettings.listenAddr.trim() && !parsedAddr) {
      setHubNotice({
        tone: "warn",
        message: "监听地址格式不正确，请使用 host:port 格式（例如 0.0.0.0:9580）。",
      });
      return;
    }
    if (
      hubSettings.tlsEnabled &&
      (!hubSettings.tlsCertFile.trim() || !hubSettings.tlsKeyFile.trim())
    ) {
      setHubNotice({
        tone: "warn",
        message: "启用 TLS 时请填写证书路径（certFile）和私钥路径（keyFile）。",
      });
      return;
    }

    setHubSaving(true);
    try {
      const saved = await updateNodeHubConfig({
        enabled: hubSettings.enabled,
        bindHost: parsedAddr?.bindHost || "127.0.0.1",
        port: parsedAddr?.port || 9580,
        listenAddr: hubSettings.listenAddr.trim() || undefined,
        publicBaseURL: hubSettings.publicBaseURL.trim() || undefined,
        allowedCIDRs:
          hubSettings.allowedCIDRs.length > 0 ? hubSettings.allowedCIDRs : undefined,
        tls: {
          enabled: hubSettings.tlsEnabled,
          certFile: hubSettings.tlsEnabled ? hubSettings.tlsCertFile.trim() : "",
          keyFile: hubSettings.tlsEnabled ? hubSettings.tlsKeyFile.trim() : "",
        },
      });
      applyHubConfigResponse(saved);
      setHubNotice({ tone: "good", message: "多机节点服务设置已保存。" });
      await loadAll(true);
    } catch (error) {
      setHubNotice({ tone: "danger", message: formatError(error) });
    } finally {
      setHubSaving(false);
    }
  }

  async function handleProbeNode(nodeID: string) {
    setBusy(`probe:${nodeID}`);
    setNotice(null);
    try {
      const res = await probeNode(nodeID);
      if (res.node) {
        setNodes((prev) =>
          prev.map((item) => (item.id === res.node!.id ? res.node! : item)),
        );
      }
      await loadAll(true);
      setNotice({
        tone: "good",
        message: `已完成节点「${nodeDisplayTitle(res.node, nodeID)}」的能力探测。`,
      });
    } catch (error) {
      setNotice({ tone: "danger", message: formatError(error) });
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
      if (upgradeNodeID === nodeID) {
        setUpgradeNodeID(null);
      }
      await loadAll(true);
      setNotice({ tone: "good", message: `已移除节点 ${nodeID}。` });
    } catch (error) {
      setNotice({ tone: "danger", message: formatError(error) });
    } finally {
      setBusy("");
    }
  }

  async function handleRunDoctor(nodeID: string) {
    setBusy(`doctor:${nodeID}`);
    setExpandedDebugNodeID(nodeID);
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
    setExpandedDebugNodeID(nodeID);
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
    setExpandedDebugNodeID(nodeID);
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

  return (
    <div className="detail-stack">
      <div className="backend-header-row">
        <h1 className="area-title">执行节点</h1>
        <div className="card-actions">
          <button
            className="secondary-button"
            disabled={busy !== ""}
            type="button"
            onClick={() => void loadAll(true)}
          >
            刷新列表
          </button>
          <button
            className="primary-button"
            disabled={busy !== ""}
            type="button"
            onClick={() => setOnboardingOpen((prev) => !prev)}
          >
            {onboardingOpen ? "收起添加向导" : "添加远端节点"}
          </button>
        </div>
      </div>

      {notice ? (
        <div className={`notice-banner ${notice.tone}`} role="status">
          {notice.message}
        </div>
      ) : null}

      {onboardingOpen ? (
        <section className="card" aria-label="添加远端节点">
          <NodeOnboardingPanel
            nodeHubEnabled={nodeHubEnabled}
            onClose={() => setOnboardingOpen(false)}
            onNodeReady={() => void loadAll(true)}
          />
        </section>
      ) : null}

      <section className="card" aria-label="多机节点服务设置">
        <div className="card-head">
          <div>
            <h3>多机节点服务设置</h3>
            <p className="card-sub">
              {nodeHubEnabled
                ? `已开启多机接入${hubBaseURL ? `（${hubBaseURL}）` : ""}，支持跨机单聊与 AI 团队调度。`
                : "当前仅本机运行；开启后可接入局域网或 Tailscale 上的远端电脑。"}
            </p>
          </div>
          <div className="card-actions">
            <span className={`badge ${nodeHubEnabled ? "good" : "neutral"}`}>
              {nodeHubEnabled ? "服务已启用" : "未启用"}
            </span>
            <button
              className="ghost-button"
              type="button"
              onClick={() => setHubSettingsOpen((prev) => !prev)}
            >
              {hubSettingsOpen ? "收起配置" : "展开配置"}
            </button>
          </div>
        </div>

        {hubNotice ? (
          <div className={`notice-banner ${hubNotice.tone} stack-top`} role="status">
            {hubNotice.message}
          </div>
        ) : null}

        {hubSettingsOpen ? (
          <form className="form-grid stack-top" noValidate onSubmit={(e) => void handleSaveHubConfig(e)}>
            <label className="checkbox-line form-grid-span-2">
              <input
                checked={hubSettings.enabled}
                disabled={hubSaving}
                type="checkbox"
                onChange={(event) =>
                  setHubSettings((prev) => ({ ...prev, enabled: event.target.checked }))
                }
              />
              <span>启用多机节点服务</span>
            </label>

            <label className="field">
              <span>监听地址 (listenAddr)</span>
              <input
                aria-label="监听地址"
                disabled={hubSaving}
                placeholder="例如：0.0.0.0:9580"
                value={hubSettings.listenAddr}
                onChange={(event) =>
                  setHubSettings((prev) => ({ ...prev, listenAddr: event.target.value }))
                }
              />
            </label>

            <label className="field">
              <span>对外访问地址 (publicBaseURL)</span>
              <input
                aria-label="对外访问地址"
                disabled={hubSaving}
                placeholder="例如：http://100.64.0.1:9580 或 https://hub.example.com:9580"
                value={hubSettings.publicBaseURL}
                onChange={(event) =>
                  setHubSettings((prev) => ({ ...prev, publicBaseURL: event.target.value }))
                }
              />
            </label>

            <label className="checkbox-line form-grid-span-2">
              <input
                checked={hubSettings.tlsEnabled}
                disabled={hubSaving}
                type="checkbox"
                onChange={(event) =>
                  setHubSettings((prev) => ({
                    ...prev,
                    tlsEnabled: event.target.checked,
                  }))
                }
              />
              <span>启用 TLS 加密通信</span>
            </label>

            {hubSettings.tlsEnabled ? (
              <>
                <label className="field">
                  <span>
                    TLS 证书路径 (certFile) <em className="field-required">*</em>
                  </span>
                  <input
                    aria-label="TLS 证书路径"
                    disabled={hubSaving}
                    placeholder="/etc/certs/nodehub.crt"
                    value={hubSettings.tlsCertFile}
                    onChange={(event) =>
                      setHubSettings((prev) => ({
                        ...prev,
                        tlsCertFile: event.target.value,
                      }))
                    }
                  />
                </label>

                <label className="field">
                  <span>
                    TLS 私钥路径 (keyFile) <em className="field-required">*</em>
                  </span>
                  <input
                    aria-label="TLS 私钥路径"
                    disabled={hubSaving}
                    placeholder="/etc/certs/nodehub.key"
                    value={hubSettings.tlsKeyFile}
                    onChange={(event) =>
                      setHubSettings((prev) => ({
                        ...prev,
                        tlsKeyFile: event.target.value,
                      }))
                    }
                  />
                </label>
              </>
            ) : null}

            <div className="button-row form-grid-span-2">
              <button className="primary-button" disabled={hubSaving} type="submit">
                {hubSaving ? "保存中…" : "保存服务设置"}
              </button>
            </div>
          </form>
        ) : null}
      </section>

      <section className="detail-stack" aria-label="已注册节点列表">
        {loading && nodes.length === 0 ? (
          <section className="card">
            <div className="loading-line">
              <span className="spinner" />
              正在读取执行节点状态…
            </div>
          </section>
        ) : nodes.length === 0 ? (
          <section className="card">
            <div className="empty-state">
              暂无已注册节点，请刷新或开启多机节点服务后添加远端节点。
            </div>
          </section>
        ) : (
          nodes.map((node) => {
            const compat = compatibilityBadgeInfo(node.compatibility);
            const dbg = debugByNode[node.id];
            const isDebugOpen = expandedDebugNodeID === node.id && Boolean(dbg);
            const isUpgradeOpen = upgradeNodeID === node.id;
            const installedBackends = resolveInstalledBackendsSummary(node);
            const linkedBots = node.usage?.singleChatBots ?? [];
            const linkedRoles = node.usage?.teamRoles ?? [];

            return (
              <article key={node.id} className="card" aria-label={`节点 ${nodeDisplayTitle(node)}`}>
                <div className="card-head">
                  <div>
                    <div className="inline-status-row" style={{ flexWrap: "wrap" }}>
                      <h3>{nodeDisplayTitle(node)}</h3>
                      <span className={`badge ${node.online ? "good" : "warn"}`}>
                        {node.online ? "在线" : "离线"}
                      </span>
                      {compat ? (
                        <span className={`badge ${compat.tone}`}>{compat.label}</span>
                      ) : null}
                      <span className="robot-tag">
                        {node.isLocal ? "本机节点" : "远端节点"}
                      </span>
                    </div>
                    <p className="card-sub">
                      标识：<code className="mono">{node.id}</code>
                      {node.os ? ` · ${node.os}/${node.arch || ""}` : ""}
                      {node.hostname ? ` · 主机 ${node.hostname}` : ""}
                      {node.agentVersion ? ` · 版本 ${node.agentVersion}` : ""}
                    </p>
                  </div>

                  <div className="card-actions">
                    <button
                      className="secondary-button"
                      disabled={busy !== ""}
                      type="button"
                      onClick={() => void handleProbeNode(node.id)}
                    >
                      {busy === `probe:${node.id}` ? "探测中…" : "重新探测"}
                    </button>
                    {!node.isLocal ? (
                      <button
                        className={
                          node.compatibility === "incompatible"
                            ? "primary-button"
                            : "secondary-button"
                        }
                        disabled={busy !== ""}
                        type="button"
                        onClick={() =>
                          setUpgradeNodeID((prev) => (prev === node.id ? null : node.id))
                        }
                      >
                        OTA 升级
                      </button>
                    ) : null}
                    {!node.isLocal ? (
                      <button
                        className="danger-button"
                        disabled={busy !== ""}
                        type="button"
                        onClick={() => void handleDeleteNode(node.id)}
                      >
                        {busy === `delete:${node.id}` ? "删除中…" : "删除"}
                      </button>
                    ) : null}
                  </div>
                </div>

                {node.compatibility === "incompatible" ? (
                  <div className="notice-banner danger stack-top">
                    <strong>维护门禁：节点版本不兼容</strong>
                    {node.compatibilityReason ||
                      "请尽快对该节点执行 OTA 升级后再继续派发新会话或团队任务。"}
                  </div>
                ) : node.compatibility === "update_recommended" && node.compatibilityReason ? (
                  <div className="notice-banner warn stack-top">
                    {node.compatibilityReason}
                  </div>
                ) : null}

                <dl className="definition-list">
                  <div>
                    <dt>已装后端</dt>
                    <dd>
                      {installedBackends.length > 0 ? (
                        <div className="pill-list">
                          {installedBackends.map((b) => (
                            <span className="badge good" key={b.backend}>
                              {backendDisplayLabel(b.backend)}
                              {b.version ? ` ${b.version}` : ""}
                              {b.profiles.length > 0
                                ? ` · ${b.profiles.map((p) => p.name).join(" / ")}`
                                : ""}
                            </span>
                          ))}
                        </div>
                      ) : (
                        "暂未检测到可用对话后端"
                      )}
                    </dd>
                  </div>
                  {node.defaultWorkspaceRoot ? (
                    <div>
                      <dt>默认工作区</dt>
                      <dd className="mono">{node.defaultWorkspaceRoot}</dd>
                    </div>
                  ) : null}
                  <div>
                    <dt>绑定与负载</dt>
                    <dd>
                      <div className="pill-list">
                        {linkedBots.map((bot) => (
                          <span className="robot-tag" key={`bot-${bot.id}`}>
                            单聊：{bot.name?.trim() || bot.id}
                            {bot.pinned ? "（已锁定）" : ""}
                          </span>
                        ))}
                        {linkedRoles.map((role) => (
                          <span className="robot-tag team" key={`role-${role.id}`}>
                            团队：{role.name}
                          </span>
                        ))}
                        {linkedBots.length === 0 && linkedRoles.length === 0 ? (
                          <span className="card-sub">暂未绑定机器人或团队角色</span>
                        ) : null}
                        {(node.usage?.activeRuns ?? 0) > 0 ||
                        (node.usage?.activeSessions ?? 0) > 0 ? (
                          <span className="badge warn">
                            运行中：任务 {node.usage?.activeRuns ?? 0} · 单聊{" "}
                            {node.usage?.activeSessions ?? 0}
                          </span>
                        ) : null}
                      </div>
                    </dd>
                  </div>
                </dl>

                {isUpgradeOpen ? (
                  <NodeUpgradeCard
                    hubVersion={hubVersion}
                    node={node}
                    onClose={() => setUpgradeNodeID(null)}
                    onUpgraded={() => void loadAll(true)}
                  />
                ) : null}

                <details className="advanced-disclosure">
                  <summary className="advanced-disclosure-toggle">
                    <span className="advanced-disclosure-title">诊断与技术详情</span>
                    <span className="advanced-disclosure-summary">自检 · 日志 · 诊断包</span>
                  </summary>
                  <div className="advanced-disclosure-body">
                    <div className="button-row">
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
                    </div>
                    {node.executablePath || node.installMode || node.protocolVersion ? (
                      <p className="card-sub stack-top">
                        {node.installMode ? `安装方式：${node.installMode} · ` : ""}
                        {node.protocolVersion ? `协议 v${node.protocolVersion} · ` : ""}
                        {node.executablePath ? `可执行文件：${node.executablePath}` : ""}
                      </p>
                    ) : null}

                    {isDebugOpen && dbg ? (
                      <div className="stack-top">
                        {dbg.error ? (
                          <div className="notice-banner danger">{dbg.error}</div>
                        ) : dbg.kind === "doctor" && dbg.doctor ? (
                          <div className="card-sub">
                            系统：{dbg.doctor.os}/{dbg.doctor.arch} · Git：
                            {dbg.doctor.git_version || "未检测到"} · 状态目录可写：
                            {dbg.doctor.state_writable ? "是" : "否"}
                          </div>
                        ) : dbg.kind === "logs" ? (
                          <pre
                            style={{
                              maxHeight: "220px",
                              overflow: "auto",
                              whiteSpace: "pre-wrap",
                            }}
                          >
                            {dbg.logs && dbg.logs.length > 0
                              ? dbg.logs.join("\n")
                              : "（暂无最近日志）"}
                          </pre>
                        ) : dbg.kind === "bundle" ? (
                          <div className="notice-banner good">
                            已生成脱敏诊断包，交换地址：<code>{dbg.bundleURI}</code>
                          </div>
                        ) : null}
                      </div>
                    ) : null}
                  </div>
                </details>
              </article>
            );
          })
        )}
      </section>
    </div>
  );
}

function resolveInstalledBackendsSummary(node: TeamNodeSummary) {
  const results: Array<{
    backend: string;
    version?: string;
    profiles: Array<{ id: string; name: string }>;
  }> = [];

  if (Array.isArray(node.backendsDetail) && node.backendsDetail.length > 0) {
    for (const cap of node.backendsDetail) {
      if (!cap.installed) {
        continue;
      }
      results.push({
        backend: cap.backend,
        version: cap.version,
        profiles: getRemoteNodeLocalProfiles(node, cap.backend).map((p) => ({
          id: p.id,
          name: p.name,
        })),
      });
    }
    return results;
  }

  for (const backend of node.backends ?? []) {
    results.push({
      backend,
      profiles: getRemoteNodeLocalProfiles(node, backend).map((p) => ({
        id: p.id,
        name: p.name,
      })),
    });
  }
  return results;
}

function parseListenAddress(raw: string): { bindHost: string; port: number } | null {
  const trimmed = raw.trim();
  if (!trimmed) {
    return null;
  }
  let host = "";
  let portStr = "";
  if (trimmed.startsWith("[")) {
    const closeIdx = trimmed.indexOf("]");
    if (closeIdx <= 0 || trimmed[closeIdx + 1] !== ":") {
      return null;
    }
    host = trimmed.slice(1, closeIdx).trim();
    portStr = trimmed.slice(closeIdx + 2).trim();
  } else {
    const lastColon = trimmed.lastIndexOf(":");
    if (lastColon < 0) {
      return null;
    }
    host = trimmed.slice(0, lastColon).trim();
    portStr = trimmed.slice(lastColon + 1).trim();
  }
  if (!host || !/^\d+$/.test(portStr)) {
    return null;
  }
  const port = Number.parseInt(portStr, 10);
  if (!Number.isInteger(port) || port < 1 || port > 65535) {
    return null;
  }
  return { bindHost: host, port };
}
