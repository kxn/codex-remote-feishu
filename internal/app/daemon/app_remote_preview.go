package daemon

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	previewpkg "github.com/kxn/codex-remote-feishu/internal/adapter/feishu/preview"
	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

const (
	remoteNodeBlobRefPrefix   = "nodeblob:"
	remotePreviewReadChunkLen = 512 << 10
	remotePreviewRPCTimeout   = 15 * time.Second
)

type daemonRemotePreviewSnapshotter struct {
	app *App
}

func (a *App) configureRemotePreview(previewer previewpkg.FinalBlockPreviewService) {
	if a == nil || previewer == nil {
		return
	}
	if configurable, ok := previewer.(previewpkg.RemotePreviewConfigurable); ok {
		configurable.SetRemotePreviewSnapshotter(daemonRemotePreviewSnapshotter{app: a})
	}
}

func (s daemonRemotePreviewSnapshotter) SnapshotRemotePreview(ctx context.Context, req previewpkg.RemotePreviewSnapshotRequest) (previewpkg.RemotePreviewSnapshotResult, error) {
	if s.app == nil {
		return previewpkg.RemotePreviewSnapshotResult{}, nil
	}
	normNodeID := team.NormalizeNodeID(req.NodeID)
	if normNodeID == "" || normNodeID == team.LocalNodeID {
		return previewpkg.RemotePreviewSnapshotResult{}, nil
	}
	nh := s.app.activeNodeHub()
	if nh == nil || !nh.Registry().IsOnline(normNodeID) {
		return previewpkg.RemotePreviewSnapshotResult{}, nil
	}

	callCtx := ctx
	if callCtx == nil {
		callCtx = context.Background()
	}
	callCtx, cancel := context.WithTimeout(callCtx, remotePreviewRPCTimeout)
	defer cancel()

	resp, err := nh.Registry().PreviewSnapshot(callCtx, normNodeID, nodehub.PreviewSnapshotRequest{
		BaseDirs:     req.BaseDirs,
		RawTarget:    req.RawTarget,
		MaxFileBytes: req.MaxFileBytes,
	})
	if err != nil {
		var rpcErr *nodehub.RPCError
		if errors.As(err, &rpcErr) && rpcErr.Code == "NOT_IMPLEMENTED" {
			return previewpkg.RemotePreviewSnapshotResult{}, nil
		}
		if errors.Is(err, nodehub.ErrNodeOffline) || errors.Is(err, nodehub.ErrNodeIncompatible) {
			return previewpkg.RemotePreviewSnapshotResult{}, nil
		}
		return previewpkg.RemotePreviewSnapshotResult{}, err
	}
	if !resp.Found || strings.TrimSpace(resp.BlobHash) == "" {
		return previewpkg.RemotePreviewSnapshotResult{}, nil
	}
	return previewpkg.RemotePreviewSnapshotResult{
		Found:           true,
		SourcePath:      strings.TrimSpace(resp.SourcePath),
		DisplayName:     strings.TrimSpace(resp.DisplayName),
		ContentHash:     strings.TrimSpace(resp.BlobHash),
		MIMEType:        strings.TrimSpace(resp.MIMEType),
		SizeBytes:       resp.SizeBytes,
		ExternalBlobRef: formatRemoteNodeBlobRef(normNodeID, resp.BlobHash),
	}, nil
}

func formatRemoteNodeBlobRef(nodeID, blobHash string) string {
	return remoteNodeBlobRefPrefix + team.NormalizeNodeID(nodeID) + "|" + strings.ToLower(strings.TrimSpace(blobHash))
}

func parseRemoteNodeBlobRef(externalRef string) (nodeID, blobHash string, ok bool) {
	trimmed := strings.TrimSpace(externalRef)
	if !strings.HasPrefix(trimmed, remoteNodeBlobRefPrefix) {
		return "", "", false
	}
	rest := strings.TrimPrefix(trimmed, remoteNodeBlobRefPrefix)
	rawNode, rawHash, hasSep := strings.Cut(rest, "|")
	if !hasSep {
		return "", "", false
	}
	nodeID = team.NormalizeNodeID(rawNode)
	blobHash = strings.ToLower(strings.TrimSpace(rawHash))
	if nodeID == "" || nodeID == team.LocalNodeID || blobHash == "" {
		return "", "", false
	}
	return nodeID, blobHash, true
}

func (a *App) openRemoteNodePreviewBlob(ctx context.Context, nodeID, blobHash string) (io.ReadCloser, error) {
	if a == nil {
		return nil, fmt.Errorf("app is not configured")
	}
	normNodeID := team.NormalizeNodeID(nodeID)
	nh := a.activeNodeHub()
	if nh == nil || !nh.Registry().IsOnline(normNodeID) {
		return nil, fmt.Errorf("%w: %s", nodehub.ErrNodeOffline, normNodeID)
	}
	if ctx == nil {
		ctx = context.Background()
	}

	first, err := fetchRemoteNodeBlobChunk(ctx, nh.Registry(), normNodeID, blobHash, 0)
	if err != nil {
		return nil, err
	}
	firstBytes, err := base64.StdEncoding.DecodeString(first.DataBase64)
	if err != nil {
		return nil, fmt.Errorf("decode remote preview chunk: %w", err)
	}
	return &remoteNodeBlobReader{
		ctx:       ctx,
		registry:  nh.Registry(),
		nodeID:    normNodeID,
		blobHash:  blobHash,
		buf:       firstBytes,
		nextOff:   first.NextOffset,
		remoteEOF: first.EOF,
	}, nil
}

func fetchRemoteNodeBlobChunk(ctx context.Context, reg *nodehub.Registry, nodeID, blobHash string, offset int64) (nodehub.PreviewReadResponse, error) {
	if reg == nil {
		return nodehub.PreviewReadResponse{}, nodehub.ErrNodeOffline
	}
	callCtx, cancel := context.WithTimeout(ctx, remotePreviewRPCTimeout)
	defer cancel()
	resp, err := reg.PreviewRead(callCtx, nodeID, nodehub.PreviewReadRequest{
		BlobHash: blobHash,
		Offset:   offset,
		MaxBytes: remotePreviewReadChunkLen,
	})
	if err != nil {
		var rpcErr *nodehub.RPCError
		if errors.As(err, &rpcErr) && rpcErr.Code == "NOT_FOUND" {
			return nodehub.PreviewReadResponse{}, os.ErrNotExist
		}
		return nodehub.PreviewReadResponse{}, err
	}
	return resp, nil
}

type remoteNodeBlobReader struct {
	ctx       context.Context
	registry  *nodehub.Registry
	nodeID    string
	blobHash  string
	buf       []byte
	pos       int
	nextOff   int64
	remoteEOF bool
	closed    bool
}

func (r *remoteNodeBlobReader) Read(p []byte) (int, error) {
	if r.closed {
		return 0, io.ErrClosedPipe
	}
	for r.pos >= len(r.buf) {
		if r.remoteEOF {
			return 0, io.EOF
		}
		chunk, err := fetchRemoteNodeBlobChunk(r.ctx, r.registry, r.nodeID, r.blobHash, r.nextOff)
		if err != nil {
			return 0, err
		}
		decoded, err := base64.StdEncoding.DecodeString(chunk.DataBase64)
		if err != nil {
			return 0, fmt.Errorf("decode remote preview chunk: %w", err)
		}
		r.buf = decoded
		r.pos = 0
		r.nextOff = chunk.NextOffset
		r.remoteEOF = chunk.EOF
		if len(r.buf) == 0 && r.remoteEOF {
			return 0, io.EOF
		}
	}
	n := copy(p, r.buf[r.pos:])
	r.pos += n
	return n, nil
}

func (r *remoteNodeBlobReader) Close() error {
	r.closed = true
	r.buf = nil
	return nil
}
