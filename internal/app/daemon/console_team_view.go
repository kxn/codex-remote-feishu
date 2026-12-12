package daemon

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

type consoleProjectMeta struct {
	ID                    string `json:"id"`
	Name                  string `json:"name"`
	State                 string `json:"state"`
	StateLabel            string `json:"stateLabel"`
	Objective             string `json:"objective"`
	TasksCount            int    `json:"tasksCount"`
	ActiveMembersCount    int    `json:"activeMembersCount"`
	PendingDecisionsCount int    `json:"pendingDecisionsCount"`
	UpdatedAt             string `json:"updatedAt"`
}

type consoleRunSummary struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	TaskID     string `json:"taskId,omitempty"`
	TaskNumber int    `json:"taskNumber,omitempty"`
	Status     string `json:"status"`
	StatusText string `json:"statusLabel"`
	StartedAt  string `json:"startedAt"`
	EndedAt    string `json:"endedAt,omitempty"`
	NodeID     string `json:"nodeId,omitempty"`
}

type consoleMemberView struct {
	ID            string              `json:"id"`
	Name          string              `json:"name"`
	Role          string              `json:"role"`
	Status        string              `json:"status"`
	StatusLabel   string              `json:"statusLabel"`
	SilentLabel   string              `json:"silentLabel,omitempty"`
	Phase         string              `json:"phase,omitempty"`
	LastAction    string              `json:"lastAction"`
	CurrentTaskID string              `json:"currentTaskId,omitempty"`
	CurrentTaskNo int                 `json:"currentTaskNumber,omitempty"`
	ActiveRunID   string              `json:"activeRunId,omitempty"`
	Runs          []consoleRunSummary `json:"runs"`
}

type consoleMessageView struct {
	ID       string   `json:"id"`
	Seq      int64    `json:"seq,omitempty"`
	Channel  string   `json:"channel,omitempty"`
	Author   string   `json:"author"`
	Role     string   `json:"role"`
	IsHuman  bool     `json:"isHuman"`
	TS       string   `json:"ts"`
	Text     string   `json:"text"`
	TaskRefs []string `json:"taskRefs,omitempty"`
}

type consoleTaskView struct {
	ID          string               `json:"id"`
	TaskNumber  int                  `json:"taskNumber"`
	DisplayID   string               `json:"displayId"`
	Title       string               `json:"title"`
	Summary     string               `json:"summary"`
	Status      string               `json:"status"`
	StatusLabel string               `json:"statusLabel"`
	Priority    string               `json:"priority"`
	OwnerID     string               `json:"ownerId"`
	OwnerName   string               `json:"ownerName"`
	OwnerRole   string               `json:"ownerRole"`
	UpdatedAt   string               `json:"updatedAt"`
	ArtifactIDs []string             `json:"artifactIds"`
	DecisionIDs []string             `json:"decisionIds"`
	RunIDs      []string             `json:"runIds"`
	Thread      []consoleMessageView `json:"thread"`
}

type consoleArtifactView struct {
	ID          string `json:"id"`
	Category    string `json:"category"`
	Title       string `json:"title"`
	Author      string `json:"author"`
	UpdatedAt   string `json:"updatedAt"`
	TaskID      string `json:"taskId,omitempty"`
	TaskDisplay string `json:"taskDisplay,omitempty"`
	Excerpt     string `json:"excerpt"`
	ExternalURL string `json:"externalUrl,omitempty"`
	HasContent  bool   `json:"hasContent"`
}

type consoleDecisionOptionView struct {
	Key  string `json:"key"`
	Name string `json:"name"`
	Desc string `json:"desc,omitempty"`
}

type consoleDecisionView struct {
	ID           string                      `json:"id"`
	Title        string                      `json:"title"`
	Status       string                      `json:"status"`
	StatusLabel  string                      `json:"statusLabel"`
	TaskID       string                      `json:"taskId,omitempty"`
	TaskDisplay  string                      `json:"taskDisplay,omitempty"`
	AskedBy      string                      `json:"askedBy"`
	AskedAt      string                      `json:"askedAt,omitempty"`
	ChosenOption string                      `json:"chosenOption,omitempty"`
	ResolvedAt   string                      `json:"resolvedAt,omitempty"`
	Context      string                      `json:"context,omitempty"`
	Options      []consoleDecisionOptionView `json:"options"`
}

type consoleProjectSnapshotResponse struct {
	Project     consoleProjectMeta    `json:"project"`
	Members     []consoleMemberView   `json:"members"`
	Tasks       []consoleTaskView     `json:"tasks"`
	ChannelFeed []consoleMessageView  `json:"channelFeed"`
	Artifacts   []consoleArtifactView `json:"artifacts"`
	Decisions   []consoleDecisionView `json:"decisions"`
	GeneratedAt string                `json:"generatedAt"`
}

type consoleRunStepView struct {
	ID     string `json:"id"`
	TS     string `json:"ts"`
	Level  string `json:"level"`
	Msg    string `json:"msg"`
	Detail string `json:"detail,omitempty"`
}

type consoleRunLogsResponse struct {
	RunID  string               `json:"runId"`
	Status string               `json:"status"`
	Source string               `json:"source"`
	Steps  []consoleRunStepView `json:"steps"`
}

func buildConsoleMemberViews(
	members []team.ProjectMember,
	roleMap map[string]team.Role,
	liveByRole map[string]team.ActiveRunSnapshot,
	runByRole map[string][]consoleRunSummary,
	taskByID map[string]team.Task,
) []consoleMemberView {
	out := make([]consoleMemberView, 0, len(members))
	seen := make(map[string]bool, len(members))
	for _, m := range members {
		if m.Status == team.MemberRemoved {
			continue
		}
		seen[m.RoleID] = true
		role := roleMap[m.RoleID]
		name := firstNonEmptyConsole(strings.TrimSpace(role.Name), m.RoleID)
		roleTitle := firstNonEmptyConsole(strings.TrimSpace(role.Archetype), strings.TrimSpace(role.Backend))
		if role.IsLeader && roleTitle == "" {
			roleTitle = "负责人"
		}
		status := "idle"
		statusLabel := "空闲"
		silentLabel := ""
		phase := ""
		lastAction := "等待下一项分工"
		currentTaskID := ""
		currentTaskNo := 0
		activeRunID := ""

		if snap, ok := liveByRole[m.RoleID]; ok {
			activeRunID = snap.RunID
			currentTaskID = snap.TaskID
			if t, ok := taskByID[snap.TaskID]; ok {
				currentTaskNo = t.TaskNumber
			}
			phase = strings.TrimSpace(snap.Phase)
			switch {
			case snap.Compacting:
				status, statusLabel = "compacting", "整理上下文"
			case snap.SteerPending:
				status, statusLabel = "attention", "新指令待读"
			case snap.StallWarning:
				status, statusLabel = "silent", "静默监控"
				silentLabel = fmt.Sprintf("静默 %dm", maxIntConsole(1, int(snap.SilentFor.Minutes())))
			default:
				status, statusLabel = "working", "工作中"
			}
			if len(snap.RecentActions) > 0 {
				lastAction = snap.RecentActions[len(snap.RecentActions)-1]
			} else if phase != "" {
				lastAction = phase
			}
		} else if runs := runByRole[m.RoleID]; len(runs) > 0 {
			lastAction = "最近完成：" + runs[0].Title
			currentTaskID = runs[0].TaskID
			currentTaskNo = runs[0].TaskNumber
		}
		runs := runByRole[m.RoleID]
		if runs == nil {
			runs = []consoleRunSummary{}
		}
		out = append(out, consoleMemberView{
			ID:            m.RoleID,
			Name:          name,
			Role:          roleTitle,
			Status:        status,
			StatusLabel:   statusLabel,
			SilentLabel:   silentLabel,
			Phase:         phase,
			LastAction:    lastAction,
			CurrentTaskID: currentTaskID,
			CurrentTaskNo: currentTaskNo,
			ActiveRunID:   activeRunID,
			Runs:          runs,
		})
	}
	for roleID, snap := range liveByRole {
		if seen[roleID] {
			continue
		}
		role := roleMap[roleID]
		runs := runByRole[roleID]
		if runs == nil {
			runs = []consoleRunSummary{}
		}
		out = append(out, consoleMemberView{
			ID:            roleID,
			Name:          firstNonEmptyConsole(strings.TrimSpace(role.Name), roleID),
			Role:          firstNonEmptyConsole(strings.TrimSpace(role.Archetype), strings.TrimSpace(role.Backend)),
			Status:        "working",
			StatusLabel:   "工作中",
			LastAction:    firstNonEmptyConsole(snap.Phase, "处理中"),
			CurrentTaskID: snap.TaskID,
			ActiveRunID:   snap.RunID,
			Runs:          runs,
		})
	}
	return out
}

func buildConsoleArtifactViews(artifacts []team.Artifact, roleMap map[string]team.Role, taskByID map[string]team.Task) ([]consoleArtifactView, map[string][]string) {
	out := make([]consoleArtifactView, 0, len(artifacts))
	byTask := make(map[string][]string)
	for _, a := range artifacts {
		role := roleMap[a.AuthorRoleID]
		tDisp := ""
		if t, ok := taskByID[a.TaskID]; ok && t.TaskNumber > 0 {
			tDisp = fmt.Sprintf("#%d", t.TaskNumber)
		}
		if a.TaskID != "" {
			byTask[a.TaskID] = append(byTask[a.TaskID], a.ID)
		}
		out = append(out, consoleArtifactView{
			ID:          a.ID,
			Category:    consoleArtifactCategory(a.Kind),
			Title:       firstNonEmptyConsole(strings.TrimSpace(a.Title), a.ID),
			Author:      firstNonEmptyConsole(strings.TrimSpace(role.Name), a.AuthorRoleID),
			UpdatedAt:   a.CreatedAt.UTC().Format(time.RFC3339),
			TaskID:      a.TaskID,
			TaskDisplay: tDisp,
			Excerpt:     firstNonEmptyConsole(strings.TrimSpace(a.Summary), "点击查看交付内容详情"),
			ExternalURL: strings.TrimSpace(a.ExternalURL),
			HasContent:  strings.TrimSpace(a.LocalPath) != "" || strings.TrimSpace(a.Summary) != "",
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt > out[j].UpdatedAt })
	return out, byTask
}

func buildConsoleDecisionViews(decisions []team.HumanDecision, roleMap map[string]team.Role, taskByID map[string]team.Task) ([]consoleDecisionView, map[string][]string) {
	out := make([]consoleDecisionView, 0, len(decisions))
	byTask := make(map[string][]string)
	for _, d := range decisions {
		if d.TaskID != "" {
			byTask[d.TaskID] = append(byTask[d.TaskID], d.ID)
		}
		role := roleMap[d.RequestedByRoleID]
		tDisp := ""
		if t, ok := taskByID[d.TaskID]; ok && t.TaskNumber > 0 {
			tDisp = fmt.Sprintf("#%d", t.TaskNumber)
		}
		st, stLabel := "pending", "待确认"
		if d.Status == team.DecisionDecided || d.Status == team.DecisionCanceled {
			st, stLabel = "resolved", "已确认"
			if d.Status == team.DecisionCanceled {
				stLabel = "已取消"
			}
		}
		resolvedAt := ""
		if !d.DecidedAt.IsZero() {
			resolvedAt = d.DecidedAt.UTC().Format(time.RFC3339)
		}
		out = append(out, consoleDecisionView{
			ID:           d.ID,
			Title:        firstNonEmptyConsole(strings.TrimSpace(d.Question), d.ID),
			Status:       st,
			StatusLabel:  stLabel,
			TaskID:       d.TaskID,
			TaskDisplay:  tDisp,
			AskedBy:      firstNonEmptyConsole(strings.TrimSpace(role.Name), d.RequestedByRoleID),
			ChosenOption: strings.TrimSpace(d.Decision),
			ResolvedAt:   resolvedAt,
			Context:      strings.TrimSpace(d.Context),
			Options:      parseDecisionOptions(d.OptionsJSON),
		})
	}
	return out, byTask
}

func parseDecisionOptions(raw string) []consoleDecisionOptionView {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return []consoleDecisionOptionView{}
	}
	var strList []string
	if err := json.Unmarshal([]byte(raw), &strList); err == nil && len(strList) > 0 {
		out := make([]consoleDecisionOptionView, 0, len(strList))
		for idx, item := range strList {
			out = append(out, consoleDecisionOptionView{
				Key:  fmt.Sprintf("选项 %d", idx+1),
				Name: strings.TrimSpace(item),
			})
		}
		return out
	}
	var objList []map[string]any
	if err := json.Unmarshal([]byte(raw), &objList); err == nil && len(objList) > 0 {
		out := make([]consoleDecisionOptionView, 0, len(objList))
		for idx, obj := range objList {
			key := firstNonEmptyConsole(fmt.Sprint(obj["key"]), fmt.Sprintf("选项 %d", idx+1))
			if key == "<nil>" {
				key = fmt.Sprintf("选项 %d", idx+1)
			}
			name := firstNonEmptyConsole(stringFromMap(obj, "label"), stringFromMap(obj, "name"), stringFromMap(obj, "title"), key)
			desc := firstNonEmptyConsole(stringFromMap(obj, "desc"), stringFromMap(obj, "description"))
			out = append(out, consoleDecisionOptionView{Key: key, Name: name, Desc: desc})
		}
		return out
	}
	return []consoleDecisionOptionView{}
}

func stringFromMap(m map[string]any, key string) string {
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

func buildConsoleMessagesAndThreads(messages []team.TeamMessage, roleMap map[string]team.Role, taskByID map[string]team.Task) (map[string][]consoleMessageView, []consoleMessageView) {
	threads := make(map[string][]consoleMessageView)
	feed := make([]consoleMessageView, 0, len(messages))
	for i := len(messages) - 1; i >= 0; i-- {
		m := messages[i]
		isHuman := strings.EqualFold(m.SenderType, "human") || strings.EqualFold(m.SenderType, "user")
		author := strings.TrimSpace(m.SenderName)
		roleLabel := ""
		if isHuman {
			if author == "" {
				author = "项目负责人"
			}
			roleLabel = "飞书群"
		} else {
			if role, ok := roleMap[m.SenderID]; ok {
				if author == "" {
					author = strings.TrimSpace(role.Name)
				}
				roleLabel = strings.TrimSpace(role.Archetype)
			}
			if author == "" {
				author = firstNonEmptyConsole(m.SenderID, "团队成员")
			}
		}
		var refs []string
		if m.TaskID != "" {
			if t, ok := taskByID[m.TaskID]; ok && t.TaskNumber > 0 {
				refs = append(refs, strconv.Itoa(t.TaskNumber))
			}
		}
		chName := "工作间"
		if m.Target == "" || m.Target == "#group" {
			chName = "主群"
		}
		msgView := consoleMessageView{
			ID:       m.ID,
			Seq:      m.Seq,
			Channel:  chName,
			Author:   author,
			Role:     roleLabel,
			IsHuman:  isHuman,
			TS:       m.CreatedAt.UTC().Format(time.RFC3339),
			Text:     strings.TrimSpace(m.Body),
			TaskRefs: refs,
		}
		feed = append(feed, msgView)
		if m.TaskID != "" {
			threads[m.TaskID] = append(threads[m.TaskID], msgView)
		}
	}
	for taskID := range threads {
		list := threads[taskID]
		for l, r := 0, len(list)-1; l < r; l, r = l+1, r-1 {
			list[l], list[r] = list[r], list[l]
		}
		threads[taskID] = list
	}
	return threads, feed
}

func buildConsoleTaskViews(
	tasks []team.Task,
	roleMap map[string]team.Role,
	artsByTask map[string][]string,
	decsByTask map[string][]string,
	runByTask map[string][]string,
	threadByTask map[string][]consoleMessageView,
) []consoleTaskView {
	out := make([]consoleTaskView, 0, len(tasks))
	for _, t := range tasks {
		st, stLabel := consoleTaskState(t.Status)
		role := roleMap[t.OwnerRoleID]
		displayID := t.ID
		if t.TaskNumber > 0 {
			displayID = strconv.Itoa(t.TaskNumber)
		}
		summary := firstNonEmptyConsole(strings.TrimSpace(t.ResultSummary), strings.TrimSpace(t.BlockedReason), firstNonEmptyLine(t.Description, 140))
		arts := artsByTask[t.ID]
		if arts == nil {
			arts = []string{}
		}
		decs := decsByTask[t.ID]
		if decs == nil {
			decs = []string{}
		}
		runIDs := runByTask[t.ID]
		if runIDs == nil {
			runIDs = []string{}
		}
		thread := threadByTask[t.ID]
		if thread == nil {
			thread = []consoleMessageView{}
		}
		out = append(out, consoleTaskView{
			ID:          t.ID,
			TaskNumber:  t.TaskNumber,
			DisplayID:   displayID,
			Title:       firstNonEmptyConsole(strings.TrimSpace(t.Title), "#"+displayID),
			Summary:     summary,
			Status:      st,
			StatusLabel: stLabel,
			Priority:    "常规",
			OwnerID:     t.OwnerRoleID,
			OwnerName:   firstNonEmptyConsole(strings.TrimSpace(role.Name), t.OwnerRoleID),
			OwnerRole:   strings.TrimSpace(role.Archetype),
			UpdatedAt:   t.UpdatedAt.UTC().Format(time.RFC3339),
			ArtifactIDs: arts,
			DecisionIDs: decs,
			RunIDs:      runIDs,
			Thread:      thread,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt > out[j].UpdatedAt })
	return out
}

func consoleProjectState(st team.ProjectStatus, activeMembers, openTasks int) (string, string) {
	if st == team.ProjectPaused {
		return "paused", "已暂停"
	}
	if activeMembers > 0 || openTasks > 0 {
		return "running", "运行中"
	}
	return "idle", "空闲"
}

func consoleTaskState(st team.TaskStatus) (string, string) {
	switch st {
	case team.TaskRunning:
		return "running", "进行中"
	case team.TaskReview:
		return "attention", "待验收"
	case team.TaskWaitingHuman, team.TaskWaitingNode, team.TaskFailed:
		return "blocked", "已阻塞"
	case team.TaskDone, team.TaskCanceled:
		if st == team.TaskCanceled {
			return "done", "已取消"
		}
		return "done", "已完成"
	default:
		return "idle", "未开始"
	}
}

func consoleRunState(st team.RunStatus) string {
	switch st {
	case team.RunStarting, team.RunRunning, team.RunStopping:
		return "running"
	case team.RunFailed:
		return "blocked"
	default:
		return "done"
	}
}

func consoleRunStateLabel(st team.RunStatus) string {
	switch st {
	case team.RunStarting:
		return "启动中"
	case team.RunRunning:
		return "运行中"
	case team.RunStopping:
		return "停止中"
	case team.RunFailed:
		return "异常结束"
	case team.RunCanceled:
		return "已取消"
	default:
		return "已完成"
	}
}

func consoleArtifactCategory(kind team.ArtifactKind) string {
	switch kind {
	case team.ArtifactReport:
		return "验收报告"
	case team.ArtifactDoc:
		return "方案文档"
	case team.ArtifactPatch:
		return "变更记录"
	default:
		return "交付文件"
	}
}

func consoleRunTitle(run team.AgentRun, taskNumber int, taskTitle string) string {
	if taskNumber > 0 && strings.TrimSpace(taskTitle) != "" {
		return fmt.Sprintf("#%d %s", taskNumber, strings.TrimSpace(taskTitle))
	}
	if taskNumber > 0 {
		return fmt.Sprintf("任务 #%d 执行", taskNumber)
	}
	return "团队协同处理"
}

func firstTimeString(primary, fallback time.Time) string {
	if !primary.IsZero() {
		return primary.UTC().Format("15:04:05")
	}
	if !fallback.IsZero() {
		return fallback.UTC().Format("15:04:05")
	}
	return ""
}

func firstNonEmptyConsole(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func firstNonEmptyLine(text string, maxRunes int) string {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		runes := []rune(line)
		if maxRunes > 0 && len(runes) > maxRunes {
			return string(runes[:maxRunes]) + "…"
		}
		return line
	}
	return ""
}

func maxIntConsole(a, b int) int {
	if a > b {
		return a
	}
	return b
}
