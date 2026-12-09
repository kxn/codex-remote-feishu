import { useEffect, useMemo, useRef, useState, type FormEvent } from "react";
import {
  createNodeOnboarding,
  formatError,
  getNodeOnboarding,
} from "../../lib/api";
import type { NodeOnboardingSession } from "../../lib/types";
import type { DetailNotice } from "./ConfigEditorShared";

type NodeOnboardingPanelProps = {
  nodeHubEnabled: boolean;
  onNodeReady?: (session: NodeOnboardingSession) => void | Promise<void>;
  onClose?: () => void;
};

export function NodeOnboardingPanel({
  nodeHubEnabled,
  onNodeReady,
  onClose,
}: NodeOnboardingPanelProps) {
  const [hintNodeId, setHintNodeId] = useState("");
  const [displayName, setDisplayName] = useState("");
  const [creating, setCreating] = useState(false);
  const [session, setSession] = useState<NodeOnboardingSession | null>(null);
  const [notice, setNotice] = useState<DetailNotice | null>(null);
  const [nowMs, setNowMs] = useState(() => Date.now());
  const readyNotifiedSessionRef = useRef<string>("");

  const onNodeReadyRef = useRef(onNodeReady);
  onNodeReadyRef.current = onNodeReady;

  const isTerminal =
    !session || session.status === "online_ready" || session.status === "expired";

  useEffect(() => {
    if (!session || isTerminal) {
      return;
    }
    const pollTimer = window.setInterval(() => {
      void getNodeOnboarding(session.id)
        .then((res) => {
          const next = res.session;
          setSession(next);
          if (
            next.status === "online_ready" &&
            readyNotifiedSessionRef.current !== next.id
          ) {
            readyNotifiedSessionRef.current = next.id;
            void onNodeReadyRef.current?.(next);
          }
        })
        .catch(() => {
          // Keep current state on transient polling failure.
        });
    }, 2000);

    const tickTimer = window.setInterval(() => {
      setNowMs(Date.now());
    }, 1000);

    return () => {
      window.clearInterval(pollTimer);
      window.clearInterval(tickTimer);
    };
  }, [session?.id, isTerminal]);

  const commands = useMemo(() => {
    if (!session) {
      return { linux: "", windows: "", manual: "" };
    }
    return deriveOnboardingCommands(session);
  }, [session]);

  const expiryLabel = useMemo(() => {
    if (!session?.expiresAt) {
      return "";
    }
    const targetMs = Date.parse(session.expiresAt);
    if (!Number.isFinite(targetMs)) {
      return "";
    }
    const diffSec = Math.max(0, Math.floor((targetMs - nowMs) / 1000));
    if (diffSec === 0 || session.status === "expired") {
      return "已过期";
    }
    const mins = Math.floor(diffSec / 60);
    const secs = diffSec % 60;
    return `有效期剩余 ${String(mins).padStart(2, "0")}:${String(secs).padStart(2, "0")}`;
  }, [session?.expiresAt, session?.status, nowMs]);

  async function handleCreateSession(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!nodeHubEnabled) {
      setNotice({
        tone: "warn",
        message: "请先启用并保存「多机节点服务」，然后再生成接入命令。",
      });
      return;
    }
    setCreating(true);
    setNotice(null);
    readyNotifiedSessionRef.current = "";
    try {
      const res = await createNodeOnboarding({
        hintNodeId: hintNodeId.trim() || undefined,
        displayName: displayName.trim() || undefined,
      });
      setSession(res.session);
      setNowMs(Date.now());
    } catch (error) {
      setNotice({ tone: "danger", message: formatError(error) });
    } finally {
      setCreating(false);
    }
  }

  async function copyCommand(label: string, text: string) {
    if (!text) {
      return;
    }
    if (!navigator.clipboard?.writeText) {
      setNotice({
        tone: "warn",
        message: "当前环境不支持一键复制，请手动全选命令复制。",
      });
      return;
    }
    try {
      await navigator.clipboard.writeText(text);
      setNotice({ tone: "good", message: `${label}已复制到剪贴板。` });
    } catch {
      setNotice({
        tone: "warn",
        message: "复制失败，请手动全选命令复制。",
      });
    }
  }

  const statusPill = session ? describeOnboardingStatus(session.status) : null;

  return (
    <div className="advanced-disclosure-body stack-top" aria-label="添加远端节点向导">
      <div className="card-head">
        <div>
          <strong>添加远端执行节点</strong>
          <p className="card-sub">
            生成一次性安装与配对命令，在目标机器运行即可自动安装节点守护进程并接入中心节点。
          </p>
        </div>
        {onClose ? (
          <button className="ghost-button" type="button" onClick={onClose}>
            收起
          </button>
        ) : null}
      </div>

      {!nodeHubEnabled ? (
        <div className="notice-banner warn stack-top">
          当前尚未启用多机节点服务。请先在上方开启「启用多机节点服务」并保存配置。
        </div>
      ) : null}

      {notice ? (
        <div className={`notice-banner ${notice.tone} stack-top`} role="status">
          {notice.message}
        </div>
      ) : null}

      <form className="form-grid stack-top" noValidate onSubmit={(e) => void handleCreateSession(e)}>
        <label className="field">
          <span>节点 ID 提示（可选）</span>
          <input
            aria-label="节点 ID 提示（可选）"
            placeholder="例如：win-dev-01 或 mac-studio"
            value={hintNodeId}
            onChange={(event) => setHintNodeId(event.target.value)}
          />
        </label>

        <label className="field">
          <span>显示名称（可选）</span>
          <input
            aria-label="显示名称（可选）"
            placeholder="例如：Windows 构建机"
            value={displayName}
            onChange={(event) => setDisplayName(event.target.value)}
          />
        </label>

        <div className="button-row form-grid-span-2">
          <button
            className="primary-button"
            disabled={!nodeHubEnabled || creating}
            type="submit"
          >
            {creating
              ? "正在生成接入命令…"
              : session
                ? "重新生成接入命令"
                : "生成一键安装命令"}
          </button>
        </div>
      </form>

      {session ? (
        <div className="detail-stack stack-top">
          <div className="inline-status-row" style={{ flexWrap: "wrap" }}>
            {statusPill ? (
              <span className={`badge ${statusPill.tone}`}>{statusPill.label}</span>
            ) : null}
            {session.pairedNodeId ? (
              <span className="robot-tag">节点：{session.pairedNodeId}</span>
            ) : null}
            {expiryLabel ? <span className="card-sub">{expiryLabel}</span> : null}
          </div>

          {session.status === "online_ready" ? (
            <div className="notice-banner good">
              远端节点「
              {session.node?.displayName?.trim() ||
                session.pairedNodeId ||
                session.node?.id ||
                "新节点"}
              」已上线就绪，现可在「机器人」单聊设置或「AI 团队」角色中选择此节点。
            </div>
          ) : null}

          {session.status === "expired" ? (
            <div className="notice-banner danger">
              当前引导会话已过期，请点击上方「重新生成接入命令」获取新的安装指令。
            </div>
          ) : null}

          <div className="hero-card">
            <div className="card-head">
              <strong>Linux / macOS 一键安装（curl | sh）</strong>
              <button
                className="secondary-button"
                type="button"
                onClick={() => void copyCommand("Linux / macOS 安装命令", commands.linux)}
              >
                复制 Linux/macOS 命令
              </button>
            </div>
            <pre className="onboarding-cmd mono">{commands.linux}</pre>
          </div>

          <div className="hero-card">
            <div className="card-head">
              <strong>Windows 一键安装（PowerShell irm | iex）</strong>
              <button
                className="secondary-button"
                type="button"
                onClick={() => void copyCommand("Windows PowerShell 命令", commands.windows)}
              >
                复制 Windows 命令
              </button>
            </div>
            <pre className="onboarding-cmd mono">{commands.windows}</pre>
          </div>

          {commands.manual ? (
            <details className="advanced-disclosure">
              <summary className="advanced-disclosure-toggle">
                <span className="advanced-disclosure-title">备用：手动配对命令（已安装二进制时使用）</span>
              </summary>
              <div className="advanced-disclosure-body">
                <div className="inline-status-row stack-top">
                  <code className="mono" style={{ flex: 1, overflowWrap: "anywhere" }}>
                    {commands.manual}
                  </code>
                  <button
                    className="secondary-button"
                    type="button"
                    onClick={() => void copyCommand("手动配对命令", commands.manual)}
                  >
                    复制手动命令
                  </button>
                </div>
              </div>
            </details>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}

function describeOnboardingStatus(status: string): {
  label: string;
  tone: "good" | "warn" | "danger";
} {
  switch (status) {
    case "online_ready":
      return { label: "已上线就绪", tone: "good" };
    case "paired":
      return { label: "已完成配对，等待节点上线", tone: "warn" };
    case "expired":
      return { label: "已过期", tone: "danger" };
    default:
      return { label: "等待运行安装脚本", tone: "warn" };
  }
}

function deriveOnboardingCommands(session: NodeOnboardingSession): {
  linux: string;
  windows: string;
  manual: string;
} {
  const manual = session.manualPairCommand?.trim() || "";
  if (session.linuxCommand?.trim() && session.windowsCommand?.trim()) {
    return {
      linux: session.linuxCommand.trim(),
      windows: session.windowsCommand.trim(),
      manual,
    };
  }
  const oneLine = session.oneLineCommand?.trim() || "";
  const base = session.hubBaseURL?.trim().replace(/\/+$/, "") || "";
  const isWindowsOneLine =
    session.targetOS === "windows" ||
    oneLine.includes("bootstrap.ps1") ||
    /\birm\b/i.test(oneLine);

  if (isWindowsOneLine) {
    const windows = session.windowsCommand?.trim() || oneLine;
    const linux =
      session.linuxCommand?.trim() ||
      (oneLine.includes("bootstrap.ps1")
        ? extractSwappedURLCommand(oneLine, "bootstrap.ps1", "bootstrap.sh", "sh")
        : base
          ? `curl -fsSL "${base}/api/node/v1/bootstrap.sh?session=${encodeURIComponent(session.id)}" | sh`
          : oneLine);
    return { linux, windows, manual };
  }

  const linux = session.linuxCommand?.trim() || oneLine;
  const windows =
    session.windowsCommand?.trim() ||
    (oneLine.includes("bootstrap.sh")
      ? extractSwappedURLCommand(oneLine, "bootstrap.sh", "bootstrap.ps1", "ps1")
      : base
        ? `irm "${base}/api/node/v1/bootstrap.ps1?session=${encodeURIComponent(session.id)}" | iex`
        : oneLine);
  return { linux, windows, manual };
}

function extractSwappedURLCommand(
  rawCommand: string,
  fromSuffix: string,
  toSuffix: string,
  targetShell: "sh" | "ps1",
): string {
  const urlMatch = rawCommand.match(/https?:\/\/[^\s"'|]+/);
  if (!urlMatch) {
    return rawCommand;
  }
  const swappedUrl = urlMatch[0].replace(fromSuffix, toSuffix);
  if (targetShell === "ps1") {
    return `irm "${swappedUrl}" | iex`;
  }
  return `curl -fsSL "${swappedUrl}" | sh`;
}
