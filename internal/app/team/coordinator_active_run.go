package team

import (
	"context"
	"sync"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

type activeRunHandle struct {
	run                   AgentRun
	backend               agentproto.Backend
	isLeader              bool
	inboxID               string
	token                 string
	teamHomeDir           string
	standingDigest        StandingPromptDigest
	tokenFilePath         string
	taskIsolated          bool
	mainWorkspaceRoot     string
	workspaceIdentity     string
	mainDirtyBaseline     map[string]string
	mainDirtyGuardEnabled bool
	mainPollutionReported bool
	sourceMsgID           string
	chatID                string
	gatewayID             string
	pid                   int
	startedAt             time.Time
	lastEventAt           time.Time
	openTools             map[string]struct{}
	phase                 string
	compacting            bool
	recentActions         []string
	pendingSteers         map[string]*steerDelivery
	stalledWarn           bool
	recovering            bool
	stopped               bool
	finalized             bool
	stopFinalStatus       RunStatus
	stopReason            string
	stopRequeueInbox      bool
	cancel                context.CancelFunc
	doneCh                chan struct{}
	once                  sync.Once
}

func (h *activeRunHandle) closeDone() {
	if h == nil {
		return
	}
	h.once.Do(func() {
		if h.cancel != nil {
			h.cancel()
		}
		close(h.doneCh)
	})
}
