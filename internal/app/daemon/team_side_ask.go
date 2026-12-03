package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
)

var errSideAskSkipped = errors.New("claude fork side-ask skipped")

const (
	defaultSideAskTimeout         = 25 * time.Second
	maxSideAskContextPct          = 85
	maxSideAskAnswerRunes         = 1200
	sideAskToolsAllowed           = "Read,Grep,Glob"
	sideAskSettingsJSON           = `{"disableAllHooks":true}`
	sideAskEmptyMCPConfigJSON     = `{"mcpServers":{}}`
	sideAskReadOnlyAllowedPattern = "Read(./**)"
	sideAskGrepOnlyAllowedPattern = "Grep(./**)"
	sideAskGlobOnlyAllowedPattern = "Glob(./**)"
)

// ClaudeForkSideAskExecutor implements team.SideAskExecutor using Claude Code's
// ephemeral `--resume <id> --fork-session --no-session-persistence` read-only invocation.
type ClaudeForkSideAskExecutor struct {
	app            *App
	coord          *team.Coordinator
	binaryOverride string
	timeout        time.Duration

	mu      sync.Mutex
	running map[string]context.CancelFunc
}

func NewClaudeForkSideAskExecutor(app *App, coord *team.Coordinator) *ClaudeForkSideAskExecutor {
	return &ClaudeForkSideAskExecutor{
		app:     app,
		coord:   coord,
		timeout: defaultSideAskTimeout,
		running: map[string]context.CancelFunc{},
	}
}

func (e *ClaudeForkSideAskExecutor) RunningCount() int {
	if e == nil {
		return 0
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.running)
}

func (e *ClaudeForkSideAskExecutor) StopAll() {
	if e == nil {
		return
	}
	e.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(e.running))
	for k, fn := range e.running {
		cancels = append(cancels, fn)
		delete(e.running, k)
	}
	e.mu.Unlock()
	for _, fn := range cancels {
		fn()
	}
}

func (e *ClaudeForkSideAskExecutor) RunReadOnlySideAsk(ctx context.Context, req team.SideAskRequest) (string, error) {
	if e == nil {
		return "", errSideAskSkipped
	}
	if nodeID := team.NormalizeNodeID(req.Role.NodeID); nodeID != team.LocalNodeID {
		return "", fmt.Errorf("%w: remote role node %s", errSideAskSkipped, nodeID)
	}
	sessionID := strings.TrimSpace(req.SessionID)
	question := strings.TrimSpace(req.Question)
	if sessionID == "" || question == "" {
		return "", errSideAskSkipped
	}
	if e.app != nil && e.app.isBackendUpgradeActive(agentproto.BackendClaude) {
		return "", fmt.Errorf("%w: claude upgrade in progress", errSideAskSkipped)
	}
	if e.coord != nil && e.coord.Guards() != nil {
		if pct := e.coord.Guards().ContextUtilization(req.Project.ID, req.Role.ID); pct >= maxSideAskContextPct {
			return "", fmt.Errorf("%w: context utilization %d%% >= %d%%", errSideAskSkipped, pct, maxSideAskContextPct)
		}
	}

	roleKey := strings.TrimSpace(req.Project.ID) + "::" + strings.TrimSpace(req.Role.ID)
	timeout := e.timeout
	if timeout <= 0 {
		timeout = defaultSideAskTimeout
	}
	forkCtx, cancel := context.WithTimeout(ctx, timeout)

	e.mu.Lock()
	if _, busy := e.running[roleKey]; busy {
		e.mu.Unlock()
		cancel()
		return "", fmt.Errorf("%w: side-ask already running for %s", errSideAskSkipped, roleKey)
	}
	e.running[roleKey] = cancel
	e.mu.Unlock()
	defer func() {
		cancel()
		e.mu.Lock()
		delete(e.running, roleKey)
		e.mu.Unlock()
	}()
	if e.app != nil && e.app.isBackendUpgradeActive(agentproto.BackendClaude) {
		return "", fmt.Errorf("%w: claude upgrade in progress", errSideAskSkipped)
	}

	env, err := e.buildForkEnv(req.Role.ModelProfile)
	if err != nil {
		return "", err
	}
	claudeBin := strings.TrimSpace(e.binaryOverride)
	if claudeBin == "" {
		configured := ""
		if e.app != nil {
			if loaded, cfgErr := e.app.loadAdminConfig(); cfgErr == nil {
				configured = strings.TrimSpace(loaded.Config.Claude.BinaryPath)
			}
		}
		resolved, resolveErr := config.ResolveClaudeBinaryWithStaleFallback(env, configured)
		if resolveErr != nil {
			return "", resolveErr
		}
		claudeBin = resolved.Path
	}

	promptFile, err := os.CreateTemp("", "team-side-ask-prompt-*.md")
	if err != nil {
		return "", err
	}
	promptFilePath := promptFile.Name()
	defer os.Remove(promptFilePath)
	standing := team.BuildStandingPrompt(req.Project, req.Role, nil, "")
	_, _ = promptFile.WriteString(standing)
	_ = promptFile.Close()

	settingsFilePath, cleanupSettings, err := writeTempSideAskJSONFile("team-side-ask-settings-*.json", sideAskSettingsJSON)
	if err != nil {
		return "", err
	}
	defer cleanupSettings()

	mcpConfigFilePath, cleanupMCPConfig, err := writeTempSideAskJSONFile("team-side-ask-mcp-*.json", sideAskEmptyMCPConfigJSON)
	if err != nil {
		return "", err
	}
	defer cleanupMCPConfig()

	args := buildClaudeSideAskArgs(sessionID, settingsFilePath, mcpConfigFilePath, promptFilePath)
	cmd := execlaunch.CommandContextWithEnv(forkCtx, claudeBin, env, args...)
	if cwd := strings.TrimSpace(req.CWD); cwd != "" {
		cmd.Dir = cwd
	} else if ws := strings.TrimSpace(req.Project.WorkspaceRoot); ws != "" {
		cmd.Dir = ws
	}
	cmd.Stdin = strings.NewReader(buildSideAskPrompt(req.Role, question))

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("claude side-ask run failed: %w", err)
	}
	ans := parseClaudeSideAskOutput(stdout.String())
	if ans == "" {
		return "", fmt.Errorf("empty side-ask output")
	}
	return ans, nil
}

func writeTempSideAskJSONFile(pattern, content string) (string, func(), error) {
	f, err := os.CreateTemp("", pattern)
	if err != nil {
		return "", func() {}, err
	}
	path := f.Name()
	if _, writeErr := f.WriteString(content); writeErr != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return "", func() {}, writeErr
	}
	if closeErr := f.Close(); closeErr != nil {
		_ = os.Remove(path)
		return "", func() {}, closeErr
	}
	return path, func() { _ = os.Remove(path) }, nil
}

func buildClaudeSideAskArgs(sessionID, settingsFilePath, mcpConfigFilePath, standingPromptFilePath string) []string {
	return []string{
		"-p",
		"--resume", sessionID,
		"--fork-session",
		"--no-session-persistence",
		"--settings", settingsFilePath,
		"--strict-mcp-config",
		"--mcp-config", mcpConfigFilePath,
		"--tools", sideAskToolsAllowed,
		"--permission-mode", "dontAsk",
		"--allowedTools",
		sideAskReadOnlyAllowedPattern,
		sideAskGrepOnlyAllowedPattern,
		sideAskGlobOnlyAllowedPattern,
		"--append-system-prompt-file", standingPromptFilePath,
		"--output-format", "json",
	}
}

func (e *ClaudeForkSideAskExecutor) buildForkEnv(modelProfile string) ([]string, error) {
	var env []string
	if e.app != nil {
		env = e.app.effectiveHeadlessBaseEnv()
	} else {
		env = os.Environ()
	}
	if len(env) == 0 {
		env = os.Environ()
	}
	if e.app != nil {
		normalizedProfile := state.NormalizeBackendProfileID(agentproto.BackendClaude, modelProfile)
		if projected, _, err := e.app.applyClaudeHeadlessProfileEnv(env, agentproto.BackendClaude, normalizedProfile); err == nil {
			env = projected
		}
	}
	return sanitizeSideAskEnv(env), nil
}

func sanitizeSideAskEnv(in []string) []string {
	out := make([]string, 0, len(in)+2)
	for _, entry := range in {
		key, _, hasEq := strings.Cut(entry, "=")
		if !hasEq {
			continue
		}
		if key == "CLAUDECODE" ||
			strings.HasPrefix(key, "TEAMCTL_") ||
			strings.HasPrefix(key, "CODEX_REMOTE_") {
			continue
		}
		out = append(out, entry)
	}
	out = config.UpsertEnvValue(out, "CLAUDE_CODE_DISABLE_AUTO_MEMORY", "1")
	return out
}

func buildSideAskPrompt(role team.Role, question string) string {
	cleanQ := strings.Join(strings.Fields(strings.TrimSpace(question)), " ")
	var b strings.Builder
	b.WriteString("[只读旁问分叉（Side Ask）。本问答仅基于你当前活跃会话记忆与工作区只读文件回答后立即销毁；主会话完全不受影响。]\n")
	fmt.Fprintf(&b, "角色身份：%s (`%s`)\n", strings.TrimSpace(role.Name), strings.TrimSpace(role.ID))
	b.WriteString("限制：严格禁止对外发送任何消息、禁止改写文件、禁止执行命令或泄露任何凭据与私密信息。\n")
	b.WriteString("请直接、简短、基于实事给出回答：\n\nQuestion: ")
	b.WriteString(cleanQ)
	return b.String()
}

func parseClaudeSideAskOutput(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var parsed struct {
		Result  string `json:"result"`
		IsError bool   `json:"is_error"`
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return ""
	}
	if parsed.IsError || strings.TrimSpace(parsed.Result) == "" {
		return ""
	}
	ans := strings.TrimSpace(parsed.Result)
	runes := []rune(ans)
	if len(runes) > maxSideAskAnswerRunes {
		return string(runes[:maxSideAskAnswerRunes-1]) + "…"
	}
	return ans
}
