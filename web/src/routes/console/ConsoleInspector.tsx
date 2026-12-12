import { useState } from "react";
import type {
  ConsoleArtifactContentResponse,
  ConsoleArtifactView,
  ConsoleDecisionView,
  ConsoleMemberView,
  ConsoleProjectSnapshot,
  ConsoleRunLogsResponse,
  ConsoleRunSummary,
  ConsoleTaskView,
} from "./consoleTypes";

export type ConsoleInspectorTarget =
  | { kind: "task"; id: string; tab: "thread" | "trace" | "deliverables"; runId?: string }
  | { kind: "agent"; id: string; tab: "live" | "history"; runId?: string }
  | { kind: "artifact"; id: string };

interface ConsoleInspectorProps {
  snapshot: ConsoleProjectSnapshot;
  target: ConsoleInspectorTarget | null;
  runLogs: ConsoleRunLogsResponse | null;
  runLogsLoading: boolean;
  runLogsError: string;
  artifactContent: ConsoleArtifactContentResponse | null;
  artifactLoading: boolean;
  artifactError: string;
  autoFollow: boolean;
  formatShortTime: (iso?: string) => string;
  onChangeTarget: (next: ConsoleInspectorTarget) => void;
  onClose: () => void;
  onToggleAutoFollow: () => void;
  onRetryRunLogs: () => void;
  onRetryArtifact: () => void;
  onCopyText: (text: string, notice: string) => void;
}

function tagTone(status: string): string {
  if (status === "running" || status === "working") return "running";
  if (status === "compacting") return "compacting";
  if (status === "attention" || status === "pending" || status === "silent") return "attention";
  if (status === "blocked") return "blocked";
  return "idle";
}

export function ConsoleInspector(props: ConsoleInspectorProps) {
  const {
    snapshot,
    target,
    runLogs,
    runLogsLoading,
    runLogsError,
    artifactContent,
    artifactLoading,
    artifactError,
    autoFollow,
    formatShortTime,
    onChangeTarget,
    onClose,
    onToggleAutoFollow,
    onRetryRunLogs,
    onRetryArtifact,
    onCopyText,
  } = props;

  const [logLevel, setLogLevel] = useState<"all" | "step" | "warn">("all");
  const [logQuery, setLogQuery] = useState("");
  const [expandedSteps, setExpandedSteps] = useState<Record<string, boolean>>({});

  if (!target) {
    return null;
  }

  const findTask = (id?: string): ConsoleTaskView | undefined =>
    snapshot.tasks.find((t) => t.id === id);
  const findMember = (id?: string): ConsoleMemberView | undefined =>
    snapshot.members.find((m) => m.id === id);
  const findArtifact = (id?: string): ConsoleArtifactView | undefined =>
    snapshot.artifacts.find((a) => a.id === id);
  const findDecision = (id?: string): ConsoleDecisionView | undefined =>
    snapshot.decisions.find((d) => d.id === id);

  const findRunEntry = (
    runId?: string,
  ): { run: ConsoleRunSummary; memberName: string } | undefined => {
    for (const m of snapshot.members) {
      const hit = m.runs.find((r) => r.id === runId);
      if (hit) return { run: hit, memberName: m.name };
    }
    return undefined;
  };

  const renderLogSection = (hasRun: boolean) => {
    if (!hasRun) {
      return <div className="cs-readonly-note">暂无可展示的执行轨迹记录。</div>;
    }
    if (runLogsError) {
      return (
        <div className="cs-slot-c">
          <strong>实时执行轨迹读取失败</strong>
          <span>{runLogsError}</span>
          <div>
            <button className="cs-btn-flat" type="button" onClick={onRetryRunLogs}>
              重试读取
            </button>
          </div>
        </div>
      );
    }
    const q = logQuery.trim().toLowerCase();
    const steps = (runLogs?.steps ?? []).filter((s) => {
      if (logLevel === "step" && s.level !== "step") return false;
      if (logLevel === "warn" && s.level !== "warn" && s.level !== "error") return false;
      if (q && !`${s.msg} ${s.detail ?? ""}`.toLowerCase().includes(q)) return false;
      return true;
    });

    return (
      <div className="cs-log-box">
        <div className="cs-log-bar">
          <div className="cs-log-bar-row">
            <div className="cs-log-chips">
              {(
                [
                  ["all", "全部"],
                  ["step", "关键步骤"],
                  ["warn", "提示异常"],
                ] as const
              ).map(([id, label]) => (
                <button
                  key={id}
                  className={`cs-log-chip ${logLevel === id ? "active" : ""}`}
                  type="button"
                  onClick={() => setLogLevel(id)}
                >
                  {label}
                </button>
              ))}
            </div>
            <div className="cs-log-chips">
              <button
                className={`cs-log-chip ${autoFollow ? "active" : ""}`}
                type="button"
                onClick={onToggleAutoFollow}
              >
                {autoFollow ? "自动跟随" : "已暂停跟随"}
              </button>
              <button
                className="cs-log-chip"
                type="button"
                onClick={() =>
                  onCopyText(
                    steps.map((s) => `${s.ts} ${s.msg}`).join("\n"),
                    "已复制当前执行日志",
                  )
                }
              >
                复制
              </button>
            </div>
          </div>
          <input
            className="cs-log-search"
            type="search"
            value={logQuery}
            onChange={(e) => setLogQuery(e.target.value)}
            placeholder="过滤执行步骤..."
          />
        </div>
        <div className="cs-log-stream" data-testid="console-log-stream">
          {runLogsLoading && steps.length === 0 ? (
            <div style={{ padding: 12, textAlign: "center", color: "var(--log-muted)" }}>
              正在读取执行轨迹...
            </div>
          ) : steps.length === 0 ? (
            <div style={{ padding: 12, textAlign: "center", color: "var(--log-muted)" }}>
              暂无匹配的执行步骤
            </div>
          ) : (
            steps.map((s) => {
              const expanded = Boolean(expandedSteps[s.id]);
              const kindLabel = s.level === "step" ? "步骤" : s.level === "warn" ? "提醒" : "实况";
              return (
                <div key={s.id} className={`cs-log-step ${s.level === "warn" || s.level === "error" ? "warn" : ""}`}>
                  <div className="cs-log-step-top">
                    <span className="cs-log-ts cs-tabular">{s.ts}</span>
                    <span className="cs-log-kind">{kindLabel}</span>
                    <span className="cs-log-msg">{s.msg}</span>
                  </div>
                  {s.detail ? (
                    <button
                      type="button"
                      style={{ fontSize: 11, color: "var(--accent-text)", marginTop: 2 }}
                      onClick={() =>
                        setExpandedSteps((prev) => ({ ...prev, [s.id]: !prev[s.id] }))
                      }
                    >
                      {expanded ? "收起" : "详情"}
                    </button>
                  ) : null}
                  {s.detail && expanded ? <div className="cs-log-detail">{s.detail}</div> : null}
                </div>
              );
            })
          )}
        </div>
      </div>
    );
  };

  let headerTitle = "详情";
  let tabsNode: React.ReactNode = null;
  let bodyNode: React.ReactNode = null;

  if (target.kind === "task") {
    const task = findTask(target.id);
    if (!task) return null;
    headerTitle = `#${task.displayId} · ${task.title}`;
    tabsNode = (
      <>
        <button
          className={`cs-subtab ${target.tab === "thread" ? "active" : ""}`}
          type="button"
          onClick={() => onChangeTarget({ ...target, tab: "thread" })}
        >
          讨论 ({task.thread.length})
        </button>
        <button
          className={`cs-subtab ${target.tab === "trace" ? "active" : ""}`}
          type="button"
          onClick={() => onChangeTarget({ ...target, tab: "trace" })}
        >
          执行轨迹 ({task.runIds.length})
        </button>
        <button
          className={`cs-subtab ${target.tab === "deliverables" ? "active" : ""}`}
          type="button"
          onClick={() => onChangeTarget({ ...target, tab: "deliverables" })}
        >
          交付 ({task.artifactIds.length + task.decisionIds.length})
        </button>
      </>
    );

    if (target.tab === "thread") {
      bodyNode = (
        <>
          <div className="cs-ins-meta">
            <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
              <span className={`cs-tag ${tagTone(task.status)}`}>{task.statusLabel}</span>
              <span className="cs-tabular" style={{ fontSize: 12, color: "var(--text-muted)" }}>
                更新于 {formatShortTime(task.updatedAt)}
              </span>
            </div>
            <div style={{ fontSize: 15, fontWeight: 700, lineHeight: 1.4 }}>{task.title}</div>
            <div className="cs-ins-kv">
              <div>
                <div style={{ color: "var(--text-muted)" }}>负责人</div>
                <div style={{ fontWeight: 600 }}>
                  {task.ownerName}
                  {task.ownerRole ? ` · ${task.ownerRole}` : ""}
                </div>
              </div>
              <div>
                <div style={{ color: "var(--text-muted)" }}>优先级</div>
                <div style={{ fontWeight: 600 }}>{task.priority}</div>
              </div>
            </div>
            <div style={{ fontSize: 12.5, color: "var(--text-secondary)" }}>{task.summary}</div>
          </div>
          <div>
            {task.thread.length === 0 ? (
              <div className="cs-readonly-note">暂无讨论消息。</div>
            ) : (
              task.thread.map((msg) => (
                <div key={msg.id} className="cs-thread-row">
                  <div className="cs-msg-meta">
                    <span className="cs-msg-author">{msg.author}</span>
                    {msg.role ? <span className="cs-msg-role">{msg.role}</span> : null}
                    <span className="cs-msg-time cs-tabular">{formatShortTime(msg.ts)}</span>
                  </div>
                  <div className="cs-msg-text">{msg.text}</div>
                </div>
              ))
            )}
          </div>
          <div className="cs-readonly-note">只读展示 · 如需补充指令请在飞书群回复任务编号。</div>
        </>
      );
    } else if (target.tab === "trace") {
      const entries = task.runIds.map((rid) => findRunEntry(rid)).filter(Boolean) as Array<{
        run: ConsoleRunSummary;
        memberName: string;
      }>;
      const activeRunId =
        target.runId && entries.some((e) => e.run.id === target.runId)
          ? target.runId
          : entries[0]?.run.id;
      bodyNode = (
        <>
          {entries.length > 0 ? (
            <div className="cs-run-list">
              {entries.map((entry) => (
                <button
                  key={entry.run.id}
                  className={`cs-run-btn ${entry.run.id === activeRunId ? "active" : ""}`}
                  type="button"
                  onClick={() => onChangeTarget({ ...target, runId: entry.run.id })}
                >
                  <div style={{ minWidth: 0 }}>
                    <div
                      style={{
                        fontSize: 12.5,
                        fontWeight: 600,
                        whiteSpace: "nowrap",
                        overflow: "hidden",
                        textOverflow: "ellipsis",
                      }}
                    >
                      {entry.run.title}
                    </div>
                    <div style={{ fontSize: 11.5, color: "var(--text-muted)" }}>
                      {entry.memberName} · {formatShortTime(entry.run.startedAt)}
                    </div>
                  </div>
                  <span className={`cs-tag ${tagTone(entry.run.status)}`}>{entry.run.statusLabel}</span>
                </button>
              ))}
            </div>
          ) : null}
          {renderLogSection(Boolean(activeRunId))}
        </>
      );
    } else {
      const arts = task.artifactIds.map((aid) => findArtifact(aid)).filter(Boolean) as ConsoleArtifactView[];
      const decs = task.decisionIds.map((did) => findDecision(did)).filter(Boolean) as ConsoleDecisionView[];
      bodyNode =
        arts.length === 0 && decs.length === 0 ? (
          <div className="cs-readonly-note">当前任务暂未关联交付产物或决策项。</div>
        ) : (
          <>
            {arts.map((art) => (
              <div
                key={art.id}
                style={{
                  paddingBottom: 12,
                  borderBottom: "1px solid var(--border)",
                  display: "flex",
                  flexDirection: "column",
                  gap: 6,
                }}
              >
                <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center" }}>
                  <span className="cs-tag idle">{art.category}</span>
                  <span className="cs-tabular" style={{ fontSize: 11.5, color: "var(--text-muted)" }}>
                    {formatShortTime(art.updatedAt)}
                  </span>
                </div>
                <div style={{ fontSize: 13.5, fontWeight: 600 }}>{art.title}</div>
                <div style={{ fontSize: 12.5, color: "var(--text-secondary)" }}>{art.excerpt}</div>
                <div>
                  <button
                    className="cs-btn-flat"
                    type="button"
                    onClick={() => onChangeTarget({ kind: "artifact", id: art.id })}
                  >
                    阅读正文
                  </button>
                </div>
              </div>
            ))}
            {decs.map((dec) => (
              <div
                key={dec.id}
                style={{
                  paddingBottom: 12,
                  borderBottom: "1px solid var(--border)",
                  display: "flex",
                  flexDirection: "column",
                  gap: 4,
                }}
              >
                <span className={`cs-tag ${dec.status === "pending" ? "attention" : "done"}`} style={{ alignSelf: "flex-start" }}>
                  {dec.statusLabel}
                </span>
                <div style={{ fontSize: 13.5, fontWeight: 600 }}>{dec.title}</div>
                <div style={{ fontSize: 12.5, color: "var(--text-secondary)" }}>
                  {dec.status === "pending" ? "待飞书群回复确认" : `已采用：${dec.chosenOption}`}
                </div>
              </div>
            ))}
          </>
        );
    }
  } else if (target.kind === "agent") {
    const member = findMember(target.id);
    if (!member) return null;
    headerTitle = member.role ? `${member.name} · ${member.role}` : member.name;
    tabsNode = (
      <>
        <button
          className={`cs-subtab ${target.tab === "live" ? "active" : ""}`}
          type="button"
          onClick={() => onChangeTarget({ ...target, tab: "live" })}
        >
          实时轨迹
        </button>
        <button
          className={`cs-subtab ${target.tab === "history" ? "active" : ""}`}
          type="button"
          onClick={() => onChangeTarget({ ...target, tab: "history" })}
        >
          历史记录 ({member.runs.length})
        </button>
      </>
    );

    const activeRunId =
      target.runId && member.runs.some((r) => r.id === target.runId)
        ? target.runId
        : member.activeRunId || member.runs[0]?.id;
    const linkedTask = findTask(member.currentTaskId);

    if (target.tab === "live") {
      bodyNode = (
        <>
          <div className="cs-ins-meta">
            <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 8 }}>
              <span className={`cs-tag ${tagTone(member.status)}`}>
                {member.silentLabel || member.statusLabel}
              </span>
              {linkedTask ? (
                <button
                  className="cs-chip"
                  type="button"
                  onClick={() => onChangeTarget({ kind: "task", id: linkedTask.id, tab: "thread" })}
                >
                  关联任务 #{linkedTask.displayId}
                </button>
              ) : null}
            </div>
            <div style={{ fontSize: 13 }}>{member.lastAction}</div>
          </div>
          {renderLogSection(Boolean(activeRunId))}
        </>
      );
    } else {
      bodyNode =
        member.runs.length === 0 ? (
          <div className="cs-readonly-note">暂无执行记录。</div>
        ) : (
          <>
            <div className="cs-run-list">
              {member.runs.map((r) => (
                <button
                  key={r.id}
                  className={`cs-run-btn ${r.id === activeRunId ? "active" : ""}`}
                  type="button"
                  onClick={() => onChangeTarget({ ...target, tab: "live", runId: r.id })}
                >
                  <div style={{ minWidth: 0 }}>
                    <div style={{ fontSize: 12.5, fontWeight: 600 }}>{r.title}</div>
                    <div style={{ fontSize: 11.5, color: "var(--text-muted)" }}>
                      {formatShortTime(r.startedAt)}
                    </div>
                  </div>
                  <span className={`cs-tag ${tagTone(r.status)}`}>{r.statusLabel}</span>
                </button>
              ))}
            </div>
            {renderLogSection(Boolean(activeRunId))}
          </>
        );
    }
  } else {
    const art = findArtifact(target.id);
    if (!art) return null;
    headerTitle = art.title;
    tabsNode = (
      <button className="cs-subtab active" type="button">
        文档正文
      </button>
    );
    const bodyText = artifactContent?.content || art.excerpt;
    bodyNode = (
      <>
        <div className="cs-ins-meta">
          <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 8 }}>
            <span className="cs-tag idle">
              {art.category} · {art.author}
            </span>
            <span className="cs-tabular" style={{ fontSize: 12, color: "var(--text-muted)" }}>
              {formatShortTime(art.updatedAt)}
            </span>
          </div>
          <div style={{ display: "flex", gap: 8, flexWrap: "wrap" }}>
            {art.taskId ? (
              <button
                className="cs-btn-flat"
                type="button"
                onClick={() => onChangeTarget({ kind: "task", id: art.taskId!, tab: "thread" })}
              >
                查看任务 {art.taskDisplay || `#${art.taskId}`}
              </button>
            ) : null}
            <button
              className="cs-btn-primary"
              type="button"
              onClick={() => onCopyText(bodyText, "已复制文档正文")}
            >
              复制正文
            </button>
          </div>
        </div>
        {artifactError ? (
          <div className="cs-slot-c">
            <strong>正文读取失败</strong>
            <span>{artifactError}</span>
            <div>
              <button className="cs-btn-flat" type="button" onClick={onRetryArtifact}>
                重试读取
              </button>
            </div>
          </div>
        ) : artifactLoading ? (
          <div className="cs-readonly-note">正在读取文档正文...</div>
        ) : (
          <pre className="cs-doc-pre">{bodyText}</pre>
        )}
      </>
    );
  }

  return (
    <aside className="cs-inspector" aria-label="详情检查器">
      <div className="cs-col-header cs-ins-head">
        <div className="cs-ins-title-wrap">
          <button className="cs-ins-back" type="button" onClick={onClose}>
            <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2">
              <path d="m15 18-6-6 6-6" />
            </svg>
            <span>返回</span>
          </button>
          <span className="cs-ins-title">{headerTitle}</span>
        </div>
        <button className="cs-icon-btn cs-ins-close" type="button" aria-label="关闭详情栏" onClick={onClose}>
          <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2">
            <path d="M18 6 6 18M6 6l12 12" />
          </svg>
        </button>
      </div>
      <div className="cs-ins-tabs">{tabsNode}</div>
      <div className="cs-ins-body">{bodyNode}</div>
    </aside>
  );
}
