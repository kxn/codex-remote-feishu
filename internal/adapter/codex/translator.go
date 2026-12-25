package codex

import (
	"github.com/kxn/codex-remote-feishu/internal/adapter/adapterkit"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

type Translator struct {
	adapterkit.TranslatorBase
	instanceID                 string
	sharedDaemon               bool
	currentThreadID            string
	subscribedThreads          map[string]bool
	pendingDeferredSubscribe   map[string]bool
	pendingThreadSubscribe     map[string]string
	pendingLoadedList          map[string]bool
	activeTurnByThread         map[string]string
	subagentRootByThread       map[string]string
	knownThreadCWD             map[string]string
	observedThreads            map[string]codexObservedThread
	pendingRemoteTurnByThread  map[string]string
	pendingLocalTurnByThread   map[string]bool
	pendingCodexPolicyByThread map[string]*agentproto.CodexResumePolicy
	pendingLocalNewThreadTurn  bool
	pendingTurnProblems        map[string]agentproto.ErrorInfo
	pendingThreadCreate        map[string]pendingThreadCreate
	pendingThreadResume        map[string]pendingThreadResume
	pendingReviewStart         map[string]pendingReviewStart
	pendingReviewThreadCreate  map[string]pendingReviewThreadCreate
	pendingReviewThreads       map[string]pendingReviewThread
	pendingThreadNameSet       map[string]pendingThreadNameSet
	pendingChildRestartRestore map[string]pendingChildRestartRestore
	pendingInternalThreadSet   map[string]bool
	pendingInternalTurnSet     map[string]bool
	internalThreadIDs          map[string]bool
	internalTurnIDs            map[string]bool
	turnInitiators             map[string]agentproto.Initiator
	suppressedThreadStarted    map[string]bool
	childRestartRestorePolicy  *agentproto.CodexResumePolicy

	latestThreadStartParams map[string]any
	latestTurnStartTemplate map[string]any
	turnStartByThread       map[string]map[string]any
	newThreadTurnTemplate   map[string]any

	threadListBroker          *threadListBroker
	threadListRefresh         *threadListRefreshSession
	pendingThreadHistoryReads map[string]pendingThreadHistoryRead
	pendingSuppressedResponse map[string]suppressedResponseContext
	pendingRequestTypes       map[string]agentproto.RequestType
	pendingMCPOAuthLogins     map[string]pendingMCPOAuthLogin
	pendingMCPOAuthLoginKeys  map[string]string
	earlyMCPOAuthCompletions  map[string]map[string]any
	completedMCPOAuthLoginIDs map[string]bool
	pendingModelList          map[string]pendingModelList
	pendingGoalRequests       map[string]pendingGoalRequest
	pendingThreadReads        map[string]pendingThreadRead
	lastOwnedGoalMutations    map[string]ownedGoalMutation
	reasoningSummaryIndexes   map[string]map[int]bool
	pendingPrediction         map[string]pendingPredictionRequest
	activePredictionByThread  map[string]string
	sampleUnsupported         bool
	lastAccountAuthMode       string
	lastAccountPlanType       string
}

type pendingThreadCreate struct {
	Command agentproto.Command
	Action  string
}

type pendingThreadResume struct {
	ThreadID string
	Command  agentproto.Command
}

type pendingReviewStart struct {
	CommandID      string
	ThreadID       string
	ReviewThreadID string
	Independent    bool
	Initiator      agentproto.Initiator
}

type pendingReviewThreadCreate struct {
	Command          agentproto.Command
	PreviousThreadID string
}

type pendingReviewThread struct {
	Closed         bool
	ParentThreadID string
	Initiator      agentproto.Initiator
	Independent    bool
}

type pendingThreadNameSet struct {
	ThreadID string
	Name     string
}

type pendingChildRestartRestore struct {
	CommandID string
	ThreadID  string
	CWD       string
}

type pendingThreadHistoryRead struct {
	CommandID string
	ThreadID  string
}

type pendingMCPOAuthLogin struct {
	CommandID        string
	Initiator        agentproto.Initiator
	ServerName       string
	ThreadID         string
	Scopes           []string
	TimeoutSecs      int
	AuthorizationURL string
	LoginID          string
}

type pendingModelList struct {
	CommandID     string
	IncludeHidden bool
}

type pendingGoalRequest struct {
	CommandID string
	ThreadID  string
	Operation string
	Purpose   string
}

type pendingThreadRead struct {
	CommandID string
	ThreadID  string
}

type ownedGoalMutation struct {
	UpdatedAt int64
	Cleared   bool
	AwaitNext bool
}

type codexObservedThread struct {
	ModelProviderID string
	Model           string
	ReasoningEffort string
}

type suppressedResponseContext struct {
	CommandID        string
	Initiator        agentproto.Initiator
	Action           string
	ThreadID         string
	SurfaceSessionID string
}

type Result struct {
	Events           []agentproto.Event
	OutboundToCodex  [][]byte
	OutboundToParent [][]byte
	Suppress         bool
}

func NewTranslator(instanceID string) *Translator {
	return &Translator{
		instanceID:                 instanceID,
		subscribedThreads:          map[string]bool{},
		pendingDeferredSubscribe:   map[string]bool{},
		pendingThreadSubscribe:     map[string]string{},
		pendingLoadedList:          map[string]bool{},
		knownThreadCWD:             map[string]string{},
		activeTurnByThread:         map[string]string{},
		observedThreads:            map[string]codexObservedThread{},
		pendingRemoteTurnByThread:  map[string]string{},
		pendingLocalTurnByThread:   map[string]bool{},
		pendingCodexPolicyByThread: map[string]*agentproto.CodexResumePolicy{},
		pendingTurnProblems:        map[string]agentproto.ErrorInfo{},
		pendingThreadCreate:        map[string]pendingThreadCreate{},
		pendingThreadResume:        map[string]pendingThreadResume{},
		pendingReviewStart:         map[string]pendingReviewStart{},
		pendingReviewThreadCreate:  map[string]pendingReviewThreadCreate{},
		pendingReviewThreads:       map[string]pendingReviewThread{},
		pendingThreadNameSet:       map[string]pendingThreadNameSet{},
		pendingChildRestartRestore: map[string]pendingChildRestartRestore{},
		pendingInternalThreadSet:   map[string]bool{},
		pendingInternalTurnSet:     map[string]bool{},
		internalThreadIDs:          map[string]bool{},
		internalTurnIDs:            map[string]bool{},
		turnInitiators:             map[string]agentproto.Initiator{},
		suppressedThreadStarted:    map[string]bool{},
		turnStartByThread:          map[string]map[string]any{},
		threadListBroker:           newThreadListBroker(),
		pendingThreadHistoryReads:  map[string]pendingThreadHistoryRead{},
		pendingSuppressedResponse:  map[string]suppressedResponseContext{},
		pendingRequestTypes:        map[string]agentproto.RequestType{},
		pendingMCPOAuthLogins:      map[string]pendingMCPOAuthLogin{},
		pendingMCPOAuthLoginKeys:   map[string]string{},
		earlyMCPOAuthCompletions:   map[string]map[string]any{},
		completedMCPOAuthLoginIDs:  map[string]bool{},
		pendingModelList:           map[string]pendingModelList{},
		pendingGoalRequests:        map[string]pendingGoalRequest{},
		pendingThreadReads:         map[string]pendingThreadRead{},
		lastOwnedGoalMutations:     map[string]ownedGoalMutation{},
		reasoningSummaryIndexes:    map[string]map[int]bool{},
		pendingPrediction:          map[string]pendingPredictionRequest{},
		activePredictionByThread:   map[string]string{},
	}
}
