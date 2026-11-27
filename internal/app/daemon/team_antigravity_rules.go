package daemon

import (
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
)

const antigravityRuleFileSoftLimitBytes = 24000

func sanitizeAntigravityRuleSegment(raw, fallback string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback
	}
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-' {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
	}
	sanitized := strings.Trim(b.String(), ".")
	if sanitized == "" {
		return fallback
	}
	return sanitized
}

func antigravityTeamRuleDir(stateDir string, req team.CarrierLaunchRequest) string {
	if teamHome := strings.TrimSpace(req.TeamHomeDir); teamHome != "" {
		return filepath.Join(teamHome, "antigravity-rules")
	}
	baseDir := strings.TrimSpace(stateDir)
	if baseDir == "" {
		baseDir = os.TempDir()
	}
	safeProj := sanitizeAntigravityRuleSegment(req.ProjectID, "default")
	roleRaw := strings.TrimSpace(req.RoleID)
	if roleRaw == "" {
		roleRaw = strings.TrimSpace(req.InstanceID)
	}
	safeRole := sanitizeAntigravityRuleSegment(roleRaw, "default")
	return filepath.Join(baseDir, "team-antigravity-rules", safeProj, safeRole)
}

func syncAntigravityTeamRuleFile(ruleDir, standingPrompt string) (string, error) {
	ruleDir = strings.TrimSpace(ruleDir)
	if ruleDir == "" {
		return "", nil
	}
	rulePath := filepath.Join(ruleDir, "AGENTS.md")
	trimmed := strings.TrimSpace(standingPrompt)
	if trimmed == "" {
		if err := os.Remove(rulePath); err != nil && !os.IsNotExist(err) {
			return "", err
		}
		return "", nil
	}
	if err := os.MkdirAll(ruleDir, 0o700); err != nil {
		return "", err
	}
	content := trimmed + "\n"
	if len(content) > antigravityRuleFileSoftLimitBytes {
		log.Printf("antigravity team rule file %s exceeds %d bytes (%d bytes); agy may truncate rule files over 24KB", rulePath, antigravityRuleFileSoftLimitBytes, len(content))
	}
	tmpFile, err := os.CreateTemp(ruleDir, ".AGENTS.md.tmp-*")
	if err != nil {
		return "", err
	}
	tmpName := tmpFile.Name()
	cleanupTmp := func() {
		_ = os.Remove(tmpName)
	}
	if _, err := tmpFile.WriteString(content); err != nil {
		_ = tmpFile.Close()
		cleanupTmp()
		return "", err
	}
	if err := tmpFile.Chmod(0o644); err != nil {
		_ = tmpFile.Close()
		cleanupTmp()
		return "", err
	}
	if err := tmpFile.Close(); err != nil {
		cleanupTmp()
		return "", err
	}
	if err := os.Rename(tmpName, rulePath); err != nil {
		cleanupTmp()
		return "", err
	}
	return ruleDir, nil
}

func (a *App) effectiveAntigravityPromptInjectionMode(env []string) string {
	if fromEnv := config.EnvAntigravityPromptInjectionMode(env); fromEnv != "" {
		return fromEnv
	}
	if a == nil {
		return config.EffectiveAntigravityPromptInjectionMode(env, "")
	}
	a.mu.Lock()
	loadConfig := a.admin.loadConfig
	configPath := strings.TrimSpace(a.headlessRuntime.ConfigPath)
	a.mu.Unlock()
	return effectiveAntigravityPromptInjectionModeFromSources(loadConfig, configPath, env)
}

func (a *App) effectiveAntigravityPromptInjectionModeLocked(env []string) string {
	if fromEnv := config.EnvAntigravityPromptInjectionMode(env); fromEnv != "" {
		return fromEnv
	}
	if a == nil {
		return config.EffectiveAntigravityPromptInjectionMode(env, "")
	}
	return effectiveAntigravityPromptInjectionModeFromSources(a.admin.loadConfig, strings.TrimSpace(a.headlessRuntime.ConfigPath), env)
}

func effectiveAntigravityPromptInjectionModeFromSources(loadConfig func() (config.LoadedAppConfig, error), configPath string, env []string) string {
	configured := ""
	switch {
	case loadConfig != nil:
		if loaded, err := loadConfig(); err == nil {
			configured = loaded.Config.Antigravity.PromptInjectionMode
		}
	case configPath != "":
		if loaded, err := config.LoadAppConfigAtPath(configPath); err == nil {
			configured = loaded.Config.Antigravity.PromptInjectionMode
		}
	default:
		if loaded, err := config.LoadAppConfig(); err == nil {
			configured = loaded.Config.Antigravity.PromptInjectionMode
		}
	}
	return config.EffectiveAntigravityPromptInjectionMode(env, configured)
}

func removeEnvKey(env []string, key string) []string {
	if len(env) == 0 || key == "" {
		return env
	}
	filtered := make([]string, 0, len(env))
	for _, entry := range env {
		currentKey, _, ok := strings.Cut(entry, "=")
		if ok && currentKey == key {
			continue
		}
		filtered = append(filtered, entry)
	}
	return filtered
}
