package nodehub

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

const (
	ProtocolVersion              = 2
	MinCompatibleProtocolVersion = 2

	EnvelopeReq   = "req"
	EnvelopeResp  = "resp"
	EnvelopeEvent = "event"
	EnvelopePing  = "ping"
	EnvelopePong  = "pong"

	PairPath             = "/api/node/v1/pair"
	HealthPath           = "/api/node/v1/health"
	BootstrapShellPath   = "/api/node/v1/bootstrap.sh"
	BootstrapPS1Path     = "/api/node/v1/bootstrap.ps1"
	BinaryDownloadPrefix = "/api/node/v1/binary/"
	WSPath               = "/ws/node"
	TeamAPIPrefix        = "/api/team/v1/"

	HeaderNodeID        = "X-Node-ID"
	HeaderNodeSecret    = "X-Node-Secret"
	HeaderAuthorization = "Authorization"
)

const (
	MethodNodeRegister      = "node.register"
	MethodNodeHeartbeat     = "node.heartbeat"
	MethodWorkspaceValidate = "node.workspace.validate"
	MethodRunPrepare        = "node.run.prepare"
	MethodRoleKitInspect    = "node.role_kit.inspect"
	MethodRoleKitDelete     = "node.role_kit.delete"
	MethodRunStart          = "node.run.start"
	MethodRunCancel         = "node.run.cancel"
	MethodRunStream         = "node.run.stream"
	MethodPreviewFetchRefs  = "node.preview.fetch_refs"
	MethodGitVerify         = "node.git.verify"
	MethodGitBootstrap      = "node.git.bootstrap"
	MethodSeedPackage       = "node.seed.package"
	MethodNodeDoctor        = "node.doctor"
	MethodLogsTail          = "node.logs.tail"
	MethodProcs             = "node.procs"
	MethodRunBundle         = "node.run.bundle"
	MethodHTTPProxy         = "node.http.proxy"
	MethodTeamProxyHTTP     = "node.team.proxy_http"

	// Single-chat interactive remote sessions & host data-plane RPCs.
	MethodSessionStartHeadless = "node.session.start_headless"
	MethodSessionKillHeadless  = "node.session.kill_headless"
	MethodSessionHello         = "node.session.hello"
	MethodSessionEvents        = "node.session.events"
	MethodSessionCommandAck    = "node.session.command_ack"
	MethodSessionDisconnect    = "node.session.disconnect"
	MethodSessionCommand       = "node.session.command"
	MethodCatalogWorkspaces    = "node.catalog.workspaces"
	MethodCatalogThreads       = "node.catalog.threads"
	MethodFSList               = "node.fs.list"
	MethodGitImport            = "node.git.import"
	MethodGitWorktreeCreate    = "node.git.worktree_create"
	MethodFileStage            = "node.file.stage"
	MethodFileExport           = "node.file.export"
	MethodPreviewSnapshot      = "node.preview.snapshot"
	MethodPreviewRead          = "node.preview.read"
	MethodPreviewCacheStatus   = "node.preview.cache_status"
	MethodPreviewCacheCleanup  = "node.preview.cache_cleanup"

	// Edge node controller OTA self-upgrade RPC.
	MethodNodeSelfUpgrade = "node.self.upgrade"
)

type RPCError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *RPCError) Error() string {
	if e == nil {
		return ""
	}
	if e.Code == "" {
		return e.Message
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// Envelope is the full-duplex JSON RPC/event frame exchanged on /ws/node.
type Envelope struct {
	V       int             `json:"v"`
	Type    string          `json:"type"`
	ID      string          `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	NodeID  string          `json:"node_id,omitempty"`
	TsMs    int64           `json:"ts_ms,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

func NewEnvelope(typ, id, method, nodeID string, payload any, rpcErr *RPCError) (Envelope, error) {
	var raw json.RawMessage
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return Envelope{}, err
		}
		raw = encoded
	}
	return Envelope{
		V:       ProtocolVersion,
		Type:    typ,
		ID:      id,
		Method:  method,
		NodeID:  nodeID,
		TsMs:    time.Now().UTC().UnixMilli(),
		Payload: raw,
		Error:   rpcErr,
	}, nil
}

type PairRequest struct {
	PairingToken         string                                    `json:"pairing_token"`
	NodeID               string                                    `json:"node_id"`
	DisplayName          string                                    `json:"display_name,omitempty"`
	OS                   string                                    `json:"os"`
	Arch                 string                                    `json:"arch"`
	Hostname             string                                    `json:"hostname"`
	AgentVersion         string                                    `json:"agent_version"`
	BootID               string                                    `json:"boot_id,omitempty"`
	BuildFingerprint     string                                    `json:"build_fingerprint,omitempty"`
	ProtocolVersion      int                                       `json:"protocol_version,omitempty"`
	DefaultWorkspaceRoot string                                    `json:"default_workspace_root,omitempty"`
	InstallMode          string                                    `json:"install_mode,omitempty"`
	ExecutablePath       string                                    `json:"executable_path,omitempty"`
	Backends             []string                                  `json:"backends,omitempty"`
	LocalProfiles        map[string][]string                       `json:"local_profiles,omitempty"`
	BackendsDetail       []team.NodeBackendCapability              `json:"backends_detail,omitempty"`
	LocalProfilesDetail  map[string][]team.NodeLocalProfileSummary `json:"local_profiles_detail,omitempty"`
}

type PairResponse struct {
	NodeID     string `json:"node_id"`
	NodeSecret string `json:"node_secret"`
	HubBaseURL string `json:"hub_base_url,omitempty"`
}

type RegisterPayload struct {
	OS                   string                                    `json:"os"`
	Arch                 string                                    `json:"arch"`
	Hostname             string                                    `json:"hostname"`
	AgentVersion         string                                    `json:"agent_version"`
	DisplayName          string                                    `json:"display_name,omitempty"`
	BootID               string                                    `json:"boot_id,omitempty"`
	BuildFingerprint     string                                    `json:"build_fingerprint,omitempty"`
	ProtocolVersion      int                                       `json:"protocol_version,omitempty"`
	DefaultWorkspaceRoot string                                    `json:"default_workspace_root,omitempty"`
	InstallMode          string                                    `json:"install_mode,omitempty"`
	ExecutablePath       string                                    `json:"executable_path,omitempty"`
	Backends             []string                                  `json:"backends,omitempty"`
	LocalProfiles        map[string][]string                       `json:"local_profiles,omitempty"`
	BackendsDetail       []team.NodeBackendCapability              `json:"backends_detail,omitempty"`
	LocalProfilesDetail  map[string][]team.NodeLocalProfileSummary `json:"local_profiles_detail,omitempty"`
}

type HeartbeatPayload struct {
	AgentVersion         string                                    `json:"agent_version,omitempty"`
	BootID               string                                    `json:"boot_id,omitempty"`
	BuildFingerprint     string                                    `json:"build_fingerprint,omitempty"`
	ProtocolVersion      int                                       `json:"protocol_version,omitempty"`
	DefaultWorkspaceRoot string                                    `json:"default_workspace_root,omitempty"`
	InstallMode          string                                    `json:"install_mode,omitempty"`
	ExecutablePath       string                                    `json:"executable_path,omitempty"`
	Backends             []string                                  `json:"backends,omitempty"`
	LocalProfiles        map[string][]string                       `json:"local_profiles,omitempty"`
	BackendsDetail       []team.NodeBackendCapability              `json:"backends_detail,omitempty"`
	LocalProfilesDetail  map[string][]team.NodeLocalProfileSummary `json:"local_profiles_detail,omitempty"`
	ActiveRuns           int                                       `json:"active_runs"`
	ActiveSessions       int                                       `json:"active_sessions,omitempty"`
}

type SessionStartRequest struct {
	InstanceID       string                `json:"instance_id"`
	SurfaceSessionID string                `json:"surface_session_id,omitempty"`
	Backend          string                `json:"backend"`
	WorkDir          string                `json:"work_dir"`
	ThreadID         string                `json:"thread_id,omitempty"`
	ModelSource      string                `json:"model_source,omitempty"`
	LocalProfileName string                `json:"local_profile_name,omitempty"`
	HubProvider      *team.DispatchedModel `json:"hub_provider,omitempty"`
	AccessMode       string                `json:"access_mode,omitempty"`
	ReasoningEffort  string                `json:"reasoning_effort,omitempty"`
	Model            string                `json:"model,omitempty"`
	PlanMode         string                `json:"plan_mode,omitempty"`
}

type SessionStartResponse struct {
	Accepted   bool   `json:"accepted"`
	InstanceID string `json:"instance_id"`
	WorkDir    string `json:"work_dir,omitempty"`
}

type SessionKillRequest struct {
	InstanceID string `json:"instance_id"`
	Reason     string `json:"reason,omitempty"`
}

type SessionCommandEnvelope struct {
	InstanceID string             `json:"instance_id"`
	Command    agentproto.Command `json:"command"`
}

type SessionDisconnectEvent struct {
	InstanceID string `json:"instance_id"`
	Reason     string `json:"reason,omitempty"`
}

type CatalogWorkspacesRequest struct {
	Backend string `json:"backend"`
	Limit   int    `json:"limit,omitempty"`
}

type CatalogWorkspacesResponse struct {
	Workspaces map[string]time.Time `json:"workspaces,omitempty"`
}

type CatalogThreadsRequest struct {
	Backend      string `json:"backend"`
	WorkspaceKey string `json:"workspace_key,omitempty"`
	ThreadID     string `json:"thread_id,omitempty"`
	Limit        int    `json:"limit,omitempty"`
}

type CatalogThreadEntry struct {
	ThreadID             string    `json:"thread_id"`
	Name                 string    `json:"name,omitempty"`
	Preview              string    `json:"preview,omitempty"`
	FirstUserMessage     string    `json:"first_user_message,omitempty"`
	LastUserMessage      string    `json:"last_user_message,omitempty"`
	LastAssistantMessage string    `json:"last_assistant_message,omitempty"`
	WorkspaceKey         string    `json:"workspace_key,omitempty"`
	CWD                  string    `json:"cwd,omitempty"`
	State                string    `json:"state,omitempty"`
	ExplicitModel        string    `json:"explicit_model,omitempty"`
	ExplicitReasoning    string    `json:"explicit_reasoning,omitempty"`
	LastUsedAt           time.Time `json:"last_used_at,omitempty"`
	Loaded               bool      `json:"loaded,omitempty"`
}

type CatalogThreadsResponse struct {
	Threads []CatalogThreadEntry `json:"threads,omitempty"`
}

type FSListRequest struct {
	Path      string `json:"path,omitempty"`
	RootsOnly bool   `json:"roots_only,omitempty"`
}

type FSEntry struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	IsDir bool   `json:"is_dir"`
}

type FSListResponse struct {
	OS         string    `json:"os"`
	Path       string    `json:"path"`
	ParentPath string    `json:"parent_path,omitempty"`
	HomePath   string    `json:"home_path,omitempty"`
	Roots      []FSEntry `json:"roots,omitempty"`
	Entries    []FSEntry `json:"entries,omitempty"`
}

type GitImportRequest struct {
	RepoURL   string `json:"repo_url"`
	TargetDir string `json:"target_dir"`
}

type GitImportResponse struct {
	WorkspacePath string `json:"workspace_path"`
	Branch        string `json:"branch,omitempty"`
}

type GitWorktreeCreateRequest struct {
	RepoDir     string `json:"repo_dir"`
	WorktreeDir string `json:"worktree_dir"`
	Branch      string `json:"branch"`
	StartPoint  string `json:"start_point,omitempty"`
}

type GitWorktreeCreateResponse struct {
	WorktreePath string `json:"worktree_path"`
	Branch       string `json:"branch"`
}

type FileStageRequest struct {
	ExchangeID string `json:"exchange_id"`
	Filename   string `json:"filename,omitempty"`
}

type FileStageResponse struct {
	LocalPath string `json:"local_path"`
	SizeBytes int64  `json:"size_bytes"`
}

type FileExportRequest struct {
	Path       string `json:"path"`
	MaxBytes   int64  `json:"max_bytes,omitempty"`
	InstanceID string `json:"instance_id,omitempty"`
}

type FileExportResponse struct {
	ExchangeID string `json:"exchange_id"`
	URI        string `json:"uri"`
	Filename   string `json:"filename"`
	MimeType   string `json:"mime_type,omitempty"`
	SizeBytes  int64  `json:"size_bytes"`
}

type NodeSelfUpgradeRequest struct {
	TargetVersion string `json:"target_version"`
	DownloadURL   string `json:"download_url"`
	SHA256        string `json:"sha256"`
	Force         bool   `json:"force,omitempty"`
}

type NodeSelfUpgradeResponse struct {
	Accepted      bool   `json:"accepted"`
	TargetVersion string `json:"target_version,omitempty"`
	Message       string `json:"message,omitempty"`
}

type HTTPProxyRequest struct {
	Port       int                 `json:"port"`
	Method     string              `json:"method"`
	Path       string              `json:"path"`
	Query      string              `json:"query,omitempty"`
	Headers    map[string][]string `json:"headers,omitempty"`
	BodyBase64 string              `json:"body_base64,omitempty"`
}

type HTTPProxyResponse struct {
	StatusCode int                 `json:"status_code"`
	Headers    map[string][]string `json:"headers,omitempty"`
	BodyBase64 string              `json:"body_base64,omitempty"`
}

type PreviewSnapshotRequest struct {
	BaseDirs     []string `json:"base_dirs"`
	RawTarget    string   `json:"raw_target"`
	MaxFileBytes int64    `json:"max_file_bytes,omitempty"`
}

type PreviewSnapshotResponse struct {
	Found       bool   `json:"found"`
	BlobHash    string `json:"blob_hash,omitempty"`
	SourcePath  string `json:"source_path,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
	MIMEType    string `json:"mime_type,omitempty"`
	SizeBytes   int64  `json:"size_bytes,omitempty"`
	SkipReason  string `json:"skip_reason,omitempty"`
}

type PreviewReadRequest struct {
	BlobHash string `json:"blob_hash"`
	Offset   int64  `json:"offset,omitempty"`
	MaxBytes int64  `json:"max_bytes,omitempty"`
}

type PreviewReadResponse struct {
	DataBase64 string `json:"data_base64,omitempty"`
	TotalBytes int64  `json:"total_bytes"`
	NextOffset int64  `json:"next_offset"`
	EOF        bool   `json:"eof"`
}

type PreviewCacheStatusResponse struct {
	RootDir    string `json:"root_dir"`
	FileCount  int    `json:"file_count"`
	TotalBytes int64  `json:"total_bytes"`
	MaxBytes   int64  `json:"max_bytes"`
	TTLHours   int    `json:"ttl_hours"`
}

type PreviewCacheCleanupRequest struct {
	OlderThanHours int  `json:"older_than_hours,omitempty"`
	All            bool `json:"all,omitempty"`
}

type PreviewCacheCleanupResponse struct {
	RootDir            string `json:"root_dir"`
	DeletedFiles       int    `json:"deleted_files"`
	DeletedBytes       int64  `json:"deleted_bytes"`
	RemainingFileCount int    `json:"remaining_file_count"`
	RemainingBytes     int64  `json:"remaining_bytes"`
}
