package team

import (
	"strings"
	"time"
)

type ProjectStatus string

const (
	ProjectActive ProjectStatus = "active"
	ProjectPaused ProjectStatus = "paused"
)

type MemberStatus string

const (
	MemberActive  MemberStatus = "active"
	MemberPaused  MemberStatus = "paused"
	MemberRemoved MemberStatus = "removed"
)

type TaskStatus string

const (
	TaskPending      TaskStatus = "pending"
	TaskRunning      TaskStatus = "running"
	TaskWaitingHuman TaskStatus = "waiting_human"
	TaskWaitingNode  TaskStatus = "waiting_node"
	TaskReview       TaskStatus = "review"
	TaskDone         TaskStatus = "done"
	TaskCanceled     TaskStatus = "canceled"
	TaskFailed       TaskStatus = "failed"
)

const (
	LocalNodeID = "node:local"

	ModelSourceNodeLocal   = "node_local"
	ModelSourceHubDispatch = "hub_dispatch"
)

type NodeStatus string

const (
	NodeOnline   NodeStatus = "online"
	NodeOffline  NodeStatus = "offline"
	NodeDisabled NodeStatus = "disabled"
)

func IsTerminalTaskStatus(status TaskStatus) bool {
	switch status {
	case TaskDone, TaskCanceled:
		return true
	default:
		return false
	}
}

func ValidTaskStatus(status TaskStatus) bool {
	switch status {
	case TaskPending, TaskRunning, TaskWaitingHuman, TaskWaitingNode, TaskReview, TaskDone, TaskCanceled, TaskFailed:
		return true
	default:
		return false
	}
}

type InboxStatus string

const (
	InboxPending  InboxStatus = "pending"
	InboxClaimed  InboxStatus = "claimed"
	InboxDone     InboxStatus = "done"
	InboxCanceled InboxStatus = "canceled"
)

type RunStatus string

const (
	RunStarting RunStatus = "starting"
	RunRunning  RunStatus = "running"
	RunStopping RunStatus = "stopping"
	RunDone     RunStatus = "done"
	RunFailed   RunStatus = "failed"
	RunCanceled RunStatus = "canceled"
)

func IsTerminalRunStatus(status RunStatus) bool {
	switch status {
	case RunDone, RunFailed, RunCanceled:
		return true
	default:
		return false
	}
}

type ArtifactKind string

const (
	ArtifactReport ArtifactKind = "report"
	ArtifactDoc    ArtifactKind = "doc"
	ArtifactFile   ArtifactKind = "file"
	ArtifactPatch  ArtifactKind = "patch"
)

func ValidArtifactKind(kind ArtifactKind) bool {
	switch kind {
	case ArtifactReport, ArtifactDoc, ArtifactFile, ArtifactPatch:
		return true
	default:
		return false
	}
}

type MemoryScope string

const (
	MemoryScopeProject MemoryScope = "project"
	MemoryScopeRole    MemoryScope = "role"
	MemoryScopeGlobal  MemoryScope = "global"
)

func ValidMemoryScope(scope MemoryScope) bool {
	switch scope {
	case MemoryScopeProject, MemoryScopeRole, MemoryScopeGlobal:
		return true
	default:
		return false
	}
}

type MemoryStatus string

const (
	MemoryActive     MemoryStatus = "active"
	MemorySuperseded MemoryStatus = "superseded"
	MemoryRevoked    MemoryStatus = "revoked"
)

type DecisionStatus string

const (
	DecisionPending       DecisionStatus = "pending"
	DecisionPendingLeader DecisionStatus = "pending_leader"
	DecisionDecided       DecisionStatus = "decided"
	DecisionCanceled      DecisionStatus = "canceled"
)

const MaxDecisionEscalationHops = 2

type OutboxStatus string

const (
	OutboxPending OutboxStatus = "pending"
	OutboxSending OutboxStatus = "sending"
	OutboxSent    OutboxStatus = "sent"
	OutboxFailed  OutboxStatus = "failed"
)

type OutboxMsgKind string

const (
	OutboxKindText       OutboxMsgKind = "text"
	OutboxKindCard       OutboxMsgKind = "card"
	OutboxKindUpdateCard OutboxMsgKind = "update_card"
	OutboxKindFile       OutboxMsgKind = "file"
	OutboxKindImage      OutboxMsgKind = "image"
)

const MaxRoleConcurrencyLimit = 6

// NormalizeMaxConcurrency clamps per-role concurrency into [1, MaxRoleConcurrencyLimit].
func NormalizeMaxConcurrency(n int) int {
	if n < 1 {
		return 1
	}
	if n > MaxRoleConcurrencyLimit {
		return MaxRoleConcurrencyLimit
	}
	return n
}

type Role struct {
	ID                string    `json:"id"`
	Name              string    `json:"name"`
	Archetype         string    `json:"archetype,omitempty"`
	IsLeader          bool      `json:"isLeader"`
	ReviewerIsolation bool      `json:"reviewerIsolation,omitempty"`
	PlanBeforeEdit    bool      `json:"planBeforeEdit,omitempty"`
	Specialties       string    `json:"specialties,omitempty"`
	MaxConcurrency    int       `json:"maxConcurrency,omitempty"`
	Responsibilities  string    `json:"responsibilities"`
	SystemPrompt      string    `json:"systemPrompt,omitempty"`
	DirectChatEnabled bool      `json:"directChatEnabled,omitempty"`
	Backend           string    `json:"backend"`
	ModelProfile      string    `json:"modelProfile"`
	NodeID            string    `json:"nodeId,omitempty"`
	ModelSource       string    `json:"modelSource,omitempty"`
	LocalProfileName  string    `json:"localProfileName,omitempty"`
	HubProviderID     string    `json:"hubProviderId,omitempty"`
	BindingGeneration int       `json:"bindingGeneration,omitempty"`
	GatewayID         string    `json:"gatewayId"`
	BotAppID          string    `json:"botAppId"`
	BotOpenID         string    `json:"botOpenId"`
	CreatedAt         time.Time `json:"createdAt"`
	UpdatedAt         time.Time `json:"updatedAt"`
}

// EffectiveMaxConcurrency returns the normalized concurrency limit for this role.
func (r Role) EffectiveMaxConcurrency() int {
	return NormalizeMaxConcurrency(r.MaxConcurrency)
}

type Project struct {
	ID                     string        `json:"id"`
	Name                   string        `json:"name"`
	ChatID                 string        `json:"chatId"`
	LeaderRoleID           string        `json:"leaderRoleId"`
	WorkspaceRoot          string        `json:"workspaceRoot"`
	RepoOrigin             string        `json:"repoOrigin"`
	PrimaryWorkspaceNodeID string        `json:"primaryWorkspaceNodeId,omitempty"`
	GitRelayBareDir        string        `json:"gitRelayBareDir,omitempty"`
	SeedObjectID           string        `json:"seedObjectId,omitempty"`
	ParticipationMode      string        `json:"participationMode"`
	DocHomeToken           string        `json:"docHomeToken"`
	WikiSpaceID            string        `json:"wikiSpaceId"`
	StatusCardMsgID        string        `json:"statusCardMsgId,omitempty"`
	StatusCardCreatedAt    time.Time     `json:"statusCardCreatedAt,omitempty"`
	DocTabID               string        `json:"docTabId,omitempty"`
	OwnerOpenID            string        `json:"ownerOpenId,omitempty"`
	HandbookRevision       int           `json:"handbookRevision,omitempty"`
	HandbookContent        string        `json:"handbookContent,omitempty"`
	HandbookHash           string        `json:"handbookHash,omitempty"`
	HandbookSyncedAt       time.Time     `json:"handbookSyncedAt,omitempty"`
	Status                 ProjectStatus `json:"status"`
	CreatedAt              time.Time     `json:"createdAt"`
	UpdatedAt              time.Time     `json:"updatedAt"`
}

type ProjectMember struct {
	ProjectID        string       `json:"projectId"`
	RoleID           string       `json:"roleId"`
	WorktreePath     string       `json:"worktreePath"`
	NativeSessionID  string       `json:"nativeSessionId"`
	SessionNodeID    string       `json:"sessionNodeId,omitempty"`
	Status           MemberStatus `json:"status"`
	JoinedAt         time.Time    `json:"joinedAt"`
	SessionTurnCount int          `json:"sessionTurnCount,omitempty"`
	SessionStartedAt time.Time    `json:"sessionStartedAt,omitempty"`
	LastActiveAt     time.Time    `json:"lastActiveAt,omitempty"`
}

type Task struct {
	ID                string     `json:"id"`
	TaskNumber        int        `json:"taskNumber,omitempty"`
	ProjectID         string     `json:"projectId"`
	ParentTaskID      string     `json:"parentTaskId,omitempty"`
	Title             string     `json:"title"`
	Description       string     `json:"description"`
	OwnerRoleID       string     `json:"ownerRoleId"`
	AssignedNodeID    string     `json:"assignedNodeId,omitempty"`
	BlockedReason     string     `json:"blockedReason,omitempty"`
	ArtifactRefsJSON  string     `json:"artifactRefsJson,omitempty"`
	AssigneeReason    string     `json:"assigneeReason,omitempty"`
	SourceMsgID       string     `json:"sourceMsgId,omitempty"`
	ThreadRootMsgID   string     `json:"threadRootMsgId,omitempty"`
	WorkroomCardMsgID string     `json:"workroomCardMsgId,omitempty"`
	WorktreePath      string     `json:"worktreePath,omitempty"`
	GitBranch         string     `json:"gitBranch,omitempty"`
	BaseRef           string     `json:"baseRef,omitempty"`
	NativeSessionID   string     `json:"nativeSessionId,omitempty"`
	RejectCount       int        `json:"rejectCount,omitempty"`
	SpecVersion       int        `json:"specVersion"`
	Revision          int        `json:"revision,omitempty"`
	Status            TaskStatus `json:"status"`
	ResultSummary     string     `json:"resultSummary,omitempty"`
	CreatedAt         time.Time  `json:"createdAt"`
	UpdatedAt         time.Time  `json:"updatedAt"`
}

type TeamMessage struct {
	Seq             int64     `json:"seq"`
	ID              string    `json:"id"`
	ShortID         string    `json:"shortId"`
	ProjectID       string    `json:"projectId"`
	Target          string    `json:"target"`
	SenderType      string    `json:"senderType"`
	SenderID        string    `json:"senderId"`
	SenderName      string    `json:"senderName,omitempty"`
	Kind            string    `json:"kind"`
	Body            string    `json:"body"`
	FeishuMsgID     string    `json:"feishuMsgId,omitempty"`
	SourceMsgID     string    `json:"sourceMsgId,omitempty"`
	TaskID          string    `json:"taskId,omitempty"`
	AttachmentsJSON string    `json:"attachmentsJson,omitempty"`
	CreatedAt       time.Time `json:"createdAt"`
}

type ReadCursor struct {
	ProjectID     string    `json:"projectId"`
	RoleID        string    `json:"roleId"`
	Target        string    `json:"target"`
	LastReadSeq   int64     `json:"lastReadSeq"`
	LastReadMsgID string    `json:"lastReadMsgId,omitempty"`
	Following     bool      `json:"following"`
	Muted         bool      `json:"muted,omitempty"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

type UnreadTargetSummary struct {
	Target        string `json:"target"`
	UnreadCount   int    `json:"unreadCount"`
	ChatCount     int    `json:"chatCount"`
	SystemCount   int    `json:"systemCount"`
	LatestSeq     int64  `json:"latestSeq"`
	LatestShortID string `json:"latestShortId,omitempty"`
	Following     bool   `json:"following"`
}

type InboxMessage struct {
	ID              string      `json:"id"`
	DedupKey        string      `json:"dedupKey"`
	ProjectID       string      `json:"projectId"`
	TaskID          string      `json:"taskId,omitempty"`
	TargetRoleID    string      `json:"targetRoleId"`
	FromActor       string      `json:"fromActor"`
	SourceMsgID     string      `json:"sourceMsgId,omitempty"`
	Content         string      `json:"content"`
	AttachmentsJSON string      `json:"attachmentsJson,omitempty"`
	Status          InboxStatus `json:"status"`
	CreatedAt       time.Time   `json:"createdAt"`
	ClaimedAt       time.Time   `json:"claimedAt,omitempty"`
}

type RunTokenUsage struct {
	InputTokens           int `json:"inputTokens,omitempty"`
	CachedInputTokens     int `json:"cachedInputTokens,omitempty"`
	OutputTokens          int `json:"outputTokens,omitempty"`
	ReasoningOutputTokens int `json:"reasoningOutputTokens,omitempty"`
	ContextTokens         int `json:"contextTokens,omitempty"`
	ContextWindow         int `json:"contextWindow,omitempty"`
}

type AgentRun struct {
	ID                    string    `json:"id"`
	ProjectID             string    `json:"projectId"`
	RoleID                string    `json:"roleId"`
	TaskID                string    `json:"taskId,omitempty"`
	NodeID                string    `json:"nodeId,omitempty"`
	CarrierInstanceID     string    `json:"carrierInstanceId,omitempty"`
	NativeSessionID       string    `json:"nativeSessionId,omitempty"`
	NativeTurnID          string    `json:"nativeTurnId,omitempty"`
	WorktreePath          string    `json:"worktreePath,omitempty"`
	SpecVersion           int       `json:"specVersion"`
	Status                RunStatus `json:"status"`
	ExitReason            string    `json:"exitReason,omitempty"`
	InputTokens           int       `json:"inputTokens,omitempty"`
	CachedInputTokens     int       `json:"cachedInputTokens,omitempty"`
	OutputTokens          int       `json:"outputTokens,omitempty"`
	ReasoningOutputTokens int       `json:"reasoningOutputTokens,omitempty"`
	ContextTokens         int       `json:"contextTokens,omitempty"`
	ContextWindow         int       `json:"contextWindow,omitempty"`
	StartedAt             time.Time `json:"startedAt"`
	EndedAt               time.Time `json:"endedAt,omitempty"`
}

type NodeRecord struct {
	ID                      string     `json:"id"`
	DisplayName             string     `json:"displayName,omitempty"`
	IsLocal                 bool       `json:"isLocal"`
	OS                      string     `json:"os,omitempty"`
	Arch                    string     `json:"arch,omitempty"`
	Hostname                string     `json:"hostname,omitempty"`
	AgentVersion            string     `json:"agentVersion,omitempty"`
	BootID                  string     `json:"bootId,omitempty"`
	BuildFingerprint        string     `json:"buildFingerprint,omitempty"`
	ProtocolVersion         int        `json:"protocolVersion,omitempty"`
	DefaultWorkspaceRoot    string     `json:"defaultWorkspaceRoot,omitempty"`
	InstallMode             string     `json:"installMode,omitempty"`
	ExecutablePath          string     `json:"executablePath,omitempty"`
	SecretHash              string     `json:"-"`
	BackendsJSON            string     `json:"backendsJson,omitempty"`
	LocalProfilesJSON       string     `json:"localProfilesJson,omitempty"`
	BackendsDetailJSON      string     `json:"backendsDetailJson,omitempty"`
	LocalProfilesDetailJSON string     `json:"localProfilesDetailJson,omitempty"`
	Status                  NodeStatus `json:"status"`
	LastHeartbeatAt         time.Time  `json:"lastHeartbeatAt,omitempty"`
	CreatedAt               time.Time  `json:"createdAt"`
	UpdatedAt               time.Time  `json:"updatedAt"`
}

type ProjectNodeWorkspace struct {
	ProjectID       string    `json:"projectId"`
	NodeID          string    `json:"nodeId"`
	WorkspaceKind   string    `json:"workspaceKind"`
	LocalRootPath   string    `json:"localRootPath"`
	LastVerifiedSHA string    `json:"lastVerifiedSha,omitempty"`
	SyncStatus      string    `json:"syncStatus"`
	UpdatedAt       time.Time `json:"updatedAt"`
}

type ExchangeObject struct {
	ID             string    `json:"id"`
	SHA256         string    `json:"sha256"`
	Driver         string    `json:"driver"`
	StorageKey     string    `json:"storageKey"`
	ProjectID      string    `json:"projectId,omitempty"`
	TaskID         string    `json:"taskId,omitempty"`
	UploaderNodeID string    `json:"uploaderNodeId,omitempty"`
	UploaderRoleID string    `json:"uploaderRoleId,omitempty"`
	Filename       string    `json:"filename,omitempty"`
	DisplayName    string    `json:"displayName,omitempty"`
	SourcePath     string    `json:"sourcePath,omitempty"`
	MimeType       string    `json:"mimeType,omitempty"`
	SizeBytes      int64     `json:"sizeBytes"`
	Scope          string    `json:"scope"`
	Pinned         bool      `json:"pinned"`
	ExpiresAt      time.Time `json:"expiresAt,omitempty"`
	CreatedAt      time.Time `json:"createdAt"`
	DeletedAt      time.Time `json:"deletedAt,omitempty"`
}

type Artifact struct {
	ID           string       `json:"id"`
	ProjectID    string       `json:"projectId"`
	TaskID       string       `json:"taskId,omitempty"`
	AuthorRoleID string       `json:"authorRoleId"`
	Kind         ArtifactKind `json:"kind"`
	Title        string       `json:"title"`
	Version      int          `json:"version"`
	ExternalURL  string       `json:"externalUrl,omitempty"`
	DocToken     string       `json:"docToken,omitempty"`
	LocalPath    string       `json:"localPath,omitempty"`
	Summary      string       `json:"summary,omitempty"`
	CreatedAt    time.Time    `json:"createdAt"`
}

type Memory struct {
	ID          string       `json:"id"`
	Scope       MemoryScope  `json:"scope"`
	ScopeID     string       `json:"scopeId"`
	Key         string       `json:"key"`
	Content     string       `json:"content"`
	SourceMsgID string       `json:"sourceMsgId,omitempty"`
	Status      MemoryStatus `json:"status"`
	Version     int          `json:"version"`
	UpdatedAt   time.Time    `json:"updatedAt"`
}

type HumanDecision struct {
	ID                string         `json:"id"`
	ProjectID         string         `json:"projectId"`
	TaskID            string         `json:"taskId,omitempty"`
	RequestedByRoleID string         `json:"requestedByRoleId"`
	DecisionKind      string         `json:"decisionKind,omitempty"`
	Context           string         `json:"context,omitempty"`
	Question          string         `json:"question"`
	OptionsJSON       string         `json:"optionsJson"`
	CardMsgID         string         `json:"cardMsgId,omitempty"`
	TargetUserOpenID  string         `json:"targetUserOpenId,omitempty"`
	Status            DecisionStatus `json:"status"`
	ParentDecisionID  string         `json:"parentDecisionId,omitempty"`
	EscalationHop     int            `json:"escalationHop,omitempty"`
	HandlerRoleID     string         `json:"handlerRoleId,omitempty"`
	Decision          string         `json:"decision,omitempty"`
	DecidedBy         string         `json:"decidedBy,omitempty"`
	DecidedAt         time.Time      `json:"decidedAt,omitempty"`
}

type OutboxItem struct {
	ID            string        `json:"id"`
	GatewayID     string        `json:"gatewayId"`
	ChatID        string        `json:"chatId"`
	ReplyToMsgID  string        `json:"replyToMsgId,omitempty"`
	ThreadID      string        `json:"threadId,omitempty"`
	MsgKind       OutboxMsgKind `json:"msgKind"`
	PayloadJSON   string        `json:"payloadJson"`
	ExternalMsgID string        `json:"externalMsgId,omitempty"`
	Status        OutboxStatus  `json:"status"`
	Attempts      int           `json:"attempts"`
	NextRetryAt   time.Time     `json:"nextRetryAt"`
	LastError     string        `json:"lastError,omitempty"`
	CreatedAt     time.Time     `json:"createdAt"`
	UpdatedAt     time.Time     `json:"updatedAt"`
}

type DelegateTaskRequest struct {
	ProjectID       string `json:"projectId"`
	ParentTaskID    string `json:"parentTaskId,omitempty"`
	BaseRef         string `json:"baseRef,omitempty"`
	Title           string `json:"title"`
	Description     string `json:"description"`
	OwnerRoleID     string `json:"ownerRoleId"`
	AssigneeReason  string `json:"assigneeReason,omitempty"`
	FromActor       string `json:"fromActor,omitempty"`
	ThreadRootMsgID string `json:"threadRootMsgId,omitempty"`
	SourceMsgID     string `json:"sourceMsgId,omitempty"`
	DedupKey        string `json:"dedupKey,omitempty"`
}

type CreateTaskRequest struct {
	ProjectID       string `json:"projectId"`
	ParentTaskID    string `json:"parentTaskId,omitempty"`
	BaseRef         string `json:"baseRef,omitempty"`
	Title           string `json:"title"`
	Description     string `json:"description"`
	OwnerRoleID     string `json:"ownerRoleId,omitempty"`
	AssigneeReason  string `json:"assigneeReason,omitempty"`
	FromActor       string `json:"fromActor,omitempty"`
	ThreadRootMsgID string `json:"threadRootMsgId,omitempty"`
	SourceMsgID     string `json:"sourceMsgId,omitempty"`
}

type UpdateTaskSpecRequest struct {
	TaskID      string `json:"taskId"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description"`
	FromActor   string `json:"fromActor,omitempty"`
	SourceMsgID string `json:"sourceMsgId,omitempty"`
	Restart     bool   `json:"restart,omitempty"`
}

type RecoveryReport struct {
	FailedRuns          int `json:"failedRuns"`
	RequeuedTasks       int `json:"requeuedTasks"`
	RequeuedInbox       int `json:"requeuedInbox"`
	CanceledInbox       int `json:"canceledInbox"`
	FailedSendingOutbox int `json:"failedSendingOutbox"`
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func parseTime(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	if ts, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return ts.UTC()
	}
	if ts, err := time.Parse(time.RFC3339, raw); err == nil {
		return ts.UTC()
	}
	return time.Time{}
}
