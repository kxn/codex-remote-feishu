package state

import (
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/frontstagecontract"
)

type RouteMode string

const (
	RouteModePinned         RouteMode = "pinned"
	RouteModeFollowLocal    RouteMode = "follow_local"
	RouteModeNewThreadReady RouteMode = "new_thread_ready"
	RouteModeUnbound        RouteMode = "unbound"
)

type DispatchMode string

const (
	DispatchModeNormal         DispatchMode = "normal"
	DispatchModeHandoffWait    DispatchMode = "handoff_wait"
	DispatchModePausedForLocal DispatchMode = "paused_for_local"
)

type ProductMode string

const (
	// ProductModeNormal is the persisted token for the headless runtime shape.
	// User-visible mode names should usually be projected as codex / claude / opencode / antigravity / deepseek.
	ProductModeNormal ProductMode = "normal"
	ProductModeVSCode ProductMode = "vscode"
)

func NormalizeProductMode(mode ProductMode) ProductMode {
	_ = mode
	return ProductModeNormal
}

func IsHeadlessProductMode(mode ProductMode) bool {
	return NormalizeProductMode(mode) == ProductModeNormal
}

func IsVSCodeProductMode(mode ProductMode) bool {
	return false
}

// IsVSCodeProductModeToken 报告 mode 字符串是否代表 VS Code 模式，
// 含历史别名（vs-code / vs_code）。这是 display/解析层识别 VS Code
// 模式 token 的唯一入口，禁止在调用点内联别名表。
func IsVSCodeProductModeToken(mode string) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "vscode", "vs-code", "vs_code":
		return true
	default:
		return false
	}
}

type SurfaceVerbosity string

const (
	SurfaceVerbosityQuiet   SurfaceVerbosity = "quiet"
	SurfaceVerbosityNormal  SurfaceVerbosity = "normal"
	SurfaceVerbosityVerbose SurfaceVerbosity = "verbose"
	SurfaceVerbosityChatty  SurfaceVerbosity = "chatty"
)

func NormalizeSurfaceVerbosity(value SurfaceVerbosity) SurfaceVerbosity {
	switch value {
	case SurfaceVerbosityQuiet:
		return SurfaceVerbosityQuiet
	case SurfaceVerbosityVerbose:
		return SurfaceVerbosityVerbose
	case SurfaceVerbosityChatty:
		return SurfaceVerbosityChatty
	default:
		return SurfaceVerbosityNormal
	}
}

type PlanModeSetting string

const (
	PlanModeSettingOff PlanModeSetting = "off"
	PlanModeSettingOn  PlanModeSetting = "on"
)

func NormalizePlanModeSetting(value PlanModeSetting) PlanModeSetting {
	switch strings.ToLower(strings.TrimSpace(string(value))) {
	case "on", "plan":
		return PlanModeSettingOn
	default:
		return PlanModeSettingOff
	}
}

type QueueItemStatus string

const (
	QueueItemQueued          QueueItemStatus = "queued"
	QueueItemDispatching     QueueItemStatus = "dispatching"
	QueueItemRunning         QueueItemStatus = "running"
	QueueItemSteering        QueueItemStatus = "steering"
	QueueItemSteered         QueueItemStatus = "steered"
	QueueItemShellCommanding QueueItemStatus = "shell-commanding"
	QueueItemShellCommanded  QueueItemStatus = "shell-commanded"
	QueueItemShellUnknown    QueueItemStatus = "shell-command-unknown"
	QueueItemCompleted       QueueItemStatus = "completed"
	QueueItemFailed          QueueItemStatus = "failed"
	QueueItemDiscarded       QueueItemStatus = "discarded"
)

type QueueItemSourceKind string

const (
	QueueItemSourceUser         QueueItemSourceKind = "user"
	QueueItemSourceAutoContinue QueueItemSourceKind = "auto_continue"
)

type ImageState string

const (
	ImageStaged    ImageState = "staged"
	ImageCancelled ImageState = "cancelled"
	ImageBound     ImageState = "bound"
	ImageDiscarded ImageState = "discarded"
)

type FileState string

const (
	FileStaged    FileState = "staged"
	FileCancelled FileState = "cancelled"
	FileBound     FileState = "bound"
	FileDiscarded FileState = "discarded"
)

type AutoContinueEpisodeState string

const (
	AutoContinueEpisodeScheduled AutoContinueEpisodeState = "scheduled"
	AutoContinueEpisodeRunning   AutoContinueEpisodeState = "running"
	AutoContinueEpisodeCompleted AutoContinueEpisodeState = "completed"
	AutoContinueEpisodeFailed    AutoContinueEpisodeState = "failed"
	AutoContinueEpisodeCancelled AutoContinueEpisodeState = "cancelled"
)

type AutoContinueTriggerKind string

const (
	AutoContinueTriggerKindEligibleFailure AutoContinueTriggerKind = "autocontinue_eligible_failure"
)

type SurfaceMessageKind string

const (
	SurfaceMessageKindText  SurfaceMessageKind = "text"
	SurfaceMessageKindCard  SurfaceMessageKind = "card"
	SurfaceMessageKindImage SurfaceMessageKind = "image"
)

type Root struct {
	Instances                       map[string]*InstanceRecord
	Surfaces                        map[string]*SurfaceConsoleRecord
	FeishuRoomContexts              map[string]*FeishuRoomContextRecord
	BotCapabilitySettings           map[string]BotCapabilitySettingsRecord
	WorkspaceDefaults               map[string]ModelConfigRecord
	CodexProfiles                   map[string]CodexProfileSummary
	ClaudeProfiles                  map[string]ClaudeProfileRecord
	OpenCodeProfiles                map[string]OpenCodeProfileSummary
	AntigravityProfiles             map[string]AntigravityProfileSummary
	DeepSeekProfiles                map[string]DeepSeekProfileSummary
	AntigravityAvailability         AntigravityAvailability
	DeepSeekAvailability            DeepSeekAvailability
	ClaudeWorkspaceProfileSnapshots map[string]ClaudeWorkspaceProfileSnapshotRecord
}

type AntigravityAvailability struct {
	Checked        bool
	BinaryResolved bool
	BinaryPath     string
	ErrorMessage   string
}

type DeepSeekAvailability struct {
	Checked        bool
	BinaryResolved bool
	BinaryPath     string
	NodeVersion    string
	NodeSupported  bool
	ErrorMessage   string
}

type ModelConfigRecord struct {
	Model           string
	ReasoningEffort string
	AccessMode      string
}

type ClaudeWorkspaceProfileSnapshotRecord struct {
	ReasoningEffort string
	AccessMode      string
}

type BotCapabilitySettingsRecord struct {
	GatewayID                 string
	ProductMode               ProductMode
	Backend                   agentproto.Backend
	CodexProfileID            string
	LegacyCodexProviderID     string `json:"CodexProviderID,omitempty"`
	ClaudeProfileID           string
	OpenCodeProfileID         string
	OpenCodeAdmissionRef      *OpenCodeAdmissionRef
	AntigravityProfileID      string
	DeepSeekProfileID         string
	NodeID                    string `json:",omitempty"`
	NodeLockMode              string `json:",omitempty"`
	RemoteModelSource         string `json:",omitempty"`
	RemoteLocalProfileName    string `json:",omitempty"`
	RemoteHubProviderID       string `json:",omitempty"`
	RemoteHubModel            string `json:",omitempty"`
	DesiredAccessMode         string `json:",omitempty"`
	DesiredReasoningEffort    string `json:",omitempty"`
	PromptOverride            ModelConfigRecord
	CodexPromptOverride       ModelConfigRecord
	ClaudePromptOverride      ModelConfigRecord
	OpenCodePromptOverride    ModelConfigRecord
	AntigravityPromptOverride ModelConfigRecord
	DeepSeekPromptOverride    ModelConfigRecord
	PlanMode                  PlanModeSetting
	PlanModeOverrideSet       bool
	UpdatedBy                 string
	UpdatedAt                 time.Time
}

type SurfaceCapabilitySettings struct {
	Contract            SurfaceBackendContract
	PromptOverride      ModelConfigRecord
	PlanMode            PlanModeSetting
	PlanModeOverrideSet bool
	Source              string
}

type InstanceRecord struct {
	InstanceID                   string
	NodeID                       string
	NodeDisplayName              string
	NodeOS                       string
	DisplayName                  string
	WorkspaceRoot                string
	WorkspaceKey                 string
	ShortName                    string
	Backend                      agentproto.Backend
	CodexProfileID               string
	CodexAdmissionRef            *CodexAdmissionRef
	CodexConnectionContract      *CodexConnectionContract
	CodexThreadPolicy            *CodexThreadPolicy
	ClaudeProfileID              string
	ClaudeReasoningEffort        string
	OpenCodeProfileID            string
	OpenCodeAdmissionRef         *OpenCodeAdmissionRef
	OpenCodeRuntimeAccessMode    string
	AntigravityProfileID         string
	AntigravityRuntimeAccessMode string
	DeepSeekProfileID            string
	DeepSeekRuntimeAccessMode    string
	Source                       string
	BackendBinaryPath            string
	BackendBinarySource          string
	BackendBinaryFingerprint     string
	BackendBinaryVersion         string
	Capabilities                 agentproto.Capabilities
	CapabilitiesDeclared         bool
	Managed                      bool
	PID                          int
	Online                       bool
	ObservedFocusedThreadID      string
	ActiveThreadID               string
	ActiveTurnID                 string
	ModelCatalog                 *agentproto.ModelCatalogSnapshot
	LastCapabilityState          *agentproto.CapabilityStateUpdate
	ProtocolNotices              []agentproto.ProtocolNotice
	CWDDefaults                  map[string]ModelConfigRecord
	Threads                      map[string]*ThreadRecord
}

type ThreadRecord struct {
	ThreadID                 string
	ForkedFromID             string
	Source                   *agentproto.ThreadSourceRecord
	Name                     string
	PersistedName            string `json:"-"` // Explicit name from a fresh catalog read; projection-only.
	Preview                  string
	FirstUserMessage         string
	LastUserMessage          string
	LastAssistantMessage     string
	WorkspaceKey             string
	CWD                      string
	State                    string
	RuntimeStatus            *agentproto.ThreadRuntimeStatus
	LifecycleState           *agentproto.ThreadLifecycleUpdate
	ThreadGoal               *agentproto.ThreadGoalUpdate
	ThreadSettings           *agentproto.ThreadSettingsUpdate
	LastCapabilityState      *agentproto.CapabilityStateUpdate
	ExplicitModel            string
	ExplicitReasoningEffort  string
	ObservedPermission       *agentproto.ObservedPermissionState
	ObservedAccessMode       string
	ObservedPlanMode         PlanModeSetting
	ObservedPlanModeRaw      string
	LastModelReroute         *agentproto.TurnModelReroute
	LastModelVerification    *agentproto.TurnModelVerification
	LastModelSafetyBuffering *agentproto.TurnModelSafetyBuffering
	CodexEffectiveThread     *agentproto.CodexEffectiveThreadContract
	Loaded                   bool
	Archived                 bool
	TrafficClass             agentproto.TrafficClass
	TokenUsage               *agentproto.ThreadTokenUsage
	ProtocolNotices          []agentproto.ProtocolNotice
	UndeliveredReplay        *ThreadReplayRecord
	LastUsedAt               time.Time
	ListOrder                int
}

type ThreadReplayKind string

const (
	ThreadReplayAssistantFinal ThreadReplayKind = "assistant_final"
	ThreadReplayNotice         ThreadReplayKind = "notice"
)

type ThreadReplayRecord struct {
	Kind                 ThreadReplayKind
	TurnID               string
	ItemID               string
	Text                 string
	SourceMessageID      string
	SourceMessagePreview string
	NoticeCode           string
	NoticeTitle          string
	NoticeText           string
	NoticeThemeKey       string
}

type SurfaceConsoleRecord struct {
	SurfaceSessionID string
	Platform         string
	GatewayID        string
	ChatID           string
	ActorUserID      string
	// ProductMode carries the outer runtime shape: headless vs vscode.
	// Backend carries the inner provider choice inside that shape.
	ProductMode               ProductMode
	Backend                   agentproto.Backend
	CodexProfileID            string
	CodexAdmissionRef         *CodexAdmissionRef
	CodexConnectionContract   *CodexConnectionContract
	CodexThreadPolicy         *CodexThreadPolicy
	ContractRefreshPending    bool
	ContractRefreshInstanceID string
	ClaudeProfileID           string
	OpenCodeProfileID         string
	OpenCodeAdmissionRef      *OpenCodeAdmissionRef
	AntigravityProfileID      string
	DeepSeekProfileID         string
	Verbosity                 SurfaceVerbosity
	PlanMode                  PlanModeSetting
	PlanModeOverrideSet       bool
	ClaimedWorkspaceKey       string
	AttachedInstanceID        string
	SelectedThreadID          string
	LastInboundAt             time.Time
	RouteMode                 RouteMode
	Abandoning                bool
	DispatchMode              DispatchMode
	ActiveTurnOrigin          agentproto.InitiatorKind
	ActiveQueueItemID         string
	QueuedQueueItemIDs        []string
	StagedImages              map[string]*StagedImageRecord
	StagedFiles               map[string]*StagedFileRecord
	QueueItems                map[string]*QueueItemRecord
	PreparedThreadCWD         string
	PreparedFromThreadID      string
	PreparedAt                time.Time
	PromptOverride            ModelConfigRecord
	PendingHeadless           *HeadlessLaunchRecord
	PendingRequests           map[string]*RequestPromptRecord
	PendingRequestOrder       []string
	ActiveRequestCapture      *RequestCaptureRecord
	ActiveExecProgress        *ExecCommandProgressRecord
	ActiveReasoning           *SurfaceReasoningProgressRecord
	RecentFinalCards          []*FinalCardRecord
	SurfaceMessageSeq         int
	SurfaceMessages           map[string]*SurfaceMessageRecord
	LastThreadHistory         *agentproto.ThreadHistoryRecord
	LastSelection             *SelectionAnnouncementRecord
	AutoContinue              AutoContinueRuntimeRecord
	ReviewSession             *ReviewSessionRecord
	PendingTextInput          *PendingTextInputRecord
	PromptSuggestion          *PromptSuggestionRecord
}

type PromptSuggestionRecord struct {
	InstanceID        string
	ThreadID          string
	SourceTurnID      string
	MessageID         string
	SuggestionText    string
	PendingCodexTurn  string
	Editing           bool
	Submitted         bool
	DaemonLifecycleID string
	CreatedAt         time.Time
}

type FeishuRoomContextRecord struct {
	RoomID                   string
	ChatID                   string
	WorkspaceKey             string
	WorkspaceUpdatedBy       string
	WorkspaceUpdatedAt       time.Time
	WorkspaceResetGeneration int
	PrimaryGatewayID         string
	PrimaryUpdatedBy         string
	PrimaryUpdatedAt         time.Time
	ConcurrencyLimit         *int
	ActiveReservations       map[string]*FeishuRoomActiveReservationRecord
	GatewayIDs               map[string]bool
	SurfaceSessionIDs        map[string]bool
}

type FeishuRoomStateRecord struct {
	RoomID                   string
	ChatID                   string
	WorkspaceKey             string
	WorkspaceUpdatedBy       string
	WorkspaceUpdatedAt       time.Time
	WorkspaceResetGeneration int
	PrimaryGatewayID         string
	PrimaryUpdatedBy         string
	PrimaryUpdatedAt         time.Time
	ConcurrencyLimit         *int
}

type FeishuRoomActiveReservationRecord struct {
	ReservationID    string
	SurfaceSessionID string
	InstanceID       string
	ThreadID         string
	TurnID           string
	QueueItemID      string
	Reason           string
	UpdatedAt        time.Time
}

type ReviewSessionPhase string

const (
	ReviewSessionPhasePending ReviewSessionPhase = "pending"
	ReviewSessionPhaseActive  ReviewSessionPhase = "active"
	ReviewSessionPhaseReady   ReviewSessionPhase = "ready"
)

type ReviewExecutorKind string

const (
	ReviewExecutorCodexNative       ReviewExecutorKind = "codex_native_detached"
	ReviewExecutorClaudeForkSession ReviewExecutorKind = "claude_fork_session"
	ReviewExecutorOpenCodeACPFork   ReviewExecutorKind = "opencode_acp_fork"
	ReviewExecutorAntigravityACPNew ReviewExecutorKind = "antigravity_acp_new"
	ReviewExecutorDeepSeekACPNew    ReviewExecutorKind = "deepseek_acp_new"
)

// PendingTextInputRecord holds a user text message that could not be processed
// immediately (e.g., implicit thread preparation failed). The message is saved
// and replayed when the blocking condition is resolved (e.g., user selects a
// thread from the target picker).
type PendingTextInputRecord struct {
	Text             string             `json:"text,omitempty"`
	Inputs           []agentproto.Input `json:"inputs,omitempty"`
	SourceMessageID  string             `json:"sourceMessageID,omitempty"`
	ActorUserID      string             `json:"actorUserID,omitempty"`
	ReplyToMessageID string             `json:"replyToMessageID,omitempty"`
	StagedMessageIDs []string           `json:"stagedMessageIDs,omitempty"`
	CreatedAt        time.Time          `json:"createdAt,omitempty"`
	ExpiresAt        time.Time          `json:"expiresAt,omitempty"`
}

type ReviewSessionRecord struct {
	Phase                ReviewSessionPhase
	Backend              agentproto.Backend
	ExecutorKind         ReviewExecutorKind
	FrozenAccessMode     string
	ParentThreadID       string
	ReviewThreadID       string
	InitialTurnID        string
	ActiveTurnID         string
	ThreadCWD            string
	SourceMessageID      string
	TargetLabel          string
	PendingReviewText    string
	PendingReviewItemIDs []string
	LastReviewText       string
	AwaitingFollowUpText bool
	ExitRequested        bool
	ActionMessageID      string
	StartedAt            time.Time
	LastUpdatedAt        time.Time
}

type ExecCommandProgressEntryRecord struct {
	ItemID     string
	Kind       string
	Label      string
	Summary    string
	Status     string
	FileChange *ExecCommandProgressFileChangeRecord
	LastSeq    int
	Transient  bool
}

type ExecCommandProgressFileChangeRecord struct {
	Path         string
	MovePath     string
	Kind         string
	Diff         string
	AddedLines   int
	RemovedLines int
}

type ExecCommandProgressBlockRowRecord struct {
	RowID     string
	Kind      string
	Items     []string
	Summary   string
	Secondary string
	MergeKey  string
	Status    string
	LastSeq   int
}

type ExecCommandProgressBlockRecord struct {
	BlockID string
	Kind    string
	Status  string
	Rows    []ExecCommandProgressBlockRowRecord
}

type ExecCommandProgressExplorationRecord struct {
	Block         ExecCommandProgressBlockRecord
	ActiveItemIDs map[string]bool
	FailedItemIDs map[string]bool
	ItemRowIDs    map[string][]string
	Failed        bool
}

type ExecCommandProgressSegmentRecord struct {
	SegmentID string
	MessageID string
	StartSeq  int
	EndSeq    int
}

type ExecCommandProgressRecord struct {
	InstanceID           string
	ThreadID             string
	TurnID               string
	ItemID               string
	ActiveSegmentID      string
	Segments             []ExecCommandProgressSegmentRecord
	Verbosity            SurfaceVerbosity
	Entries              []ExecCommandProgressEntryRecord
	Exploration          *ExecCommandProgressExplorationRecord
	ExplorationItems     map[string]string
	Reasoning            *ExecCommandProgressReasoningRecord
	DynamicToolItemGroup map[string]string
	DynamicToolGroups    map[string]*DynamicToolProgressGroupRecord
	LastVisibleSeq       int
	LastEmittedAt        time.Time
}

type ExecCommandProgressReasoningRecord struct {
	ItemID              string
	VisibleEntryID      string
	VisibleSegment      int
	VisibleAfterSeq     int
	VisibleVerbosity    SurfaceVerbosity
	Active              bool
	Text                string
	VisibleSummaryIndex int
	Buffer              string
	BufferSummaryIndex  int
	LastUpdatedAt       time.Time
	Revision            int64
	LastEmittedRevision int64
}

type SurfaceReasoningProgressRecord struct {
	InstanceID string
	ThreadID   string
	TurnID     string
	Reasoning  *ExecCommandProgressReasoningRecord
}

type DynamicToolProgressGroupRecord struct {
	GroupKey      string
	Tool          string
	Label         string
	Args          []string
	Summary       string
	Status        string
	ActiveItemIDs map[string]bool
	Failed        bool
}

type AutoContinueRuntimeRecord struct {
	Enabled bool
	Episode *PendingAutoContinueEpisodeRecord
}

type PendingAutoContinueEpisodeRecord struct {
	EpisodeID                  string
	InstanceID                 string
	FrozenDispatchPlan         agentproto.PromptDispatchPlan
	FrozenRouteMode            RouteMode
	FrozenOverride             ModelConfigRecord
	FrozenPlanMode             PlanModeSetting
	CodexAdmissionRef          *CodexAdmissionRef
	CodexConnectionContract    *CodexConnectionContract
	CodexThreadPolicy          *CodexThreadPolicy
	OpenCodeAdmissionRef       *OpenCodeAdmissionRef
	RootReplyToMessageID       string
	RootReplyToMessagePreview  string
	NoticeMessageID            string
	NoticeAppendSeq            int
	State                      AutoContinueEpisodeState
	TriggerKind                AutoContinueTriggerKind
	AttemptCount               int
	ConsecutiveDryFailureCount int
	PendingDueAt               time.Time
	LastTurnID                 string
	LastProblem                *agentproto.ErrorInfo
	CurrentAttemptOutputSeen   bool
}

type SurfaceMessageRecord struct {
	MessageID        string
	Kind             SurfaceMessageKind
	ReplyToMessageID string
	AppendSeq        int
	RecordedAt       time.Time
}

type HeadlessLaunchStatus string

const (
	HeadlessLaunchStarting HeadlessLaunchStatus = "starting"
)

type HeadlessLaunchPurpose string

const (
	HeadlessLaunchPurposeThreadRestore         HeadlessLaunchPurpose = "thread_restore"
	HeadlessLaunchPurposeFreshWorkspace        HeadlessLaunchPurpose = "fresh_workspace"
	HeadlessLaunchPurposePromptDispatchRestart HeadlessLaunchPurpose = "prompt_dispatch_restart"
	HeadlessLaunchPurposeWorkspaceRouteRestart HeadlessLaunchPurpose = "workspace_route_restart"
)

type HeadlessLaunchRecord struct {
	InstanceID                   string
	ThreadID                     string
	ThreadTitle                  string
	WorkspaceKey                 string
	ThreadCWD                    string
	Backend                      agentproto.Backend
	CodexProfileID               string
	CodexAdmissionRef            *CodexAdmissionRef
	CodexConnectionContract      *CodexConnectionContract
	CodexThreadPolicy            *CodexThreadPolicy
	ClaudeProfileID              string
	ClaudeReasoningEffort        string
	OpenCodeProfileID            string
	OpenCodeAdmissionRef         *OpenCodeAdmissionRef
	OpenCodeRuntimeAccessMode    string
	AntigravityProfileID         string
	AntigravityRuntimeAccessMode string
	DeepSeekProfileID            string
	DeepSeekRuntimeAccessMode    string
	ThreadName                   string
	ThreadPreview                string
	RequestedAt                  time.Time
	ExpiresAt                    time.Time
	Status                       HeadlessLaunchStatus
	Purpose                      HeadlessLaunchPurpose
	PrepareNewThread             bool
	PID                          int
	SourceInstanceID             string
	AutoRestore                  bool
	SlowNoticeSent               bool
}

type SelectionAnnouncementRecord struct {
	ThreadID  string
	RouteMode string
	Title     string
	Preview   string
}

type RequestPromptOptionRecord struct {
	OptionID string
	Label    string
	Style    string
}

type RequestPromptQuestionOptionRecord struct {
	Label       string
	Description string
}

type RequestPromptQuestionRecord struct {
	ID             string
	Header         string
	Question       string
	Optional       bool
	AllowOther     bool
	Secret         bool
	Options        []RequestPromptQuestionOptionRecord
	Placeholder    string
	DefaultValue   string
	DirectResponse bool
}

type RequestPromptFormFieldKind string

const (
	RequestPromptFormFieldSelectStatic      RequestPromptFormFieldKind = "select_static"
	RequestPromptFormFieldMultiSelectStatic RequestPromptFormFieldKind = "multi_select_static"
)

type RequestPromptFormFieldOptionRecord struct {
	Label string
	Value string
}

type RequestPromptFormFieldRecord struct {
	Name          string
	Kind          RequestPromptFormFieldKind
	Label         string
	Placeholder   string
	DefaultValue  string
	DefaultValues []string
	Options       []RequestPromptFormFieldOptionRecord
}

type RequestPromptStructuredFormRecord struct {
	SubmitLabel string
	Fields      []RequestPromptFormFieldRecord
}

type RequestPromptTextSectionRecord struct {
	Label string
	Lines []string
}

func (s RequestPromptTextSectionRecord) Normalized() RequestPromptTextSectionRecord {
	lines := make([]string, 0, len(s.Lines))
	for _, line := range s.Lines {
		for _, part := range strings.Split(line, "\n") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				lines = append(lines, trimmed)
			}
		}
	}
	return RequestPromptTextSectionRecord{
		Label: strings.TrimSpace(s.Label),
		Lines: lines,
	}
}

type RequestPromptRecord struct {
	RequestID                string
	RequestType              string
	SemanticKind             string
	Backend                  agentproto.Backend
	Prompt                   *agentproto.RequestPrompt
	InstanceID               string
	ThreadID                 string
	TurnID                   string
	OwnerSurfaceSessionID    string
	OwnerGatewayID           string
	OwnerChatID              string
	LifecycleState           string
	VisibilityState          string
	VisibleMessageID         string
	VisibleAt                time.Time
	LastDeliveryAttemptAt    time.Time
	LastDeliveryError        string
	NeedsRedelivery          bool
	DeliveryAttemptCount     int
	SourceContextLabel       string
	SourceMessageID          string
	ItemID                   string
	Title                    string
	Sections                 []RequestPromptTextSectionRecord
	Options                  []RequestPromptOptionRecord
	Questions                []RequestPromptQuestionRecord
	StructuredForm           *RequestPromptStructuredFormRecord
	CurrentQuestionIndex     int
	HintText                 string
	LocalMeta                map[string]string
	DraftAnswers             map[string]string
	StructuredDraftAnswers   map[string][]string
	SkippedQuestionIDs       map[string]bool
	CardRevision             int
	Phase                    frontstagecontract.Phase
	PendingDispatchCommandID string
	CreatedAt                time.Time
}

type RequestCaptureRecord struct {
	RequestID   string
	RequestType string
	InstanceID  string
	ThreadID    string
	TurnID      string
	Mode        string
	CreatedAt   time.Time
	ExpiresAt   time.Time
}

type QueueItemRecord struct {
	ID                    string
	SurfaceSessionID      string
	ActorUserID           string
	SourceKind            QueueItemSourceKind
	AutoContinueEpisodeID string
	SourceMessageID       string
	SourceMessagePreview  string
	SourceMessageIDs      []string
	ReplyToMessageID      string
	ReplyToMessagePreview string
	Inputs                []agentproto.Input
	SteerInputs           []agentproto.Input
	RestoreAsStagedImage  bool
	ShellCommandThreadID  string
	ShellCommandTurnID    string
	// #429 execution carrier; runtime/product follow-ups are in #430/#428.
	FrozenDispatchPlan      agentproto.PromptDispatchPlan
	FrozenOverride          ModelConfigRecord
	FrozenPlanMode          PlanModeSetting
	CodexAdmissionRef       *CodexAdmissionRef
	CodexConnectionContract *CodexConnectionContract
	CodexThreadPolicy       *CodexThreadPolicy
	OpenCodeAdmissionRef    *OpenCodeAdmissionRef
	RouteModeAtEnqueue      RouteMode
	Status                  QueueItemStatus
}

type StagedImageRecord struct {
	ImageID          string
	SurfaceSessionID string
	SourceMessageID  string
	ActorUserID      string
	LocalPath        string
	MIMEType         string
	State            ImageState
}

type StagedFileRecord struct {
	FileID           string
	SurfaceSessionID string
	SourceMessageID  string
	ActorUserID      string
	LocalPath        string
	FileName         string
	State            FileState
}

func NewRoot() *Root {
	return &Root{
		Instances:                       map[string]*InstanceRecord{},
		Surfaces:                        map[string]*SurfaceConsoleRecord{},
		FeishuRoomContexts:              map[string]*FeishuRoomContextRecord{},
		BotCapabilitySettings:           map[string]BotCapabilitySettingsRecord{},
		WorkspaceDefaults:               map[string]ModelConfigRecord{},
		CodexProfiles:                   map[string]CodexProfileSummary{},
		ClaudeProfiles:                  map[string]ClaudeProfileRecord{},
		OpenCodeProfiles:                map[string]OpenCodeProfileSummary{},
		AntigravityProfiles:             map[string]AntigravityProfileSummary{},
		DeepSeekProfiles:                map[string]DeepSeekProfileSummary{},
		ClaudeWorkspaceProfileSnapshots: map[string]ClaudeWorkspaceProfileSnapshotRecord{},
	}
}
