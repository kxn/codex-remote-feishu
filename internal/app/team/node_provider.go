package team

import (
	"context"
	"strings"
	"time"
)

// NormalizeNodeID returns LocalNodeID when id is blank.
func NormalizeNodeID(id string) string {
	trimmed := strings.TrimSpace(id)
	if trimmed == "" {
		return LocalNodeID
	}
	return trimmed
}

// NormalizeModelSource normalizes model dispatch source to node_local or hub_dispatch.
func NormalizeModelSource(src string) string {
	switch strings.ToLower(strings.TrimSpace(src)) {
	case ModelSourceHubDispatch:
		return ModelSourceHubDispatch
	default:
		return ModelSourceNodeLocal
	}
}

// ExecutionWorkspaceTaskID follows the coordinator's isolation policy. A missing
// flag retains the old peer's per-task workspace convention.
func ExecutionWorkspaceTaskID(taskID string, isolated *bool) string {
	if isolated != nil && !*isolated {
		return ""
	}
	return strings.TrimSpace(taskID)
}

// NodeCompatibilityStatus describes Hub-vs-Node binary and protocol compatibility.
type NodeCompatibilityStatus string

const (
	NodeCompatibilityCompatible        NodeCompatibilityStatus = "compatible"
	NodeCompatibilityUpdateRecommended NodeCompatibilityStatus = "update_recommended"
	NodeCompatibilityIncompatible      NodeCompatibilityStatus = "incompatible"
)

// NodeBackendCapability describes the availability and metadata of one agent backend on a node.
type NodeBackendCapability struct {
	Backend    string `json:"backend"`
	Installed  bool   `json:"installed"`
	Version    string `json:"version,omitempty"`
	Reason     string `json:"reason,omitempty"`
	BinaryPath string `json:"binaryPath,omitempty"`
}

// NodeLocalProfileSummary describes one zero-secret local backend profile discovered on a node.
type NodeLocalProfileSummary struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Model     string `json:"model,omitempty"`
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
}

// NodeCapabilitySummary describes fixed runtime facts reported by a self-registering node.
type NodeCapabilitySummary struct {
	NodeID               string                               `json:"node_id"`
	Hostname             string                               `json:"hostname"`
	OS                   string                               `json:"os"`
	Arch                 string                               `json:"arch"`
	AgentVersion         string                               `json:"agent_version"`
	BootID               string                               `json:"boot_id,omitempty"`
	BuildFingerprint     string                               `json:"build_fingerprint,omitempty"`
	ProtocolVersion      int                                  `json:"protocol_version,omitempty"`
	DefaultWorkspaceRoot string                               `json:"default_workspace_root,omitempty"`
	InstallMode          string                               `json:"install_mode,omitempty"`
	ExecutablePath       string                               `json:"executable_path,omitempty"`
	Backends             []string                             `json:"backends"`
	LocalProfiles        map[string][]string                  `json:"local_profiles"`
	BackendsDetail       []NodeBackendCapability              `json:"backends_detail,omitempty"`
	LocalProfilesDetail  map[string][]NodeLocalProfileSummary `json:"local_profiles_detail,omitempty"`
	Online               bool                                 `json:"online"`
	LastHeartbeat        time.Time                            `json:"last_heartbeat"`
}

// DispatchedModel captures API-key model provider settings dispatched by Hub (never OAuth).
type DispatchedModel struct {
	ProviderID string `json:"provider_id"`
	Protocol   string `json:"protocol"`
	BaseURL    string `json:"base_url"`
	APIKey     string `json:"api_key"`
	Model      string `json:"model"`
}

type RoleKitSyncItem struct {
	Kind    string `json:"kind"` // "skill" | "tool" | "prompt"
	Name    string `json:"name"`
	RelPath string `json:"rel_path"`
	SHA256  string `json:"sha256"`
	Content []byte `json:"content,omitempty"`
	Mode    uint32 `json:"mode,omitempty"`
}

// RoleKitRequest addresses node-owned role assets; native dependencies stay on their node.
type RoleKitRequest struct {
	RoleID string `json:"role_id"`
	Kind   string `json:"kind,omitempty"`
	Name   string `json:"name,omitempty"`
}

type MemorySyncItem struct {
	Scope   string `json:"scope"`
	ScopeID string `json:"scope_id,omitempty"`
	Key     string `json:"key"`
	Content string `json:"content"`
	Version int    `json:"version"`
}

type WorkspaceProbeResult struct {
	Path       string   `json:"path"`
	Exists     bool     `json:"exists"`
	IsDir      bool     `json:"is_dir"`
	IsGit      bool     `json:"is_git"`
	RepoRoot   string   `json:"repo_root,omitempty"`
	HeadSHA    string   `json:"head_sha,omitempty"`
	Branch     string   `json:"branch,omitempty"`
	IsDirty    bool     `json:"is_dirty,omitempty"`
	DirtyFiles []string `json:"dirty_files,omitempty"`
	Error      string   `json:"error,omitempty"`
}

// PrepareRunRequest collapses pre-launch local setup steps into a single RPC.
type PrepareRunRequest struct {
	RunID                string                 `json:"run_id,omitempty"`
	ProjectID            string                 `json:"project_id"`
	TaskID               string                 `json:"task_id,omitempty"`
	TaskIsolated         *bool                  `json:"task_isolated,omitempty"`
	ProjectWorkspace     bool                   `json:"project_workspace,omitempty"`
	PreviousWorktreePath string                 `json:"previous_worktree_path,omitempty"`
	Mode                 string                 `json:"mode"` // "team" | "dm"
	ChatID               string                 `json:"chat_id,omitempty"`
	RoleID               string                 `json:"role_id"`
	RoleName             string                 `json:"role_name"`
	Backend              string                 `json:"backend"`
	ModelSource          string                 `json:"model_source"`
	LocalProfileName     string                 `json:"local_profile_name,omitempty"`
	HubProvider          *DispatchedModel       `json:"hub_provider,omitempty"`
	StandingPrompt       string                 `json:"standing_prompt"`
	StandingPromptSHA256 string                 `json:"standing_prompt_sha256"`
	RoleKitSyncManifest  []RoleKitSyncItem      `json:"role_kit_sync_manifest,omitempty"`
	RoleKitSyncWarnings  []string               `json:"role_kit_sync_warnings,omitempty"`
	RoleKitSyncPartial   bool                   `json:"role_kit_sync_partial,omitempty"`
	MemorySyncDelta      []MemorySyncItem       `json:"memory_sync_delta,omitempty"`
	WorkspaceKind        string                 `json:"workspace_kind"` // "git" | "non_git" | "none"
	WorkspacePath        string                 `json:"workspace_path,omitempty"`
	WorktreeBranch       string                 `json:"worktree_branch,omitempty"`
	BaseCommitSHA        string                 `json:"base_commit_sha,omitempty"`
	SeedObjectID         string                 `json:"seed_object_id,omitempty"`
	SeedObjectSHA256     string                 `json:"seed_object_sha256,omitempty"`
	InboundAttachments   []InboundAttachmentRef `json:"inbound_attachments,omitempty"`
	RoleToken            string                 `json:"role_token"`
	TaskToken            string                 `json:"task_token,omitempty"`
	HubTeamAPIURL        string                 `json:"hub_team_api_url"`
	PreviousSessionID    string                 `json:"previous_session_id,omitempty"`
	PreviousSessionNode  string                 `json:"previous_session_node,omitempty"`
}

type InboundAttachmentRef struct {
	ExchangeID   string `json:"exchange_id"`
	Filename     string `json:"filename"`
	OriginalPath string `json:"original_path,omitempty"`
}

type PrepareRunResult struct {
	WorkDir             string            `json:"work_dir"`
	RoleHome            string            `json:"role_home"`
	TeamHome            string            `json:"team_home,omitempty"`
	RuntimeDir          string            `json:"runtime_dir,omitempty"`
	StandingPromptPath  string            `json:"standing_prompt_path,omitempty"`
	TokenFilePath       string            `json:"token_file_path"`
	EffectiveSessionID  string            `json:"effective_session_id,omitempty"`
	GitStatusBefore     string            `json:"git_status_before,omitempty"`
	StartupMemoryDigest string            `json:"startup_memory_digest,omitempty"`
	StartupMemory       string            `json:"startup_memory,omitempty"`
	WorkspaceNotice     string            `json:"workspace_notice,omitempty"`
	ResolvedWorktreeSHA string            `json:"resolved_worktree_sha,omitempty"`
	AttachmentPaths     map[string]string `json:"attachment_paths,omitempty"`
}

type RunDispatchRequest struct {
	RunID              string           `json:"run_id"`
	ProjectID          string           `json:"project_id"`
	TaskID             string           `json:"task_id,omitempty"`
	TaskIsolated       *bool            `json:"task_isolated,omitempty"`
	RoleID             string           `json:"role_id"`
	Backend            string           `json:"backend"`
	Prompt             string           `json:"prompt"`
	WorkDir            string           `json:"work_dir"`
	RoleHome           string           `json:"role_home"`
	TeamHome           string           `json:"team_home,omitempty"`
	RuntimeDir         string           `json:"runtime_dir,omitempty"`
	StandingPromptPath string           `json:"standing_prompt_path,omitempty"`
	SessionID          string           `json:"session_id,omitempty"`
	ModelSource        string           `json:"model_source,omitempty"`
	LocalProf          string           `json:"local_profile_name,omitempty"`
	HubProvider        *DispatchedModel `json:"hub_provider,omitempty"`
	Attachments        []string         `json:"attachments,omitempty"`
	WorktreeBranch     string           `json:"worktree_branch,omitempty"`
	TokenFilePath      string           `json:"token_file_path,omitempty"`
}

type RunStreamEvent struct {
	RunID     string `json:"run_id"`
	Kind      string `json:"kind"` // "phase" | "delta" | "final" | "turn_diff" | "exit"
	ItemID    string `json:"item_id,omitempty"`
	Text      string `json:"text,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	TurnID    string `json:"turn_id,omitempty"`
	Status    string `json:"status,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

type RunDispatchResult struct {
	RunID     string `json:"run_id"`
	SessionID string `json:"session_id,omitempty"`
	TurnID    string `json:"turn_id,omitempty"`
	FinalText string `json:"final_text,omitempty"`
	Status    string `json:"status"`
	Reason    string `json:"reason,omitempty"`
}

type PreviewFetchRef struct {
	Path string `json:"path"`
	Kind string `json:"kind"` // "file" | "image" | "video" | "inline_image" | "diff_anchor"
}

type PreviewFetchRequest struct {
	BaseDir  string            `json:"base_dir"`
	Refs     []PreviewFetchRef `json:"refs"`
	MaxBytes int64             `json:"max_bytes"`
}

type PreviewFetchItem struct {
	Path          string `json:"path"`
	Status        string `json:"status"` // "ok" | "too_large" | "missing" | "denied"
	MimeType      string `json:"mime,omitempty"`
	SizeBytes     int64  `json:"size,omitempty"`
	ContentBase64 string `json:"content_base64,omitempty"`
	ExchangeID    string `json:"exchange_id,omitempty"`
	Error         string `json:"error,omitempty"`
}

type PreviewFetchResult struct {
	Items []PreviewFetchItem `json:"items"`
}

type GitVerifyRequest struct {
	WorktreePath string   `json:"worktree_path"`
	Commands     []string `json:"commands"`
	TimeoutSec   int      `json:"timeout_sec"`
}

type GitVerifyResult struct {
	Passed   bool   `json:"passed"`
	ExitCode int    `json:"exit_code"`
	HeadSHA  string `json:"head_sha,omitempty"`
	Summary  string `json:"summary,omitempty"`
}

type NodeDoctorReport struct {
	NodeID        string              `json:"node_id"`
	OS            string              `json:"os"`
	Arch          string              `json:"arch"`
	Hostname      string              `json:"hostname"`
	AgentVersion  string              `json:"agent_version"`
	GitVersion    string              `json:"git_version,omitempty"`
	GitExecPath   string              `json:"git_exec_path,omitempty"`
	StateDir      string              `json:"state_dir"`
	StateWritable bool                `json:"state_writable"`
	Backends      []string            `json:"backends"`
	LocalProfiles map[string][]string `json:"local_profiles"`
	Warnings      []string            `json:"warnings,omitempty"`
	CheckedAt     time.Time           `json:"checked_at"`
}

type LogTailRequest struct {
	RunID    string `json:"run_id,omitempty"`
	MaxLines int    `json:"max_lines,omitempty"`
	MaxBytes int    `json:"max_bytes,omitempty"`
}

type ManagedProcInfo struct {
	RunID     string    `json:"run_id"`
	RoleID    string    `json:"role_id"`
	Backend   string    `json:"backend"`
	PID       int       `json:"pid"`
	WorkDir   string    `json:"work_dir"`
	StartedAt time.Time `json:"started_at"`
}

type ExchangeUploadRef struct {
	ObjectID  string `json:"object_id"`
	URI       string `json:"uri"`
	SHA256    string `json:"sha256"`
	SizeBytes int64  `json:"size_bytes"`
	Filename  string `json:"filename,omitempty"`
}

type GitBootstrapRequest struct {
	ProjectID string `json:"project_id"`
	LocalPath string `json:"local_path"`
}

type GitBootstrapResult struct {
	HeadSHA string `json:"head_sha"`
	Branch  string `json:"branch,omitempty"`
}

type SeedPackageRequest struct {
	ProjectID string `json:"project_id"`
	LocalPath string `json:"local_path"`
}

type SeedPackageResult struct {
	ObjectID  string `json:"object_id"`
	URI       string `json:"uri,omitempty"`
	SHA256    string `json:"sha256"`
	SizeBytes int64  `json:"size_bytes"`
}

type HarnessUpgradeRequest struct {
	Backend       string `json:"backend"`
	TargetVersion string `json:"target_version,omitempty"`
}

type HarnessUpgradeResult struct {
	Backend  string   `json:"backend"`
	Upgraded bool     `json:"upgraded"`
	Output   string   `json:"output,omitempty"`
	Backends []string `json:"backends,omitempty"`
}

// NodeProvider abstracts local (node:local) and remote Edge Node execution backends.
type NodeProvider interface {
	NodeID() string
	Capability(ctx context.Context) (*NodeCapabilitySummary, error)
	ValidateWorkspace(ctx context.Context, path string) (*WorkspaceProbeResult, error)
	BootstrapGitRepo(ctx context.Context, req *GitBootstrapRequest) (*GitBootstrapResult, error)
	PackageSeed(ctx context.Context, req *SeedPackageRequest) (*SeedPackageResult, error)
	PrepareRunContext(ctx context.Context, req *PrepareRunRequest) (*PrepareRunResult, error)
	EnsureSlotAndRun(ctx context.Context, req *RunDispatchRequest, onEvent func(RunStreamEvent)) (*RunDispatchResult, error)
	CancelRun(ctx context.Context, runID string, reason string) error
	FetchPreviewRefs(ctx context.Context, req *PreviewFetchRequest) (*PreviewFetchResult, error)
	RunGitVerify(ctx context.Context, req *GitVerifyRequest) (*GitVerifyResult, error)
	Doctor(ctx context.Context) (*NodeDoctorReport, error)
	TailLogs(ctx context.Context, req *LogTailRequest) ([]string, error)
	ListProcs(ctx context.Context) ([]ManagedProcInfo, error)
	ExportRunBundle(ctx context.Context, runID string) (*ExchangeUploadRef, error)
	UpgradeHarness(ctx context.Context, req *HarnessUpgradeRequest) (*HarnessUpgradeResult, error)
}
