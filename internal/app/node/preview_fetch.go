package node

import (
	"context"
	"encoding/base64"
	"fmt"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

const (
	DefaultPreviewMaxBytes      int64 = 10 << 20
	DefaultPreviewBatchMaxBytes int64 = 25 << 20
)

// FetchPreviewRefs retrieves referenced preview files within BaseDir up to MaxBytes (default 10MB)
// per file and 25MB per batch; oversized files are uploaded to Hub Exchange and downgraded to "too_large".
func FetchPreviewRefs(ctx context.Context, cfg NodeConfig, req team.PreviewFetchRequest) (*team.PreviewFetchResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cfg = cfg.Normalized("")
	maxBytes := req.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultPreviewMaxBytes
	}

	allowedRoots := buildAllowedPreviewRoots(cfg, req.BaseDir)
	if len(allowedRoots) == 0 {
		return &team.PreviewFetchResult{}, nil
	}

	res := &team.PreviewFetchResult{
		Items: make([]team.PreviewFetchItem, 0, len(req.Refs)),
	}
	var batchBytes int64

	for _, ref := range req.Refs {
		rawPath := strings.TrimSpace(ref.Path)
		if rawPath == "" {
			continue
		}
		resolved, status := resolveSafePreviewPath(rawPath, allowedRoots)
		if status != "" {
			res.Items = append(res.Items, team.PreviewFetchItem{
				Path:   rawPath,
				Status: status,
				Error:  "path outside allowed preview base directory",
			})
			continue
		}
		info, err := os.Stat(resolved)
		if err != nil {
			res.Items = append(res.Items, team.PreviewFetchItem{
				Path:   rawPath,
				Status: "missing",
				Error:  err.Error(),
			})
			continue
		}
		if info.IsDir() {
			res.Items = append(res.Items, team.PreviewFetchItem{
				Path:   rawPath,
				Status: "missing",
				Error:  "target is a directory",
			})
			continue
		}
		size := info.Size()
		if size > maxBytes || (batchBytes+size > DefaultPreviewBatchMaxBytes && size > 0) {
			item := team.PreviewFetchItem{
				Path:      rawPath,
				Status:    "too_large",
				SizeBytes: size,
				MimeType:  detectFileMIME(resolved, nil),
			}
			if cfg.HubBaseURL != "" && cfg.NodeSecret != "" {
				f, openErr := os.Open(resolved)
				if openErr == nil {
					uploaded, upErr := UploadToExchange(ctx, cfg, ExchangePutHeaders{
						Filename: filepath.Base(resolved),
						MimeType: item.MimeType,
						Scope:    "artifact",
					}, f)
					_ = f.Close()
					if upErr == nil && uploaded != nil {
						item.ExchangeID = uploaded.ID
					} else if upErr != nil {
						item.Error = upErr.Error()
					}
				} else {
					item.Error = openErr.Error()
				}
			}
			res.Items = append(res.Items, item)
			continue
		}

		rawBytes, readErr := os.ReadFile(resolved)
		if readErr != nil {
			res.Items = append(res.Items, team.PreviewFetchItem{
				Path:   rawPath,
				Status: "missing",
				Error:  readErr.Error(),
			})
			continue
		}
		batchBytes += int64(len(rawBytes))
		res.Items = append(res.Items, team.PreviewFetchItem{
			Path:          rawPath,
			Status:        "ok",
			MimeType:      detectFileMIME(resolved, rawBytes),
			SizeBytes:     int64(len(rawBytes)),
			ContentBase64: base64.StdEncoding.EncodeToString(rawBytes),
		})
	}
	return res, nil
}

func buildAllowedPreviewRoots(cfg NodeConfig, baseDir string) []string {
	var candidates []string
	if cleanBase := strings.TrimSpace(baseDir); cleanBase != "" {
		candidates = append(candidates, cleanBase)
	}
	if cfg.StateDir != "" {
		candidates = append(candidates, cfg.StateDir)
	}
	if cfg.WorkspaceRootDir != "" {
		candidates = append(candidates, cfg.WorkspaceRootDir)
	}
	var out []string
	seen := map[string]bool{}
	for _, c := range candidates {
		abs := filepath.Clean(c)
		if realPath, err := filepath.EvalSymlinks(abs); err == nil {
			abs = realPath
		}
		if !seen[abs] {
			seen[abs] = true
			out = append(out, abs)
		}
	}
	return out
}

func resolveSafePreviewPath(rawPath string, allowedRoots []string) (resolved string, status string) {
	if len(allowedRoots) == 0 {
		return "", "denied"
	}
	primaryBase := allowedRoots[0]
	normalized := strings.ReplaceAll(strings.TrimSpace(rawPath), "\\", string(filepath.Separator))
	var candidate string
	if filepath.IsAbs(normalized) || (len(normalized) >= 2 && normalized[1] == ':') {
		candidate = filepath.Clean(normalized)
	} else {
		cleanedRel := filepath.Clean(normalized)
		if cleanedRel == ".." || strings.HasPrefix(cleanedRel, ".."+string(filepath.Separator)) {
			return "", "denied"
		}
		candidate = filepath.Clean(filepath.Join(primaryBase, cleanedRel))
	}

	realCand := candidate
	if evalPath, err := filepath.EvalSymlinks(candidate); err == nil {
		realCand = evalPath
	} else if !os.IsNotExist(err) {
		return "", "missing"
	}

	// Strictly enforce boundary check against allowedRoots.
	for i, root := range allowedRoots {
		// If the caller supplied an explicit BaseDir (index 0), relative paths may only resolve within BaseDir,
		// while absolute paths must still be inside BaseDir or node StateDir/WorkspaceRootDir.
		if i > 0 && !filepath.IsAbs(normalized) {
			continue
		}
		if pathWithinRoot(realCand, root) {
			return realCand, ""
		}
	}
	return "", "denied"
}

func pathWithinRoot(target, root string) bool {
	target = filepath.Clean(target)
	root = filepath.Clean(root)
	if target == root {
		return true
	}
	return strings.HasPrefix(target, root+string(filepath.Separator))
}

func detectFileMIME(path string, sample []byte) string {
	if ext := strings.ToLower(filepath.Ext(path)); ext != "" {
		if m := mime.TypeByExtension(ext); m != "" {
			return m
		}
	}
	if len(sample) > 0 {
		if len(sample) > 512 {
			sample = sample[:512]
		}
		return http.DetectContentType(sample)
	}
	return fmt.Sprintf("application/octet-stream")
}
