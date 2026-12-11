package team

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

func TestResumedSessionPromptIsSlimAndKeepsEssentials(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	proj, lead, eng := seedTestProject(t, store)
	proj.WorkspaceRoot = "/tmp/repo-main"
	proj.SeedObjectID = "obj_seed_1"
	_, _ = store.PutMemory(ctx, Memory{
		Scope:   MemoryScopeProject,
		ScopeID: proj.ID,
		Key:     "legacy-rule",
		Content: "Do not hardcode ports",
		Version: 1,
	})
	if _, err := store.PublishArtifact(ctx, Artifact{
		ProjectID:    proj.ID,
		AuthorRoleID: lead.ID,
		Kind:         ArtifactDoc,
		Title:        "Spec",
		Summary:      "Full architectural spec",
	}); err != nil {
		t.Fatalf("PublishArtifact: %v", err)
	}

	ws := t.TempDir()
	_ = os.WriteFile(filepath.Join(ws, ".workspacestatus"), []byte("DIRTY REPO"), 0o644)

	longDesc := strings.Repeat("需要修复直播播放器的异常状态切换和回放逻辑。", 20)
	task := &Task{
		ID:              "task_1",
		TaskNumber:      7,
		ProjectID:       proj.ID,
		Title:           "Repair IPTV playback",
		Status:          TaskRunning,
		SpecVersion:     2,
		GitBranch:       "team/proj/task-7",
		ThreadRootMsgID: "om_root_7",
		Description:     longDesc,
	}
	msg := InboxMessage{
		FromActor:   lead.Name,
		SourceMsgID: "om_trig_1",
		Content:     "请先跑真机验证。",
	}
	workroom := []TeamMessage{{
		ID:         "msg_w1",
		ProjectID:  proj.ID,
		Target:     "#group:#7",
		SenderName: lead.Name,
		Body:       "已补充真机环境 IP",
	}}
	roster := []RosterMemberInfo{
		{Role: lead, MemberStatus: MemberActive},
		{Role: eng, MemberStatus: MemberActive},
	}

	fresh, err := BuildRunPromptWithOptions(ctx, store, proj, eng, task, msg, RunPromptOptions{
		Roster:           roster,
		TeamHomeDir:      t.TempDir(),
		WakeBriefing:     "## Wake Briefing\nfresh summary",
		WorkroomMessages: workroom,
		WorktreePath:     ws,
		GitBranch:        "team/proj/task-7",
	})
	if err != nil {
		t.Fatalf("fresh BuildRunPromptWithOptions: %v", err)
	}
	for _, want := range []string{"## 你的身份", "## 当前项目", "## 同项目活跃成员", "## 生效记忆与约定", "## 最近交付物", "## 执行提醒"} {
		if !strings.Contains(fresh, want) {
			t.Fatalf("expected fresh prompt to include %q", want)
		}
	}

	resumed, err := BuildRunPromptWithOptions(ctx, store, proj, eng, task, msg, RunPromptOptions{
		IsResumedSession:      true,
		StandingRefreshPrompt: "## 3. 本项目同事花名册\n- `qa` | QA",
		Roster:                roster,
		TeamHomeDir:           t.TempDir(),
		WakeBriefing:          "## Wake Briefing\nidle resume",
		WorkroomMessages:      workroom,
		WorktreePath:          ws,
		GitBranch:             "team/proj/task-7",
	})
	if err != nil {
		t.Fatalf("resumed BuildRunPromptWithOptions: %v", err)
	}
	for _, omit := range []string{"## 你的身份", "## 当前项目", "## 同项目活跃成员", "## 生效记忆与约定", "## 最近交付物", "## 执行提醒", "非 Git 资料快照模式"} {
		if strings.Contains(resumed, omit) {
			t.Fatalf("expected resumed prompt to omit %q, got:\n%s", omit, resumed)
		}
	}
	for _, keep := range []string{
		"<standing-instructions-update>",
		"当前隔离工作区:",
		"team/proj/task-7",
		"## Wake Briefing",
		"## 当前任务 (Spec v2)",
		"完整要求见 `teamctl task view --task #7`",
		"### 任务工作间近期动态 (`#group:#7`)",
		"已补充真机环境 IP",
		"## 触发消息",
		"请先跑真机验证。",
	} {
		if !strings.Contains(resumed, keep) {
			t.Fatalf("expected resumed prompt to keep %q, got:\n%s", keep, resumed)
		}
	}
}

func TestStandingPromptPrecedenceSubagentAndDeltaRefresh(t *testing.T) {
	store := openTestStore(t)
	proj, lead, eng := seedTestProject(t, store)
	proj.HandbookContent = "必须走真实设备验收"
	roster := []RosterMemberInfo{
		{Role: lead, MemberStatus: MemberActive},
		{Role: eng, MemberStatus: MemberActive},
	}

	full := BuildStandingPromptWithRoleKit(proj, lead, roster, nil, t.TempDir(), "")
	for _, want := range []string{"## 1.2 守则适用优先级", "本地子代理 vs 团队派单", "Stay Reachable"} {
		if !strings.Contains(full, want) {
			t.Fatalf("expected standing prompt to contain %q", want)
		}
	}

	th := t.TempDir()
	now := time.Now().UTC()
	d1 := BuildStandingPromptDigest(proj, eng, roster, nil, th, "")
	CommitStandingPromptDigest(th, "sess-delta-1", d1, now)

	// Roster-only change emits only the roster section without repeating ## 4. teamctl.
	qa := Role{ID: "qa", Name: "测试", Backend: "codex", Archetype: "verify-gate"}
	roster2 := append(append([]RosterMemberInfo(nil), roster...), RosterMemberInfo{Role: qa, MemberStatus: MemberActive})
	d2 := BuildStandingPromptDigest(proj, eng, roster2, nil, th, "")
	deltaRoster, changed := ComputeStandingRefreshDelta(th, "sess-delta-1", d2)
	if !changed {
		t.Fatal("expected roster change to trigger delta refresh")
	}
	if !strings.Contains(deltaRoster, "测试") || strings.Contains(deltaRoster, "## 4. `teamctl`") || strings.Contains(deltaRoster, "必须走真实设备验收") {
		t.Fatalf("expected compact roster-only delta, got:\n%s", deltaRoster)
	}
	CommitStandingPromptDigest(th, "sess-delta-1", d2, now.Add(time.Minute))

	// Handbook-only change emits only handbook section.
	proj2 := proj
	proj2.HandbookContent = "补充：验收前先跑 git sync"
	d3 := BuildStandingPromptDigest(proj2, eng, roster2, nil, th, "")
	deltaHB, changed := ComputeStandingRefreshDelta(th, "sess-delta-1", d3)
	if !changed {
		t.Fatal("expected handbook change to trigger delta refresh")
	}
	if !strings.Contains(deltaHB, "补充：验收前先跑 git sync") || strings.Contains(deltaHB, "## 4. `teamctl`") || strings.Contains(deltaHB, "## 3. 本项目同事花名册") {
		t.Fatalf("expected compact handbook-only delta, got:\n%s", deltaHB)
	}
	CommitStandingPromptDigest(th, "sess-delta-1", d3, now.Add(2*time.Minute))

	// Core instruction change falls back to full standing prompt.
	engRenamed := eng
	engRenamed.Responsibilities = "新的核心职责边界"
	d4 := BuildStandingPromptDigest(proj2, engRenamed, roster2, nil, th, "")
	deltaCore, changed := ComputeStandingRefreshDelta(th, "sess-delta-1", d4)
	if !changed {
		t.Fatal("expected core change to trigger full standing refresh")
	}
	if !strings.Contains(deltaCore, "## 4. `teamctl`") || !strings.Contains(deltaCore, "新的核心职责边界") {
		t.Fatalf("expected full standing prompt on core change, got:\n%s", deltaCore)
	}
	if strings.Contains(d1.CorePrompt, "teamctl workspace enable-git") || strings.Contains(d1.CorePrompt, "teamctl commit request") || !strings.Contains(d1.CorePrompt, "输出防爆纪律") {
		t.Fatalf("expected non-leader CorePrompt to omit leader-only commands and include output hygiene:\n%s", d1.CorePrompt)
	}
	leadDigest := BuildStandingPromptDigest(proj, Role{ID: "lead", Name: "负责人", IsLeader: true, Backend: "codex"}, roster2, nil, th, "")
	if !strings.Contains(leadDigest.CorePrompt, "teamctl workspace enable-git") {
		t.Fatalf("expected leader CorePrompt to include enable-git:\n%s", leadDigest.CorePrompt)
	}

	// Concurrent taskIsolated sessions sharing one teamHomeDir must track delta refreshes independently per sessionID.
	sharedHome := t.TempDir()
	CommitStandingPromptDigest(sharedHome, "sess-task-a", d1, now)
	CommitStandingPromptDigest(sharedHome, "sess-task-b", d1, now)

	// Task A receives handbook update -> unchanged on next turn -> Task B still receives its own delta once.
	deltaA1, chA1 := ComputeStandingRefreshDelta(sharedHome, "sess-task-a", d3)
	if !chA1 || !strings.Contains(deltaA1, "补充：验收前先跑 git sync") {
		t.Fatalf("expected task A session to receive handbook delta, got changed=%v %q", chA1, deltaA1)
	}
	CommitStandingPromptDigest(sharedHome, "sess-task-a", d3, now.Add(time.Minute))
	if _, chA2 := ComputeStandingRefreshDelta(sharedHome, "sess-task-a", d3); chA2 {
		t.Fatal("expected 0-byte delta on unchanged resumed turn for task A")
	}

	deltaB1, chB1 := ComputeStandingRefreshDelta(sharedHome, "sess-task-b", d3)
	if !chB1 || !strings.Contains(deltaB1, "补充：验收前先跑 git sync") {
		t.Fatalf("expected task B session to still receive its own handbook delta, got changed=%v %q", chB1, deltaB1)
	}
	CommitStandingPromptDigest(sharedHome, "sess-task-b", d3, now.Add(2*time.Minute))
	if d3.CorePrompt == "" || strings.Contains(d3.CorePrompt, "补充：验收前先跑 git sync") {
		t.Fatalf("expected CorePrompt to stay static without handbook, got:\n%s", d3.CorePrompt)
	}
}

func TestPromptMemorySectionDedupsAndCaps(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	proj, _, eng := seedTestProject(t, store)

	// PutMemory revokes prior versions, and we also verify multi-entry capping & truncation.
	for i := 1; i <= 25; i++ {
		content := fmt.Sprintf("rule %d", i)
		if i == 25 {
			content = strings.Repeat("长规则内容", 120)
		}
		_, err := store.PutMemory(ctx, Memory{
			Scope:   MemoryScopeProject,
			ScopeID: proj.ID,
			Key:     fmt.Sprintf("k-%02d", i),
			Content: content,
		})
		if err != nil {
			t.Fatalf("PutMemory %d: %v", i, err)
		}
	}
	// Duplicate key with newer version keeps latest only.
	_, err := store.PutMemory(ctx, Memory{
		Scope:   MemoryScopeProject,
		ScopeID: proj.ID,
		Key:     "k-24",
		Content: "updated k-24 rule",
	})
	if err != nil {
		t.Fatalf("update k-24: %v", err)
	}

	sec, err := buildPromptMemorySection(ctx, store, proj.ID, eng.ID)
	if err != nil {
		t.Fatalf("buildPromptMemorySection: %v", err)
	}
	if !strings.Contains(sec, "updated k-24 rule") {
		t.Fatalf("expected latest k-24 rule, got:\n%s", sec)
	}
	if !strings.Contains(sec, "完整内容见 `teamctl memory get") {
		t.Fatalf("expected long memory truncation notice, got:\n%s", sec)
	}
	if !strings.Contains(sec, "条生效记忆已折叠") {
		t.Fatalf("expected capped memory overflow notice, got:\n%s", sec)
	}
}

func TestTrySteerActiveRoleForTaskRespectsCompactionAndTaskTarget(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	proj, _, eng := seedTestProject(t, store)
	rt := &trackTaskAwareSteerMock{}
	coord := NewCoordinator(store, nil, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), rt, CoordinatorConfig{
		StateDir: t.TempDir(),
	})

	coord.mu.Lock()
	coord.activeRuns["run-a"] = &activeRunHandle{
		run:     AgentRun{ID: "run-a", ProjectID: proj.ID, RoleID: eng.ID, TaskID: "task-a"},
		backend: agentproto.BackendCodex,
	}
	coord.activeRuns["run-b"] = &activeRunHandle{
		run:        AgentRun{ID: "run-b", ProjectID: proj.ID, RoleID: eng.ID, TaskID: "task-b"},
		backend:    agentproto.BackendCodex,
		compacting: true,
	}
	coord.mu.Unlock()

	if coord.TrySteerActiveRoleForTask(ctx, proj.ID, eng.ID, "task-b", "please check B") {
		t.Fatal("expected TrySteerActiveRoleForTask to return false while task-b is compacting")
	}
	if !coord.TrySteerActiveRoleForTask(ctx, proj.ID, eng.ID, "task-a", "please check A") {
		t.Fatal("expected TrySteerActiveRoleForTask to steer non-compacting task-a")
	}
	steers := rt.snapshotSteers()
	if len(steers) != 1 || steers[0].taskID != "task-a" || steers[0].prompt != "please check A" {
		t.Fatalf("expected steer targeted to task-a, got %+v", steers)
	}

	// Runtime returning ErrCarrierCompacting also returns false cleanly and marks handle.compacting.
	rt.muSteer.Lock()
	rt.compacting = true
	rt.muSteer.Unlock()
	if coord.TrySteerActiveRoleForTask(ctx, proj.ID, eng.ID, "task-a", "during compaction") {
		t.Fatal("expected ErrCarrierCompacting to return false")
	}
	coord.mu.Lock()
	marked := coord.activeRuns["run-a"].compacting
	coord.mu.Unlock()
	if !marked {
		t.Fatal("expected handle.compacting to be marked true on ErrCarrierCompacting")
	}
}

func TestAllRolesStandingPromptIncludesCompactionSafetyAndMemoryBoundary(t *testing.T) {
	store := openTestStore(t)
	proj, lead, eng := seedTestProject(t, store)
	qa := Role{ID: "qa", Name: "测试", Backend: "codex", Archetype: "verify-gate", ReviewerIsolation: true}
	roster := []RosterMemberInfo{
		{Role: lead, MemberStatus: MemberActive},
		{Role: eng, MemberStatus: MemberActive},
		{Role: qa, MemberStatus: MemberActive},
	}

	for _, r := range []Role{eng, qa} {
		sp := BuildStandingPromptWithRoleKit(proj, r, roster, nil, t.TempDir(), "")
		for _, want := range []string{"Compaction safety & 记忆落盘边界", "Active Context", "严禁写入外层角色级 `MEMORY.md`"} {
			if !strings.Contains(sp, want) {
				t.Fatalf("expected non-leader role %s standing prompt to include %q", r.ID, want)
			}
		}
	}
}

func TestStartupMemoryIndexAttributesCompleteAndShown(t *testing.T) {
	smallDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(smallDir, "MEMORY.md"), []byte("# Memory\n- item 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	small := ReadStartupMemoryIndex(smallDir)
	if !strings.Contains(small, `complete="true"`) || !strings.Contains(small, `note="no need to re-read MEMORY.md unless you change it"`) {
		t.Fatalf("expected complete=\"true\" and no-reread note for small MEMORY.md, got:\n%s", small)
	}

	bigDir := t.TempDir()
	var lines []string
	for i := 1; i <= 215; i++ {
		lines = append(lines, fmt.Sprintf("- entry %d", i))
	}
	if err := os.WriteFile(filepath.Join(bigDir, "MEMORY.md"), []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	big := ReadStartupMemoryIndex(bigDir)
	if !strings.Contains(big, `shown="first `) || !strings.Contains(big, `note="read MEMORY.md for the rest"`) || !strings.Contains(big, "[memory-index truncated:") {
		t.Fatalf("expected truncated shown attributes and factual footer, got:\n%s", big)
	}
}

func TestStandingLedgerUpdatesSessionIDOnBinding(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	proj, _, eng := seedTestProject(t, store)
	stateDir := t.TempDir()
	rt := &trackTaskAwareSteerMock{}
	coord := NewCoordinator(store, nil, NewWorkspaceManager(stateDir), NewTokenRegistry(), rt, CoordinatorConfig{
		StateDir: stateDir,
	})

	if _, _, err := store.EnqueueInbox(ctx, InboxMessage{
		DedupKey:     "ledger:bind:1",
		ProjectID:    proj.ID,
		TargetRoleID: eng.ID,
		Content:      "fresh launch",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := coord.DispatchOnce(ctx); err != nil {
		t.Fatal(err)
	}
	homeDir := ProjectRoleHomeDir(stateDir, proj.ID, eng.ID)
	ledgerPath := filepath.Join(homeDir, standingPromptLedgerFile)

	runID := rt.launches[0].RunID
	coord.RecordRunBinding(ctx, runID, "sess-bound-real-1", "turn-1")

	raw, err := os.ReadFile(ledgerPath)
	if err != nil {
		t.Fatalf("expected ledger written after RecordRunBinding: %v", err)
	}
	var rec standingPromptRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatalf("unmarshal ledger: %v", err)
	}
	if rec.SessionID != "sess-bound-real-1" || rec.PromptHash == "" || rec.CoreHash == "" {
		t.Fatalf("expected populated sessionId and hashes, got %+v", rec)
	}
}
