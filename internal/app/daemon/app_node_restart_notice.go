package daemon

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

func (a *App) surfaceTargetNodeIDLocked(surface *state.SurfaceConsoleRecord) string {
	if a == nil || surface == nil {
		return team.LocalNodeID
	}
	if wkNode, _, ok := parseRemoteWorkspaceKeySimple(surface.ClaimedWorkspaceKey); ok {
		return wkNode
	}
	if instID := strings.TrimSpace(surface.AttachedInstanceID); instID != "" {
		if nodeID := a.remoteSessionNodeID(instID); nodeID != "" {
			return nodeID
		}
	}
	if gw := canonicalGatewayID(surface.GatewayID); gw != "" {
		return state.EffectiveBotNodeID(a.lookupBotCapabilitySettingsLocked(gw))
	}
	return team.LocalNodeID
}

func parseRemoteWorkspaceKeySimple(workspaceKey string) (string, string, bool) {
	trimmed := strings.TrimSpace(workspaceKey)
	if !strings.HasPrefix(trimmed, "node:") || strings.HasPrefix(trimmed, team.LocalNodeID+"|") {
		return "", "", false
	}
	rest := strings.TrimPrefix(trimmed, "node:")
	nodePart, pathPart, ok := strings.Cut(rest, "|")
	if !ok {
		return "", "", false
	}
	nodePart = strings.TrimSpace(nodePart)
	if nodePart == "" || nodePart == "local" {
		return "", "", false
	}
	return nodePart, pathPart, true
}

func formatNodeRestartNoticeText(nodeLabel, prevVersion, newVersion, prevFingerprint, newFingerprint string) string {
	nodeLabel = strings.TrimSpace(nodeLabel)
	prevVer := strings.TrimSpace(prevVersion)
	newVer := strings.TrimSpace(newVersion)
	prevFP := strings.TrimSpace(prevFingerprint)
	newFP := strings.TrimSpace(newFingerprint)
	versionChanged := prevVer != "" && newVer != "" && !strings.EqualFold(prevVer, newVer)
	fingerprintChanged := prevFP != "" && newFP != "" && !strings.EqualFold(prevFP, newFP)
	if versionChanged {
		return fmt.Sprintf("节点 %s 已更新（%s → %s）并重连，可继续发送消息。", nodeLabel, prevVer, newVer)
	}
	if fingerprintChanged && newVer != "" {
		return fmt.Sprintf("节点 %s 已更新至版本 %s 并重连，可继续发送消息。", nodeLabel, newVer)
	}
	return fmt.Sprintf("节点 %s 已重启并恢复在线，可继续发送消息。", nodeLabel)
}

func (a *App) handleNodeRestartNotice(nodeID, displayName, newBootID, prevVersion, newVersion, prevFingerprint, newFingerprint string) {
	if a == nil {
		return
	}
	nodeID = team.NormalizeNodeID(nodeID)
	if nodeID == "" || nodeID == team.LocalNodeID {
		return
	}
	nodeLabel := xutil.FirstNonEmpty(strings.TrimSpace(displayName), nodeID)
	noticeText := formatNodeRestartNoticeText(nodeLabel, prevVersion, newVersion, prevFingerprint, newFingerprint)
	dedupKey := "node_restart:" + nodeID + ":" + xutil.FirstNonEmpty(strings.TrimSpace(newBootID), fmt.Sprintf("%d", time.Now().UnixNano()))

	a.mu.Lock()
	if a.shuttingDown {
		a.mu.Unlock()
		return
	}
	surfaces := a.service.Surfaces()
	events := make([]eventcontract.Event, 0, len(surfaces))
	seen := make(map[string]struct{}, len(surfaces))
	for _, surface := range surfaces {
		if surface == nil || !surfaceAllowsDaemonLifecycleNotice(surface) {
			continue
		}
		if !surfaceHasActiveFreeSessionState(surface) {
			continue
		}
		if team.NormalizeNodeID(a.surfaceTargetNodeIDLocked(surface)) != nodeID {
			continue
		}
		surfaceID := strings.TrimSpace(surface.SurfaceSessionID)
		if surfaceID == "" {
			continue
		}
		if _, ok := seen[surfaceID]; ok {
			continue
		}
		seen[surfaceID] = struct{}{}
		notice := control.Notice{
			Code:             "remote_node_restarted",
			Title:            "远端节点重连",
			Text:             noticeText,
			ThemeKey:         "info",
			DeliveryDedupKey: dedupKey,
		}
		events = append(events, eventcontract.Event{
			Kind:             eventcontract.KindNotice,
			SurfaceSessionID: surfaceID,
			GatewayID:        surface.GatewayID,
			Notice:           &notice,
		})
	}
	a.mu.Unlock()

	if len(events) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, ev := range events {
		if err := a.deliverUIEventWithContext(ctx, ev); err != nil {
			log.Printf("node restart notice delivery failed: node=%s surface=%s err=%v", nodeID, ev.SurfaceSessionID, err)
		}
	}
}
