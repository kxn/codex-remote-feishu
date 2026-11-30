package team

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	previewpkg "github.com/kxn/codex-remote-feishu/internal/adapter/feishu/preview"
)

type stubTeamPreviewer struct {
	mu      sync.Mutex
	calls   []previewpkg.FinalBlockPreviewRequest
	rewrite func(context.Context, previewpkg.FinalBlockPreviewRequest) (previewpkg.FinalBlockPreviewResult, error)
}

func (s *stubTeamPreviewer) RewriteFinalBlock(ctx context.Context, req previewpkg.FinalBlockPreviewRequest) (previewpkg.FinalBlockPreviewResult, error) {
	s.mu.Lock()
	s.calls = append(s.calls, req)
	fn := s.rewrite
	s.mu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	return previewpkg.FinalBlockPreviewResult{Block: req.Block}, nil
}

func (s *stubTeamPreviewer) snapshotCalls() []previewpkg.FinalBlockPreviewRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]previewpkg.FinalBlockPreviewRequest(nil), s.calls...)
}

type fakeTeamDriveAPI struct {
	mu            sync.Mutex
	nextFolder    int
	nextFile      int
	uploadCount   int
	uploadedNames []string
	granted       []previewpkg.Principal
}

func (f *fakeTeamDriveAPI) CreateFolder(_ context.Context, name, parentToken string) (previewpkg.RemoteNode, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextFolder++
	tok := fmt.Sprintf("fld_%d", f.nextFolder)
	return previewpkg.RemoteNode{
		Token: tok,
		URL:   "https://feishu.example/drive/folder/" + tok,
		Type:  previewpkg.FolderType,
		Name:  name,
	}, nil
}

func (f *fakeTeamDriveAPI) UploadFile(_ context.Context, parentToken, fileName string, content []byte) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextFile++
	f.uploadCount++
	f.uploadedNames = append(f.uploadedNames, fileName)
	return fmt.Sprintf("doc_%d", f.nextFile), nil
}

func (f *fakeTeamDriveAPI) QueryMetaURL(_ context.Context, token, docType string) (string, error) {
	return "https://feishu.example/docx/" + token, nil
}

func (f *fakeTeamDriveAPI) GrantPermission(_ context.Context, token, docType string, principal previewpkg.Principal) error {
	f.mu.Lock()
	f.granted = append(f.granted, principal)
	f.mu.Unlock()
	return nil
}

func (f *fakeTeamDriveAPI) DeleteFile(context.Context, string, string) error {
	return nil
}

func (f *fakeTeamDriveAPI) ListFiles(context.Context, string) ([]previewpkg.RemoteNode, error) {
	return nil, nil
}

func (f *fakeTeamDriveAPI) ListPermissionMembers(context.Context, string, string) (map[string]bool, error) {
	return map[string]bool{}, nil
}

func writeTeamTestFile(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

func setupPreviewTeamEnv(t *testing.T) (context.Context, *Store, *WorkspaceManager, Project, Role, Role, Task, string) {
	t.Helper()
	ctx := context.Background()
	stateDir := t.TempDir()
	store, err := OpenStore(filepath.Join(stateDir, "team.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	workspaces := NewWorkspaceManager(stateDir)

	leader, err := store.UpsertRole(ctx, Role{
		ID: "role_leader", Name: "总管", IsLeader: true, Backend: "codex", GatewayID: "gw-lead",
	})
	if err != nil {
		t.Fatal(err)
	}
	designer, err := store.UpsertRole(ctx, Role{
		ID: "role_design", Name: "设计", Backend: "claude", GatewayID: "gw-design",
	})
	if err != nil {
		t.Fatal(err)
	}
	proj, err := store.CreateProject(ctx, Project{
		Name:         "健康记录 App",
		ChatID:       "oc_team_preview",
		LeaderRoleID: leader.ID,
		OwnerOpenID:  "ou_owner_1",
	})
	if err != nil {
		t.Fatal(err)
	}
	designerWS, err := workspaces.EnsureMemberWorkspace(ctx, proj, designer.ID)
	if err != nil {
		t.Fatal(err)
	}
	leaderWS, err := workspaces.EnsureMemberWorkspace(ctx, proj, leader.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertProjectMember(ctx, ProjectMember{
		ProjectID: proj.ID, RoleID: leader.ID, WorktreePath: leaderWS, Status: MemberActive,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertProjectMember(ctx, ProjectMember{
		ProjectID: proj.ID, RoleID: designer.ID, WorktreePath: designerWS, Status: MemberActive,
	}); err != nil {
		t.Fatal(err)
	}
	taskWT := filepath.Join(stateDir, "task-wt-1")
	if err := os.MkdirAll(taskWT, 0o755); err != nil {
		t.Fatal(err)
	}
	task, _, err := store.CreateTask(ctx, CreateTaskRequest{
		ProjectID:   proj.ID,
		Title:       "首版 UI/UX 基准设计",
		Description: "设计稿",
		OwnerRoleID: designer.ID,
		FromActor:   "role:" + leader.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateTaskWorkspace(ctx, task.ID, taskWT, "team/proj/task-1"); err != nil {
		t.Fatal(err)
	}
	task, err = store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	return ctx, store, workspaces, proj, leader, designer, task, designerWS
}

func TestTeamOutboxDecisionSummaryArtifactTaskCardsAndSafetyGuards(t *testing.T) {
	ctx, store, workspaces, proj, leader, designer, task, designerWS := setupPreviewTeamEnv(t)

	specFile := writeTeamTestFile(t, filepath.Join(designerWS, "docs", "spec.md"), "# UI Spec\n")
	wtReport := writeTeamTestFile(t, filepath.Join(task.WorktreePath, "reports", "audit.md"), "# Audit\n")
	outsideFile := writeTeamTestFile(t, filepath.Join(t.TempDir(), "secret.md"), "# Secret\n")

	gw := &fakeMultiBotFeishuGateway{}
	driveAPI := &fakeTeamDriveAPI{}
	previewer := previewpkg.NewDriveMarkdownPreviewer(driveAPI, previewpkg.MarkdownPreviewConfig{
		GatewayID: leader.GatewayID,
		StatePath: filepath.Join(t.TempDir(), "preview-state.json"),
	})
	sender := NewFeishuOutboxSender(gw).ConfigureCardPreview(FeishuOutboxPreviewOptions{
		Previewer:  previewer,
		Store:      store,
		Workspaces: workspaces,
	})
	outbox := NewOutboxWorker(store, sender, OutboxConfig{OnSent: NewTeamOutboxSentHook(store)})

	// 1. Decision card referencing designer's relative doc, outside path, and missing local link.
	decPayload := marshalOutboxCardPayload(outboxCardPayload{
		DecisionID:    "dec_1",
		DecisionKind:  "decision",
		Question:      "是否批准规格？",
		Options:       []string{"批准", "修改"},
		Context:       "规格：`docs/spec.md`\n缺失：[缺文件](docs/missing.md)\n越界：`" + outsideFile + "`",
		TaskID:        task.ID,
		TaskNumber:    task.TaskNumber,
		RoleID:        designer.ID,
		RoleName:      designer.Name,
		MentionOpenID: proj.OwnerOpenID,
	})
	if _, err := store.CreateDecision(ctx, HumanDecision{
		ID:                "dec_1",
		ProjectID:         proj.ID,
		TaskID:            task.ID,
		RequestedByRoleID: designer.ID,
		DecisionKind:      "decision",
		Question:          "是否批准规格？",
		TargetUserOpenID:  proj.OwnerOpenID,
	}, OutboxItem{
		GatewayID:   designer.GatewayID,
		ChatID:      proj.ChatID,
		MsgKind:     OutboxKindCard,
		PayloadJSON: decPayload,
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Leader summary card with >5 tables + cross-role doc refs (task worktree + designer workspace).
	var tablesBuf strings.Builder
	for i := 1; i <= 6; i++ {
		fmt.Fprintf(&tablesBuf, "| A%d | B%d |\n| --- | --- |\n| 1 | 2 |\n\n", i, i)
	}
	summaryBody := fmt.Sprintf("总结：请看 `%s` 与 `reports/audit.md`\n\n%s", specFile, tablesBuf.String())
	if _, err := store.EnqueueOutbox(ctx, OutboxItem{
		GatewayID: leader.GatewayID,
		ChatID:    proj.ChatID,
		MsgKind:   OutboxKindCard,
		PayloadJSON: marshalOutboxCardPayload(outboxCardPayload{
			Title:         "总管总结",
			Body:          summaryBody,
			Theme:         "final",
			RoleID:        leader.ID,
			RoleName:      leader.Name,
			MentionOpenID: proj.OwnerOpenID,
		}),
	}); err != nil {
		t.Fatal(err)
	}

	// 3. Artifact card & Task anchor update card.
	if _, err := store.EnqueueOutbox(ctx, OutboxItem{
		GatewayID: designer.GatewayID,
		ChatID:    proj.ChatID,
		MsgKind:   OutboxKindCard,
		PayloadJSON: marshalOutboxCardPayload(outboxCardPayload{
			ArtifactID: "art_1",
			DecisionID: "dec_art_1",
			Title:      "设计规格",
			Version:    1,
			Summary:    "详情见 `docs/spec.md`",
			RoleID:     designer.ID,
			RoleName:   designer.Name,
			TaskID:     task.ID,
			TaskNumber: task.TaskNumber,
		}),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnqueueOutbox(ctx, OutboxItem{
		GatewayID: leader.GatewayID,
		ChatID:    proj.ChatID,
		MsgKind:   OutboxKindUpdateCard,
		PayloadJSON: marshalOutboxCardPayload(outboxCardPayload{
			MessageID:      "om_anchor_1",
			WorkroomTaskID: task.ID,
			TaskNumber:     task.TaskNumber,
			Title:          task.Title,
			Status:         string(TaskDone),
			OwnerRoleID:    designer.ID,
			OwnerName:      designer.Name,
			ResultSummary:  "已交付 `docs/spec.md`",
		}),
	}); err != nil {
		t.Fatal(err)
	}

	// 4. Plain text item must NOT be rewritten with Markdown links.
	if _, err := store.EnqueueOutbox(ctx, OutboxItem{
		GatewayID:   designer.GatewayID,
		ChatID:      proj.ChatID,
		MsgKind:     OutboxKindText,
		PayloadJSON: `{"text":"纯文本提及 docs/spec.md"}`,
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := outbox.DrainOnce(ctx); err != nil {
		t.Fatalf("DrainOnce: %v", err)
	}

	ops := gw.snapshotOps()
	if len(ops) != 5 {
		t.Fatalf("expected 5 gateway ops, got %d", len(ops))
	}

	// Check decision card: spec rewritten, missing neutralized, outside kept raw, buttons/form preserved.
	decOp := ops[0]
	if !strings.Contains(decOp.CardBody, "[docs/spec.md](https://feishu.example/docx/doc_1)") {
		t.Fatalf("expected decision card spec link rewritten, got %q", decOp.CardBody)
	}
	if !strings.Contains(decOp.CardBody, "缺文件 (`docs/missing.md`)") || strings.Contains(decOp.CardBody, "[缺文件](docs/missing.md)") {
		t.Fatalf("expected unresolved local link neutralized, got %q", decOp.CardBody)
	}
	if strings.Contains(decOp.CardBody, "](https://feishu.example/docx/doc_3)") || !strings.Contains(decOp.CardBody, "`"+outsideFile+"`") {
		t.Fatalf("expected outside file not uploaded, got %q", decOp.CardBody)
	}
	rawDecElems, _ := json.Marshal(decOp.CardElements)
	if !strings.Contains(string(rawDecElems), `"tag":"form"`) || !strings.Contains(string(rawDecElems), "批准") {
		t.Fatalf("expected decision buttons and form preserved, got %s", string(rawDecElems))
	}

	// Check Leader summary card: cross-role specFile + task worktree report rewritten, 6th table fenced.
	sumOp := ops[1]
	if !strings.Contains(sumOp.CardBody, "](https://feishu.example/docx/") || !strings.Contains(sumOp.CardBody, "[reports/audit.md](https://feishu.example/docx/") {
		t.Fatalf("expected cross-role files rewritten in summary card, got %q", sumOp.CardBody)
	}
	if !strings.Contains(sumOp.CardBody, "```text\n| A6 | B6 |") {
		t.Fatalf("expected 6th table overflowed to fenced text block, got %q", sumOp.CardBody)
	}

	// Check artifact card (same gw-design scope -> reuses doc_1) & task anchor update card (same gw-lead scope -> reuses doc_2).
	if !strings.Contains(ops[2].CardBody, "[docs/spec.md](https://feishu.example/docx/doc_1)") {
		t.Fatalf("expected artifact card to reuse gw-design cached doc_1, got %q", ops[2].CardBody)
	}
	if ops[3].Kind != feishu.OperationUpdateCard || !strings.Contains(ops[3].CardBody, "[docs/spec.md](https://feishu.example/docx/doc_2)") {
		t.Fatalf("expected task anchor update card to reuse gw-lead cached doc_2, got %#v", ops[3])
	}

	// Check plain text item untouched.
	if ops[4].Kind != feishu.OperationSendText || ops[4].Text != "纯文本提及 docs/spec.md" {
		t.Fatalf("expected plain text untouched, got %#v", ops[4])
	}

	// Check per-gateway content-hash cache reuse:
	// - gw-design uploaded spec.md once (doc_1), reused across decision card & artifact card.
	// - gw-lead uploaded spec.md once (doc_2), reused across summary card & task anchor card, plus audit.md (doc_3).
	if driveAPI.uploadCount != 3 {
		t.Fatalf("expected 3 Drive uploads (per-gateway dedup for spec.md + %s), got %d (%v)", wtReport, driveAPI.uploadCount, driveAPI.uploadedNames)
	}
	// Check openchat + openid permissions were granted.
	var hasChat, hasOwner bool
	for _, p := range driveAPI.granted {
		if p.MemberType == "openchat" && p.MemberID == proj.ChatID {
			hasChat = true
		}
		if p.MemberType == "openid" && p.MemberID == proj.OwnerOpenID {
			hasOwner = true
		}
	}
	if !hasChat || !hasOwner {
		t.Fatalf("expected permissions for chat and owner, got %+v", driveAPI.granted)
	}
}

func TestTeamOutboxSecondChancePatchAndRaceGuards(t *testing.T) {
	t.Run("timeout schedules second-chance update_card preserving buttons and form", func(t *testing.T) {
		ctx, store, workspaces, proj, _, designer, task, _ := setupPreviewTeamEnv(t)
		gw := &fakeMultiBotFeishuGateway{}
		patchedCh := make(chan feishu.Operation, 1)
		baseApply := gw.Apply
		_ = baseApply

		patchAwareGW := &callbackSpyGateway{
			inner: gw,
			onUpdate: func(op feishu.Operation) {
				select {
				case patchedCh <- op:
				default:
				}
			},
		}

		var attempt int
		var mu sync.Mutex
		previewer := &stubTeamPreviewer{
			rewrite: func(_ context.Context, req previewpkg.FinalBlockPreviewRequest) (previewpkg.FinalBlockPreviewResult, error) {
				mu.Lock()
				attempt++
				cur := attempt
				mu.Unlock()
				if cur == 1 {
					return previewpkg.FinalBlockPreviewResult{Block: req.Block}, context.DeadlineExceeded
				}
				next := req.Block
				next.Text = strings.ReplaceAll(next.Text, "`docs/spec.md`", "[docs/spec.md](https://feishu.example/docx/doc_retry)")
				return previewpkg.FinalBlockPreviewResult{Block: next}, nil
			},
		}

		sender := NewFeishuOutboxSender(patchAwareGW).ConfigureCardPreview(FeishuOutboxPreviewOptions{
			Previewer:           previewer,
			Store:               store,
			Workspaces:          workspaces,
			PreviewTimeout:      time.Second,
			SecondChanceTimeout: 2 * time.Second,
			ApplyTimeout:        2 * time.Second,
		})
		if _, err := store.CreateDecision(ctx, HumanDecision{
			ID: "dec_retry", ProjectID: proj.ID, TaskID: task.ID, RequestedByRoleID: designer.ID,
			DecisionKind: "decision", Question: "批准吗？", TargetUserOpenID: proj.OwnerOpenID,
		}, OutboxItem{
			GatewayID: designer.GatewayID,
			ChatID:    proj.ChatID,
			MsgKind:   OutboxKindCard,
			PayloadJSON: marshalOutboxCardPayload(outboxCardPayload{
				DecisionID: "dec_retry", DecisionKind: "decision", Question: "批准吗？",
				Options: []string{"批准", "调整"}, Context: "查看 `docs/spec.md`",
				TaskID: task.ID, RoleID: designer.ID, MentionOpenID: proj.OwnerOpenID,
			}),
		}); err != nil {
			t.Fatal(err)
		}
		outbox := NewOutboxWorker(store, sender, OutboxConfig{OnSent: NewTeamOutboxSentHook(store)})
		if _, err := outbox.DrainOnce(ctx); err != nil {
			t.Fatal(err)
		}
		select {
		case patchOp := <-patchedCh:
			if patchOp.Kind != feishu.OperationUpdateCard || patchOp.MessageID == "" {
				t.Fatalf("expected valid UpdateCard patch, got %+v", patchOp)
			}
			if !strings.Contains(patchOp.CardBody, "[docs/spec.md](https://feishu.example/docx/doc_retry)") {
				t.Fatalf("expected rewritten link in second-chance patch, got %q", patchOp.CardBody)
			}
			rawElems, _ := json.Marshal(patchOp.CardElements)
			if !strings.Contains(string(rawElems), `"tag":"form"`) || !strings.Contains(string(rawElems), "批准") {
				t.Fatalf("expected second-chance patch to preserve buttons and form, got %s", string(rawElems))
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for second-chance patch")
		}
	})

	t.Run("resolved decision before patch completes aborts second-chance overwrite", func(t *testing.T) {
		ctx, store, workspaces, proj, _, designer, task, _ := setupPreviewTeamEnv(t)
		gw := &fakeMultiBotFeishuGateway{}
		secondEntered := make(chan struct{})
		releaseSecond := make(chan struct{})
		patchDone := make(chan struct{})

		var attempt int
		var mu sync.Mutex
		previewer := &stubTeamPreviewer{
			rewrite: func(_ context.Context, req previewpkg.FinalBlockPreviewRequest) (previewpkg.FinalBlockPreviewResult, error) {
				mu.Lock()
				attempt++
				cur := attempt
				mu.Unlock()
				if cur == 1 {
					return previewpkg.FinalBlockPreviewResult{Block: req.Block}, errors.New("temporary error")
				}
				close(secondEntered)
				<-releaseSecond
				defer close(patchDone)
				next := req.Block
				next.Text = strings.ReplaceAll(next.Text, "`docs/spec.md`", "[docs/spec.md](https://feishu.example/docx/doc_late)")
				return previewpkg.FinalBlockPreviewResult{Block: next}, nil
			},
		}

		sender := NewFeishuOutboxSender(gw).ConfigureCardPreview(FeishuOutboxPreviewOptions{
			Previewer:           previewer,
			Store:               store,
			Workspaces:          workspaces,
			PreviewTimeout:      time.Second,
			SecondChanceTimeout: 2 * time.Second,
			ApplyTimeout:        2 * time.Second,
		})
		if _, err := store.CreateDecision(ctx, HumanDecision{
			ID: "dec_raced", ProjectID: proj.ID, TaskID: task.ID, RequestedByRoleID: designer.ID,
			DecisionKind: "decision", Question: "批准吗？", TargetUserOpenID: proj.OwnerOpenID,
		}, OutboxItem{
			GatewayID: designer.GatewayID,
			ChatID:    proj.ChatID,
			MsgKind:   OutboxKindCard,
			PayloadJSON: marshalOutboxCardPayload(outboxCardPayload{
				DecisionID: "dec_raced", DecisionKind: "decision", Question: "批准吗？",
				Context: "查看 `docs/spec.md`", TaskID: task.ID, RoleID: designer.ID,
			}),
		}); err != nil {
			t.Fatal(err)
		}
		outbox := NewOutboxWorker(store, sender, OutboxConfig{OnSent: NewTeamOutboxSentHook(store)})
		if _, err := outbox.DrainOnce(ctx); err != nil {
			t.Fatal(err)
		}

		<-secondEntered
		if _, err := store.ResolveDecision(ctx, "dec_raced", "批准", "ou_owner_1"); err != nil {
			t.Fatal(err)
		}
		close(releaseSecond)
		<-patchDone
		// Give any synchronous post-return check a brief moment to settle, then verify zero UpdateCard calls occurred.
		time.Sleep(30 * time.Millisecond)
		for _, op := range gw.snapshotOps() {
			if op.Kind == feishu.OperationUpdateCard {
				t.Fatalf("expected resolved decision to abort second-chance UpdateCard, got %+v", op)
			}
		}
	})

	t.Run("permanent DriveAccessDeniedError skips second-chance retry", func(t *testing.T) {
		ctx, store, workspaces, proj, _, designer, task, _ := setupPreviewTeamEnv(t)
		gw := &fakeMultiBotFeishuGateway{}
		previewer := &stubTeamPreviewer{
			rewrite: func(_ context.Context, req previewpkg.FinalBlockPreviewRequest) (previewpkg.FinalBlockPreviewResult, error) {
				return previewpkg.FinalBlockPreviewResult{Block: req.Block}, &previewpkg.DriveAPIError{Code: 99991672, Msg: "no permission"}
			},
		}
		sender := NewFeishuOutboxSender(gw).ConfigureCardPreview(FeishuOutboxPreviewOptions{
			Previewer:           previewer,
			Store:               store,
			Workspaces:          workspaces,
			SecondChanceTimeout: time.Second,
		})
		if _, err := store.EnqueueOutbox(ctx, OutboxItem{
			GatewayID: designer.GatewayID,
			ChatID:    proj.ChatID,
			MsgKind:   OutboxKindCard,
			PayloadJSON: marshalOutboxCardPayload(outboxCardPayload{
				Title: "权限不足测试", Body: "查看 `docs/spec.md`", TaskID: task.ID, RoleID: designer.ID,
			}),
		}); err != nil {
			t.Fatal(err)
		}
		outbox := NewOutboxWorker(store, sender, OutboxConfig{})
		if _, err := outbox.DrainOnce(ctx); err != nil {
			t.Fatal(err)
		}
		time.Sleep(40 * time.Millisecond)
		if calls := previewer.snapshotCalls(); len(calls) != 1 {
			t.Fatalf("expected DriveAccessDeniedError to skip second-chance retry, got %d preview calls", len(calls))
		}
	})
}

type callbackSpyGateway struct {
	inner    *fakeMultiBotFeishuGateway
	onUpdate func(feishu.Operation)
}

func (g *callbackSpyGateway) Apply(ctx context.Context, ops []feishu.Operation) error {
	if err := g.inner.Apply(ctx, ops); err != nil {
		return err
	}
	if g.onUpdate != nil {
		for _, op := range ops {
			if op.Kind == feishu.OperationUpdateCard {
				g.onUpdate(op)
			}
		}
	}
	return nil
}
