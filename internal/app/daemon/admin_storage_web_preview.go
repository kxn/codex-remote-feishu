package daemon

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	previewpkg "github.com/kxn/codex-remote-feishu/internal/adapter/feishu/preview"
	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

const webPreviewCacheNodeRPCTimeout = 4 * time.Second

type webPreviewCacheLocalSummary struct {
	RootDir     string `json:"rootDir"`
	FileCount   int    `json:"fileCount"`
	RecordCount int    `json:"recordCount"`
	TotalBytes  int64  `json:"totalBytes"`
	MaxBytes    int64  `json:"maxBytes"`
	TTLHours    int    `json:"ttlHours"`
}

type webPreviewCacheNodeEntry struct {
	NodeID       string `json:"nodeId"`
	DisplayName  string `json:"displayName,omitempty"`
	Online       bool   `json:"online"`
	Status       string `json:"status"`
	RootDir      string `json:"rootDir,omitempty"`
	FileCount    int    `json:"fileCount"`
	TotalBytes   int64  `json:"totalBytes"`
	MaxBytes     int64  `json:"maxBytes,omitempty"`
	TTLHours     int    `json:"ttlHours,omitempty"`
	DeletedFiles int    `json:"deletedFiles,omitempty"`
	DeletedBytes int64  `json:"deletedBytes,omitempty"`
	Error        string `json:"error,omitempty"`
}

type webPreviewCacheStatusResponse struct {
	Local            webPreviewCacheLocalSummary `json:"local"`
	Nodes            []webPreviewCacheNodeEntry  `json:"nodes"`
	TotalFiles       int                         `json:"totalFiles"`
	TotalBytes       int64                       `json:"totalBytes"`
	OnlineNodeCount  int                         `json:"onlineNodeCount"`
	OfflineNodeCount int                         `json:"offlineNodeCount"`
}

type webPreviewCacheCleanupRequest struct {
	OlderThanHours int  `json:"olderThanHours,omitempty"`
	All            bool `json:"all,omitempty"`
}

type webPreviewCacheCleanupResponse struct {
	Local               webPreviewCacheLocalSummary `json:"local"`
	Nodes               []webPreviewCacheNodeEntry  `json:"nodes"`
	DeletedFiles        int                         `json:"deletedFiles"`
	DeletedBytes        int64                       `json:"deletedBytes"`
	RemainingFiles      int                         `json:"remainingFiles"`
	RemainingBytes      int64                       `json:"remainingBytes"`
	OnlineNodeCount     int                         `json:"onlineNodeCount"`
	OfflineNodeCount    int                         `json:"offlineNodeCount"`
	SkippedOfflineNodes []string                    `json:"skippedOfflineNodes,omitempty"`
}

func (a *App) localWebPreviewCacheAdmin() previewpkg.WebPreviewCacheAdminService {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	previewer := a.finalBlockPreviewer
	a.mu.Unlock()
	admin, _ := previewer.(previewpkg.WebPreviewCacheAdminService)
	return admin
}

func (a *App) collectWebPreviewNodes(ctx context.Context) ([]team.NodeRecord, *nodehub.Server) {
	if a == nil {
		return nil, nil
	}
	nh := a.activeNodeHub()
	store := a.existingNodeStoreNoAppLock()
	if store == nil {
		var err error
		store, err = a.openNodesStoreForAdmin()
		if err != nil {
			store = nil
		}
	}
	if store == nil {
		return nil, nh
	}
	records, err := store.ListNodes(ctx)
	if err != nil {
		return nil, nh
	}
	out := make([]team.NodeRecord, 0, len(records))
	for _, rec := range records {
		if rec.IsLocal || team.NormalizeNodeID(rec.ID) == team.LocalNodeID {
			continue
		}
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].ID < out[j].ID
	})
	return out, nh
}

func (a *App) handleWebPreviewCacheStatus(w http.ResponseWriter, r *http.Request) {
	var localSummary webPreviewCacheLocalSummary
	if admin := a.localWebPreviewCacheAdmin(); admin != nil {
		st, err := admin.WebPreviewCacheStatus()
		if err != nil {
			writeAPIError(w, http.StatusInternalServerError, apiError{
				Code:    "web_preview_status_failed",
				Message: "读取本机网页预览缓存状态失败。",
				Details: err.Error(),
			})
			return
		}
		localSummary = webPreviewCacheLocalSummary{
			RootDir:     st.RootDir,
			FileCount:   st.FileCount,
			RecordCount: st.RecordCount,
			TotalBytes:  st.TotalBytes,
			MaxBytes:    st.MaxBytes,
			TTLHours:    st.TTLHours,
		}
	}

	records, nh := a.collectWebPreviewNodes(r.Context())
	entries := make([]webPreviewCacheNodeEntry, len(records))
	var wg sync.WaitGroup
	for i, rec := range records {
		nodeID := team.NormalizeNodeID(rec.ID)
		displayName := xutil.FirstNonEmpty(strings.TrimSpace(rec.DisplayName), nodeID)
		online := nh != nil && nh.Registry().IsOnline(nodeID)
		if !online {
			entries[i] = webPreviewCacheNodeEntry{
				NodeID:      nodeID,
				DisplayName: displayName,
				Online:      false,
				Status:      "offline",
			}
			continue
		}
		wg.Add(1)
		go func(idx int, id, name string) {
			defer wg.Done()
			callCtx, cancel := context.WithTimeout(r.Context(), webPreviewCacheNodeRPCTimeout)
			defer cancel()
			res, err := nh.Registry().PreviewCacheStatus(callCtx, id)
			if err != nil {
				entries[idx] = webPreviewCacheNodeEntry{
					NodeID:      id,
					DisplayName: name,
					Online:      true,
					Status:      "error",
					Error:       err.Error(),
				}
				return
			}
			entries[idx] = webPreviewCacheNodeEntry{
				NodeID:      id,
				DisplayName: name,
				Online:      true,
				Status:      "ok",
				RootDir:     res.RootDir,
				FileCount:   res.FileCount,
				TotalBytes:  res.TotalBytes,
				MaxBytes:    res.MaxBytes,
				TTLHours:    res.TTLHours,
			}
		}(i, nodeID, displayName)
	}
	wg.Wait()

	resp := webPreviewCacheStatusResponse{
		Local:      localSummary,
		Nodes:      entries,
		TotalFiles: localSummary.FileCount,
		TotalBytes: localSummary.TotalBytes,
	}
	for _, e := range entries {
		if e.Online {
			resp.OnlineNodeCount++
			resp.TotalFiles += e.FileCount
			resp.TotalBytes += e.TotalBytes
		} else {
			resp.OfflineNodeCount++
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (a *App) handleWebPreviewCacheCleanup(w http.ResponseWriter, r *http.Request) {
	req := webPreviewCacheCleanupRequest{All: true}
	if r.Body != nil && r.Body != http.NoBody {
		defer r.Body.Close()
		if body, err := io.ReadAll(r.Body); err != nil {
			writeAPIError(w, http.StatusBadRequest, apiError{
				Code:    "invalid_request",
				Message: "读取清理参数失败。",
				Details: err.Error(),
			})
			return
		} else if len(strings.TrimSpace(string(body))) > 0 {
			r.Body = io.NopCloser(strings.NewReader(string(body)))
			req = webPreviewCacheCleanupRequest{}
			if err := decodeJSONBody(r, &req); err != nil && !errors.Is(err, io.EOF) {
				writeAPIError(w, http.StatusBadRequest, apiError{
					Code:    "invalid_request",
					Message: "解析清理参数失败。",
					Details: err.Error(),
				})
				return
			}
		}
	}

	var (
		localSummary webPreviewCacheLocalSummary
		deletedFiles int
		deletedBytes int64
	)
	if admin := a.localWebPreviewCacheAdmin(); admin != nil {
		clRes, err := admin.CleanupWebPreviewCache(time.Now().UTC(), req.OlderThanHours, req.All)
		if err != nil {
			writeAPIError(w, http.StatusInternalServerError, apiError{
				Code:    "web_preview_cleanup_failed",
				Message: "清理本机网页预览缓存失败。",
				Details: err.Error(),
			})
			return
		}
		deletedFiles += clRes.DeletedFiles
		deletedBytes += clRes.DeletedBytes
		st, _ := admin.WebPreviewCacheStatus()
		localSummary = webPreviewCacheLocalSummary{
			RootDir:     xutil.FirstNonEmpty(st.RootDir, clRes.RootDir),
			FileCount:   clRes.RemainingFileCount,
			RecordCount: st.RecordCount,
			TotalBytes:  clRes.RemainingBytes,
			MaxBytes:    st.MaxBytes,
			TTLHours:    st.TTLHours,
		}
	}

	records, nh := a.collectWebPreviewNodes(r.Context())
	entries := make([]webPreviewCacheNodeEntry, len(records))
	var wg sync.WaitGroup
	for i, rec := range records {
		nodeID := team.NormalizeNodeID(rec.ID)
		displayName := xutil.FirstNonEmpty(strings.TrimSpace(rec.DisplayName), nodeID)
		online := nh != nil && nh.Registry().IsOnline(nodeID)
		if !online {
			entries[i] = webPreviewCacheNodeEntry{
				NodeID:      nodeID,
				DisplayName: displayName,
				Online:      false,
				Status:      "offline",
			}
			continue
		}
		wg.Add(1)
		go func(idx int, id, name string) {
			defer wg.Done()
			callCtx, cancel := context.WithTimeout(r.Context(), webPreviewCacheNodeRPCTimeout)
			defer cancel()
			res, err := nh.Registry().PreviewCacheCleanup(callCtx, id, nodehub.PreviewCacheCleanupRequest{
				OlderThanHours: req.OlderThanHours,
				All:            req.All,
			})
			if err != nil {
				entries[idx] = webPreviewCacheNodeEntry{
					NodeID:      id,
					DisplayName: name,
					Online:      true,
					Status:      "error",
					Error:       err.Error(),
				}
				return
			}
			entries[idx] = webPreviewCacheNodeEntry{
				NodeID:       id,
				DisplayName:  name,
				Online:       true,
				Status:       "ok",
				RootDir:      res.RootDir,
				FileCount:    res.RemainingFileCount,
				TotalBytes:   res.RemainingBytes,
				DeletedFiles: res.DeletedFiles,
				DeletedBytes: res.DeletedBytes,
			}
		}(i, nodeID, displayName)
	}
	wg.Wait()

	resp := webPreviewCacheCleanupResponse{
		Local:          localSummary,
		Nodes:          entries,
		DeletedFiles:   deletedFiles,
		DeletedBytes:   deletedBytes,
		RemainingFiles: localSummary.FileCount,
		RemainingBytes: localSummary.TotalBytes,
	}
	for _, e := range entries {
		if !e.Online {
			resp.OfflineNodeCount++
			resp.SkippedOfflineNodes = append(resp.SkippedOfflineNodes, e.DisplayName)
			continue
		}
		resp.OnlineNodeCount++
		resp.DeletedFiles += e.DeletedFiles
		resp.DeletedBytes += e.DeletedBytes
		resp.RemainingFiles += e.FileCount
		resp.RemainingBytes += e.TotalBytes
	}
	writeJSON(w, http.StatusOK, resp)
}
