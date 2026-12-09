package config

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/kxn/codex-remote-feishu/internal/pathscope"
)

type CodexModelProviderEnvInfo struct {
	ConfigPath     string
	ActiveProfile  string
	ActiveProvider string
	RequiredEnvKey string
}

type CodexNativeDefaults struct {
	Model           string
	ReasoningEffort string
}

type codexConfigToml struct {
	Profile              string                            `toml:"profile"`
	Model                string                            `toml:"model"`
	ModelReasoningEffort string                            `toml:"model_reasoning_effort"`
	ModelProvider        string                            `toml:"model_provider"`
	Profiles             map[string]codexProfileToml       `toml:"profiles"`
	ModelProviders       map[string]codexModelProviderToml `toml:"model_providers"`
}

type codexProfileToml struct {
	Model                string `toml:"model"`
	ModelReasoningEffort string `toml:"model_reasoning_effort"`
	ModelProvider        string `toml:"model_provider"`
}

type codexModelProviderToml struct {
	EnvKey string `toml:"env_key"`
}

type codexLaunchOverrides struct {
	Profile          string
	ModelProvider    string
	ProfileProviders map[string]string
	ProviderEnvKeys  map[string]string
}

type codexShellType string

const (
	codexShellBash codexShellType = "bash"
	codexShellZsh  codexShellType = "zsh"
	codexShellFish codexShellType = "fish"
	codexShellSh   codexShellType = "sh"
)

const (
	codexConfigFileName        = "config.toml"
	codexShellLookupTimeout    = 4 * time.Second
	codexShellLookupValueStart = "__CODEX_REMOTE_ENV_VALUE_START__"
	codexShellLookupValueEnd   = "__CODEX_REMOTE_ENV_VALUE_END__"
	userShellPATHCacheTTL      = 20 * time.Second
)

type userShellPATHCacheEntry struct {
	value     string
	err       error
	fetchedAt time.Time
}

var (
	lookupUserShellEnvValue = lookupUserShellEnvValueReal
	userShellPATHCacheMu    sync.Mutex
	userShellPATHCache      = map[string]userShellPATHCacheEntry{}
	userShellPATHInflight   = map[string]chan struct{}{}
)

// InvalidateUserShellEnvCache clears the short-lived cache of user shell PATH
// snapshots so subsequent resolutions immediately re-sample the shell environment.
func InvalidateUserShellEnvCache() {
	userShellPATHCacheMu.Lock()
	clear(userShellPATHCache)
	clear(userShellPATHInflight)
	userShellPATHCacheMu.Unlock()
}

// LookupUserShellEnvValueFresh bypasses the user-shell PATH cache and samples
// a fresh value from the user's login shell / platform environment.
func LookupUserShellEnvValueFresh(env []string, key string) (string, error) {
	InvalidateUserShellEnvCache()
	return LookupUserShellEnvValue(env, key)
}

// SetUserShellEnvLookupForTest overrides lookupUserShellEnvValue for tests that
// should not spawn an interactive user login shell, returning a restore closure.
func SetUserShellEnvLookupForTest(fn func(env []string, key string) (string, error)) func() {
	previous := lookupUserShellEnvValue
	if fn == nil {
		lookupUserShellEnvValue = lookupUserShellEnvValueReal
	} else {
		lookupUserShellEnvValue = fn
	}
	return func() {
		lookupUserShellEnvValue = previous
	}
}

func LookupUserShellEnvValue(env []string, key string) (string, error) {
	return lookupUserShellEnvValue(env, key)
}

func BuildCodexChildEnv(currentEnv, proxyEnv, args []string) []string {
	return buildCodexChildEnv(currentEnv, proxyEnv, args, true)
}

func BuildCodexResolvedChildEnv(currentEnv, proxyEnv, args []string) []string {
	return buildCodexChildEnv(currentEnv, proxyEnv, args, false)
}

func buildCodexChildEnv(currentEnv, proxyEnv, args []string, supplementProvider bool) []string {
	env := RestoreChildProxyEnv(currentEnv, proxyEnv)
	env = SupplementDetachedPATH(env)
	if supplementProvider {
		supplemented, _ := supplementCodexModelProviderEnv(env, args)
		return supplemented
	}
	return env
}

func SupplementDetachedPATH(env []string) []string {
	separator := string(os.PathListSeparator)
	prependParts := normalizePathListBySeparator(lookupPlatformEnvOrEmpty(env, PrependPATHOverrideEnv), separator)
	var base string
	if shellPath, err := lookupUserShellEnvValue(env, "PATH"); err == nil {
		base = mergePATHValue(lookupPlatformEnvOrEmpty(env, "PATH"), shellPath)
	} else {
		base = strings.Join(normalizePathListBySeparator(lookupPlatformEnvOrEmpty(env, "PATH"), separator), separator)
	}
	merged := mergePATHLists(separator, prependParts, normalizePathListBySeparator(base, separator))
	if strings.TrimSpace(merged) == "" {
		return env
	}
	return upsertPlatformEnv(env, "PATH", merged)
}

func ResolveCodexModelProviderEnv(args []string, env []string) (CodexModelProviderEnvInfo, error) {
	overrides := parseCodexLaunchOverrides(args)
	cfg := codexConfigToml{
		Profiles:       map[string]codexProfileToml{},
		ModelProviders: map[string]codexModelProviderToml{},
	}

	configPath, pathErr := resolveCodexConfigPath(env)
	if configPath != "" {
		loaded, loadErr := loadCodexConfigToml(configPath)
		if loadErr == nil {
			cfg = loaded
		}
		if pathErr == nil {
			pathErr = loadErr
		}
	}
	applyCodexLaunchOverrides(&cfg, overrides)

	info := CodexModelProviderEnvInfo{ConfigPath: configPath}
	info.ActiveProfile = chooseNonEmpty(overrides.Profile, cfg.Profile)

	profileProvider, err := activeProfileProvider(cfg, info.ActiveProfile)
	if err != nil {
		return info, err
	}

	info.ActiveProvider = chooseNonEmpty(overrides.ModelProvider, profileProvider, cfg.ModelProvider, "openai")
	if provider, ok := cfg.ModelProviders[info.ActiveProvider]; ok {
		info.RequiredEnvKey = strings.TrimSpace(provider.EnvKey)
	}
	return info, pathErr
}

// ResolveCodexNativeDefaults reads default model and model_reasoning_effort
// from $CODEX_HOME/config.toml (or $HOME/.codex/config.toml), honoring the
// active [profiles.<name>] table when configured.
func ResolveCodexNativeDefaults(env []string) CodexNativeDefaults {
	configPath, err := resolveCodexConfigPath(env)
	if err != nil || configPath == "" {
		return CodexNativeDefaults{}
	}
	cfg, err := loadCodexConfigToml(configPath)
	if err != nil {
		return CodexNativeDefaults{}
	}
	model := strings.TrimSpace(cfg.Model)
	effort := strings.TrimSpace(cfg.ModelReasoningEffort)
	if activeProfile := strings.TrimSpace(cfg.Profile); activeProfile != "" {
		if profile, ok := cfg.Profiles[activeProfile]; ok {
			model = chooseNonEmpty(profile.Model, model)
			effort = chooseNonEmpty(profile.ModelReasoningEffort, effort)
		}
	}
	return CodexNativeDefaults{
		Model:           strings.TrimSpace(model),
		ReasoningEffort: strings.TrimSpace(effort),
	}
}

func supplementCodexModelProviderEnv(env, args []string) ([]string, error) {
	info, err := ResolveCodexModelProviderEnv(args, env)
	requiredKey := strings.TrimSpace(info.RequiredEnvKey)
	if requiredKey == "" {
		return env, nil
	}
	if value, ok := lookupPlatformEnv(env, requiredKey); ok && strings.TrimSpace(value) != "" {
		return env, nil
	}
	value, lookupErr := lookupUserShellEnvValue(env, requiredKey)
	if lookupErr != nil {
		return env, lookupErr
	}
	if strings.TrimSpace(value) == "" {
		return env, nil
	}
	return upsertPlatformEnv(env, requiredKey, value), err
}

func resolveCodexConfigPath(env []string) (string, error) {
	if codexHome := strings.TrimSpace(lookupPlatformEnvOrEmpty(env, "CODEX_HOME")); codexHome != "" {
		info, err := os.Stat(codexHome)
		if err != nil {
			return "", fmt.Errorf("resolve CODEX_HOME %q: %w", codexHome, err)
		}
		if !info.IsDir() {
			return "", fmt.Errorf("CODEX_HOME %q is not a directory", codexHome)
		}
		return filepath.Join(codexHome, codexConfigFileName), nil
	}
	home := homeDirFromEnv(env)
	if home == "" {
		return "", fmt.Errorf("resolve codex home: home directory is unavailable")
	}
	return filepath.Join(home, ".codex", codexConfigFileName), nil
}

func currentUserHomeDir() string {
	if runtime.GOOS == "windows" {
		if home := strings.TrimSpace(os.Getenv("USERPROFILE")); isUsablePlatformHomeDir(home) {
			return pathscope.ApplyPrefix(home)
		}
		if home := strings.TrimSpace(os.Getenv("HOME")); isUsablePlatformHomeDir(home) {
			return pathscope.ApplyPrefix(home)
		}
	} else {
		if home := strings.TrimSpace(os.Getenv("HOME")); isUsablePlatformHomeDir(home) {
			return pathscope.ApplyPrefix(home)
		}
		if home := strings.TrimSpace(os.Getenv("USERPROFILE")); isUsablePlatformHomeDir(home) {
			return pathscope.ApplyPrefix(home)
		}
	}
	if home, err := pathscope.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		return home
	}
	current, err := user.Current()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(current.HomeDir)
}

func loadCodexConfigToml(path string) (codexConfigToml, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return codexConfigToml{
				Profiles:       map[string]codexProfileToml{},
				ModelProviders: map[string]codexModelProviderToml{},
			}, nil
		}
		return codexConfigToml{}, err
	}
	var cfg codexConfigToml
	if _, err := toml.Decode(string(raw), &cfg); err != nil {
		return codexConfigToml{}, err
	}
	if cfg.Profiles == nil {
		cfg.Profiles = map[string]codexProfileToml{}
	}
	if cfg.ModelProviders == nil {
		cfg.ModelProviders = map[string]codexModelProviderToml{}
	}
	return cfg, nil
}

func activeProfileProvider(cfg codexConfigToml, activeProfile string) (string, error) {
	activeProfile = strings.TrimSpace(activeProfile)
	if activeProfile == "" {
		return "", nil
	}
	profile, ok := cfg.Profiles[activeProfile]
	if !ok {
		return "", fmt.Errorf("codex profile %q not found", activeProfile)
	}
	return strings.TrimSpace(profile.ModelProvider), nil
}

func applyCodexLaunchOverrides(cfg *codexConfigToml, overrides codexLaunchOverrides) {
	if cfg.Profiles == nil {
		cfg.Profiles = map[string]codexProfileToml{}
	}
	if cfg.ModelProviders == nil {
		cfg.ModelProviders = map[string]codexModelProviderToml{}
	}
	if overrides.Profile != "" {
		cfg.Profile = overrides.Profile
	}
	if overrides.ModelProvider != "" {
		cfg.ModelProvider = overrides.ModelProvider
	}
	for profileName, providerID := range overrides.ProfileProviders {
		profile := cfg.Profiles[profileName]
		profile.ModelProvider = providerID
		cfg.Profiles[profileName] = profile
	}
	for providerID, envKey := range overrides.ProviderEnvKeys {
		provider := cfg.ModelProviders[providerID]
		provider.EnvKey = envKey
		cfg.ModelProviders[providerID] = provider
	}
}

func parseCodexLaunchOverrides(args []string) codexLaunchOverrides {
	overrides := codexLaunchOverrides{
		ProfileProviders: map[string]string{},
		ProviderEnvKeys:  map[string]string{},
	}
	for i := 0; i < len(args); i++ {
		arg := strings.TrimSpace(args[i])
		switch {
		case arg == "--profile" && i+1 < len(args):
			overrides.Profile = strings.TrimSpace(args[i+1])
			i++
		case strings.HasPrefix(arg, "--profile="):
			overrides.Profile = strings.TrimSpace(strings.TrimPrefix(arg, "--profile="))
		case arg == "-c" && i+1 < len(args):
			applyCodexOverride(&overrides, args[i+1])
			i++
		case arg == "--config" && i+1 < len(args):
			applyCodexOverride(&overrides, args[i+1])
			i++
		case strings.HasPrefix(arg, "--config="):
			applyCodexOverride(&overrides, strings.TrimPrefix(arg, "--config="))
		case len(arg) > 2 && strings.HasPrefix(arg, "-c"):
			applyCodexOverride(&overrides, arg[2:])
		}
	}
	return overrides
}

func applyCodexOverride(overrides *codexLaunchOverrides, raw string) {
	key, value, ok := splitCodexOverride(raw)
	if !ok {
		return
	}
	switch {
	case key == "profile":
		overrides.Profile = value
	case key == "model_provider":
		overrides.ModelProvider = value
	case strings.HasPrefix(key, "profiles.") && strings.HasSuffix(key, ".model_provider"):
		parts := strings.Split(key, ".")
		if len(parts) != 3 || parts[1] == "" {
			return
		}
		overrides.ProfileProviders[parts[1]] = value
	case strings.HasPrefix(key, "model_providers.") && strings.HasSuffix(key, ".env_key"):
		parts := strings.Split(key, ".")
		if len(parts) != 3 || parts[1] == "" {
			return
		}
		overrides.ProviderEnvKeys[parts[1]] = value
	}
}

func splitCodexOverride(raw string) (string, string, bool) {
	key, value, ok := strings.Cut(raw, "=")
	if !ok {
		return "", "", false
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return "", "", false
	}
	return key, parseCodexOverrideString(value), true
}

func parseCodexOverrideString(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var holder struct {
		Value string `toml:"value"`
	}
	if _, err := toml.Decode("value = "+raw, &holder); err == nil {
		return holder.Value
	}
	return strings.Trim(raw, `"'`)
}

func lookupUserShellEnvValueReal(env []string, key string) (string, error) {
	if !isValidShellEnvKey(key) {
		return "", fmt.Errorf("lookup codex env %q: invalid key", key)
	}
	if strings.EqualFold(strings.TrimSpace(key), "PATH") {
		cacheKey := userShellPATHCacheKey(env)
		for {
			userShellPATHCacheMu.Lock()
			if entry, ok := userShellPATHCache[cacheKey]; ok && time.Since(entry.fetchedAt) < userShellPATHCacheTTL {
				userShellPATHCacheMu.Unlock()
				return entry.value, entry.err
			}
			if waitCh, inFlight := userShellPATHInflight[cacheKey]; inFlight {
				userShellPATHCacheMu.Unlock()
				<-waitCh
				continue
			}
			waitCh := make(chan struct{})
			userShellPATHInflight[cacheKey] = waitCh
			userShellPATHCacheMu.Unlock()

			value, err := lookupPlatformShellEnvValue(env, key)
			if err == nil && strings.TrimSpace(value) == "" {
				err = fmt.Errorf("lookup codex env %q: shell returned empty PATH", key)
			}

			userShellPATHCacheMu.Lock()
			// Only populate cache if the inflight slot was not invalidated mid-probe,
			// and do not negative-cache transient shell startup timeouts for 20s.
			if userShellPATHInflight[cacheKey] == waitCh {
				if err == nil || !errors.Is(err, context.DeadlineExceeded) {
					userShellPATHCache[cacheKey] = userShellPATHCacheEntry{
						value:     value,
						err:       err,
						fetchedAt: time.Now(),
					}
				}
				delete(userShellPATHInflight, cacheKey)
			}
			close(waitCh)
			userShellPATHCacheMu.Unlock()
			return value, err
		}
	}
	return lookupPlatformShellEnvValue(env, key)
}

func userShellPATHCacheKey(env []string) string {
	home := homeDirFromEnv(env)
	parts := []string{
		home,
		strings.TrimSpace(lookupPlatformEnvOrEmpty(env, "SHELL")),
		strings.TrimSpace(lookupPlatformEnvOrEmpty(env, "ZDOTDIR")),
		strings.TrimSpace(lookupPlatformEnvOrEmpty(env, "XDG_CONFIG_HOME")),
	}
	if runtime.GOOS == "windows" {
		parts = append(parts,
			strings.TrimSpace(lookupPlatformEnvOrEmpty(env, "APPDATA")),
			strings.TrimSpace(lookupPlatformEnvOrEmpty(env, "LOCALAPPDATA")),
		)
	}
	return strings.Join(parts, "\x00")
}

func shellLookupArgs(shellType codexShellType, key string) []string {
	return shellLookupArgsWithNonce(shellType, key, "")
}

func shellLookupArgsWithNonce(shellType codexShellType, key, nonce string) []string {
	script := shellLookupScriptWithNonce(shellType, key, nonce)
	switch shellType {
	case codexShellBash, codexShellZsh, codexShellFish:
		return []string{"-ilc", script}
	default:
		return []string{"-lc", script}
	}
}

// DetectUserLoginShell resolves the user's configured login shell path across
// SHELL, macOS Open Directory, and Linux NSS/passwd without falling back to a default.
func DetectUserLoginShell(env []string) string {
	for _, candidate := range []string{
		strings.TrimSpace(lookupPlatformEnvOrEmpty(env, "SHELL")),
		macOSUserLoginShell(env),
		currentUserShellFromPasswd(),
	} {
		resolved := resolveExecutableShellPath(env, candidate)
		if resolved != "" {
			return resolved
		}
	}
	return ""
}

func detectUserShell(env []string) (codexShellType, string) {
	if explicit := strings.TrimSpace(lookupPlatformEnvOrEmpty(env, "SHELL")); explicit != "" {
		shellType, shellPath, unsupported := supportedShellWithEnv(env, explicit)
		if shellPath != "" {
			return shellType, shellPath
		}
		if unsupported {
			return "", ""
		}
	}
	if macShell := macOSUserLoginShell(env); macShell != "" {
		shellType, shellPath, unsupported := supportedShellWithEnv(env, macShell)
		if shellPath != "" {
			return shellType, shellPath
		}
		if unsupported {
			return "", ""
		}
	}
	if passwdShell := currentUserShellFromPasswd(); passwdShell != "" {
		shellType, shellPath, unsupported := supportedShellWithEnv(env, passwdShell)
		if shellPath != "" {
			return shellType, shellPath
		}
		if unsupported {
			return "", ""
		}
	}
	var fallbacks []string
	if runtime.GOOS == "darwin" {
		fallbacks = []string{"/bin/zsh", "/bin/bash", "/opt/homebrew/bin/fish", "/usr/bin/fish", "/bin/sh"}
	} else {
		fallbacks = []string{"/bin/bash", "/bin/zsh", "/usr/bin/fish", "/opt/homebrew/bin/fish", "/bin/sh"}
	}
	for _, candidate := range fallbacks {
		shellType, shellPath := supportedShell(candidate)
		if shellPath != "" {
			return shellType, shellPath
		}
	}
	return "", ""
}

func currentUserShellFromPasswd() string {
	current, err := user.Current()
	if err != nil || strings.TrimSpace(current.Uid) == "" {
		return ""
	}
	file, err := os.Open("/etc/passwd")
	if err == nil {
		defer file.Close()
		uidMatch := ""
		scanner := bufio.NewScanner(file)
		for scanner.Scan() {
			line := scanner.Text()
			if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
				continue
			}
			fields := strings.Split(line, ":")
			if len(fields) < 7 || fields[2] != current.Uid {
				continue
			}
			shell := strings.TrimSpace(fields[6])
			if current.Username != "" && fields[0] == current.Username {
				return shell
			}
			if uidMatch == "" {
				uidMatch = shell
			}
		}
		if uidMatch != "" {
			return uidMatch
		}
	}
	return currentUserShellFromNSS(current.Uid)
}

func resolveExecutableShellPath(env []string, path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	if !strings.Contains(path, string(filepath.Separator)) {
		if pathVal := lookupPlatformEnvOrEmpty(env, "PATH"); strings.TrimSpace(pathVal) != "" {
			if resolved, err := resolveExecutableFromPATHValue(path, pathVal, ""); err == nil && strings.TrimSpace(resolved) != "" {
				return resolved
			}
		}
		resolved, err := exec.LookPath(path)
		if err != nil {
			return ""
		}
		path = resolved
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return ""
	}
	if runtime.GOOS != "windows" && info.Mode()&0o111 == 0 {
		return ""
	}
	return path
}

func supportedShell(path string) (codexShellType, string) {
	shellType, resolved, _ := supportedShellWithEnv(nil, path)
	return shellType, resolved
}

func supportedShellWithEnv(env []string, path string) (codexShellType, string, bool) {
	resolved := resolveExecutableShellPath(env, path)
	if resolved == "" {
		return "", "", false
	}
	switch strings.ToLower(filepath.Base(resolved)) {
	case "bash":
		return codexShellBash, resolved, false
	case "zsh":
		return codexShellZsh, resolved, false
	case "fish":
		return codexShellFish, resolved, false
	case "sh", "dash", "ash":
		return codexShellSh, resolved, false
	default:
		return "", "", true
	}
}

func shellLookupTokens(nonce string) (string, string) {
	nonce = strings.TrimSpace(nonce)
	if nonce == "" {
		return codexShellLookupValueStart, codexShellLookupValueEnd
	}
	return "__CODEX_REMOTE_ENV_VALUE_START_" + nonce + "__", "__CODEX_REMOTE_ENV_VALUE_END_" + nonce + "__"
}

func shellLookupScript(shellType codexShellType, key string) string {
	return shellLookupScriptWithNonce(shellType, key, "")
}

func shellLookupScriptWithNonce(shellType codexShellType, key, nonce string) string {
	startSuffix := "_ENV_VALUE_START__"
	endSuffix := "_ENV_VALUE_END__"
	if trimmed := strings.TrimSpace(nonce); trimmed != "" {
		startSuffix = "_ENV_VALUE_START_" + trimmed + "__"
		endSuffix = "_ENV_VALUE_END_" + trimmed + "__"
	}
	var builder strings.Builder
	switch shellType {
	case codexShellBash:
		builder.WriteString("if [ -r \"$HOME/.bashrc\" ]; then . \"$HOME/.bashrc\" >/dev/null 2>&1 || true; fi\n")
		builder.WriteString("trap - DEBUG 2>/dev/null || true\n")
	case codexShellZsh:
		builder.WriteString("trap - DEBUG 2>/dev/null || true; unfunction TRAPDEBUG 2>/dev/null || true; preexec_functions=() 2>/dev/null || true\n")
	case codexShellFish:
		builder.WriteString("functions -e fish_preexec 2>/dev/null\n")
		if strings.EqualFold(strings.TrimSpace(key), "PATH") {
			builder.WriteString(fmt.Sprintf("command printf '%%s%%s%%s%%s%%s' '__CODEX_REMOTE' '%s' (string join ':' -- $PATH) '__CODEX_REMOTE' '%s'\n", startSuffix, endSuffix))
		} else {
			builder.WriteString(fmt.Sprintf("if set -q %s; command printf '%%s%%s%%s%%s%%s' '__CODEX_REMOTE' '%s' (string join ' ' -- $%s) '__CODEX_REMOTE' '%s'; else; command printf '%%s%%s%%s%%s' '__CODEX_REMOTE' '%s' '__CODEX_REMOTE' '%s'; end\n", key, startSuffix, key, endSuffix, startSuffix, endSuffix))
		}
		return builder.String()
	case codexShellSh:
		builder.WriteString("if [ -n \"$ENV\" ] && [ -r \"$ENV\" ]; then . \"$ENV\" >/dev/null 2>&1 || true; fi\n")
		builder.WriteString("trap - DEBUG 2>/dev/null || true\n")
	}
	builder.WriteString(fmt.Sprintf("command printf '%%s%%s%%s%%s%%s' '__CODEX_REMOTE' '%s' \"${%s-}\" '__CODEX_REMOTE' '%s'\n", startSuffix, key, endSuffix))
	return builder.String()
}

func parseShellLookupValue(raw []byte) (string, error) {
	return parseShellLookupValueWithTokens(raw, codexShellLookupValueStart, codexShellLookupValueEnd)
}

func parseShellLookupValueWithTokens(raw []byte, startToken, endToken string) (string, error) {
	output := string(raw)
	start := strings.LastIndex(output, startToken)
	if start < 0 {
		return "", fmt.Errorf("missing shell lookup start sentinel")
	}
	start += len(startToken)
	end := strings.Index(output[start:], endToken)
	if end < 0 {
		return "", fmt.Errorf("missing shell lookup end sentinel")
	}
	return strings.TrimSpace(output[start : start+end]), nil
}

func ensureHomeEnv(env []string) []string {
	if value, ok := lookupPlatformEnv(env, "HOME"); ok && isUsablePlatformHomeDir(value) {
		return env
	}
	if runtime.GOOS == "windows" {
		if value, ok := lookupPlatformEnv(env, "USERPROFILE"); ok && isUsablePlatformHomeDir(value) {
			return upsertPlatformEnv(env, "HOME", strings.TrimSpace(value))
		}
	}
	home := currentUserHomeDir()
	if strings.TrimSpace(home) == "" {
		return env
	}
	return upsertPlatformEnv(env, "HOME", home)
}

func UpsertEnvValue(env []string, key, value string) []string {
	return upsertPlatformEnv(env, key, value)
}

func mergePATHValue(current, shell string) string {
	separator := string(os.PathListSeparator)
	currentParts := normalizePathListBySeparator(current, separator)
	shellParts := normalizePathListBySeparator(shell, separator)
	// Place fresh user shell PATH ahead of any stale inherited/unit PATH entries
	// so upgraded toolchains (NVM/fnm/volta/mise/homebrew) shadow old dirs.
	return mergePATHLists(separator, shellParts, currentParts)
}

func mergePATHLists(separator string, lists ...[]string) string {
	if separator == "" {
		separator = string(os.PathListSeparator)
	}
	total := 0
	for _, list := range lists {
		total += len(list)
	}
	if total == 0 {
		return ""
	}
	seen := make(map[string]struct{}, total)
	out := make([]string, 0, total)
	for _, list := range lists {
		for _, part := range list {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			key := pathDedupKey(part, separator)
			if _, exists := seen[key]; exists {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, part)
		}
	}
	return strings.Join(out, separator)
}

func normalizePathListBySeparator(value, separator string) []string {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	if separator == "" {
		separator = string(os.PathListSeparator)
	}
	parts := strings.Split(value, separator)
	seen := make(map[string]struct{}, len(parts))
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = stripPathEntryQuotes(part)
		if part == "" || part == "." {
			continue
		}
		key := pathDedupKey(part, separator)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, part)
	}
	return out
}

func isValidShellEnvKey(key string) bool {
	if key == "" {
		return false
	}
	for i, r := range key {
		switch {
		case i == 0 && (r == '_' || ('A' <= r && r <= 'Z') || ('a' <= r && r <= 'z')):
		case i > 0 && (r == '_' || ('A' <= r && r <= 'Z') || ('a' <= r && r <= 'z') || ('0' <= r && r <= '9')):
		default:
			return false
		}
	}
	return true
}
