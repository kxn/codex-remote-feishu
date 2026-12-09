import { useState } from "react";
import {
  APIRequestError,
  createNodeOnboarding,
  formatError,
  selfUpgradeNode,
} from "../../lib/api";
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

type ManualCommandState = {
  command: string;
  os?: string;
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
  const [generatingManual, setGeneratingManual] = useState(false);
  const [busyState, setBusyState] = useState<BusyState | null>(null);
  const [manualState, setManualState] = useState<ManualCommandState | null>(null);
  const [feedback, setFeedback] = useState<UpgradeFeedback | null>(null);

  const compat = compatibilityBadgeInfo(node.compatibility);
  const activeRuns = node.usage?.activeRuns ?? 0;
  const activeSessions = node.usage?.activeSessions ?? 0;
  const isLegacyProtocol =
    typeof node.protocolVersion === "number" && node.protocolVersion > 0 && node.protocolVersion < 2;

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
        setManualState(null);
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
      } else if (res.requiresManual && res.manualCommand?.trim()) {
        setBusyState(null);
        setManualState({
          command: res.manualCommand.trim(),
          os: res.manualCommandOS?.trim() || node.os,
        });
        setFeedback({
          tone: "warn",
          targetVersion: res.targetVersion,
          message:
            res.message?.trim() ||
            "该节点当前运行旧版协议，请先在目标机器执行一次下方一键升级命令；升级后即可使用一键 OTA 升级。",
        });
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
        if (error instanceof APIRequestError) {
          const manualFromErr = extractManualCommand(error.details, node.os);
          if (manualFromErr) {
            setManualState(manualFromErr);
          }
        }
        setFeedback({
          tone: "danger",
          message: formatError(error),
        });
      }
    } finally {
      setUpgrading(false);
    }
  }

  async function handleGenerateManualCommand() {
    setGeneratingManual(true);
    setFeedback(null);
    try {
      const res = await createNodeOnboarding({
        targetOS: (node.os as "linux" | "darwin" | "windows" | undefined) || undefined,
        hintNodeId: node.id,
        displayName: node.displayName?.trim() || undefined,
      });
      const sess = res.session;
      const isWin = (sess.targetOS || node.os || "").toLowerCase() === "windows";
      const cmd =
        sess.oneLineCommand?.trim() ||
        (isWin ? sess.windowsCommand?.trim() : sess.linuxCommand?.trim()) ||
        "";
      if (!cmd) {
        setFeedback({
          tone: "warn",
          message: "未能生成一次性升级命令，请检查节点 OS 配置或 Hub 地址。",
        });
        return;
      }
      setManualState({
        command: cmd,
        os: sess.targetOS || node.os,
      });
      setFeedback({
        tone: "warn",
        message: "已生成一次性安装/升级命令，请复制并在目标机器终端中运行。",
      });
    } catch (error) {
      setFeedback({
        tone: "danger",
        message: formatError(error),
      });
    } finally {
      setGeneratingManual(false);
    }
  }

  async function handleCopyManualCommand() {
    if (!manualState?.command) {
      return;
    }
    if (!navigator.clipboard?.writeText) {
      setFeedback({
        tone: "warn",
        message: "当前环境不支持一键复制，请手动全选命令复制。",
      });
      return;
    }
    try {
      await navigator.clipboard.writeText(manualState.command);
      setFeedback({
        tone: "good",
        message: "升级命令已复制到剪贴板。",
      });
    } catch {
      setFeedback({
        tone: "warn",
        message: "复制失败，请手动全选命令复制。",
      });
    }
  }

  return (
    <div className="advanced-disclosure-body stack-top" aria-label="节点 OTA 升级">
      <div className="card-head">
        <div>
          <strong>OTA 远端升级 · {nodeDisplayTitle(node)}</strong>
          <p className="card-sub">
            当前版本：{node.agentVersion || "未知"}
            {typeof node.protocolVersion === "number" && node.protocolVersion > 0
              ? ` · 协议 v${node.protocolVersion}`
              : ""}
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
          节点当前离线，无法直接下发在线 OTA 升级；可先恢复节点在线连接，或生成下方一次性手动升级命令在目标机器执行。
        </div>
      ) : null}

      {node.online && isLegacyProtocol ? (
        <div className="notice-banner warn stack-top">
          检测到该节点正在运行协议 v{node.protocolVersion} 旧版程序（可能尚未支持远端 OTA），如点击 OTA 升级提示需手动升级，请在目标机器执行一次生成的升级命令，升级后即可全程一键 OTA。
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
            disabled={upgrading || generatingManual || !node.online}
            type="button"
            onClick={() => void triggerUpgrade(false)}
          >
            {upgrading ? "正在下发升级…" : "开始 OTA 升级"}
          </button>
          <button
            className="secondary-button"
            disabled={upgrading || generatingManual}
            type="button"
            onClick={() => void handleGenerateManualCommand()}
          >
            {generatingManual ? "生成中…" : "生成手动升级命令"}
          </button>
        </div>
      )}

      {manualState ? (
        <div className="hero-card stack-top">
          <div className="card-head">
            <strong>
              一次性手动升级命令（{manualState.os === "windows" ? "Windows PowerShell" : "Linux / macOS Shell"}）
            </strong>
            <button
              className="secondary-button"
              type="button"
              onClick={() => void handleCopyManualCommand()}
            >
              复制升级命令
            </button>
          </div>
          <pre className="onboarding-cmd mono">{manualState.command}</pre>
        </div>
      ) : null}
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

function extractManualCommand(
  details: unknown,
  fallbackOS?: string,
): ManualCommandState | null {
  if (!details || typeof details !== "object") {
    return null;
  }
  const rec = details as Record<string, unknown>;
  if (typeof rec.manualCommand !== "string" || !rec.manualCommand.trim()) {
    return null;
  }
  const os =
    typeof rec.manualCommandOS === "string" && rec.manualCommandOS.trim()
      ? rec.manualCommandOS.trim()
      : fallbackOS;
  return {
    command: rec.manualCommand.trim(),
    os,
  };
}
