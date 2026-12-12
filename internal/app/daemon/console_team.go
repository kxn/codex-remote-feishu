package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/daemon/adminui"
	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

const maxConsoleArtifactBytes = 128 * 1024

var titleTagRegexp = regexp.MustCompile(`(?is)<title>.*?</title>`)

func (a *App) registerConsoleRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /{$}", a.handleConsolePage)
	mux.Handle("GET /assets/", http.FileServerFS(adminui.FS()))
	mux.HandleFunc("GET /icon.svg", handleConsoleIconSVG)
	mux.HandleFunc("GET /manifest.webmanifest", handleConsoleManifest)
	mux.HandleFunc("GET /sw.js", handleConsoleServiceWorker)
	mux.HandleFunc("GET /api/console/keepalive", a.requireAdmin(a.handleKeepalive))
	mux.HandleFunc("GET /api/console/projects", a.requireAdmin(a.handleConsoleProjectsList))
	mux.HandleFunc("GET /api/console/projects/{id}/snapshot", a.requireAdmin(a.handleConsoleProjectSnapshot))
	mux.HandleFunc("GET /api/console/projects/{id}/artifacts/{artifactId}", a.requireAdmin(a.handleConsoleArtifactContent))
	mux.HandleFunc("GET /api/console/runs/{runId}/logs", a.requireAdmin(a.handleConsoleRunLogs))
	mux.HandleFunc("GET /api/", handleUnknownAPIPath)
}

func (a *App) consolePrefixMux(base http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeAPIError(w, http.StatusMethodNotAllowed, apiError{
				Code:    "console_read_only",
				Message: "团队控制台仅支持只读访问，请在飞书群中操作。",
			})
			return
		}
		if r.URL.Path == "/console" {
			target := "/console/"
			if r.URL.RawQuery != "" {
				target += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, target, http.StatusFound)
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/console/") {
			http.NotFound(w, r)
			return
		}
		rewritten := r.Clone(r.Context())
		rewritten.URL.Path = strings.TrimPrefix(r.URL.Path, "/console")
		if rewritten.URL.Path == "" {
			rewritten.URL.Path = "/"
		}
		if rawPath := strings.TrimPrefix(r.URL.RawPath, "/console"); rawPath != "" {
			rewritten.URL.RawPath = rawPath
		}
		rewritten.RequestURI = ""
		base.ServeHTTP(w, rewritten)
	})
}

func (a *App) handleConsolePage(w http.ResponseWriter, r *http.Request) {
	auth := a.requestAuth(r)
	if !a.authAllowsAdmin(auth) {
		writePageUnauthorized(w, "team console access is limited to localhost or a valid access link")
		return
	}
	indexHTML, err := adminui.IndexHTML()
	if err != nil {
		writePageError(w, http.StatusInternalServerError, "console ui unavailable", err)
		return
	}
	patched := patchConsoleHTMLShell(indexHTML)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(patched)
}

func patchConsoleHTMLShell(raw []byte) []byte {
	html := string(raw)
	html = strings.Replace(html, `<html lang="zh-CN">`, `<html lang="zh-CN" data-app-route="console">`, 1)
	if !strings.Contains(html, `data-app-route="console"`) {
		html = strings.Replace(html, `<html`, `<html data-app-route="console"`, 1)
	}
	html = titleTagRegexp.ReplaceAllString(html, `<title>AI 团队控制台</title>`)
	pwaMeta := `<meta name="theme-color" content="#F3F0E8" />` +
		`<meta name="apple-mobile-web-app-capable" content="yes" />` +
		`<meta name="apple-mobile-web-app-status-bar-style" content="default" />` +
		`<link rel="manifest" href="./manifest.webmanifest" />` +
		`<link rel="icon" type="image/svg+xml" href="./icon.svg" />` +
		`<link rel="apple-touch-icon" href="./icon.svg" />`
	if strings.Contains(html, "</head>") {
		html = strings.Replace(html, "</head>", pwaMeta+"</head>", 1)
	}
	return []byte(html)
}

func handleConsoleIconSVG(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 128 128"><rect width="128" height="128" rx="28" fill="#0D7C72"/><circle cx="64" cy="64" r="34" fill="none" stroke="#FDFCF9" stroke-width="8"/><path d="M64 44v20l14 14" fill="none" stroke="#FDFCF9" stroke-width="8" stroke-linecap="round" stroke-linejoin="round"/></svg>`)
}

func handleConsoleManifest(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/manifest+json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	writeJSON(w, http.StatusOK, map[string]any{
		"name":             "AI 团队控制台",
		"short_name":       "团队控制台",
		"description":      "只读观测 AI 团队实时进度、任务讨论与交付产物",
		"start_url":        "./",
		"scope":            "./",
		"display":          "standalone",
		"orientation":      "any",
		"theme_color":      "#F3F0E8",
		"background_color": "#FDFCF9",
		"icons": []map[string]string{{
			"src":     "./icon.svg",
			"sizes":   "any",
			"type":    "image/svg+xml",
			"purpose": "any maskable",
		}},
	})
}

func handleConsoleServiceWorker(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, `const CACHE = "team-console-v1";
self.addEventListener("install", (event) => {
  self.skipWaiting();
  event.waitUntil(caches.open(CACHE).then((c) => c.addAll(["./manifest.webmanifest", "./icon.svg"])).catch(() => {}));
});
self.addEventListener("activate", (event) => {
  event.waitUntil(self.clients.claim());
});
self.addEventListener("fetch", (event) => {
  const req = event.request;
  if (req.method !== "GET") return;
  const url = new URL(req.url);
  if (url.pathname.includes("/api/")) return;
  if (url.pathname.includes("/assets/") || url.pathname.endsWith("/icon.svg") || url.pathname.endsWith("/manifest.webmanifest")) {
    event.respondWith(
      caches.match(req).then((hit) => hit || fetch(req).then((resp) => {
        if (resp && resp.ok) {
          const copy = resp.clone();
          caches.open(CACHE).then((c) => c.put(req, copy)).catch(() => {});
        }
        return resp;
      }))
    );
  }
});
`)
}

func (a *App) handleConsoleProjectsList(w http.ResponseWriter, r *http.Request) {
	tr, ok := a.requireTeamRuntime(w)
	if !ok {
		return
	}
	projects, err := tr.Store.ListProjects(r.Context())
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "console_projects_failed",
			Message: "读取项目列表失败。",
			Details: err.Error(),
		})
		return
	}
	sort.Slice(projects, func(i, j int) bool {
		return projects[i].UpdatedAt.After(projects[j].UpdatedAt)
	})
	items := make([]consoleProjectMeta, 0, len(projects))
	for _, p := range projects {
		meta, mErr := a.buildConsoleProjectMeta(r.Context(), tr, p)
		if mErr != nil {
			continue
		}
		items = append(items, meta)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"projects": items})
}

func (a *App) buildConsoleProjectMeta(ctx context.Context, tr *TeamRuntime, proj team.Project) (consoleProjectMeta, error) {
	summary, err := buildAdminTeamProjectSummary(ctx, tr.Store, proj)
	if err != nil {
		return consoleProjectMeta{}, err
	}
	activeSnapshots := tr.Coordinator.SnapshotActiveRuns(proj.ID)
	activeMembers := summary.ActiveRuns
	if len(activeSnapshots) > activeMembers {
		activeMembers = len(activeSnapshots)
	}
	state, stateLabel := consoleProjectState(proj.Status, activeMembers, summary.OpenTasks)
	objective := strings.TrimSpace(proj.HandbookContent)
	if objective != "" {
		objective = firstNonEmptyLine(objective, 140)
	} else {
		objective = fmt.Sprintf("群项目共 %d 项待推进任务，%d 项待拍板决策。", summary.OpenTasks, summary.PendingDecisions)
	}
	return consoleProjectMeta{
		ID:                    proj.ID,
		Name:                  firstNonEmptyConsole(strings.TrimSpace(proj.Name), proj.ID),
		State:                 state,
		StateLabel:            stateLabel,
		Objective:             objective,
		TasksCount:            summary.OpenTasks,
		ActiveMembersCount:    activeMembers,
		PendingDecisionsCount: summary.PendingDecisions,
		UpdatedAt:             proj.UpdatedAt.UTC().Format(time.RFC3339),
	}, nil
}

func (a *App) handleConsoleProjectSnapshot(w http.ResponseWriter, r *http.Request) {
	tr, ok := a.requireTeamRuntime(w)
	if !ok {
		return
	}
	ctx := r.Context()
	projectID := strings.TrimSpace(r.PathValue("id"))
	proj, err := tr.Store.GetProject(ctx, projectID)
	if errors.Is(err, team.ErrNotFound) {
		writeAPIError(w, http.StatusNotFound, apiError{Code: "project_not_found", Message: "未找到指定项目。"})
		return
	}
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{Code: "project_lookup_failed", Message: "读取项目失败。", Details: err.Error()})
		return
	}

	roles, _ := tr.Store.ListRoles(ctx)
	roleMap := make(map[string]team.Role, len(roles))
	for _, role := range roles {
		roleMap[role.ID] = role
	}
	projMembers, _ := tr.Store.ListProjectMembers(ctx, proj.ID)
	tasks, _ := tr.Store.ListTasks(ctx, proj.ID)
	runs, _ := tr.Store.ListProjectRuns(ctx, proj.ID, 60)
	artifacts, _ := tr.Store.ListArtifacts(ctx, proj.ID, "")
	decisions, _ := tr.Store.ListDecisions(ctx, proj.ID)
	messages, _ := tr.Store.ListMessages(ctx, team.ListMessagesQuery{ProjectID: proj.ID, Limit: 160, Latest: true})
	liveRuns := tr.Coordinator.SnapshotActiveRuns(proj.ID)

	taskByID := make(map[string]team.Task, len(tasks))
	for _, t := range tasks {
		taskByID[t.ID] = t
	}
	runByTask := make(map[string][]string)
	runByRole := make(map[string][]consoleRunSummary)
	for _, run := range runs {
		tNo := 0
		if t, ok := taskByID[run.TaskID]; ok {
			tNo = t.TaskNumber
		}
		summary := consoleRunSummary{
			ID:         run.ID,
			Title:      consoleRunTitle(run, tNo, taskByID[run.TaskID].Title),
			TaskID:     run.TaskID,
			TaskNumber: tNo,
			Status:     consoleRunState(run.Status),
			StatusText: consoleRunStateLabel(run.Status),
			StartedAt:  run.StartedAt.UTC().Format(time.RFC3339),
			NodeID:     team.NormalizeNodeID(run.NodeID),
		}
		if !run.EndedAt.IsZero() {
			summary.EndedAt = run.EndedAt.UTC().Format(time.RFC3339)
		}
		runByRole[run.RoleID] = append(runByRole[run.RoleID], summary)
		if run.TaskID != "" {
			runByTask[run.TaskID] = append(runByTask[run.TaskID], run.ID)
		}
	}

	liveByRole := make(map[string]team.ActiveRunSnapshot)
	for _, snap := range liveRuns {
		if _, exists := liveByRole[snap.RoleID]; !exists {
			liveByRole[snap.RoleID] = snap
		}
	}

	memberViews := buildConsoleMemberViews(projMembers, roleMap, liveByRole, runByRole, taskByID)
	artViews, artsByTask := buildConsoleArtifactViews(artifacts, roleMap, taskByID)
	decViews, decsByTask := buildConsoleDecisionViews(decisions, roleMap, taskByID)
	threadByTask, feedViews := buildConsoleMessagesAndThreads(messages, roleMap, taskByID)
	taskViews := buildConsoleTaskViews(tasks, roleMap, artsByTask, decsByTask, runByTask, threadByTask)

	meta, _ := a.buildConsoleProjectMeta(ctx, tr, proj)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, consoleProjectSnapshotResponse{
		Project:     meta,
		Members:     memberViews,
		Tasks:       taskViews,
		ChannelFeed: feedViews,
		Artifacts:   artViews,
		Decisions:   decViews,
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
	})
}

func (a *App) handleConsoleArtifactContent(w http.ResponseWriter, r *http.Request) {
	tr, ok := a.requireTeamRuntime(w)
	if !ok {
		return
	}
	ctx := r.Context()
	projectID := strings.TrimSpace(r.PathValue("id"))
	artifactID := strings.TrimSpace(r.PathValue("artifactId"))
	proj, err := tr.Store.GetProject(ctx, projectID)
	if errors.Is(err, team.ErrNotFound) {
		writeAPIError(w, http.StatusNotFound, apiError{Code: "project_not_found", Message: "未找到指定项目。"})
		return
	}
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{Code: "project_lookup_failed", Message: "读取项目失败。", Details: err.Error()})
		return
	}
	artifacts, err := tr.Store.ListArtifacts(ctx, proj.ID, "")
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{Code: "artifact_query_failed", Message: "读取交付产物失败。", Details: err.Error()})
		return
	}
	var target *team.Artifact
	for i := range artifacts {
		if artifacts[i].ID == artifactID {
			target = &artifacts[i]
			break
		}
	}
	if target == nil {
		writeAPIError(w, http.StatusNotFound, apiError{Code: "artifact_not_found", Message: "未找到该交付产物。"})
		return
	}

	content := ""
	truncated := false
	if safePath := a.resolveSafeConsoleArtifactPath(proj, tr, target.LocalPath); safePath != "" {
		if f, err := os.Open(safePath); err == nil {
			defer f.Close()
			buf, rErr := io.ReadAll(io.LimitReader(f, maxConsoleArtifactBytes+1))
			if rErr == nil {
				if len(buf) > maxConsoleArtifactBytes {
					buf = buf[:maxConsoleArtifactBytes]
					truncated = true
				}
				if !bytes.ContainsRune(buf, 0) {
					content = string(buf)
				}
			}
		}
	}
	if content == "" {
		content = strings.TrimSpace(target.Summary)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"id":          target.ID,
		"title":       firstNonEmptyConsole(strings.TrimSpace(target.Title), target.ID),
		"content":     content,
		"truncated":   truncated,
		"externalUrl": strings.TrimSpace(target.ExternalURL),
	})
}

func (a *App) resolveSafeConsoleArtifactPath(proj team.Project, tr *TeamRuntime, rawPath string) string {
	rawPath = strings.TrimSpace(rawPath)
	if rawPath == "" {
		return ""
	}
	absPath, err := filepath.Abs(rawPath)
	if err != nil {
		return ""
	}
	if realPath, err := filepath.EvalSymlinks(absPath); err == nil {
		absPath = realPath
	}
	info, err := os.Stat(absPath)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	var roots []string
	if strings.TrimSpace(proj.WorkspaceRoot) != "" {
		roots = append(roots, proj.WorkspaceRoot)
	}
	if tr.Workspaces != nil && strings.TrimSpace(tr.Workspaces.StateDir()) != "" {
		roots = append(roots, tr.Workspaces.StateDir())
	}
	for _, root := range roots {
		absRoot, err := filepath.Abs(strings.TrimSpace(root))
		if err != nil {
			continue
		}
		if realRoot, err := filepath.EvalSymlinks(absRoot); err == nil {
			absRoot = realRoot
		}
		rel, err := filepath.Rel(absRoot, absPath)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return absPath
		}
	}
	return ""
}

func (a *App) handleConsoleRunLogs(w http.ResponseWriter, r *http.Request) {
	tr, ok := a.requireTeamRuntime(w)
	if !ok {
		return
	}
	ctx := r.Context()
	runID := strings.TrimSpace(r.PathValue("runId"))
	if runID == "" {
		writeAPIError(w, http.StatusBadRequest, apiError{Code: "invalid_run_id", Message: "缺少执行记录编号。"})
		return
	}
	run, err := tr.Store.GetRun(ctx, runID)
	if errors.Is(err, team.ErrNotFound) {
		writeAPIError(w, http.StatusNotFound, apiError{Code: "run_not_found", Message: "未找到该执行记录。"})
		return
	}
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{Code: "run_lookup_failed", Message: "读取执行记录失败。", Details: err.Error()})
		return
	}

	steps := make([]consoleRunStepView, 0)
	for _, snap := range tr.Coordinator.SnapshotActiveRuns(run.ProjectID) {
		if snap.RunID != run.ID {
			continue
		}
		for idx, act := range snap.RecentActions {
			steps = append(steps, consoleRunStepView{
				ID:    fmt.Sprintf("live-%d", idx+1),
				TS:    snap.StartedAt.UTC().Format("15:04:05"),
				Level: "step",
				Msg:   strings.TrimSpace(act),
			})
		}
	}

	nodeID := team.NormalizeNodeID(run.NodeID)
	req := team.LogTailRequest{RunID: run.ID, MaxLines: 120, MaxBytes: 64 * 1024}
	source := "live"
	var rawLines []string
	if nodeID == "" || nodeID == team.LocalNodeID {
		if paths := a.snapshotHeadlessRuntime().Paths; lookupRunLogIndex(paths, run.ID) != "" {
			if lines, lErr := a.localNodeLogs(ctx, req); lErr == nil {
				rawLines = lines
				source = "local"
			}
		}
	} else if nh := a.activeNodeHub(); nh != nil && nh.Registry().IsOnline(nodeID) {
		provider := nodehub.NewRemoteNodeProvider(nodeID, nh.Registry(), nh.BaseURL())
		if lines, lErr := provider.TailLogs(ctx, &req); lErr == nil {
			rawLines = lines
			source = "remote"
		}
	}

	for idx, line := range rawLines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		level := "info"
		lower := strings.ToLower(trimmed)
		if strings.Contains(lower, "error") || strings.Contains(lower, "warn") || strings.Contains(trimmed, "失败") || strings.Contains(trimmed, "阻塞") {
			level = "warn"
		}
		steps = append(steps, consoleRunStepView{
			ID:    fmt.Sprintf("log-%d", idx+1),
			TS:    run.StartedAt.UTC().Format("15:04:05"),
			Level: level,
			Msg:   trimmed,
		})
	}

	if len(steps) == 0 && strings.TrimSpace(run.ExitReason) != "" {
		steps = append(steps, consoleRunStepView{
			ID:    "exit-reason",
			TS:    firstTimeString(run.EndedAt, run.StartedAt),
			Level: "step",
			Msg:   "执行结束：" + strings.TrimSpace(run.ExitReason),
		})
	}

	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, consoleRunLogsResponse{
		RunID:  run.ID,
		Status: consoleRunState(run.Status),
		Source: source,
		Steps:  steps,
	})
}
