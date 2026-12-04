package wrapper

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/orchestrator"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

// Read the target from the actual launched app-server. It includes the selected
// native profile and per-instance -c overrides; stored session settings do not
// define the target profile for a resumed run.
func (a *App) captureNativeCodexTarget(reader *bufio.Reader, writer io.Writer, replay io.Writer) error {
	const requestID = "codex-remote-target-config"
	request, _ := json.Marshal(map[string]any{"id": requestID, "method": "config/read", "params": map[string]any{"includeLayers": false, "cwd": a.config.WorkspaceRoot}})
	if _, err := writer.Write(append(request, '\n')); err != nil {
		return err
	}
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			var message struct {
				ID     any `json:"id"`
				Result struct {
					Config map[string]any `json:"config"`
				} `json:"result"`
				Error any `json:"error"`
			}
			if json.Unmarshal(line, &message) == nil && message.ID == requestID {
				if message.Error != nil {
					return fmt.Errorf("native target config/read failed: %v", message.Error)
				}
				if message.Result.Config == nil {
					return fmt.Errorf("native target config/read did not return effective configuration")
				}
				policy := nativeCodexPolicyFromConfig(message.Result.Config, a.config.CodexTargetInstructions)
				if policy == nil {
					return fmt.Errorf("native target configuration is missing its provider contract")
				}
				a.policyMu.Lock()
				a.nativeCodexPolicy = policy
				a.policyMu.Unlock()
				return nil
			}
			// Preserve unrelated lifecycle frames for the normal shared IO
			// observer; only this explicit helper request's response is private.
			if _, writeErr := replay.Write(line); writeErr != nil {
				return writeErr
			}
		}
		if err != nil {
			return fmt.Errorf("read effective native target: %w", err)
		}
	}
}

func nativeCodexPolicyFromConfig(values map[string]any, standing string) *agentproto.CodexResumePolicy {
	text := func(key string) string { value, _ := values[key].(string); return strings.TrimSpace(value) }
	integer := func(key string) int64 {
		switch value := values[key].(type) {
		case float64:
			return int64(value)
		case int64:
			return value
		case json.Number:
			n, _ := value.Int64()
			return n
		}
		return 0
	}
	provider := text("model_provider")
	connection := &state.CodexConnectionContract{Kind: state.CodexProfileKindNative, ModelProviderID: provider}
	thread := &state.CodexThreadPolicy{ModelMode: agentproto.CodexThreadValueDefault, ReviewModelMode: agentproto.CodexReviewModelConfig, ReasoningMode: agentproto.CodexThreadValueDefault, ContextMode: "codex_default"}
	if thread.Model = text("model"); thread.Model != "" {
		thread.ModelMode = agentproto.CodexThreadValueExplicit
	}
	if thread.ReviewModel = text("review_model"); thread.ReviewModel != "" {
		thread.ReviewModelMode = agentproto.CodexReviewModelExplicit
	}
	if thread.ReasoningEffort = text("model_reasoning_effort"); thread.ReasoningEffort != "" {
		thread.ReasoningMode = agentproto.CodexThreadValueExplicit
	}
	thread.ContextWindow = integer("model_context_window")
	thread.AutoCompactLimit = integer("model_auto_compact_token_limit")
	thread.DeveloperInstruction = text("developer_instructions")
	if standing = strings.TrimSpace(standing); standing != "" && !strings.Contains(thread.DeveloperInstruction, standing) {
		thread.DeveloperInstruction = strings.TrimSpace(thread.DeveloperInstruction + "\n\n" + standing)
	}
	public, _ := json.Marshal(struct {
		Provider string
		Thread   *state.CodexThreadPolicy
	}{provider, thread})
	sum := sha256.Sum256(public)
	fingerprint := hex.EncodeToString(sum[:12])
	connection.ConnectionContractID = "native-target-" + fingerprint
	thread.ThreadPolicyID = "native-target-" + fingerprint
	return orchestrator.CodexResumePolicyFromContract(connection, thread)
}

func (a *App) applyNativeCodexTarget(command agentproto.Command) agentproto.Command {
	if command.CodexResume != nil || !a.config.CodexTargetPolicyFromConfig || a.runtime.Backend() != agentproto.BackendCodex {
		return command
	}
	a.policyMu.RLock()
	policy := agentproto.CloneCodexResumePolicy(a.nativeCodexPolicy)
	a.policyMu.RUnlock()
	if policy != nil {
		command.CodexResume = policy
	}
	return command
}
