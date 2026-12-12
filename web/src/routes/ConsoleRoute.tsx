import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  formatError,
  isAuthExpiredError,
  subscribeAuthExpired,
} from "../lib/api";
import { useSessionKeepalive } from "../lib/keepalive";
import { ConsoleInspector, type ConsoleInspectorTarget } from "./console/ConsoleInspector";
import {
  fetchConsoleArtifactContent,
  fetchConsoleProjectSnapshot,
  fetchConsoleProjects,
  fetchConsoleRunLogs,
} from "./console/consoleApi";
import type {
  ConsoleArtifactContentResponse,
  ConsoleProjectMeta,
  ConsoleProjectSnapshot,
  ConsoleRunLogsResponse,
  ConsoleTaskView,
} from "./console/consoleTypes";
import "./console/console.css";

type ConsoleViewID = "ch-main" | "ch-work" | "tasks" | "roster" | "artifacts" | "decisions";

function formatShortTime(iso?: string): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  const now = new Date();
  const sameDay =
    d.getFullYear() === now.getFullYear() &&
    d.getMonth() === now.getMonth() &&
    d.getDate() === now.getDate();
  const hh = String(d.getHours()).padStart(2, "0");
  const mm = String(d.getMinutes()).padStart(2, "0");
  if (sameDay) return `${hh}:${mm}`;
  const mon = String(d.getMonth() + 1).padStart(2, "0");
  const day = String(d.getDate()).padStart(2, "0");
  return `${mon}-${day} ${hh}:${mm}`;
}

function tagTone(status: string): string {
  if (status === "running" || status === "working") return "running";
  if (status === "compacting") return "compacting";
  if (status === "attention" || status === "pending" || status === "silent") return "attention";
  if (status === "blocked") return "blocked";
  return "idle";
}

function initialProjectFromQuery(): string {
  if (typeof window === "undefined") return "";
  return new URLSearchParams(window.location.search).get("project")?.trim() || "";
}

export function ConsoleRoute() {
  const [projects, setProjects] = useState<ConsoleProjectMeta[]>([]);
  const [projectId, setProjectId] = useState<string>(() => initialProjectFromQuery());
  const [snapshot, setSnapshot] = useState<ConsoleProjectSnapshot | null>(null);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState("");
  const [connectionLost, setConnectionLost] = useState(false);
  const [sessionExpiredMsg, setSessionExpiredMsg] = useState("");

  const [view, setView] = useState<ConsoleViewID>("ch-main");
  const [taskStatusFilter, setTaskStatusFilter] = useState<string>("all");
  const [taskSort, setTaskSort] = useState<"updated" | "title">("updated");
  const [artifactCatFilter, setArtifactCatFilter] = useState<string>("all");
  const [decisionFilter, setDecisionFilter] = useState<"all" | "pending" | "resolved">("all");
  const [searchQuery, setSearchQuery] = useState("");

  const [inspector, setInspector] = useState<ConsoleInspectorTarget | null>(null);
  const [runLogs, setRunLogs] = useState<ConsoleRunLogsResponse | null>(null);
  const [runLogsLoading, setRunLogsLoading] = useState(false);
  const [runLogsError, setRunLogsError] = useState("");
  const [artifactContent, setArtifactContent] = useState<ConsoleArtifactContentResponse | null>(null);
  const [artifactLoading, setArtifactLoading] = useState(false);
  const [artifactError, setArtifactError] = useState("");
  const [autoFollow, setAutoFollow] = useState(true);

  const [popoverOpen, setPopoverOpen] = useState(false);
  const [railOpen, setRailOpen] = useState(false);
  const [refreshing, setRefreshing] = useState(false);
  const [lastSyncText, setLastSyncText] = useState("刚刚");
  const [toast, setToast] = useState("");
  const [theme, setTheme] = useState<"light" | "dark">(() => {
    try {
      return localStorage.getItem("console_theme_pref") === "dark" ? "dark" : "light";
    } catch {
      return "light";
    }
  });

  const toastTimerRef = useRef<number | null>(null);

  const showToast = useCallback((msg: string) => {
    setToast(msg);
    if (toastTimerRef.current !== null) {
      window.clearTimeout(toastTimerRef.current);
    }
    toastTimerRef.current = window.setTimeout(() => setToast(""), 2500);
  }, []);

  useEffect(() => {
    document.title = "AI 团队控制台";
    try {
      localStorage.setItem("console_theme_pref", theme);
    } catch {
      // ignore storage failure
    }
    const metaTheme = document.querySelector('meta[name="theme-color"]');
    if (metaTheme) {
      metaTheme.setAttribute("content", theme === "dark" ? "#0E1418" : "#F3F0E8");
    }
  }, [theme]);

  useEffect(() => {
    if (typeof navigator !== "undefined" && "serviceWorker" in navigator) {
      navigator.serviceWorker.register("./sw.js").catch(() => {});
    }
    return subscribeAuthExpired((event) => {
      if (event) {
        setSessionExpiredMsg(event.message);
      }
    });
  }, []);

  const loadAll = useCallback(
    async (opts?: { preferredProjectId?: string; silent?: boolean }) => {
      if (!opts?.silent) {
        setLoading(true);
      }
      try {
        const list = await fetchConsoleProjects();
        setProjects(list);
        const requested = opts?.preferredProjectId ?? projectId;
        const chosen =
          (requested && list.find((p) => p.id === requested)?.id) || list[0]?.id || "";
        if (chosen && chosen !== projectId) {
          setProjectId(chosen);
        }
        if (!chosen) {
          setSnapshot(null);
          setLoadError("");
          setConnectionLost(false);
          setLastSyncText(formatShortTime(new Date().toISOString()) || "刚刚");
          return;
        }
        const snap = await fetchConsoleProjectSnapshot(chosen);
        setSnapshot(snap);
        setLoadError("");
        setConnectionLost(false);
        setLastSyncText(formatShortTime(snap.generatedAt) || "刚刚");
        setInspector((prev) => {
          if (prev) return prev;
          if (typeof window !== "undefined" && window.innerWidth >= 1100 && snap.tasks.length > 0) {
            return { kind: "task", id: snap.tasks[0].id, tab: "thread" };
          }
          return null;
        });
      } catch (err) {
        if (isAuthExpiredError(err)) {
          setSessionExpiredMsg(formatError(err));
          return;
        }
        if (snapshot) {
          setConnectionLost(true);
        } else {
          setLoadError(formatError(err));
        }
      } finally {
        if (!opts?.silent) {
          setLoading(false);
        }
      }
    },
    [projectId, snapshot],
  );

  useEffect(() => {
    void loadAll({ preferredProjectId: projectId });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  useSessionKeepalive({
    endpoint: "/api/console/keepalive",
    enabled: !sessionExpiredMsg,
    onTick: (at) => {
      setConnectionLost(false);
      setLastSyncText(formatShortTime(at.toISOString()) || "刚刚");
    },
    onAuthExpired: () => {
      setSessionExpiredMsg(
        "访问凭证已到期，请回到飞书项目群发送 /console 获取新的只读访问链接。",
      );
    },
    onNetworkError: () => setConnectionLost(true),
  });

  // Auto-refresh active project snapshot every 5s when visible.
  useEffect(() => {
    if (!projectId || sessionExpiredMsg) return;
    const timer = window.setInterval(() => {
      if (document.visibilityState === "hidden") return;
      void loadAll({ preferredProjectId: projectId, silent: true });
    }, 5000);
    return () => window.clearInterval(timer);
  }, [loadAll, projectId, sessionExpiredMsg]);

  const activeRunIdForInspector = useMemo(() => {
    if (!snapshot || !inspector) return "";
    if (inspector.kind === "task" && inspector.tab === "trace") {
      const t = snapshot.tasks.find((item) => item.id === inspector.id);
      if (!t || t.runIds.length === 0) return "";
      if (inspector.runId && t.runIds.includes(inspector.runId)) return inspector.runId;
      return t.runIds[0];
    }
    if (inspector.kind === "agent") {
      const m = snapshot.members.find((item) => item.id === inspector.id);
      if (!m) return "";
      if (inspector.runId && m.runs.some((r) => r.id === inspector.runId)) return inspector.runId;
      return m.activeRunId || m.runs[0]?.id || "";
    }
    return "";
  }, [inspector, snapshot]);

  const loadRunLogs = useCallback(
    async (runId: string) => {
      if (!runId) {
        setRunLogs(null);
        return;
      }
      setRunLogsLoading(true);
      setRunLogsError("");
      try {
        const res = await fetchConsoleRunLogs(runId);
        setRunLogs(res);
      } catch (err) {
        if (isAuthExpiredError(err)) {
          setSessionExpiredMsg(formatError(err));
          return;
        }
        setRunLogsError(formatError(err));
      } finally {
        setRunLogsLoading(false);
      }
    },
    [],
  );

  useEffect(() => {
    if (!activeRunIdForInspector) {
      setRunLogs(null);
      setRunLogsError("");
      return;
    }
    void loadRunLogs(activeRunIdForInspector);
    if (!autoFollow || sessionExpiredMsg) return;
    const timer = window.setInterval(() => {
      if (document.visibilityState === "hidden") return;
      void loadRunLogs(activeRunIdForInspector);
    }, 4000);
    return () => window.clearInterval(timer);
  }, [activeRunIdForInspector, autoFollow, loadRunLogs, sessionExpiredMsg]);

  const loadArtifact = useCallback(
    async (artId: string) => {
      if (!projectId || !artId) return;
      setArtifactLoading(true);
      setArtifactError("");
      try {
        const res = await fetchConsoleArtifactContent(projectId, artId);
        setArtifactContent(res);
      } catch (err) {
        if (isAuthExpiredError(err)) {
          setSessionExpiredMsg(formatError(err));
          return;
        }
        setArtifactError(formatError(err));
      } finally {
        setArtifactLoading(false);
      }
    },
    [projectId],
  );

  useEffect(() => {
    if (inspector?.kind === "artifact") {
      void loadArtifact(inspector.id);
    } else {
      setArtifactContent(null);
      setArtifactError("");
    }
  }, [inspector, loadArtifact]);

  const handleManualRefresh = async () => {
    if (sessionExpiredMsg) {
      showToast("凭证已失效，请在飞书群发 /console 重新打开");
      return;
    }
    setRefreshing(true);
    await loadAll({ preferredProjectId: projectId, silent: Boolean(snapshot) });
    setRefreshing(false);
    showToast("已刷新项目实况并续期会话");
  };

  const handleSelectProject = async (nextId: string) => {
    setPopoverOpen(false);
    setRailOpen(false);
    setProjectId(nextId);
    setInspector(null);
    setSearchQuery("");
    await loadAll({ preferredProjectId: nextId });
  };

  const handleCopyText = (text: string, notice: string) => {
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard
        .writeText(text)
        .then(() => showToast(notice))
        .catch(() => showToast("请手动选中复制"));
    } else {
      showToast("请手动选中复制");
    }
  };

  const activeProject =
    snapshot?.project ?? projects.find((p) => p.id === projectId) ?? projects[0] ?? null;

  const openTaskByNumberOrID = (ref: string) => {
    if (!snapshot) return;
    const hit =
      snapshot.tasks.find((t) => String(t.taskNumber) === ref || t.id === ref || t.displayId === ref);
    if (hit) {
      setInspector({ kind: "task", id: hit.id, tab: "thread" });
    }
  };

  const q = searchQuery.trim().toLowerCase();
  const groupCount = snapshot?.channelFeed.filter((m) => m.channel === "主群").length ?? 0;
  const workCount = snapshot?.channelFeed.filter((m) => m.channel === "工作间").length ?? 0;
  const pendingDecisionsCount =
    snapshot?.decisions.filter((d) => d.status === "pending").length ??
    activeProject?.pendingDecisionsCount ??
    0;
  const activeMembersCount =
    snapshot?.members.filter((m) => m.status !== "idle").length ??
    activeProject?.activeMembersCount ??
    0;

  const filteredFeed = useMemo(() => {
    if (!snapshot) return [];
    const targetCh = view === "ch-work" ? "工作间" : "主群";
    return snapshot.channelFeed.filter((m) => {
      if (m.channel !== targetCh) return false;
      if (q && !`${m.author} ${m.role} ${m.text}`.toLowerCase().includes(q)) return false;
      return true;
    });
  }, [q, snapshot, view]);

  const filteredTasks = useMemo(() => {
    if (!snapshot) return [];
    const list = snapshot.tasks.filter((t) => {
      if (taskStatusFilter !== "all" && t.status !== taskStatusFilter) return false;
      if (q && !`#${t.displayId} ${t.title} ${t.summary} ${t.ownerName}`.toLowerCase().includes(q)) {
        return false;
      }
      return true;
    });
    if (taskSort === "title") {
      return [...list].sort((a, b) => a.title.localeCompare(b.title, "zh-CN"));
    }
    return list;
  }, [q, snapshot, taskSort, taskStatusFilter]);

  const filteredArtifacts = useMemo(() => {
    if (!snapshot) return [];
    return snapshot.artifacts.filter((a) => {
      if (artifactCatFilter !== "all" && a.category !== artifactCatFilter) return false;
      if (q && !`${a.title} ${a.excerpt} ${a.author} ${a.category}`.toLowerCase().includes(q)) {
        return false;
      }
      return true;
    });
  }, [artifactCatFilter, q, snapshot]);

  const filteredDecisions = useMemo(() => {
    if (!snapshot) return [];
    return snapshot.decisions.filter((d) => {
      if (decisionFilter !== "all" && d.status !== decisionFilter) return false;
      if (q && !`${d.title} ${d.context ?? ""} ${d.askedBy}`.toLowerCase().includes(q)) {
        return false;
      }
      return true;
    });
  }, [decisionFilter, q, snapshot]);

  const artifactCategories = useMemo(() => {
    if (!snapshot) return ["all"];
    return ["all", ...Array.from(new Set(snapshot.artifacts.map((a) => a.category)))];
  }, [snapshot]);

  const renderSlotB = (title: string, desc: string, isError: boolean, action?: React.ReactNode) => (
    <div className={`cs-slot-b ${isError ? "error" : ""}`}>
      <div className="cs-slot-b-ico">
        <svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2">
          {isError ? (
            <>
              <circle cx="12" cy="12" r="10" />
              <path d="M12 8v4M12 16h.01" />
            </>
          ) : (
            <path d="M3 7h18M3 12h18M3 17h12" />
          )}
        </svg>
      </div>
      <div style={{ fontSize: 15, fontWeight: 600 }}>{title}</div>
      <div style={{ fontSize: 13, color: "var(--text-secondary)" }}>{desc}</div>
      {action}
    </div>
  );

  const renderWorkspaceContent = () => {
    if (loading && !snapshot) {
      return renderSlotB("正在加载项目实况", "请稍候，正在同步团队成员状态与最新消息。", false);
    }
    if (loadError && !snapshot) {
      return renderSlotB(
        "项目实况加载失败",
        loadError,
        true,
        <button className="cs-btn-primary" type="button" onClick={() => void handleManualRefresh()}>
          重新加载
        </button>,
      );
    }
    if (!snapshot) {
      return renderSlotB(
        "暂无飞书协作项目",
        "将团队机器人拉入飞书群并发起协作消息后，项目进度与产物会实时同步到这里。",
        false,
      );
    }
    if (
      snapshot.tasks.length === 0 &&
      snapshot.channelFeed.length === 0 &&
      snapshot.members.length === 0
    ) {
      return renderSlotB(
        "项目已创建，等待首条任务",
        `${snapshot.project.objective} 在飞书群中下达任务后，进展与产物会同步显示在此处。`,
        false,
      );
    }

    if (view === "ch-main" || view === "ch-work") {
      if (filteredFeed.length === 0) {
        return renderSlotB(
          "暂无消息动态",
          q ? "清空搜索关键词后可查看当前频道全部动态。" : "当前频道暂未记录新的协作消息。",
          false,
          q ? (
            <button className="cs-btn-flat" type="button" onClick={() => setSearchQuery("")}>
              清除筛选
            </button>
          ) : null,
        );
      }
      return (
        <>
          <div className="cs-intro">
            {view === "ch-main"
              ? `目标：${snapshot.project.objective}`
              : "成员工作间实况：仅展示协同推进过程，关键决策会同步至 # 主群。"}
          </div>
          {filteredFeed.map((item) => (
            <article key={item.id} className="cs-feed-row">
              <span className={`cs-avatar ${item.isHuman ? "human" : ""}`}>
                {item.author.slice(0, 1)}
              </span>
              <div className="cs-msg-wrap">
                <div className="cs-msg-meta">
                  <span className="cs-msg-author">{item.author}</span>
                  {item.role ? <span className="cs-msg-role">{item.role}</span> : null}
                  <span className="cs-msg-time cs-tabular">{formatShortTime(item.ts)}</span>
                </div>
                <div className="cs-msg-text">
                  {item.text}{" "}
                  {(item.taskRefs ?? []).map((ref) => (
                    <button
                      key={ref}
                      className="cs-chip"
                      type="button"
                      onClick={() => openTaskByNumberOrID(ref)}
                    >
                      #{ref}
                    </button>
                  ))}
                </div>
              </div>
            </article>
          ))}
        </>
      );
    }

    if (view === "tasks") {
      if (filteredTasks.length === 0) {
        return renderSlotB(
          "没有符合条件的任务",
          "请切换状态筛选或清空搜索关键词。",
          false,
          <button
            className="cs-btn-flat"
            type="button"
            onClick={() => {
              setTaskStatusFilter("all");
              setSearchQuery("");
            }}
          >
            清除筛选
          </button>,
        );
      }
      return filteredTasks.map((t: ConsoleTaskView) => {
        const selected = inspector?.kind === "task" && inspector.id === t.id;
        return (
          <button
            key={t.id}
            className={`cs-row-btn ${selected ? "selected" : ""}`}
            type="button"
            onClick={() => setInspector({ kind: "task", id: t.id, tab: "thread" })}
          >
            <div className="cs-row-top">
              <div className="cs-row-title-wrap">
                <span className={`cs-dot ${t.status}`} />
                <span className="cs-mono-id">#{t.displayId}</span>
                <span className="cs-row-title">{t.title}</span>
              </div>
              <span className={`cs-tag ${tagTone(t.status)}`}>{t.statusLabel}</span>
            </div>
            {t.summary ? <div className="cs-row-sub">{t.summary}</div> : null}
            <div className="cs-row-meta">
              <span>
                {t.ownerName}
                {t.ownerRole ? `（${t.ownerRole}）` : ""} · 讨论 {t.thread.length}
              </span>
              <span className="cs-tabular">更新于 {formatShortTime(t.updatedAt)}</span>
            </div>
          </button>
        );
      });
    }

    if (view === "roster") {
      const members = snapshot.members.filter(
        (m) => !q || `${m.name} ${m.role} ${m.lastAction}`.toLowerCase().includes(q),
      );
      if (members.length === 0) {
        return renderSlotB("未找到匹配成员", "清空搜索后可查看全部成员。", false);
      }
      return members.map((m) => {
        const selected = inspector?.kind === "agent" && inspector.id === m.id;
        return (
          <button
            key={m.id}
            className={`cs-row-btn ${selected ? "selected" : ""}`}
            type="button"
            onClick={() =>
              setInspector({
                kind: "agent",
                id: m.id,
                tab: "live",
                runId: m.activeRunId || m.runs[0]?.id,
              })
            }
          >
            <div className="cs-row-top">
              <div className="cs-row-title-wrap">
                <span className={`cs-dot ${m.status}`} />
                <span className="cs-row-title">{m.name}</span>
                {m.role ? <span style={{ fontSize: 12, color: "var(--text-muted)" }}>{m.role}</span> : null}
              </div>
              <span className={`cs-tag ${tagTone(m.status)}`}>{m.silentLabel || m.statusLabel}</span>
            </div>
            <div className="cs-row-sub">{m.lastAction}</div>
          </button>
        );
      });
    }

    if (view === "artifacts") {
      if (filteredArtifacts.length === 0) {
        return renderSlotB(
          "暂无交付产物",
          "切换分类或清空搜索关键词后重试。",
          false,
          q || artifactCatFilter !== "all" ? (
            <button
              className="cs-btn-flat"
              type="button"
              onClick={() => {
                setArtifactCatFilter("all");
                setSearchQuery("");
              }}
            >
              清除筛选
            </button>
          ) : null,
        );
      }
      return filteredArtifacts.map((a) => {
        const selected = inspector?.kind === "artifact" && inspector.id === a.id;
        return (
          <button
            key={a.id}
            className={`cs-row-btn ${selected ? "selected" : ""}`}
            type="button"
            onClick={() => setInspector({ kind: "artifact", id: a.id })}
          >
            <div className="cs-row-top">
              <div className="cs-row-title-wrap">
                <span className="cs-tag idle">{a.category}</span>
                <span className="cs-row-title">{a.title}</span>
              </div>
              <span className="cs-tabular" style={{ fontSize: 11.5, color: "var(--text-muted)" }}>
                {formatShortTime(a.updatedAt)}
              </span>
            </div>
            <div className="cs-row-sub">{a.excerpt}</div>
            <div className="cs-row-meta">
              <span>
                产出：{a.author}
                {a.taskDisplay ? ` · 关联 ${a.taskDisplay}` : ""}
              </span>
              <span>点击阅读 →</span>
            </div>
          </button>
        );
      });
    }

    if (filteredDecisions.length === 0) {
      return renderSlotB("暂无决策记录", "待人工拍板的问题会展示在这里。", false);
    }
    return filteredDecisions.map((d) => {
      const isPending = d.status === "pending";
      return (
        <article key={d.id} className={`cs-decision-row ${isPending ? "pending" : ""}`}>
          <div className="cs-row-top">
            <div>
              <div style={{ fontSize: 14, fontWeight: 600 }}>{d.title}</div>
              <div style={{ fontSize: 12, color: "var(--text-muted)", marginTop: 2 }}>
                {d.askedBy}
                {d.taskId ? (
                  <>
                    {" · 任务 "}
                    <button
                      className="cs-chip"
                      type="button"
                      onClick={() => openTaskByNumberOrID(d.taskId!)}
                    >
                      {d.taskDisplay || `#${d.taskId}`}
                    </button>
                  </>
                ) : null}
              </div>
            </div>
            <span className={`cs-tag ${isPending ? "attention" : "done"}`}>{d.statusLabel}</span>
          </div>
          {d.context ? <div style={{ fontSize: 13, color: "var(--text-secondary)" }}>{d.context}</div> : null}
          {d.options.length > 0 ? (
            <div className="cs-dec-options">
              {d.options.map((opt) => {
                const chosen = !isPending && (d.chosenOption === opt.key || d.chosenOption === opt.name);
                return (
                  <div key={`${opt.key}-${opt.name}`} className={`cs-dec-opt ${chosen ? "chosen" : ""}`}>
                    <div style={{ fontSize: 12.5, fontWeight: 600 }}>
                      {opt.key} · {opt.name} {chosen ? "✓" : ""}
                    </div>
                    {opt.desc ? (
                      <div style={{ fontSize: 12, color: "var(--text-secondary)", marginTop: 2 }}>
                        {opt.desc}
                      </div>
                    ) : null}
                  </div>
                );
              })}
            </div>
          ) : null}
          <div className="cs-dec-foot">
            <span>
              {isPending
                ? "请在飞书群中回复确认选项（当前控制台为只读展示）。"
                : `已在飞书群确认「${d.chosenOption || d.statusLabel}」${d.resolvedAt ? `（${formatShortTime(d.resolvedAt)}）` : ""}。`}
            </span>
            {d.taskId ? (
              <button
                className="cs-btn-flat"
                type="button"
                onClick={() => openTaskByNumberOrID(d.taskId!)}
              >
                查看任务
              </button>
            ) : null}
          </div>
        </article>
      );
    });
  };

  const renderSubbar = () => {
    if (!snapshot || loadError) return null;
    if (view === "ch-main") {
      const runningCount = snapshot.tasks.filter(
        (t) => t.status === "running" || t.status === "attention",
      ).length;
      const blockedCount = snapshot.tasks.filter((t) => t.status === "blocked").length;
      return (
        <div className="cs-subbar">
          <div className="cs-summary-line">
            <button className="cs-summary-link" type="button" onClick={() => setView("tasks")}>
              <span className="cs-dot running" /> 推进中 {runningCount}
            </button>
            <button
              className={`cs-summary-link ${blockedCount > 0 ? "alert" : ""}`}
              type="button"
              onClick={() => {
                setView("tasks");
                setTaskStatusFilter("blocked");
              }}
            >
              <span className="cs-dot blocked" /> 阻塞 {blockedCount}
            </button>
            <button className="cs-summary-link" type="button" onClick={() => setView("artifacts")}>
              交付产物 {snapshot.artifacts.length}
            </button>
            <button
              className={`cs-summary-link ${pendingDecisionsCount > 0 ? "alert" : ""}`}
              type="button"
              onClick={() => setView("decisions")}
            >
              待拍板 {pendingDecisionsCount}
            </button>
          </div>
          <button className="cs-summary-link" type="button" onClick={() => setView("ch-work")}>
            # 工作间 →
          </button>
        </div>
      );
    }
    if (view === "ch-work") {
      return (
        <div className="cs-subbar">
          <div className="cs-summary-line">
            <span>成员间分工协商、核对与自动化交接过程</span>
          </div>
          <button className="cs-summary-link" type="button" onClick={() => setView("ch-main")}>
            ← 返回 # 主群
          </button>
        </div>
      );
    }
    if (view === "tasks") {
      return (
        <div className="cs-subbar">
          <div className="cs-subtabs">
            {(
              [
                ["all", "全部"],
                ["running", "进行中"],
                ["attention", "待验收"],
                ["blocked", "已阻塞"],
                ["done", "已完成"],
              ] as const
            ).map(([id, label]) => (
              <button
                key={id}
                className={`cs-subtab ${taskStatusFilter === id ? "active" : ""}`}
                type="button"
                onClick={() => setTaskStatusFilter(id)}
              >
                {label}
              </button>
            ))}
          </div>
          <button
            className="cs-summary-link"
            type="button"
            onClick={() => setTaskSort((s) => (s === "updated" ? "title" : "updated"))}
          >
            排序：{taskSort === "updated" ? "最近更新" : "名称"}
          </button>
        </div>
      );
    }
    if (view === "artifacts") {
      return (
        <div className="cs-subbar">
          <div className="cs-subtabs">
            {artifactCategories.map((c) => (
              <button
                key={c}
                className={`cs-subtab ${artifactCatFilter === c ? "active" : ""}`}
                type="button"
                onClick={() => setArtifactCatFilter(c)}
              >
                {c === "all" ? "全部类型" : c}
              </button>
            ))}
          </div>
        </div>
      );
    }
    if (view === "decisions") {
      return (
        <div className="cs-subbar">
          <div className="cs-subtabs">
            {(
              [
                ["all", "全部"],
                ["pending", "待确认"],
                ["resolved", "已确认"],
              ] as const
            ).map(([id, label]) => (
              <button
                key={id}
                className={`cs-subtab ${decisionFilter === id ? "active" : ""}`}
                type="button"
                onClick={() => setDecisionFilter(id)}
              >
                {label}
              </button>
            ))}
          </div>
        </div>
      );
    }
    return null;
  };

  const titleLabel =
    view === "ch-main"
      ? "# 主群"
      : view === "ch-work"
        ? "# 工作间"
        : view === "tasks"
          ? "任务"
          : view === "roster"
            ? "团队成员"
            : view === "artifacts"
              ? "交付产物"
              : "决策记录";

  const themeIcon =
    theme === "dark" ? (
      <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2">
        <circle cx="12" cy="12" r="4" />
        <path d="M12 2v2M12 20v2M4.93 4.93l1.41 1.41M17.66 17.66l1.41 1.41M2 12h2M20 12h2M4.93 19.07l1.41-1.41M17.66 6.34l1.41-1.41" />
      </svg>
    ) : (
      <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2">
        <path d="M12 3a6 6 0 0 0 9 9 9 9 0 1 1-9-9Z" />
      </svg>
    );

  return (
    <div
      className={`console-shell ${inspector ? "" : "inspector-closed"}`}
      data-theme={theme}
    >
      {railOpen ? (
        <div className="cs-backdrop" onClick={() => setRailOpen(false)} />
      ) : null}

      <aside className={`cs-rail ${railOpen ? "mobile-open" : ""}`} aria-label="频道与团队成员">
        <div className="cs-col-header cs-rail-head">
          <button
            className="cs-proj-btn"
            type="button"
            aria-expanded={popoverOpen}
            onClick={() => setPopoverOpen((prev) => !prev)}
          >
            <span className="cs-proj-left">
              <span className="cs-proj-seal" aria-hidden="true">
                <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.2">
                  <circle cx="12" cy="12" r="8" />
                  <path d="M12 7.5v4.5l3 3" />
                </svg>
              </span>
              <span className="cs-proj-name">{activeProject?.name || "AI 团队控制台"}</span>
            </span>
            <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2">
              <path d="m7 10 5 5 5-5" />
            </svg>
          </button>
          <button
            className="cs-rail-close"
            type="button"
            aria-label="关闭侧栏"
            onClick={() => setRailOpen(false)}
          >
            <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2">
              <path d="M18 6 6 18M6 6l12 12" />
            </svg>
          </button>

          {popoverOpen ? (
            <div className="cs-popover" role="listbox" aria-label="切换项目">
              <div className="cs-pop-label">切换项目空间 ({projects.length})</div>
              {projects.length === 0 ? (
                <div style={{ padding: "6px 8px", fontSize: 12, color: "var(--text-muted)" }}>
                  暂无项目
                </div>
              ) : (
                projects.map((p) => (
                  <button
                    key={p.id}
                    className={`cs-pop-item ${p.id === activeProject?.id ? "active" : ""}`}
                    type="button"
                    onClick={() => void handleSelectProject(p.id)}
                  >
                    <div style={{ minWidth: 0 }}>
                      <div style={{ fontSize: 13, fontWeight: 600 }}>{p.name}</div>
                      <div style={{ fontSize: 11.5, color: "var(--text-muted)" }}>
                        {p.tasksCount} 项进行中 · {p.activeMembersCount} 位活跃
                      </div>
                    </div>
                    <span className={`cs-tag ${tagTone(p.state)}`}>{p.stateLabel}</span>
                  </button>
                ))
              )}
            </div>
          ) : null}
        </div>

        <div className="cs-rail-scroll">
          <div>
            <div className="cs-group-title">
              <span>频道</span>
            </div>
            <div className="cs-rail-list">
              <button
                className={`cs-nav-btn ${view === "ch-main" ? "active" : ""}`}
                type="button"
                onClick={() => {
                  setView("ch-main");
                  setRailOpen(false);
                }}
              >
                <span className="cs-nav-left">
                  <span className="cs-hash">#</span>
                  <span>主群</span>
                </span>
                {groupCount > 0 ? <span className="cs-count cs-tabular">{groupCount}</span> : null}
              </button>
              <button
                className={`cs-nav-btn ${view === "ch-work" ? "active" : ""}`}
                type="button"
                onClick={() => {
                  setView("ch-work");
                  setRailOpen(false);
                }}
              >
                <span className="cs-nav-left">
                  <span className="cs-hash">#</span>
                  <span>工作间</span>
                </span>
                {workCount > 0 ? <span className="cs-count cs-tabular">{workCount}</span> : null}
              </button>
            </div>
          </div>

          <div>
            <div className="cs-group-title">
              <span>工作视图</span>
            </div>
            <div className="cs-rail-list">
              <button
                className={`cs-nav-btn ${view === "tasks" ? "active" : ""}`}
                type="button"
                onClick={() => {
                  setView("tasks");
                  setRailOpen(false);
                }}
              >
                <span className="cs-nav-left">
                  <span>任务</span>
                </span>
                {snapshot?.tasks.length ? (
                  <span className="cs-count cs-tabular">{snapshot.tasks.length}</span>
                ) : null}
              </button>
              <button
                className={`cs-nav-btn ${view === "artifacts" ? "active" : ""}`}
                type="button"
                onClick={() => {
                  setView("artifacts");
                  setRailOpen(false);
                }}
              >
                <span className="cs-nav-left">
                  <span>交付产物</span>
                </span>
                {snapshot?.artifacts.length ? (
                  <span className="cs-count cs-tabular">{snapshot.artifacts.length}</span>
                ) : null}
              </button>
              <button
                className={`cs-nav-btn ${view === "decisions" ? "active" : ""}`}
                type="button"
                onClick={() => {
                  setView("decisions");
                  setRailOpen(false);
                }}
              >
                <span className="cs-nav-left">
                  <span>决策记录</span>
                </span>
                {pendingDecisionsCount > 0 ? (
                  <span className="cs-count warn cs-tabular">{pendingDecisionsCount} 待确认</span>
                ) : null}
              </button>
            </div>
          </div>

          <div>
            <div className="cs-group-title">
              <span>团队成员</span>
              <span>
                {snapshot?.members.length ? `${activeMembersCount}/${snapshot.members.length}` : ""}
              </span>
            </div>
            <div className="cs-rail-list">
              {!snapshot?.members.length ? (
                <div style={{ padding: "6px 8px", fontSize: 12, color: "var(--text-muted)" }}>
                  暂未分配协作角色
                </div>
              ) : (
                snapshot.members.map((m) => (
                  <button
                    key={m.id}
                    className={`cs-member-btn ${inspector?.kind === "agent" && inspector.id === m.id ? "active" : ""}`}
                    type="button"
                    onClick={() => {
                      setInspector({
                        kind: "agent",
                        id: m.id,
                        tab: "live",
                        runId: m.activeRunId || m.runs[0]?.id,
                      });
                      setRailOpen(false);
                    }}
                  >
                    <div className="cs-member-top">
                      <span className="cs-member-who">
                        <span className={`cs-dot ${m.status}`} />
                        <span className="cs-member-name">{m.name}</span>
                        {m.role ? <span className="cs-member-role">{m.role}</span> : null}
                      </span>
                      <span className={`cs-member-state ${m.status}`}>
                        {m.silentLabel || m.statusLabel}
                      </span>
                    </div>
                    <div className="cs-member-sub">{m.lastAction}</div>
                  </button>
                ))
              )}
            </div>
          </div>
        </div>

        <div className="cs-rail-foot">
          <div className="cs-keepalive">
            <span
              className={`cs-dot ${sessionExpiredMsg ? "blocked" : connectionLost ? "attention" : "running"}`}
            />
            <span className="cs-keepalive-txt">
              {sessionExpiredMsg
                ? "访问凭证已失效"
                : connectionLost
                  ? "连接重连中"
                  : `会话保活 · ${lastSyncText}`}
            </span>
          </div>
          <div className="cs-icon-group">
            <button
              className="cs-icon-btn"
              type="button"
              aria-label="切换浅色与夜墨外观"
              onClick={() => setTheme((prev) => (prev === "dark" ? "light" : "dark"))}
            >
              {themeIcon}
            </button>
            <button
              className="cs-icon-btn"
              type="button"
              aria-label="刷新实况"
              onClick={() => void handleManualRefresh()}
            >
              <svg
                className={refreshing ? "cs-spin" : ""}
                width="14"
                height="14"
                viewBox="0 0 24 24"
                fill="none"
                stroke="currentColor"
                strokeWidth="2"
              >
                <path d="M21 12a9 9 0 1 1-2.64-6.36" />
                <path d="M21 3v6h-6" />
              </svg>
            </button>
          </div>
        </div>
      </aside>

      <main className="cs-workspace">
        <div className="cs-mobile-topbar">
          <button
            className="cs-mobile-trigger"
            type="button"
            aria-label="打开导航与项目切换"
            onClick={() => setRailOpen(true)}
          >
            <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2">
              <path d="M3 6h18M3 12h18M3 18h18" />
            </svg>
            <span className={`cs-dot ${activeProject?.state || "idle"}`} />
            <span className="cs-mobile-proj">{activeProject?.name || "AI 团队控制台"}</span>
          </button>
          <div className="cs-icon-group">
            <button
              className="cs-icon-btn"
              type="button"
              aria-label="切换外观"
              onClick={() => setTheme((prev) => (prev === "dark" ? "light" : "dark"))}
            >
              {themeIcon}
            </button>
            <button
              className="cs-icon-btn"
              type="button"
              aria-label="刷新"
              onClick={() => void handleManualRefresh()}
            >
              <svg
                className={refreshing ? "cs-spin" : ""}
                width="14"
                height="14"
                viewBox="0 0 24 24"
                fill="none"
                stroke="currentColor"
                strokeWidth="2"
              >
                <path d="M21 12a9 9 0 1 1-2.64-6.36" />
                <path d="M21 3v6h-6" />
              </svg>
            </button>
          </div>
        </div>

        {/* Slot A: Top Inline Connection / Session Banner */}
        {sessionExpiredMsg ? (
          <div className="cs-slot-a danger" role="alert">
            <span>{sessionExpiredMsg}</span>
          </div>
        ) : connectionLost ? (
          <div className="cs-slot-a warn" role="status">
            <span>实时连接暂时中断，正在恢复并保持会话同步，当前显示最近一次已拉取画面。</span>
            <button
              className="cs-btn-flat"
              type="button"
              onClick={() => void handleManualRefresh()}
            >
              立即重试
            </button>
          </div>
        ) : null}

        <header className="cs-col-header cs-ws-head">
          <div className="cs-ws-left">
            <h1 className="cs-ws-title">{titleLabel}</h1>
            <span className="cs-ws-meta">
              {activeMembersCount} 位成员活跃 · 同步于 {lastSyncText}
            </span>
          </div>
          <div className="cs-ws-right">
            <div className="cs-search-wrap">
              <svg
                className="cs-search-ico"
                width="13"
                height="13"
                viewBox="0 0 24 24"
                fill="none"
                stroke="currentColor"
                strokeWidth="2"
              >
                <circle cx="11" cy="11" r="8" />
                <path d="m21 21-4.3-4.3" />
              </svg>
              <input
                type="search"
                value={searchQuery}
                onChange={(e) => setSearchQuery(e.target.value)}
                placeholder="搜索..."
              />
              {searchQuery ? (
                <button
                  className="cs-search-clear"
                  type="button"
                  aria-label="清空搜索"
                  onClick={() => setSearchQuery("")}
                >
                  <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2">
                    <path d="M18 6 6 18M6 6l12 12" />
                  </svg>
                </button>
              ) : null}
            </div>
            <span className="cs-readonly-badge">只读 · 飞书协同</span>
            <button
              className="cs-icon-btn cs-ws-refresh"
              type="button"
              aria-label="刷新"
              onClick={() => void handleManualRefresh()}
            >
              <svg
                className={refreshing ? "cs-spin" : ""}
                width="14"
                height="14"
                viewBox="0 0 24 24"
                fill="none"
                stroke="currentColor"
                strokeWidth="2"
              >
                <path d="M21 12a9 9 0 1 1-2.64-6.36" />
                <path d="M21 3v6h-6" />
              </svg>
            </button>
          </div>
        </header>

        {renderSubbar()}
        <div className="cs-body">{renderWorkspaceContent()}</div>
      </main>

      {snapshot && inspector ? (
        <ConsoleInspector
          snapshot={snapshot}
          target={inspector}
          runLogs={runLogs}
          runLogsLoading={runLogsLoading}
          runLogsError={runLogsError}
          artifactContent={artifactContent}
          artifactLoading={artifactLoading}
          artifactError={artifactError}
          autoFollow={autoFollow}
          formatShortTime={formatShortTime}
          onChangeTarget={setInspector}
          onClose={() => setInspector(null)}
          onToggleAutoFollow={() => setAutoFollow((prev) => !prev)}
          onRetryRunLogs={() => void loadRunLogs(activeRunIdForInspector)}
          onRetryArtifact={() =>
            inspector.kind === "artifact" ? void loadArtifact(inspector.id) : undefined
          }
          onCopyText={handleCopyText}
        />
      ) : null}

      <nav className="cs-mobile-nav" aria-label="移动端视图">
        {(
          [
            ["ch-main", "动态", false],
            ["tasks", "任务", false],
            ["roster", "成员", false],
            ["artifacts", "交付", false],
            ["decisions", "决策", pendingDecisionsCount > 0],
          ] as const
        ).map(([id, label, showDot]) => {
          const isActive = view === id || (id === "ch-main" && view === "ch-work");
          return (
            <button
              key={id}
              className={`cs-mobile-tab ${isActive ? "active" : ""}`}
              type="button"
              onClick={() => setView(id)}
            >
              <span>{label}</span>
              {showDot ? <span className="cs-mobile-dot" /> : null}
            </button>
          );
        })}
      </nav>

      {toast ? (
        <div className="cs-toast" role="status" aria-live="polite">
          <span>{toast}</span>
        </div>
      ) : null}
    </div>
  );
}
