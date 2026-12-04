package nodehub

import (
	"encoding/json"
	"fmt"
	"time"
)

const (
	ProtocolVersion = 1

	EnvelopeReq   = "req"
	EnvelopeResp  = "resp"
	EnvelopeEvent = "event"
	EnvelopePing  = "ping"
	EnvelopePong  = "pong"

	PairPath      = "/api/node/v1/pair"
	HealthPath    = "/api/node/v1/health"
	WSPath        = "/ws/node"
	TeamAPIPrefix = "/api/team/v1/"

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
	MethodHarnessUpgrade    = "node.harness.upgrade"
	MethodNodeDoctor        = "node.doctor"
	MethodLogsTail          = "node.logs.tail"
	MethodProcs             = "node.procs"
	MethodRunBundle         = "node.run.bundle"
	MethodHTTPProxy         = "node.http.proxy"
	MethodTeamProxyHTTP     = "node.team.proxy_http"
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
	PairingToken  string              `json:"pairing_token"`
	NodeID        string              `json:"node_id"`
	DisplayName   string              `json:"display_name,omitempty"`
	OS            string              `json:"os"`
	Arch          string              `json:"arch"`
	Hostname      string              `json:"hostname"`
	AgentVersion  string              `json:"agent_version"`
	Backends      []string            `json:"backends,omitempty"`
	LocalProfiles map[string][]string `json:"local_profiles,omitempty"`
}

type PairResponse struct {
	NodeID     string `json:"node_id"`
	NodeSecret string `json:"node_secret"`
	HubBaseURL string `json:"hub_base_url,omitempty"`
}

type RegisterPayload struct {
	OS            string              `json:"os"`
	Arch          string              `json:"arch"`
	Hostname      string              `json:"hostname"`
	AgentVersion  string              `json:"agent_version"`
	DisplayName   string              `json:"display_name,omitempty"`
	Backends      []string            `json:"backends,omitempty"`
	LocalProfiles map[string][]string `json:"local_profiles,omitempty"`
}

type HeartbeatPayload struct {
	AgentVersion  string              `json:"agent_version,omitempty"`
	Backends      []string            `json:"backends,omitempty"`
	LocalProfiles map[string][]string `json:"local_profiles,omitempty"`
	ActiveRuns    int                 `json:"active_runs"`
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
