package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/jsonrpcutil"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
)

const antigravityModelsCacheTTL = 60 * time.Second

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
	binaryPath, resolveErr := resolveAntigravityBinaryForRuntimeRequirements(os.Environ(), configuredBinary)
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

	now := time.Now().UTC()
	a.admin.antigravityModelsMu.Lock()
	cached := a.admin.antigravityModelsCache
	if cached != nil && cached.binaryPath == binaryPath && now.Sub(cached.fetchedAt) < antigravityModelsCacheTTL {
		resp := cached.response
		a.admin.antigravityModelsMu.Unlock()
		writeJSON(w, http.StatusOK, resp)
		return
	}
	a.admin.antigravityModelsMu.Unlock()

	probeFn := a.admin.probeAntigravityModels
	if probeFn == nil {
		probeFn = probeAntigravityModelsACP
	}
	resp, err := probeFn(r.Context(), binaryPath)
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
		a.admin.antigravityModelsMu.Lock()
		a.admin.antigravityModelsCache = &antigravityModelsCacheEntry{
			binaryPath: binaryPath,
			fetchedAt:  time.Now().UTC(),
			response:   resp,
		}
		a.admin.antigravityModelsMu.Unlock()
	}
	writeJSON(w, http.StatusOK, resp)
}

func probeAntigravityModelsACP(parentCtx context.Context, binaryPath string) (antigravityModelsResponse, error) {
	ctx, cancel := context.WithTimeout(parentCtx, 12*time.Second)
	defer cancel()

	env := config.FilterEnvWithoutProxy(os.Environ())
	env = append(env, "NO_PROXY=127.0.0.1,localhost", "no_proxy=127.0.0.1,localhost")
	cmd := execlaunch.CommandContext(ctx, binaryPath, "acp", "--process-per-session", "--disable-telemetry")
	cmd.Dir = os.TempDir()
	cmd.Env = env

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
	resp := antigravityModelsResponse{
		Available:  true,
		BinaryPath: binaryPath,
		Models:     []antigravityModelOption{},
	}
	if result == nil {
		return resp
	}

	var efforts []string
	if rawOpts, ok := result["configOptions"].([]any); ok {
		for _, raw := range rawOpts {
			optMap, _ := raw.(map[string]any)
			if optMap == nil {
				continue
			}
			category, _ := optMap["category"].(string)
			id, _ := optMap["id"].(string)
			switch {
			case strings.EqualFold(category, "thought_level") || strings.EqualFold(id, "thought_level"):
				if values, ok := optMap["options"].([]any); ok {
					for _, rawVal := range values {
						vm, _ := rawVal.(map[string]any)
						if vm == nil {
							continue
						}
						if val, _ := vm["value"].(string); strings.TrimSpace(val) != "" {
							efforts = append(efforts, strings.TrimSpace(val))
						}
					}
				}
			case strings.EqualFold(category, "model") || strings.EqualFold(id, "model"):
				if resp.DefaultModel == "" {
					if cur, _ := optMap["currentValue"].(string); strings.TrimSpace(cur) != "" {
						resp.DefaultModel = strings.TrimSpace(cur)
					}
				}
			}
		}
	}

	seen := map[string]struct{}{}
	if modelsObj, _ := result["models"].(map[string]any); modelsObj != nil {
		if cur, _ := modelsObj["currentModelId"].(string); strings.TrimSpace(cur) != "" {
			resp.DefaultModel = strings.TrimSpace(cur)
		}
		if rawModels, ok := modelsObj["availableModels"].([]any); ok {
			for _, raw := range rawModels {
				item, _ := raw.(map[string]any)
				if item == nil {
					continue
				}
				modelID, _ := item["modelId"].(string)
				if strings.TrimSpace(modelID) == "" {
					modelID, _ = item["id"].(string)
				}
				modelID = strings.TrimSpace(modelID)
				if modelID == "" {
					continue
				}
				if _, dup := seen[modelID]; dup {
					continue
				}
				seen[modelID] = struct{}{}
				name, _ := item["name"].(string)
				desc, _ := item["description"].(string)
				resp.Models = append(resp.Models, antigravityModelOption{
					ID:          modelID,
					Name:        strings.TrimSpace(name),
					Description: strings.TrimSpace(desc),
					Efforts:     append([]string(nil), efforts...),
				})
			}
		}
	}
	return resp
}
