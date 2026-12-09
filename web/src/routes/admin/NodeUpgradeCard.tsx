import { useState } from "react";
import { APIRequestError, formatError, selfUpgradeNode } from "../../lib/api";
import type { TeamNodeSummary } from "../../lib/types";
import { compatibilityBadgeInfo, nodeDisplayTitle } from "./NodeExecutionShared";

type NodeUpgradeCardProps = {
  node: TeamNodeSummary;
  hubVersion?: string;
  onUpgraded?: () => void | Promise<void>;
  onClose?: () => void;
};

type BusyState = {
  message: string;
  details: string;
};

type UpgradeFeedback = {
  tone: "good" | "warn" | "danger";
  message: string;
  targetVersion?: string;
};

export function NodeUpgradeCard({
  node,
  hubVersion,
  onUpgraded,
  onClose,
}: NodeUpgradeCardProps) {
  const [upgrading, setUpgrading] = useState(false);
  const [busyState, setBusyState] = useState<BusyState | null>(null);
  const [feedback, setFeedback] = useState<UpgradeFeedback | null>(null);

  const compat = compatibilityBadgeInfo(node.compatibility);
  const activeRuns = node.usage?.activeRuns ?? 0;
  const activeSessions = node.usage?.activeSessions ?? 0;

  async function triggerUpgrade(force: boolean) {
    setUpgrading(true);
    setFeedback(null);
    if (force) {
      setBusyState(null);
    }
    try {
      const res = await selfUpgradeNode(node.id, force);
      if (res.accepted) {
        setBusyState(null);
        setFeedback({
          tone: "good",
          targetVersion: res.targetVersion,
          message:
            res.message?.trim() ||
            (res.targetVersion
              ? `已下发 OTA 升级至 ${res.targetVersion}，节点正在重启并重新连接。`
              : "已下发 OTA 升级指令，节点正在重启并重新连接。"),
        });
        await onUpgraded?.();
      } else {
        setFeedback({
          tone: "warn",
          message: res.message?.trim() || "节点未接受 OTA 升级请求。",
        });
      }
    } catch (error) {
      if (
        !force &&
        error instanceof APIRequestError &&
        (error.status === 409 ||
          error.code === "node_busy" ||
          error.code === "active_runs" ||
          error.code === "active_sessions")
      ) {
        setBusyState({
          message:
            error.message?.trim() ||
            "该节点当前仍有正在运行的任务或对话会话，安全升级已暂停。",
          details: formatBusyDetails(error.details),
        });
      } else {
        setFeedback({
          tone: "danger",
          message: formatError(error),
        });
      }
    } finally {
      setUpgrading(false);
    }
  }

  return (
    <div className="advanced-disclosure-body stack-top" aria-label="节点 OTA 升级">
      <div className="card-head">
        <div>
          <strong>OTA 远端升级 · {nodeDisplayTitle(node)}</strong>
          <p className="card-sub">
            当前版本：{node.agentVersion || "未知"}
            {hubVersion ? ` · 中心版本：${hubVersion}` : ""}
            {compat ? ` · ${compat.label}` : ""}
          </p>
        </div>
        {onClose ? (
          <button className="ghost-button" type="button" onClick={onClose}>
            收起
          </button>
        ) : null}
      </div>

      {!node.online ? (
        <div className="notice-banner warn stack-top">
          节点当前离线，无法下发 OTA 升级。请先恢复节点在线连接后再尝试。
        </div>
      ) : null}

      {node.online && (activeRuns > 0 || activeSessions > 0) && !busyState ? (
        <div className="notice-banner warn stack-top">
          当前负载：运行中团队任务 {activeRuns} 个、单聊会话 {activeSessions} 个。升级时节点会短暂重启。
        </div>
      ) : null}

      {feedback ? (
        <div className={`notice-banner ${feedback.tone} stack-top`} role="status">
          {feedback.message}
        </div>
      ) : null}

      {busyState ? (
        <div className="notice-banner warn stack-top" role="alert">
          <strong>节点忙碌，需要确认是否强制升级</strong>
          <p className="sub">{busyState.message}</p>
          {busyState.details ? <p className="sub">{busyState.details}</p> : null}
          <div className="button-row">
            <button
              className="danger-button"
              disabled={upgrading || !node.online}
              type="button"
              onClick={() => void triggerUpgrade(true)}
            >
              {upgrading ? "正在下发强制升级…" : "强制升级（中断当前任务并重启）"}
            </button>
            <button
              className="secondary-button"
              disabled={upgrading}
              type="button"
              onClick={() => setBusyState(null)}
            >
              取消
            </button>
          </div>
        </div>
      ) : (
        <div className="button-row">
          <button
            className="primary-button"
            disabled={upgrading || !node.online}
            type="button"
            onClick={() => void triggerUpgrade(false)}
          >
            {upgrading ? "正在下发升级…" : "开始 OTA 升级"}
          </button>
        </div>
      )}
    </div>
  );
}

function formatBusyDetails(details: unknown): string {
  if (details === null || details === undefined) {
    return "";
  }
  if (typeof details === "string") {
    return details.trim();
  }
  if (typeof details === "object") {
    const rec = details as Record<string, unknown>;
    const parts: string[] = [];
    if (typeof rec.activeRuns === "number" && rec.activeRuns > 0) {
      parts.push(`活动团队任务 ${rec.activeRuns} 个`);
    }
    if (typeof rec.activeSessions === "number" && rec.activeSessions > 0) {
      parts.push(`活动单聊会话 ${rec.activeSessions} 个`);
    }
    if (typeof rec.reason === "string" && rec.reason.trim()) {
      parts.push(rec.reason.trim());
    }
    if (parts.length > 0) {
      return parts.join(" · ");
    }
  }
  try {
    return JSON.stringify(details);
  } catch {
    return String(details);
  }
}
