package preview

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

func isRemotePreviewNodeID(nodeID string) bool {
	trimmed := strings.TrimSpace(nodeID)
	return trimmed != "" && !strings.EqualFold(trimmed, "local") && !strings.EqualFold(trimmed, "node:local")
}

func (p *DriveMarkdownPreviewer) planRemotePreview(ctx context.Context, req FinalBlockPreviewRequest, ref PreviewReference) (*PreviewPlan, bool, error) {
	if p == nil || p.remoteSnapshotter == nil {
		return nil, false, nil
	}
	target, ok := normalizePreviewReferenceTarget(ref.RawTarget)
	if !ok {
		return nil, false, nil
	}
	cleanTarget, _, _ := splitPreviewLocationSuffix(target)
	if _, _, supported := previewArtifactMetadata(cleanTarget); !supported {
		return nil, false, nil
	}

	nodeID := strings.TrimSpace(req.NodeID)
	baseDirs := remotePreviewBaseDirs(req)
	if len(baseDirs) == 0 {
		return nil, false, nil
	}

	snap, err := p.remoteSnapshotter.SnapshotRemotePreview(ctx, RemotePreviewSnapshotRequest{
		NodeID:       nodeID,
		BaseDirs:     baseDirs,
		RawTarget:    cleanTarget,
		MaxFileBytes: p.config.MaxFileBytes,
	})
	if err != nil {
		return nil, true, err
	}
	if !snap.Found || strings.TrimSpace(snap.ExternalBlobRef) == "" {
		return nil, false, nil
	}

	sourcePath := strings.TrimSpace(snap.SourcePath)
	if sourcePath == "" {
		sourcePath = cleanTarget
	}
	artifactKind, defaultMIME, supported := previewArtifactMetadata(sourcePath)
	if !supported {
		return nil, false, nil
	}
	mimeType := strings.TrimSpace(snap.MIMEType)
	if mimeType == "" {
		mimeType = defaultMIME
	}
	rendererKind := previewRendererKind(sourcePath, artifactKind, mimeType)

	return &PreviewPlan{
		HandlerID: "markdown_file",
		Artifact: PreparedPreviewArtifact{
			SourcePath:      state.FormatRemoteWorkspaceKey(nodeID, sourcePath),
			DisplayName:     xutil.FirstNonEmpty(strings.TrimSpace(snap.DisplayName), filepath.Base(sourcePath)),
			ContentHash:     strings.TrimSpace(snap.ContentHash),
			ArtifactKind:    artifactKind,
			MIMEType:        mimeType,
			RendererKind:    rendererKind,
			SizeBytes:       snap.SizeBytes,
			ExternalBlobRef: strings.TrimSpace(snap.ExternalBlobRef),
		},
		Deliveries: []PreviewDeliveryPlan{{
			Kind: PreviewDeliveryWebFileLink,
		}},
	}, true, nil
}

func remotePreviewBaseDirs(req FinalBlockPreviewRequest) []string {
	raw := make([]string, 0, len(req.ExtraRoots)+2)
	raw = append(raw, req.ThreadCWD, req.WorkspaceRoot)
	raw = append(raw, req.ExtraRoots...)

	out := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, entry := range raw {
		trimmed := strings.TrimSpace(entry)
		if trimmed == "" {
			continue
		}
		if _, unwrapped, isRemote := state.ParseRemoteWorkspaceKey(trimmed); isRemote {
			trimmed = strings.TrimSpace(unwrapped)
		}
		if trimmed == "" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		out = append(out, trimmed)
	}
	return out
}
