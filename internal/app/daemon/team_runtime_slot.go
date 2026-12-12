package daemon

import (
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"os"
	"strings"
	"sync"
	"time"
)

type teamCarrierSlot struct {
	runID                    string
	projectID                string
	roleID                   string
	taskID                   string
	taskIsolated             bool
	instanceID               string
	carrierInstanceID        string
	backend                  agentproto.Backend
	modelProfile             string
	profileFingerprint       string
	binaryFingerprint        string
	worktreePath             string
	worktreeBranch           string
	worktreeInfo             os.FileInfo
	sessionID                string
	turnID                   string
	standingPrompt           string
	promptInjectionMode      string
	roleHomeDir              string
	isDirectChat             bool
	dmSink                   roleDMRunSink
	tokenFilePath            string
	pid                      int
	connID                   uint64
	codexResumePolicy        *agentproto.CodexResumePolicy
	helloCh                  chan struct{}
	helloOnce                sync.Once
	idleTimer                *time.Timer
	idle                     bool
	finished                 bool
	stopping                 bool
	compacting               bool
	awaitingPrompt           bool
	relayBacked              bool
	remoteBacked             bool
	remoteNodeID             string
	remoteRunID              string
	remoteModelSource        string
	remoteLocalProf          string
	remoteHubProvider        *team.DispatchedModel
	remoteAttachmentPaths    map[string]string
	remoteRuntimeDir         string
	remoteTeamHome           string
	remoteStandingPromptPath string
	remoteStartupMemory      string
	remoteWorkspaceNotice    string
	promptCommandID          string
	assistantBuf             strings.Builder
	lastSessionTotal         agentproto.TokenUsageBreakdown
	runUsageBaseline         agentproto.TokenUsageBreakdown
}
