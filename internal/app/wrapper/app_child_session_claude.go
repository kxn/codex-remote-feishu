package wrapper

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/debuglog"
	"github.com/kxn/codex-remote-feishu/internal/envutil"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
)

func (a *App) launchClaudeChildSession(ctx context.Context, rawLogger *debuglog.RawLogger, reportProblem func(agentproto.ErrorInfo), resume *claudeLaunchResumeTarget) (*childSession, error) {
	childArgs, childEnv := a.buildClaudeChildLaunch(resume)
	resolved, err := a.resolveClaudeBinaryStrictWithEnv(childEnv)
	if err != nil {
		return nil, err
	}
	if resolved.FallbackWarning != "" {
		log.Printf("wrapper: %s", resolved.FallbackWarning)
	}
	a.recordResolvedBackendBinary(resolved)
	claudeBinary := resolved.Path
	log.Printf("wrapper: launching backend=claude binary=%s realpath=%s source=%s", claudeBinary, resolved.RealPath, resolved.Source)
	enablePromptSuggestions := a.claudePromptSuggestionsEligible(resume) && claudeSupportsPromptSuggestionsWithEnv(claudeBinary, childEnv)
	return a.spawnBootstrappedChildSession(ctx, "claude child", claudeBinary, childArgs, childEnv, func(childStdin io.WriteCloser, childStdout io.Reader) (io.Reader, error) {
		return a.bootstrapClaude(childStdin, childStdout, rawLogger, reportProblem, enablePromptSuggestions)
	})
}

func (a *App) resolveClaudeBinary() string {
	return a.resolveClaudeBinaryDetailedWithEnv(config.SupplementDetachedPATH(os.Environ())).Path
}

func (a *App) resolveClaudeBinaryStrictWithEnv(env []string) (config.ResolvedBackendBinary, error) {
	if len(env) == 0 {
		env = os.Environ()
	}
	configured := ""
	if a != nil && strings.TrimSpace(a.config.ConfigPath) != "" {
		if loaded, err := config.LoadAppConfigAtPath(a.config.ConfigPath); err == nil {
			configured = strings.TrimSpace(loaded.Config.Claude.BinaryPath)
		}
	}
	return config.ResolveClaudeBinaryWithStaleFallback(env, configured)
}

func (a *App) resolveClaudeBinaryDetailedWithEnv(env []string) config.ResolvedBackendBinary {
	if resolved, err := a.resolveClaudeBinaryStrictWithEnv(env); err == nil && strings.TrimSpace(resolved.Path) != "" {
		return resolved
	}
	return config.ResolvedBackendBinary{Path: "claude", RealPath: "claude", Source: config.BinarySourceProcessPATH}
}

var (
	claudeSupportsPromptSuggestionsFn  = probeClaudeSupportsPromptSuggestions
	claudePromptSuggestionSupportCache sync.Map
)

func claudeSupportsPromptSuggestionsWithEnv(binary string, env []string) bool {
	if reflect.ValueOf(claudeSupportsPromptSuggestionsFn).Pointer() != reflect.ValueOf(probeClaudeSupportsPromptSuggestions).Pointer() {
		return claudeSupportsPromptSuggestionsFn(binary)
	}
	return probeClaudeSupportsPromptSuggestionsWithEnv(binary, env)
}

func probeClaudeSupportsPromptSuggestions(binary string) bool {
	return probeClaudeSupportsPromptSuggestionsWithEnv(binary, nil)
}

func probeClaudeSupportsPromptSuggestionsWithEnv(binary string, env []string) bool {
	binary = strings.TrimSpace(binary)
	if binary == "" {
		return false
	}
	pathKey := envutil.LookupFoldOrEmpty(env, "PATH")
	cacheKey := binary + "\x00" + pathKey
	if cached, ok := claudePromptSuggestionSupportCache.Load(cacheKey); ok {
		supported, _ := cached.(bool)
		return supported
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := execlaunch.CommandContextWithEnv(ctx, binary, env, "--help")
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.Output()
	supported := err == nil && strings.Contains(string(out), "--prompt-suggestions")
	claudePromptSuggestionSupportCache.Store(cacheKey, supported)
	return supported
}

func (a *App) claudePromptSuggestionsEligible(resume *claudeLaunchResumeTarget) bool {
	if a != nil && (a.config.DisablePromptSuggestions || strings.HasPrefix(strings.TrimSpace(a.config.InstanceID), "team-")) {
		return false
	}
	if resume != nil && (resume.Ephemeral || resume.ForkEphemeral || strings.TrimSpace(resume.ReviewerAgent) != "") {
		return false
	}
	return true
}

func (a *App) buildClaudeChildLaunch(resume *claudeLaunchResumeTarget) ([]string, []string) {
	env := config.SupplementDetachedPATH(config.RestoreChildProxyEnv(a.childBaseEnv(), a.config.ChildProxyEnv))
	args := []string{
		"--print",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--include-partial-messages",
		"--replay-user-messages",
		"--verbose",
		"--allow-dangerously-skip-permissions",
		"--permission-prompt-tool", "stdio",
	}
	if a.claudePromptSuggestionsEligible(resume) {
		if resolved, err := a.resolveClaudeBinaryStrictWithEnv(env); err == nil && claudeSupportsPromptSuggestionsWithEnv(resolved.Path, env) {
			args = append(args, "--prompt-suggestions")
		}
	}
	for _, dir := range splitExistingAdditionalDirs(a.childEnvValue(config.ClaudeAdditionalDirsEnv)) {
		if !argsContainAddDir(args, dir) {
			args = append(args, "--add-dir", dir)
		}
	}
	if resume != nil && strings.TrimSpace(resume.ThreadID) != "" {
		args = append(args, "--resume", strings.TrimSpace(resume.ThreadID))
	}
	if resume != nil && (resume.Ephemeral || resume.ForkEphemeral) {
		args = append(args, "--no-session-persistence")
	}
	if resume != nil && resume.ForkEphemeral {
		args = append(args, "--fork-session")
	}
	if resume != nil && strings.TrimSpace(resume.ReviewerAgent) != "" {
		agents, _ := json.Marshal(map[string]any{
			strings.TrimSpace(resume.ReviewerAgent): map[string]any{
				"description": "Strict read-only code reviewer",
				"prompt":      "Review the supplied change for correctness, regressions, security, and missing tests. Do not modify files or run commands. Use only Read, Glob, and Grep when more context is needed.",
				"tools":       []string{"Read", "Glob", "Grep"},
			},
		})
		args = append(args,
			"--agents", string(agents),
			"--agent", strings.TrimSpace(resume.ReviewerAgent),
			"--tools", "Read,Glob,Grep",
			"--disallowedTools", "Edit,Write,MultiEdit,NotebookEdit,Task,Bash",
			"--permission-mode", "plan",
		)
		args = removeArgWithOptionalValue(args, "--allow-dangerously-skip-permissions")
	}
	args, env = a.applyClaudeRuntimeSettingsOverlay(args, env)
	args, env = a.applyClaudeFeishuMCPPublication(args, env)
	env = envutil.RemoveFold(env, config.ClaudeAppendSystemPromptEnv)
	return args, env
}

func removeArgWithOptionalValue(args []string, key string) []string {
	if key == "" || len(args) == 0 {
		return args
	}
	filtered := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if args[i] != key {
			filtered = append(filtered, args[i])
			continue
		}
		if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
			i++
		}
	}
	return filtered
}
