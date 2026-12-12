package team

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/control"
)

type deliveryFixture struct {
	*Coordinator
	project Project
	eng     Role
	task    Task
	run     AgentRun
	rt      *trackTaskAwareSteerMock
	ingress *GroupIngress
}

func newDeliveryFixture(t *testing.T, assignToLead bool) *deliveryFixture {
	t.Helper()
	ctx := t.Context()
	store := openTestStore(t)
	proj, lead, eng := seedTestProject(t, store)
	eng.BotOpenID, eng.MaxConcurrency = "ou_eng", 2
	eng, err := store.UpsertRole(ctx, eng)
	if err != nil {
		t.Fatal(err)
	}
	owner := eng
	if assignToLead {
		owner = lead
	}
	task, inbox, err := store.DelegateTask(ctx, DelegateTaskRequest{ProjectID: proj.ID, Title: "Review", OwnerRoleID: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.MarkInboxDone(ctx, inbox.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateTaskWorkroomCardMsgID(ctx, task.ID, "om_anchor"); err != nil {
		t.Fatal(err)
	}
	run, err := store.CreateRun(ctx, AgentRun{ID: "delivery-run", ProjectID: proj.ID, RoleID: owner.ID, TaskID: task.ID, SpecVersion: task.SpecVersion, Status: RunRunning})
	if err != nil {
		t.Fatal(err)
	}
	rt := &trackTaskAwareSteerMock{}
	coord := NewCoordinator(store, nil, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), rt, CoordinatorConfig{
		StateDir: t.TempDir(), SteerDebounceWindow: 5 * time.Millisecond,
	})
	coord.activeRuns[run.ID] = &activeRunHandle{run: run, backend: "codex", taskIsolated: isTaskIsolatedRun(owner, &task), doneCh: make(chan struct{})}
	return &deliveryFixture{coord, proj, eng, task, run, rt, NewGroupIngress(coord)}
}

func (f *deliveryFixture) mention(ctx context.Context) {
	f.ingress.HandleGroupAction(ctx, control.Action{
		Kind: control.ActionTextMessage, GatewayID: f.eng.GatewayID, ChatID: f.project.ChatID,
		ActorUserID: "ou_human", MessageID: "om_reply", TargetMessageID: "om_anchor",
		Text: "@Engineer 补充检查", Inbound: &control.ActionInboundMeta{MentionedOpenIDs: []string{f.eng.BotOpenID}},
	})
}

func TestWorkroomMentionSeparatesTopicAndExecutionBinding(t *testing.T) {
	for _, status := range []ProjectStatus{ProjectActive, ProjectPaused} {
		t.Run(string(status), func(t *testing.T) {
			f := newDeliveryFixture(t, true)
			ctx := t.Context()
			if err := f.store.UpdateProjectStatus(ctx, f.project.ID, status); err != nil {
				t.Fatal(err)
			}
			f.mention(ctx)
			msg, err := f.store.GetMessageByRef(ctx, f.project.ID, "om_reply")
			if err != nil || msg.TaskID != f.task.ID || msg.Target != "#group:#1" {
				t.Fatalf("workroom context lost: %+v err=%v", msg, err)
			}
			if status == ProjectPaused {
				if err := f.store.UpdateProjectStatus(ctx, f.project.ID, ProjectActive); err != nil {
					t.Fatal(err)
				}
			}
			next, err := f.store.ClaimNextInbox(ctx, time.Now())
			if err != nil || next == nil || next.TaskID != "" || next.TargetRoleID != f.eng.ID || next.SourceMsgID != "om_reply" {
				t.Fatalf("advisor cannot claim independently of the running owner: %+v err=%v", next, err)
			}
		})
	}
}

func TestRecoverOnlyMisboundFeishuReplies(t *testing.T) {
	f := newDeliveryFixture(t, true)
	ctx := t.Context()
	f.mention(ctx)
	pending := listTestPendingInboxForRole(t, f.store, f.project.ID, f.eng.ID)
	if len(pending) != 1 {
		t.Fatalf("expected one pending reply, got %v", pending)
	}
	// Recreate the old bug and a non-Feishu control row with the same task ID.
	if _, err := f.store.DB().ExecContext(ctx, "UPDATE inbox_messages SET task_id=? WHERE id=?", f.task.ID, pending[0].ID); err != nil {
		t.Fatal(err)
	}
	controlMsg, _, err := f.store.EnqueueInbox(ctx, InboxMessage{ProjectID: f.project.ID, TaskID: f.task.ID, TargetRoleID: f.eng.ID, DedupKey: "other", SourceMsgID: "om_reply", Content: "internal"})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := f.store.RecoverOnStartup(ctx, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	got, err := f.store.GetInboxMessage(ctx, pending[0].ID)
	if err != nil || got.Status != InboxPending || got.TaskID != "" || got.Content != pending[0].Content || got.DedupKey != "feishu:oc_chat_1:om_reply:eng" {
		t.Fatalf("repaired reply=%+v err=%v", got, err)
	}
	untouched, err := f.store.GetInboxMessage(ctx, controlMsg.ID)
	if err != nil || untouched.TaskID != f.task.ID {
		t.Fatalf("unrelated inbox was changed: %+v err=%v", untouched, err)
	}
}

func TestIsolatedHumanSteerRecordsActualRecipientScope(t *testing.T) {
	f := newDeliveryFixture(t, false)
	ctx := t.Context()
	f.ledger.ResetSessionForScope(f.project.ID, f.eng.ID, f.task.ID)
	f.mention(ctx)
	if calls := f.rt.snapshotSteers(); len(calls) != 1 || calls[0].taskID != f.task.ID {
		t.Fatalf("unexpected recipient: %+v", calls)
	}
	if seq := f.ledger.GetSeenForScope(f.project.ID, f.eng.ID, "", "#group:#1"); seq != 0 {
		t.Fatalf("advanced unrelated role scope to %d", seq)
	}
	caller := callerContext{Role: f.eng, Project: f.project, Auth: RunAuth{TaskID: f.task.ID, RunID: f.run.ID}}
	held, err := checkWriteHold(ctx, f.store, f.ledger, caller, "msg_send", "#group:#1", false, "{}", 0)
	if err != nil || held != nil {
		t.Fatalf("already delivered human message blocked write: %+v err=%v", held, err)
	}
}

func (f *deliveryFixture) notify(t *testing.T, target string) TeamMessage {
	t.Helper()
	msg, _, err := f.store.AppendMessage(t.Context(), TeamMessage{ProjectID: f.project.ID, Target: target, Body: "message", SenderID: "leader", SenderType: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	taskID := ""
	if target == "#group:#1" {
		taskID = f.task.ID
	}
	if !f.scheduleAgentSteer(f.eng.ID, taskID, msg, "Leader") {
		t.Fatal("expected live recipient")
	}
	return msg
}

func (f *deliveryFixture) read(t *testing.T, path string) {
	t.Helper()
	token := f.Tokens().Issue(RunAuth{RunID: f.run.ID, ProjectID: f.project.ID, RoleID: f.eng.ID, TaskID: f.task.ID, SpecVersion: f.task.SpecVersion})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/team/v1/"+path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	NewToolHandler(f.Coordinator).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
	}
}

func TestOnlyDeliveredEnvelopesSettleRunSteers(t *testing.T) {
	for _, read := range []string{"#group", "#group:#1"} {
		t.Run(read, func(t *testing.T) {
			f := newDeliveryFixture(t, false)
			f.notify(t, "#group")
			f.notify(t, "#group:#1")
			waitForCondition(t, time.Second, "two steer deliveries", func() bool { return len(f.rt.snapshotSteers()) == 2 })
			f.read(t, "inbox/check")
			f.read(t, "msg/read?unread=1&target="+url.QueryEscape(read))
			if !f.SnapshotActiveRuns(f.project.ID)[0].SteerPending {
				t.Fatal("reading one channel cleared both")
			}
			f.finalizeActiveRun(t.Context(), f.run, nil, runFinalizeOptions{Status: RunDone, Reason: "completed", SkipGuards: true, SkipCrashBreaker: true})
			pending := listTestPendingInboxForRole(t, f.store, f.project.ID, f.eng.ID)
			want := "#group"
			if read == want {
				want = "#group:#1"
			}
			if len(pending) != 1 || pending[0].FromActor != "system:steer-fallback" || !strings.Contains(pending[0].Content, "--target '"+want+"'") {
				t.Fatalf("expected one fallback for %q only, got %+v", want, pending)
			}
		})
	}
}

func TestCoalescedSteersRespectPaginationAndRunIdentity(t *testing.T) {
	f := newDeliveryFixture(t, false)
	f.RecordRunCompacting(f.run.ID, true)
	a := f.notify(t, "#group")
	b := f.notify(t, "#group")
	f.RecordRunCompacting(f.run.ID, false)
	// A parallel consumer can advance the shared cursor before our first read.
	if err := f.store.AdvanceReadCursor(t.Context(), f.project.ID, f.eng.ID, b.Target, b.Seq, b.ID); err != nil {
		t.Fatal(err)
	}
	f.recordSteerRead("another-run", a.Target, []TeamMessage{a, b})
	f.read(t, "msg/read?unread=1&limit=1")
	if !f.SnapshotActiveRuns(f.project.ID)[0].SteerPending {
		t.Fatal("first page acknowledged an omitted message")
	}
	f.retryPendingSteers(f.run.ID, time.Now().Add(time.Hour))
	f.retryPendingSteers(f.run.ID, time.Now().Add(2*time.Hour))
	if got := len(f.rt.snapshotSteers()); got != 2 {
		t.Fatalf("want coalesced notice plus one retry, got %d", got)
	}
	f.read(t, "msg/read?unread=1&limit=1")
	if f.SnapshotActiveRuns(f.project.ID)[0].SteerPending {
		t.Fatal("second page did not settle the notice")
	}
}

func TestAdvisoryMentionDoesNotSteerAnUnrelatedRun(t *testing.T) {
	f := newDeliveryFixture(t, true)
	unrelated := AgentRun{ID: "other-run", ProjectID: f.project.ID, RoleID: f.eng.ID, TaskID: "other-task", Status: RunRunning}
	f.activeRuns[unrelated.ID] = &activeRunHandle{run: unrelated, backend: "codex", taskIsolated: true}
	f.mention(t.Context())
	if calls := f.rt.snapshotSteers(); len(calls) != 0 {
		t.Fatalf("cross-task steer: %+v", calls)
	}
	pending := listTestPendingInboxForRole(t, f.store, f.project.ID, f.eng.ID)
	if len(pending) != 1 || pending[0].TaskID != "" {
		t.Fatalf("expected independent wake: %+v", pending)
	}
}

type disconnectingSteerRuntime struct {
	fakeCarrierRuntime
	started      chan struct{}
	disconnected chan struct{}
}

func (r *disconnectingSteerRuntime) SteerActiveTurn(context.Context, AgentRun, string) (bool, error) {
	close(r.started)
	<-r.disconnected
	return false, context.Canceled
}

func TestSteerDisconnectDuringReadOrFinish(t *testing.T) {
	for _, action := range []string{"read", "finish", "disconnect"} {
		t.Run(action, func(t *testing.T) {
			f := newDeliveryFixture(t, false)
			rt := &disconnectingSteerRuntime{started: make(chan struct{}), disconnected: make(chan struct{})}
			f.runtime = rt
			f.RecordRunCompacting(f.run.ID, true)
			f.notify(t, "#group")
			done := make(chan struct{})
			go func() {
				defer close(done)
				f.RecordRunCompacting(f.run.ID, false)
			}()
			select {
			case <-rt.started:
			case <-time.After(time.Second):
				close(rt.disconnected)
				t.Fatal("no steer dispatched")
			}
			finish := func() {
				f.finalizeActiveRun(t.Context(), f.run, nil, runFinalizeOptions{Status: RunFailed, Reason: "disconnected", SkipGuards: true, SkipCrashBreaker: true})
			}
			switch action {
			case "read":
				f.read(t, "msg/read?unread=1")
			case "finish":
				finish()
			}
			close(rt.disconnected)
			<-done
			if action != "finish" {
				finish()
			}
			want := 1
			if action == "read" {
				want = 0
			}
			if pending := listTestPendingInboxForRole(t, f.store, f.project.ID, f.eng.ID); len(pending) != want {
				t.Fatalf("want %d fallbacks, got %+v", want, pending)
			}
		})
	}
}
