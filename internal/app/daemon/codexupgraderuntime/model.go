package codexupgraderuntime

import (
	"context"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/backendupgrade"
	"github.com/kxn/codex-remote-feishu/internal/app/codexupgrade"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

type InspectFunc func(context.Context, codexupgrade.InspectOptions) (codexupgrade.Installation, error)

type ExternalProcessInfo struct {
	PID       int       `json:"pid"`
	PPID      int       `json:"ppid,omitempty"`
	StartTime time.Time `json:"startTime"`
	ExePath   string    `json:"exePath,omitempty"`
	RealExe   string    `json:"realExe,omitempty"`
	CmdLine   string    `json:"cmdLine,omitempty"`
	CWD       string    `json:"cwd,omitempty"`
}

type TransactionStage string

const (
	TxStagePending      TransactionStage = "pending"
	TxStageStoppingIdle TransactionStage = "stopping_idle"
	TxStageKillingExt   TransactionStage = "killing_external"
	TxStageUpgrading    TransactionStage = "upgrading"
	TxStageRestarting   TransactionStage = "restarting"
	TxStageSucceeded    TransactionStage = "succeeded"
	TxStageFailed       TransactionStage = "failed"
)

type TransactionSnapshot struct {
	ID                  string             `json:"id"`
	Backend             agentproto.Backend `json:"backend"`
	Stage               TransactionStage   `json:"stage"`
	Message             string             `json:"message,omitempty"`
	BeforeVersion       string             `json:"beforeVersion,omitempty"`
	AfterVersion        string             `json:"afterVersion,omitempty"`
	TargetVersion       string             `json:"targetVersion,omitempty"`
	Changed             bool               `json:"changed"`
	Strategy            string             `json:"strategy,omitempty"`
	StoppedManagedCount int                `json:"stoppedManagedCount"`
	StoppedTeamCount    int                `json:"stoppedTeamCount"`
	KilledExternalCount int                `json:"killedExternalCount"`
	OutputTail          string             `json:"outputTail,omitempty"`
	Error               string             `json:"error,omitempty"`
	StartedAt           time.Time          `json:"startedAt"`
	FinishedAt          *time.Time         `json:"finishedAt,omitempty"`
}

type Transaction struct {
	ID                  string
	Backend             agentproto.Backend
	Install             codexupgrade.Installation
	Inspection          backendupgrade.Inspection
	CurrentVersion      string
	BeforeVersion       string
	AfterVersion        string
	TargetVersion       string
	Changed             bool
	Strategy            string
	InitiatorSurface    string
	InitiatorUserID     string
	KillExternal        bool
	ExternalTargets     []relayruntime.ProcessTarget
	RestartInstanceIDs  []string
	PausedSurfaceIDs    map[string]bool
	Stage               TransactionStage
	Message             string
	StoppedManagedCount int
	StoppedTeamCount    int
	KilledExternalCount int
	OutputTail          string
	Error               string
	StartedAt           time.Time
	Cancel              context.CancelFunc
	Done                chan struct{}
}

func (tx *Transaction) Snapshot(finishedAt *time.Time) TransactionSnapshot {
	if tx == nil {
		return TransactionSnapshot{}
	}
	backend := tx.Backend
	if backend == "" {
		backend = agentproto.BackendCodex
	}
	snap := TransactionSnapshot{
		ID:                  tx.ID,
		Backend:             backend,
		Stage:               tx.Stage,
		Message:             tx.Message,
		BeforeVersion:       tx.BeforeVersion,
		AfterVersion:        tx.AfterVersion,
		TargetVersion:       tx.TargetVersion,
		Changed:             tx.Changed,
		Strategy:            tx.Strategy,
		StoppedManagedCount: tx.StoppedManagedCount,
		StoppedTeamCount:    tx.StoppedTeamCount,
		KilledExternalCount: tx.KilledExternalCount,
		OutputTail:          tx.OutputTail,
		Error:               tx.Error,
		StartedAt:           tx.StartedAt,
	}
	if finishedAt != nil && !finishedAt.IsZero() {
		ts := *finishedAt
		snap.FinishedAt = &ts
	}
	return snap
}

type OwnerCardFlowStage string

const (
	OwnerFlowStageOpen      OwnerCardFlowStage = "open"
	OwnerFlowStageChecking  OwnerCardFlowStage = "checking"
	OwnerFlowStageReady     OwnerCardFlowStage = "ready"
	OwnerFlowStageRunning   OwnerCardFlowStage = "running"
	OwnerFlowStageSucceeded OwnerCardFlowStage = "succeeded"
	OwnerFlowStageFailed    OwnerCardFlowStage = "failed"
)

type OwnerCardFlowRecord struct {
	FlowID            string
	Backend           agentproto.Backend
	SurfaceSessionID  string
	OwnerUserID       string
	MessageID         string
	Stage             OwnerCardFlowStage
	Inspection        backendupgrade.Inspection
	CurrentVersion    string
	LatestVersion     string
	TargetVersion     string
	Checked           bool
	HasUpdate         bool
	CanUpgrade        bool
	ExternalProcesses []ExternalProcessInfo
	KillExternal      bool
	CreatedAt         time.Time
	UpdatedAt         time.Time
	ExpiresAt         time.Time
}

type VisibilityCacheEntry struct {
	Upgradeable bool
	CheckedAt   time.Time
}

type State struct {
	Inspect                   InspectFunc
	LatestLookup              func(context.Context) (string, error)
	Install                   func(context.Context, codexupgrade.Installation, string) error
	InspectBackend            func(context.Context, backendupgrade.InspectOptions) backendupgrade.Inspection
	RunBackendUpgrade         func(context.Context, backendupgrade.Inspection, string, []string, string) (backendupgrade.RunResult, error)
	ListProcesses             func() ([]relayruntime.HostProcess, error)
	TerminateProcess          func(relayruntime.ProcessTarget, time.Duration) error
	Active                    *Transaction
	Last                      *TransactionSnapshot
	NextSeq                   int64
	NextFlowSeq               int64
	ActiveFlow                *OwnerCardFlowRecord
	ActiveFlows               map[string]*OwnerCardFlowRecord
	VisibilityCache           map[agentproto.Backend]VisibilityCacheEntry
	VisibilityCacheRefreshing bool
}

func NewState() State {
	return State{}
}
