package nodehub

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

// RemoteNodeProvider implements team.NodeProvider over WebSocket RPC calls to a paired Edge Node.
type RemoteNodeProvider struct {
	nodeID   string
	registry *Registry
	hubURL   string
}

func NewRemoteNodeProvider(nodeID string, registry *Registry, hubURL string) *RemoteNodeProvider {
	return &RemoteNodeProvider{
		nodeID:   team.NormalizeNodeID(nodeID),
		registry: registry,
		hubURL:   hubURL,
	}
}

func (p *RemoteNodeProvider) NodeID() string { return p.nodeID }

func (p *RemoteNodeProvider) Capability(ctx context.Context) (*team.NodeCapabilitySummary, error) {
	if p.registry == nil || p.registry.store == nil {
		return &team.NodeCapabilitySummary{NodeID: p.nodeID, Online: p.registry != nil && p.registry.IsOnline(p.nodeID)}, nil
	}
	n, err := p.registry.store.GetNode(ctx, p.nodeID)
	if err != nil {
		return nil, err
	}
	return &team.NodeCapabilitySummary{
		NodeID:        n.ID,
		Hostname:      n.Hostname,
		OS:            n.OS,
		Arch:          n.Arch,
		AgentVersion:  n.AgentVersion,
		Online:        p.registry.IsOnline(p.nodeID),
		LastHeartbeat: n.LastHeartbeatAt,
	}, nil
}

func (p *RemoteNodeProvider) ValidateWorkspace(ctx context.Context, path string) (*team.WorkspaceProbeResult, error) {
	var out team.WorkspaceProbeResult
	err := p.registry.Call(ctx, p.nodeID, MethodWorkspaceValidate, map[string]string{"path": path}, &out)
	return &out, err
}

func (p *RemoteNodeProvider) BootstrapGitRepo(ctx context.Context, req *team.GitBootstrapRequest) (*team.GitBootstrapResult, error) {
	if req == nil {
		return nil, fmt.Errorf("nil GitBootstrapRequest")
	}
	var out team.GitBootstrapResult
	err := p.registry.Call(ctx, p.nodeID, MethodGitBootstrap, req, &out)
	return &out, err
}

func (p *RemoteNodeProvider) PackageSeed(ctx context.Context, req *team.SeedPackageRequest) (*team.SeedPackageResult, error) {
	if req == nil {
		return nil, fmt.Errorf("nil SeedPackageRequest")
	}
	var out team.SeedPackageResult
	err := p.registry.Call(ctx, p.nodeID, MethodSeedPackage, req, &out)
	return &out, err
}

func (p *RemoteNodeProvider) PrepareRunContext(ctx context.Context, req *team.PrepareRunRequest) (*team.PrepareRunResult, error) {
	if req == nil {
		return nil, fmt.Errorf("nil PrepareRunRequest")
	}
	var out team.PrepareRunResult
	err := p.registry.Call(ctx, p.nodeID, MethodRunPrepare, req, &out)
	return &out, remoteDispatchError(err)
}

func (p *RemoteNodeProvider) EnsureSlotAndRun(ctx context.Context, req *team.RunDispatchRequest, _ func(team.RunStreamEvent)) (*team.RunDispatchResult, error) {
	if req == nil {
		return nil, fmt.Errorf("nil RunDispatchRequest")
	}
	var ack map[string]any
	if err := p.registry.Call(ctx, p.nodeID, MethodRunStart, req, &ack); err != nil {
		return nil, remoteDispatchError(err)
	}
	return &team.RunDispatchResult{
		RunID:  req.RunID,
		Status: string(team.RunRunning),
	}, nil
}

func remoteDispatchError(err error) error {
	if errors.Is(err, ErrNodeOffline) {
		return fmt.Errorf("%w: %v", team.ErrNodeOffline, err)
	}
	var rpcErr *RPCError
	if errors.As(err, &rpcErr) && rpcErr.Code == "ERR_BACKEND_BUSY" {
		return fmt.Errorf("%w: %s", team.ErrBackendUpgradeInProgress, rpcErr.Message)
	}
	return err
}

func (p *RemoteNodeProvider) CancelRun(ctx context.Context, runID string, reason string) error {
	var ack map[string]any
	return p.registry.Call(ctx, p.nodeID, MethodRunCancel, map[string]string{
		"run_id": runID,
		"reason": reason,
	}, &ack)
}

func (p *RemoteNodeProvider) FetchPreviewRefs(ctx context.Context, req *team.PreviewFetchRequest) (*team.PreviewFetchResult, error) {
	var out team.PreviewFetchResult
	err := p.registry.Call(ctx, p.nodeID, MethodPreviewFetchRefs, req, &out)
	return &out, err
}

func (p *RemoteNodeProvider) RunGitVerify(ctx context.Context, req *team.GitVerifyRequest) (*team.GitVerifyResult, error) {
	var out team.GitVerifyResult
	err := p.registry.Call(ctx, p.nodeID, MethodGitVerify, req, &out)
	return &out, err
}

func (p *RemoteNodeProvider) Doctor(ctx context.Context) (*team.NodeDoctorReport, error) {
	var out team.NodeDoctorReport
	err := p.registry.Call(ctx, p.nodeID, MethodNodeDoctor, map[string]any{}, &out)
	return &out, err
}

func (p *RemoteNodeProvider) TailLogs(ctx context.Context, req *team.LogTailRequest) ([]string, error) {
	var out struct {
		Lines []string `json:"lines"`
	}
	err := p.registry.Call(ctx, p.nodeID, MethodLogsTail, req, &out)
	return out.Lines, err
}

func (p *RemoteNodeProvider) ListProcs(ctx context.Context) ([]team.ManagedProcInfo, error) {
	var out []team.ManagedProcInfo
	err := p.registry.Call(ctx, p.nodeID, MethodProcs, map[string]any{}, &out)
	return out, err
}

func (p *RemoteNodeProvider) ExportRunBundle(ctx context.Context, runID string) (*team.ExchangeUploadRef, error) {
	var out team.ExchangeUploadRef
	err := p.registry.Call(ctx, p.nodeID, MethodRunBundle, map[string]string{"run_id": runID}, &out)
	return &out, err
}

func (p *RemoteNodeProvider) UpgradeHarness(ctx context.Context, req *team.HarnessUpgradeRequest) (*team.HarnessUpgradeResult, error) {
	if req == nil {
		return nil, fmt.Errorf("nil HarnessUpgradeRequest")
	}
	ctx, cancel := harnessUpgradeContext(ctx)
	defer cancel()
	var out team.HarnessUpgradeResult
	err := p.registry.Call(ctx, p.nodeID, MethodHarnessUpgrade, req, &out)
	return &out, err
}

// CLI installers can legitimately outlast the short control-RPC timeout. Keep
// the caller's earlier deadline/cancellation while giving upgrades a bounded window.
func harnessUpgradeContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(ctx, 10*time.Minute)
}

var _ team.NodeProvider = (*RemoteNodeProvider)(nil)

func (p *RemoteNodeProvider) InspectRoleKit(ctx context.Context, roleID string) (*team.RoleKitSnapshot, error) {
	var out team.RoleKitSnapshot
	err := p.registry.Call(ctx, p.nodeID, MethodRoleKitInspect, team.RoleKitRequest{RoleID: roleID}, &out)
	return &out, err
}

func (p *RemoteNodeProvider) DeleteRoleKitEntry(ctx context.Context, req team.RoleKitRequest) (*team.RoleKitSnapshot, error) {
	var out team.RoleKitSnapshot
	err := p.registry.Call(ctx, p.nodeID, MethodRoleKitDelete, req, &out)
	var rpcErr *RPCError
	if errors.As(err, &rpcErr) {
		switch rpcErr.Code {
		case "INVALID_ARGUMENT":
			err = fmt.Errorf("%w: %s", team.ErrInvalidArgument, rpcErr.Message)
		case "NOT_FOUND":
			err = fmt.Errorf("%w: %s", team.ErrNotFound, rpcErr.Message)
		}
	}
	return &out, err
}
