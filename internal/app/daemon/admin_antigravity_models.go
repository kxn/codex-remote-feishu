package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	acpadapter "github.com/kxn/codex-remote-feishu/internal/adapter/acp"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/jsonrpcutil"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
)

const antigravityModelsCacheTTL = 60 * time.Second

// Kept outside adminRuntimeState, which is copied for read-only projections.
type antigravityModelsCache struct {
	mu         sync.Mutex
	generation uint64
	entry      *antigravityModelsCacheEntry
}

func (c *antigravityModelsCache) invalidate() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.generation++
	c.entry = nil
}

type antigravityModelsCacheEntry struct {
	binaryPath string
	fetchedAt  time.Time
	response   antigravityModelsResponse
}

type antigravityModelOption struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Efforts     []string `json:"efforts,omitempty"`
}

type antigravityModelsResponse struct {
	Available    bool                     `json:"available"`
	BinaryPath   string                   `json:"binaryPath,omitempty"`
	DefaultModel string                   `json:"defaultModel,omitempty"`
	Models       []antigravityModelOption `json:"models"`
	Error        string                   `json:"error,omitempty"`
}

func (a *App) handleAntigravityModelsList(w http.ResponseWriter, r *http.Request) {
	configuredBinary := ""
	if loaded, err := a.loadAdminConfig(); err == nil {
		configuredBinary = strings.TrimSpace(loaded.Config.Antigravity.BinaryPath)
	}
	baseEnv := a.effectiveHeadlessBaseEnv()
	resolvedBinary, resolveErr := resolveAntigravityForRequirements(baseEnv, configuredBinary)
	binaryPath := strings.TrimSpace(resolvedBinary.Path)
	if resolveErr != nil || strings.TrimSpace(binaryPath) == "" {
		errText := "antigravity (agy) executable not found"
		if resolveErr != nil {
			errText = resolveErr.Error()
		}
		writeJSON(w, http.StatusOK, antigravityModelsResponse{
			Available: false,
			Models:    []antigravityModelOption{},
			Error:     errText,
		})
		return
	}

	refreshParam := strings.TrimSpace(r.URL.Query().Get("refresh"))
	forceRefresh := strings.EqualFold(refreshParam, "1") || strings.EqualFold(refreshParam, "true")

	now := time.Now().UTC()
	cache := &a.antigravityModels
	cache.mu.Lock()
	cached := cache.entry
	if !forceRefresh && cached != nil && cached.binaryPath == binaryPath && now.Sub(cached.fetchedAt) < antigravityModelsCacheTTL {
		resp := cached.response
		cache.mu.Unlock()
		writeJSON(w, http.StatusOK, resp)
		return
	}
	cache.generation++
	generation := cache.generation
	cache.mu.Unlock()

	var (
		resp antigravityModelsResponse
		err  error
	)
	if a.admin.probeAntigravityModels != nil {
		resp, err = a.admin.probeAntigravityModels(r.Context(), binaryPath)
	} else {
		resp, err = probeAntigravityModelsACPWithEnv(r.Context(), binaryPath, antigravityModelsProbeEnv(baseEnv))
	}
	if err != nil {
		writeJSON(w, http.StatusOK, antigravityModelsResponse{
			Available:  false,
			BinaryPath: binaryPath,
			Models:     []antigravityModelOption{},
			Error:      err.Error(),
		})
		return
	}
	if resp.Models == nil {
		resp.Models = []antigravityModelOption{}
	}
	if strings.TrimSpace(resp.BinaryPath) == "" {
		resp.BinaryPath = binaryPath
	}

	if resp.Available {
		cache.mu.Lock()
		if generation == cache.generation {
			cache.entry = &antigravityModelsCacheEntry{
				binaryPath: binaryPath,
				fetchedAt:  time.Now().UTC(),
				response:   resp,
			}
		}
		cache.mu.Unlock()
	}
	writeJSON(w, http.StatusOK, resp)
}

func antigravityModelsProbeEnv(baseEnv []string) []string {
	env := append([]string(nil), baseEnv...)
	if len(env) == 0 {
		env = append([]string(nil), os.Environ()...)
	}
	return config.EnsureLoopbackNoProxy(env)
}

func probeAntigravityModelsACPWithEnv(parentCtx context.Context, binaryPath string, env []string) (antigravityModelsResponse, error) {
	ctx, cancel := context.WithTimeout(parentCtx, 12*time.Second)
	defer cancel()

	cmd := execlaunch.CommandContextWithEnv(ctx, binaryPath, env, acpadapter.AntigravityBaseACPArgs()...)
	cmd.Dir = os.TempDir()

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return antigravityModelsResponse{}, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return antigravityModelsResponse{}, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return antigravityModelsResponse{}, err
	}
	defer func() {
		_ = stdin.Close()
		cancel()
		_ = cmd.Wait()
	}()

	type readLine struct {
		msg map[string]any
		err error
	}
	lines := make(chan readLine, 16)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for scanner.Scan() {
			text := strings.TrimSpace(scanner.Text())
			if text == "" {
				continue
			}
			var msg map[string]any
			if json.Unmarshal([]byte(text), &msg) == nil {
				lines <- readLine{msg: msg}
			}
		}
		if scanErr := scanner.Err(); scanErr != nil {
			lines <- readLine{err: scanErr}
		}
	}()

	writeRPC := func(id, method string, params any) error {
		payload, err := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"method":  method,
			"params":  params,
		})
		if err != nil {
			return err
		}
		_, err = stdin.Write(append(payload, '\n'))
		return err
	}
	waitRPC := func(wantID string) (map[string]any, error) {
		for {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case item, ok := <-lines:
				if !ok {
					return nil, io.EOF
				}
				if item.err != nil {
					return nil, item.err
				}
				id, _ := item.msg["id"].(string)
				if id != wantID {
					continue
				}
				if errMsg := strings.TrimSpace(jsonrpcutil.ExtractErrorMessage(item.msg)); errMsg != "" {
					return nil, ioErrorString(errMsg)
				}
				result, _ := item.msg["result"].(map[string]any)
				return result, nil
			}
		}
	}

	if err := writeRPC("probe-init-1", "initialize", map[string]any{
		"protocolVersion": 1,
		"clientCapabilities": map[string]any{
			"fs":       map[string]any{"readTextFile": false, "writeTextFile": false},
			"terminal": false,
		},
		"clientInfo": map[string]any{"name": "codex-remote-admin-probe", "version": "1.0"},
	}); err != nil {
		return antigravityModelsResponse{}, err
	}
	if _, err := waitRPC("probe-init-1"); err != nil {
		return antigravityModelsResponse{}, err
	}

	if err := writeRPC("probe-session-1", "session/new", map[string]any{
		"cwd":        os.TempDir(),
		"mcpServers": []any{},
	}); err != nil {
		return antigravityModelsResponse{}, err
	}
	sessResult, err := waitRPC("probe-session-1")
	if err != nil {
		return antigravityModelsResponse{}, err
	}

	sessionID, _ := sessResult["sessionId"].(string)
	if strings.TrimSpace(sessionID) != "" {
		_ = writeRPC("probe-close-1", "session/close", map[string]any{"sessionId": sessionID})
	}

	return parseAntigravityModelsResult(binaryPath, sessResult), nil
}

type probeTextError string

func (e probeTextError) Error() string { return string(e) }

func ioErrorString(msg string) error { return probeTextError(msg) }

func parseAntigravityModelsResult(binaryPath string, result map[string]any) antigravityModelsResponse {
	catalog := acpadapter.ParseAntigravitySessionCatalog(result)
	resp := antigravityModelsResponse{
		Available:    true,
		BinaryPath:   binaryPath,
		DefaultModel: catalog.DefaultModel,
		Models:       make([]antigravityModelOption, 0, len(catalog.Models)),
	}
	for _, entry := range catalog.Models {
		resp.Models = append(resp.Models, antigravityModelOption{
			ID:          entry.ID,
			Name:        entry.Name,
			Description: entry.Description,
			Efforts:     entry.Efforts,
		})
	}
	return resp
}
