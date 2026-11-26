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
	baseEnv := a.headlessRuntime.BaseEnv
	if len(baseEnv) == 0 {
		baseEnv = os.Environ()
	}
	binaryPath, resolveErr := resolveAntigravityBinaryForRuntimeRequirements(baseEnv, configuredBinary)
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

func antigravityModelsProbeEnv(baseEnv []string) []string {
	env := append([]string(nil), baseEnv...)
	if len(env) == 0 {
		env = append([]string(nil), os.Environ()...)
	}
	return config.EnsureLoopbackNoProxy(env)
}

func probeAntigravityModelsACP(parentCtx context.Context, binaryPath string) (antigravityModelsResponse, error) {
	return probeAntigravityModelsACPWithEnv(parentCtx, binaryPath, antigravityModelsProbeEnv(nil))
}

func probeAntigravityModelsACPWithEnv(parentCtx context.Context, binaryPath string, env []string) (antigravityModelsResponse, error) {
	ctx, cancel := context.WithTimeout(parentCtx, 12*time.Second)
	defer cancel()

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

	var activeEfforts []string
	var configBaseModels []antigravityModelOption
	var currentConfigBaseModel string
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
							activeEfforts = append(activeEfforts, strings.TrimSpace(val))
						}
					}
				}
			case strings.EqualFold(category, "model") || strings.EqualFold(id, "model"):
				if cur, _ := optMap["currentValue"].(string); strings.TrimSpace(cur) != "" {
					currentConfigBaseModel = strings.TrimSpace(cur)
					if resp.DefaultModel == "" {
						resp.DefaultModel = currentConfigBaseModel
					}
				}
				if values, ok := optMap["options"].([]any); ok {
					seenBase := map[string]struct{}{}
					for _, rawVal := range values {
						vm, _ := rawVal.(map[string]any)
						if vm == nil {
							continue
						}
						val, _ := vm["value"].(string)
						val = strings.TrimSpace(val)
						if val == "" {
							continue
						}
						if _, dup := seenBase[val]; dup {
							continue
						}
						seenBase[val] = struct{}{}
						name, _ := vm["name"].(string)
						desc, _ := vm["description"].(string)
						configBaseModels = append(configBaseModels, antigravityModelOption{
							ID:          val,
							Name:        strings.TrimSpace(name),
							Description: strings.TrimSpace(desc),
						})
					}
				}
			}
		}
	}

	seen := map[string]struct{}{}
	var availableModels []antigravityModelOption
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
				availableModels = append(availableModels, antigravityModelOption{
					ID:          modelID,
					Name:        strings.TrimSpace(name),
					Description: strings.TrimSpace(desc),
				})
			}
		}
	}

	if len(availableModels) == 0 {
		for _, base := range configBaseModels {
			if len(activeEfforts) > 0 && strings.EqualFold(base.ID, currentConfigBaseModel) {
				base.Efforts = append([]string(nil), activeEfforts...)
			}
			resp.Models = append(resp.Models, base)
		}
		return resp
	}

	aggregatedByBase := map[string][]string{}
	for _, item := range availableModels {
		if base, suffix, ok := splitAntigravityProbeCombinedModelID(item.ID, configBaseModels); ok {
			aggregatedByBase[base] = appendUniqueProbeString(aggregatedByBase[base], suffix)
		}
	}
	activeBase := currentConfigBaseModel
	if activeBase == "" {
		if base, _, ok := splitAntigravityProbeCombinedModelID(resp.DefaultModel, configBaseModels); ok {
			activeBase = base
		} else {
			activeBase = resp.DefaultModel
		}
	}
	for _, item := range availableModels {
		if _, suffix, ok := splitAntigravityProbeCombinedModelID(item.ID, configBaseModels); ok {
			item.Efforts = []string{suffix}
		} else if grouped := aggregatedByBase[canonicalProbeModelID(item.ID, configBaseModels)]; len(grouped) > 0 {
			if len(activeEfforts) > 0 && strings.EqualFold(item.ID, activeBase) {
				item.Efforts = append([]string(nil), activeEfforts...)
			} else {
				item.Efforts = append([]string(nil), grouped...)
			}
		} else if len(activeEfforts) > 0 && strings.EqualFold(item.ID, activeBase) {
			item.Efforts = append([]string(nil), activeEfforts...)
		}
		resp.Models = append(resp.Models, item)
	}
	return resp
}

func splitAntigravityProbeCombinedModelID(modelID string, baseModels []antigravityModelOption) (string, string, bool) {
	modelID = strings.TrimSpace(modelID)
	lastDash := strings.LastIndexByte(modelID, '-')
	if lastDash <= 0 || lastDash+1 >= len(modelID) {
		return "", "", false
	}
	suffix := strings.ToLower(strings.TrimSpace(modelID[lastDash+1:]))
	switch suffix {
	case "minimal", "low", "medium", "high", "xhigh", "max":
	default:
		return "", "", false
	}
	prefix := modelID[:lastDash]
	for _, bm := range baseModels {
		if strings.EqualFold(bm.ID, prefix) {
			return bm.ID, suffix, true
		}
	}
	return "", "", false
}

func canonicalProbeModelID(modelID string, baseModels []antigravityModelOption) string {
	for _, bm := range baseModels {
		if strings.EqualFold(bm.ID, modelID) {
			return bm.ID
		}
	}
	return modelID
}

func appendUniqueProbeString(items []string, val string) []string {
	for _, existing := range items {
		if strings.EqualFold(existing, val) {
			return items
		}
	}
	return append(items, val)
}
