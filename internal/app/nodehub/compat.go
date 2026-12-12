package nodehub

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

var (
	// ErrNodeIncompatible indicates that a node's protocol or runtime version is
	// incompatible with this Hub and requires maintenance/OTA upgrade before
	// normal runs, interactive sessions, or data-plane operations can proceed.
	ErrNodeIncompatible = errors.New("nodehub: node incompatible")
)

const preRegisterWaitTimeout = 250 * time.Millisecond

// CompatibilityReason is kept local to the Hub for presentation. Wire clients
// continue receiving the existing human-readable reason and status.
type CompatibilityReason string

const (
	ProtocolTooOld  CompatibilityReason = "protocol_too_old"
	ProtocolDiffers CompatibilityReason = "protocol_differs"
	VersionDiffers  CompatibilityReason = "version_differs"
	BuildDiffers    CompatibilityReason = "build_differs"
)

// NodeCompatibilityReport describes a node's compatibility relative to the Hub.
type NodeCompatibilityReport struct {
	ReasonCode             CompatibilityReason          `json:"-"`
	NodeID                 string                       `json:"node_id"`
	Status                 team.NodeCompatibilityStatus `json:"status"`
	MaintenanceUpgradeOnly bool                         `json:"maintenance_upgrade_only,omitempty"`
	Reason                 string                       `json:"reason,omitempty"`
	ProtocolVersion        int                          `json:"protocol_version"`
	MinProtocolVersion     int                          `json:"min_protocol_version"`
	NodeVersion            string                       `json:"node_version,omitempty"`
	HubVersion             string                       `json:"hub_version,omitempty"`
	NodeBuildFingerprint   string                       `json:"node_build_fingerprint,omitempty"`
	HubBuildFingerprint    string                       `json:"hub_build_fingerprint,omitempty"`
}

func methodRequiresCompatibility(method string) bool {
	switch method {
	case MethodNodeRegister,
		MethodNodeHeartbeat,
		MethodNodeDoctor,
		MethodLogsTail,
		MethodNodeSelfUpgrade,
		MethodProcs,
		MethodRunBundle,
		MethodRunCancel:
		return false
	default:
		return true
	}
}

// ComputeNodeCompatibility computes a compatibility report for a stored NodeRecord.
func ComputeNodeCompatibility(hubVersion, hubBuildFP string, node team.NodeRecord) NodeCompatibilityReport {
	nodeID := team.NormalizeNodeID(node.ID)
	if nodeID == team.LocalNodeID {
		return NodeCompatibilityReport{
			NodeID:             team.LocalNodeID,
			Status:             team.NodeCompatibilityCompatible,
			ProtocolVersion:    ProtocolVersion,
			MinProtocolVersion: MinCompatibleProtocolVersion,
			NodeVersion:        strings.TrimSpace(hubVersion),
			HubVersion:         strings.TrimSpace(hubVersion),
		}
	}
	nodeProto := node.ProtocolVersion
	if nodeProto <= 0 {
		nodeProto = 1
	}
	hubVerTrim := strings.TrimSpace(hubVersion)
	nodeVerTrim := strings.TrimSpace(node.AgentVersion)
	hubFPTrim := strings.TrimSpace(hubBuildFP)
	nodeFPTrim := strings.TrimSpace(node.BuildFingerprint)

	report := NodeCompatibilityReport{
		NodeID:               nodeID,
		Status:               team.NodeCompatibilityCompatible,
		ProtocolVersion:      nodeProto,
		MinProtocolVersion:   MinCompatibleProtocolVersion,
		NodeVersion:          nodeVerTrim,
		HubVersion:           hubVerTrim,
		NodeBuildFingerprint: nodeFPTrim,
		HubBuildFingerprint:  hubFPTrim,
	}

	if nodeProto < MinCompatibleProtocolVersion {
		report.Status = team.NodeCompatibilityIncompatible
		report.ReasonCode = ProtocolTooOld
		report.MaintenanceUpgradeOnly = true
		report.Reason = fmt.Sprintf(
			"node protocol v%d is below minimum v%d (maintenance upgrade only)",
			nodeProto,
			MinCompatibleProtocolVersion,
		)
		return report
	}

	normHub := normalizeCompatVersion(hubVerTrim)
	normNode := normalizeCompatVersion(nodeVerTrim)
	if normHub != "" && normNode != normHub {
		report.Status = team.NodeCompatibilityUpdateRecommended
		report.ReasonCode = VersionDiffers
		report.Reason = fmt.Sprintf(
			"node version %s differs from hub version %s",
			nonEmptyVersionLabel(nodeVerTrim),
			hubVerTrim,
		)
		return report
	}

	// Binaries for different targets necessarily have different fingerprints.
	if strings.EqualFold(strings.TrimSpace(node.OS), runtime.GOOS) && strings.EqualFold(strings.TrimSpace(node.Arch), runtime.GOARCH) &&
		hubFPTrim != "" && nodeFPTrim != "" && !strings.EqualFold(hubFPTrim, nodeFPTrim) {
		report.Status = team.NodeCompatibilityUpdateRecommended
		report.ReasonCode = BuildDiffers
		report.Reason = "node build fingerprint differs from hub"
		return report
	}

	if nodeProto != ProtocolVersion {
		report.Status = team.NodeCompatibilityUpdateRecommended
		report.ReasonCode = ProtocolDiffers
		report.Reason = fmt.Sprintf("node protocol v%d differs from hub protocol v%d", nodeProto, ProtocolVersion)
		return report
	}

	return report
}

func normalizeCompatVersion(v string) string {
	trimmed := strings.TrimSpace(strings.ToLower(v))
	return strings.TrimPrefix(trimmed, "v")
}

func nonEmptyVersionLabel(v string) string {
	trimmed := strings.TrimSpace(v)
	if trimmed == "" {
		return "unknown"
	}
	return trimmed
}

// SetHubIdentity records the running Hub version and build fingerprint used for
// node compatibility checks.
func (r *Registry) SetHubIdentity(version, buildFingerprint string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.hubVersion = strings.TrimSpace(version)
	r.hubBuildFingerprint = strings.TrimSpace(buildFingerprint)
	r.mu.Unlock()
}

// Compatibility returns the current compatibility evaluation for nodeID.
func (r *Registry) Compatibility(nodeID string) NodeCompatibilityReport {
	return r.compatibilityForContext(context.Background(), nodeID)
}

func (r *Registry) compatibilityForContext(ctx context.Context, nodeID string) NodeCompatibilityReport {
	normalized := team.NormalizeNodeID(nodeID)
	if r == nil || normalized == team.LocalNodeID {
		return NodeCompatibilityReport{
			NodeID:             normalized,
			Status:             team.NodeCompatibilityCompatible,
			ProtocolVersion:    ProtocolVersion,
			MinProtocolVersion: MinCompatibleProtocolVersion,
		}
	}
	if ctx == nil {
		ctx = context.Background()
	}

	r.waitForActiveConnRegistration(ctx, normalized)

	r.mu.RLock()
	hubVer := r.hubVersion
	hubFP := r.hubBuildFingerprint
	meta, hasMeta := r.nodeMeta[normalized]
	store := r.store
	r.mu.RUnlock()

	if hasMeta && meta.protocolVersion > 0 {
		return ComputeNodeCompatibility(hubVer, hubFP, meta.nodeRecord(normalized))
	}

	if store != nil {
		rec, err := store.GetNode(ctx, normalized)
		if err == nil {
			// If the row came from HandlePair before any WS register ever completed
			// and there is an active connection that simply hasn't registered yet,
			// fall through cleanly. Once registered, rec holds real protocol_version.
			if rec.ProtocolVersion > 0 || !rec.LastHeartbeatAt.IsZero() || rec.BootID != "" {
				return ComputeNodeCompatibility(hubVer, hubFP, rec)
			}
		}
	}

	return NodeCompatibilityReport{
		NodeID:             normalized,
		Status:             team.NodeCompatibilityCompatible,
		ProtocolVersion:    ProtocolVersion,
		MinProtocolVersion: MinCompatibleProtocolVersion,
		HubVersion:         hubVer,
	}
}

// CheckCompatibility enforces the Hub-vs-Node compatibility gate and returns
// ErrNodeIncompatible when normal operations on nodeID must be blocked.
func (r *Registry) CheckCompatibility(nodeID string) error {
	return r.checkCompatibilityContext(context.Background(), nodeID)
}

func (r *Registry) checkCompatibilityContext(ctx context.Context, nodeID string) error {
	normalized := team.NormalizeNodeID(nodeID)
	if r == nil || normalized == team.LocalNodeID {
		return nil
	}
	report := r.compatibilityForContext(ctx, normalized)
	if report.Status == team.NodeCompatibilityIncompatible {
		return fmt.Errorf("%w: node %s (%s)", ErrNodeIncompatible, normalized, report.Reason)
	}
	return nil
}

func (r *Registry) waitForActiveConnRegistration(ctx context.Context, nodeID string) {
	r.mu.Lock()
	nc := r.conns[nodeID]
	_, hasMeta := r.nodeMeta[nodeID]
	store := r.store
	if nc == nil || hasMeta || store == nil {
		r.mu.Unlock()
		return
	}
	if r.connReg == nil {
		r.connReg = map[uint64]*connRegistrationState{}
	}
	connState := r.connReg[nc.id]
	if connState == nil {
		connState = &connRegistrationState{done: make(chan struct{})}
		r.connReg[nc.id] = connState
	}
	alreadyRegistered := connState.registered
	doneCh := connState.done
	r.mu.Unlock()

	if alreadyRegistered {
		return
	}

	// Only pause briefly when the DB row looks newly paired and has never registered yet.
	rec, err := store.GetNode(ctx, nodeID)
	if err != nil || !rec.LastHeartbeatAt.IsZero() || rec.BootID != "" {
		return
	}

	waitCtx, cancel := context.WithTimeout(ctx, preRegisterWaitTimeout)
	defer cancel()
	select {
	case <-doneCh:
	case <-nc.disconnected:
	case <-waitCtx.Done():
	}
}
