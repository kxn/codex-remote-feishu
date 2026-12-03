package daemon

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/daemon/botcapabilitysettings"
	"github.com/kxn/codex-remote-feishu/internal/app/daemon/claudeworkspaceprofile"
	"github.com/kxn/codex-remote-feishu/internal/app/daemon/feishubotidentity"
	"github.com/kxn/codex-remote-feishu/internal/app/daemon/feishufacts"
	"github.com/kxn/codex-remote-feishu/internal/app/daemon/feishuroomstate"
	"github.com/kxn/codex-remote-feishu/internal/app/daemon/surfaceresume"
)

type surfaceResumeRecoveryState struct {
	Entry               surfaceresume.Entry
	NextAttemptAt       time.Time
	LastAttemptAt       time.Time
	LastFailureCode     string
	StickyFailureCode   string
	LastNoticeCode      string
	TerminalFailureCode string
}

type surfaceResumeRuntimeState struct {
	persistedStoreRuntimeState[*surfaceresume.Store]
	recovery                    map[string]*surfaceResumeRecoveryState
	vscodeResumeNotices         map[string]bool
	vscodeStartupCheckDue       bool
	vscodeDetachedPromptScanDue bool
	startupRefreshPending       map[string]bool
	startupRefreshSeen          bool
	workspaceContextRoots       map[string]string
}

type claudeWorkspaceProfileRuntimeState struct {
	persistedStoreRuntimeState[*claudeworkspaceprofile.Store]
}

type botCapabilitySettingsRuntimeState struct {
	persistedStoreRuntimeState[*botcapabilitysettings.Store]
}

type feishuBotIdentityRuntimeState struct {
	persistedStoreRuntimeState[*feishubotidentity.Store]
}

type feishuFactsRuntimeState struct {
	persistedStoreRuntimeState[*feishufacts.Store]
	mu              sync.RWMutex
	nextRefresh     time.Time
	refreshInFlight bool
}

type feishuRoomRuntimeState struct {
	persistedStoreRuntimeState[*feishuroomstate.Store]
	workspaceConflicts map[string]bool
}

type daemonAsyncRuntimeState struct {
	pending     []daemonAsyncResult
	drainQueued bool
}

type feishuRuntimeState struct {
	mu                   sync.RWMutex
	permissionMu         sync.RWMutex
	primaryGatewayByChat atomic.Value
	activeFreeRooms      atomic.Value
	runtimeApply         map[string]feishuRuntimeApplyPendingState
	attentionRequests    map[string]time.Time
	permissionGaps       map[string]map[string]*feishuPermissionGapRecord
	onboarding           map[string]*feishuOnboardingSession
	registration         feishuRegistrationRunner
}

func newSurfaceResumeRuntimeState() surfaceResumeRuntimeState {
	return surfaceResumeRuntimeState{
		recovery:                    map[string]*surfaceResumeRecoveryState{},
		vscodeResumeNotices:         map[string]bool{},
		vscodeDetachedPromptScanDue: true,
		startupRefreshPending:       map[string]bool{},
		workspaceContextRoots:       map[string]string{},
	}
}

func newFeishuRuntimeState() feishuRuntimeState {
	return feishuRuntimeState{
		runtimeApply:      map[string]feishuRuntimeApplyPendingState{},
		attentionRequests: map[string]time.Time{},
		permissionGaps:    map[string]map[string]*feishuPermissionGapRecord{},
		onboarding:        map[string]*feishuOnboardingSession{},
	}
}
