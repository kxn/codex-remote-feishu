package node

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
)

type ExchangePutHeaders struct {
	ProjectID      string
	TaskID         string
	RoleID         string
	Filename       string
	MimeType       string
	Scope          string
	Pinned         bool
	TTLHours       int
	ExpectedSHA256 string
}

type ExchangePutResult struct {
	ID        string `json:"id"`
	URI       string `json:"uri"`
	SHA256    string `json:"sha256"`
	SizeBytes int64  `json:"size_bytes"`
	Filename  string `json:"filename"`
	MimeType  string `json:"mime_type"`
	Scope     string `json:"scope"`
}

func UploadToExchange(ctx context.Context, cfg NodeConfig, meta ExchangePutHeaders, body io.Reader) (*ExchangePutResult, error) {
	hubURL := strings.TrimRight(strings.TrimSpace(cfg.HubBaseURL), "/")
	if hubURL == "" {
		return nil, fmt.Errorf("hubBaseURL is required for exchange upload")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, hubURL+"/api/node/v1/exchange/objects", body)
	if err != nil {
		return nil, err
	}
	req.Header.Set(nodehub.HeaderNodeID, cfg.NodeID)
	req.Header.Set(nodehub.HeaderAuthorization, "Bearer "+cfg.NodeSecret)
	if meta.ProjectID != "" {
		req.Header.Set("X-Project-ID", meta.ProjectID)
	}
	if meta.TaskID != "" {
		req.Header.Set("X-Task-ID", meta.TaskID)
	}
	if meta.RoleID != "" {
		req.Header.Set("X-Role-ID", meta.RoleID)
	}
	if meta.Filename != "" {
		req.Header.Set("X-Filename", meta.Filename)
	}
	if meta.Scope != "" {
		req.Header.Set("X-Scope", meta.Scope)
	}
	if meta.Pinned {
		req.Header.Set("X-Pinned", "true")
	}
	if meta.TTLHours > 0 {
		req.Header.Set("X-TTL-Hours", strconv.Itoa(meta.TTLHours))
	}
	if meta.ExpectedSHA256 != "" {
		req.Header.Set("X-Content-SHA256", meta.ExpectedSHA256)
	}
	if meta.MimeType != "" {
		req.Header.Set("Content-Type", meta.MimeType)
	} else {
		req.Header.Set("Content-Type", "application/octet-stream")
	}

	client := newHTTPClient(cfg.TLSInsecureSkipVerify, 5*time.Minute)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("exchange upload failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out ExchangePutResult
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode exchange upload response: %w", err)
	}
	return &out, nil
}

func DownloadFromExchange(ctx context.Context, cfg NodeConfig, objectIDOrURI, dstPath string) (string, error) {
	hubURL := strings.TrimRight(strings.TrimSpace(cfg.HubBaseURL), "/")
	if hubURL == "" {
		return "", fmt.Errorf("hubBaseURL is required for exchange download")
	}
	id := strings.TrimPrefix(strings.TrimSpace(objectIDOrURI), "exchange://")
	if id == "" {
		return "", fmt.Errorf("empty exchange object id")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, hubURL+"/api/node/v1/exchange/objects/"+id, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set(nodehub.HeaderNodeID, cfg.NodeID)
	req.Header.Set(nodehub.HeaderAuthorization, "Bearer "+cfg.NodeSecret)

	client := newHTTPClient(cfg.TLSInsecureSkipVerify, 5*time.Minute)
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return "", fmt.Errorf("exchange download failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dstPath), ".exch-dl-*")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	cleanupTmp := true
	defer func() {
		_ = tmp.Close()
		if cleanupTmp {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := io.Copy(tmp, resp.Body); err != nil {
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmpName, dstPath); err != nil {
		return "", err
	}
	cleanupTmp = false
	return strings.TrimSpace(resp.Header.Get("X-Filename")), nil
}
