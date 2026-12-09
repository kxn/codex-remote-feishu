package backendquota

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	codexadapter "github.com/kxn/codex-remote-feishu/internal/adapter/codex"
	"github.com/kxn/codex-remote-feishu/internal/app/codexprofile"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/jsonrpcutil"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

type codexQuotaProvider struct{}

// NewCodexProvider constructs the Codex official subscription quota provider.
func NewCodexProvider() Provider {
	return codexQuotaProvider{}
}

func (codexQuotaProvider) Backend() agentproto.Backend {
	return agentproto.BackendCodex
}

func (codexQuotaProvider) RefreshMode() RefreshMode {
	return RefreshModeActiveAndPassive
}

func (codexQuotaProvider) CacheKey(target Target, pctx ProbeContext) string {
	if pctx.CodexProfileKind == state.CodexProfileKindAPI {
		return ""
	}
	return "codex:" + state.NormalizeCodexProfileID(target.ProfileID)
}

func (codexQuotaProvider) Fetch(ctx context.Context, target Target, pctx ProbeContext) (*agentproto.AccountQuotaSnapshot, error) {
	if pctx.ResolveCodexLaunch == nil {
		return nil, nil
	}
	profileID := state.NormalizeCodexProfileID(target.ProfileID)
	spec, err := pctx.ResolveCodexLaunch(ctx, profileID)
	if err != nil {
		return nil, err
	}
	if !spec.Eligible || strings.TrimSpace(spec.BinaryPath) == "" {
		return nil, nil
	}

	workDir, err := os.MkdirTemp("", "codex-remote-quota-probe-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(workDir)

	childCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	cmd := execlaunch.CommandContextWithEnv(childCtx, strings.TrimSpace(spec.BinaryPath), spec.Env, spec.Args...)
	cmd.Dir = workDir
	cmd.Stderr = io.Discard

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, err
	}
	defer func() {
		_ = stdin.Close()
		cancel()
		_ = cmd.Wait()
	}()

	checkNativeProvider := spec.Kind == state.CodexProfileKindNative
	return runCodexQuotaSession(childCtx, stdout, stdin, pctx.CodexVersion, checkNativeProvider, time.Now().UTC())
}

func runCodexQuotaSession(
	ctx context.Context,
	reader io.Reader,
	writer io.Writer,
	version string,
	checkNativeProvider bool,
	now time.Time,
) (*agentproto.AccountQuotaSnapshot, error) {
	type readFrame struct {
		msg map[string]any
		err error
	}
	frames := make(chan readFrame, 16)
	go func() {
		defer close(frames)
		scanner := bufio.NewScanner(reader)
		scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for scanner.Scan() {
			text := strings.TrimSpace(scanner.Text())
			if text == "" {
				continue
			}
			var msg map[string]any
			if json.Unmarshal([]byte(text), &msg) == nil {
				frames <- readFrame{msg: msg}
			}
		}
		if err := scanner.Err(); err != nil {
			frames <- readFrame{err: err}
		}
	}()

	writeMsg := func(payload map[string]any) error {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		_, err = writer.Write(append(encoded, '\n'))
		return err
	}

	waitRPC := func(wantID string) (map[string]any, int64, error) {
		for {
			select {
			case <-ctx.Done():
				return nil, 0, ctx.Err()
			case item, ok := <-frames:
				if !ok {
					return nil, 0, io.EOF
				}
				if item.err != nil {
					return nil, 0, item.err
				}
				if fmt.Sprint(item.msg["id"]) != wantID {
					continue
				}
				if rpcErr, hasErr := item.msg["error"].(map[string]any); hasErr {
					code := codexJSONRPCErrorCode(rpcErr)
					errMsg := strings.TrimSpace(jsonrpcutil.ExtractErrorMessage(item.msg))
					if errMsg == "" {
						errMsg = fmt.Sprintf("json-rpc error %d", code)
					}
					return nil, code, fmt.Errorf("%s", errMsg)
				}
				result, _ := item.msg["result"].(map[string]any)
				if result == nil {
					result = map[string]any{}
				}
				return result, 0, nil
			}
		}
	}

	clientVersion := strings.TrimSpace(version)
	if clientVersion == "" {
		clientVersion = "0.0.0-dev"
	}
	if err := writeMsg(map[string]any{
		"jsonrpc": "2.0",
		"id":      "quota-init-1",
		"method":  "initialize",
		"params": map[string]any{
			"clientInfo": map[string]any{
				"name":    "codex-remote-quota-probe",
				"version": clientVersion,
			},
		},
	}); err != nil {
		return nil, err
	}
	if _, _, err := waitRPC("quota-init-1"); err != nil {
		return nil, err
	}
	if err := writeMsg(map[string]any{
		"jsonrpc": "2.0",
		"method":  "initialized",
		"params":  map[string]any{},
	}); err != nil {
		return nil, err
	}

	if err := writeMsg(map[string]any{
		"jsonrpc": "2.0",
		"id":      "quota-config-1",
		"method":  "config/read",
		"params":  map[string]any{"includeLayers": false},
	}); err != nil {
		return nil, err
	}
	configResp, _, err := waitRPC("quota-config-1")
	if err != nil {
		return nil, err
	}
	if !isOfficialCodexQuotaConfig(configResp, checkNativeProvider) {
		return nil, nil
	}

	if err := writeMsg(map[string]any{
		"jsonrpc": "2.0",
		"id":      "quota-account-1",
		"method":  "account/read",
		"params":  map[string]any{"refreshToken": false},
	}); err != nil {
		return nil, err
	}
	accountResp, _, err := waitRPC("quota-account-1")
	if err != nil {
		return nil, err
	}
	accountMap, _ := accountResp["account"].(map[string]any)
	if len(accountMap) == 0 {
		return nil, nil
	}
	if !strings.EqualFold(strings.TrimSpace(xutil.LookupStringFromAny(accountMap["type"])), "chatgpt") {
		return nil, nil
	}
	planType := strings.TrimSpace(xutil.LookupStringFromAny(accountMap["planType"]))

	if err := writeMsg(map[string]any{
		"jsonrpc": "2.0",
		"id":      "quota-ratelimits-1",
		"method":  "account/rateLimits/read",
		"params":  map[string]any{},
	}); err != nil {
		return nil, err
	}
	rateResp, rpcCode, err := waitRPC("quota-ratelimits-1")
	if err != nil {
		if rpcCode == -32601 {
			return nil, nil
		}
		return nil, err
	}

	return codexadapter.ParseRateLimitsQuotaSnapshot(
		rateResp,
		&agentproto.AccountState{AuthMode: "chatgpt", PlanType: planType},
		agentproto.AccountQuotaSourceActive,
		now,
	), nil
}

func isOfficialCodexQuotaConfig(configResp map[string]any, checkNativeProvider bool) bool {
	cfg, _ := configResp["config"].(map[string]any)
	if len(cfg) == 0 {
		return true
	}
	chatgptBaseURL := strings.TrimSpace(xutil.LookupStringFromAny(cfg["chatgpt_base_url"]))
	if !codexprofile.IsOfficialChatGPTBaseURL(chatgptBaseURL) {
		return false
	}
	if checkNativeProvider {
		modelProvider := strings.TrimSpace(xutil.LookupStringFromAny(cfg["model_provider"]))
		if modelProvider != "" && !strings.EqualFold(modelProvider, "openai") {
			return false
		}
		if strings.TrimSpace(xutil.LookupStringFromAny(cfg["openai_base_url"])) != "" {
			return false
		}
	}
	return true
}

func codexJSONRPCErrorCode(value map[string]any) int64 {
	switch code := value["code"].(type) {
	case float64:
		return int64(code)
	case json.Number:
		parsed, _ := code.Int64()
		return parsed
	default:
		return 0
	}
}
