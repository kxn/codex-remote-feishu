package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func writeFakeExecutable(t *testing.T, dir, base string) string {
	t.Helper()
	name := base
	content := "#!/bin/sh\nexit 0\n"
	if runtime.GOOS == "windows" {
		name += ".cmd"
		content = "@echo off\r\nexit /b 0\r\n"
	}
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	return path
}

func TestResolveAntigravityBinaryPrecedenceAndFallback(t *testing.T) {
	defer SetUserShellEnvLookupForTest(func([]string, string) (string, error) {
		return "", os.ErrNotExist
	})()

	tempHome := t.TempDir()
	pathDir := filepath.Join(tempHome, "path-bin")
	pathAgy := writeFakeExecutable(t, pathDir, "agy")
	fallbackAgy := writeFakeExecutable(t, filepath.Join(tempHome, ".local", "bin"), "agy")
	altEnvAgy := writeFakeExecutable(t, filepath.Join(tempHome, "alt"), "agy")
	cfgAgy := writeFakeExecutable(t, filepath.Join(tempHome, "cfg"), "agy")
	primaryEnvAgy := writeFakeExecutable(t, filepath.Join(tempHome, "primary"), "agy")

	baseEnv := []string{"HOME=" + tempHome, "SHELL=/bin/sh"}
	if runtime.GOOS == "windows" {
		baseEnv = append(baseEnv, "PATHEXT=.COM;.EXE;.BAT;.CMD")
	}
	emptyPathEnv := append(append([]string{}, baseEnv...), "PATH=")

	got, err := ResolveAntigravityBinary(emptyPathEnv, "")
	if err != nil {
		t.Fatalf("fallback ResolveAntigravityBinary error = %v", err)
	}
	if got != fallbackAgy {
		t.Fatalf("fallback ResolveAntigravityBinary = %q, want %q", got, fallbackAgy)
	}

	got, err = ResolveAntigravityBinary(append(append([]string{}, baseEnv...), "PATH="+pathDir), "")
	if err != nil || got != pathAgy {
		t.Fatalf("PATH ResolveAntigravityBinary = %q/%v, want %q", got, err, pathAgy)
	}

	got, err = ResolveAntigravityBinary(emptyPathEnv, cfgAgy)
	if err != nil || got != cfgAgy {
		t.Fatalf("config ResolveAntigravityBinary = %q/%v, want %q", got, err, cfgAgy)
	}

	got, err = ResolveAntigravityBinary(append(append([]string{}, emptyPathEnv...), AntigravityAltBinaryEnv+"="+altEnvAgy), cfgAgy)
	if err != nil || got != altEnvAgy {
		t.Fatalf("alt env ResolveAntigravityBinary = %q/%v, want %q", got, err, altEnvAgy)
	}

	got, err = ResolveAntigravityBinary(append(append([]string{}, emptyPathEnv...),
		AntigravityAltBinaryEnv+"="+altEnvAgy,
		AntigravityBinaryEnv+"="+primaryEnvAgy,
	), cfgAgy)
	if err != nil || got != primaryEnvAgy {
		t.Fatalf("primary env ResolveAntigravityBinary = %q/%v, want %q", got, err, primaryEnvAgy)
	}

	configuredEnvAgy := writeFakeExecutable(t, filepath.Join(tempHome, "configured-env"), "agy")
	got, err = ResolveAntigravityBinary(append(append([]string{}, emptyPathEnv...),
		AntigravityAltBinaryEnv+"="+altEnvAgy,
		AntigravityBinaryEnv+"="+primaryEnvAgy,
		AntigravityConfiguredBinaryEnv+"="+configuredEnvAgy,
	), cfgAgy)
	if err != nil || got != configuredEnvAgy {
		t.Fatalf("CODEX_REMOTE_ANTIGRAVITY_BINARY ResolveAntigravityBinary = %q/%v, want %q", got, err, configuredEnvAgy)
	}

	if _, err := ResolveAntigravityBinary(append(append([]string{}, emptyPathEnv...), AntigravityBinaryEnv+"="+filepath.Join(tempHome, "missing")), ""); err == nil || !strings.Contains(err.Error(), AntigravityBinaryEnv) {
		t.Fatalf("expected explicit missing AGY_BIN error, got %v", err)
	}
	if _, err := ResolveAntigravityBinary([]string{"HOME=" + t.TempDir(), "SHELL=/bin/sh", "PATH="}, ""); err == nil {
		t.Fatal("expected error when agy binary is absent")
	}
}

func TestAppConfigNormalizesAntigravityBinaryPath(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	cfg := AppConfig{
		Antigravity: AntigravitySettings{
			BinaryPath:  "  /usr/local/bin/agy  ",
			StateDBPath: "  /var/lib/agy/conversation_summaries.db  ",
		},
	}
	if err := WriteAppConfig(cfgPath, cfg); err != nil {
		t.Fatalf("WriteAppConfig: %v", err)
	}
	loaded, err := LoadAppConfigAtPath(cfgPath)
	if err != nil {
		t.Fatalf("LoadAppConfigAtPath: %v", err)
	}
	if loaded.Config.Antigravity.BinaryPath != "/usr/local/bin/agy" {
		t.Fatalf("Antigravity.BinaryPath = %q, want trimmed path", loaded.Config.Antigravity.BinaryPath)
	}
	if loaded.Config.Antigravity.StateDBPath != "/var/lib/agy/conversation_summaries.db" {
		t.Fatalf("Antigravity.StateDBPath = %q, want trimmed path", loaded.Config.Antigravity.StateDBPath)
	}

	cfg.Antigravity.PromptInjectionMode = " SYSTEM-PROMPT-APPEND "
	if err := WriteAppConfig(cfgPath, cfg); err != nil {
		t.Fatalf("WriteAppConfig (append): %v", err)
	}
	loadedAppend, err := LoadAppConfigAtPath(cfgPath)
	if err != nil {
		t.Fatalf("LoadAppConfigAtPath (append): %v", err)
	}
	if loadedAppend.Config.Antigravity.PromptInjectionMode != AntigravityPromptInjectionAppend {
		t.Fatalf("Antigravity.PromptInjectionMode = %q, want %q", loadedAppend.Config.Antigravity.PromptInjectionMode, AntigravityPromptInjectionAppend)
	}
}

func TestAntigravityPromptInjectionModePrecedenceAndAliases(t *testing.T) {
	if got := EffectiveAntigravityPromptInjectionMode(nil, ""); got != AntigravityPromptInjectionRuleFile {
		t.Fatalf("default mode = %q, want %q", got, AntigravityPromptInjectionRuleFile)
	}
	if got := EffectiveAntigravityPromptInjectionMode([]string{AntigravityPromptInjectionModeEnv + "=unknown"}, ""); got != AntigravityPromptInjectionRuleFile {
		t.Fatalf("invalid env fallback = %q, want %q", got, AntigravityPromptInjectionRuleFile)
	}
	for _, tc := range []struct {
		raw  string
		want string
	}{
		{"rule_file", AntigravityPromptInjectionRuleFile},
		{"rule-file", AntigravityPromptInjectionRuleFile},
		{"rules", AntigravityPromptInjectionRuleFile},
		{"system_prompt_append", AntigravityPromptInjectionAppend},
		{"append", AntigravityPromptInjectionAppend},
		{"meta", AntigravityPromptInjectionAppend},
		{"bogus", ""},
	} {
		if got := NormalizeAntigravityPromptInjectionMode(tc.raw); got != tc.want {
			t.Fatalf("Normalize(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
	envOverride := []string{AntigravityPromptInjectionModeEnv + "=rule-file"}
	if got := EffectiveAntigravityPromptInjectionMode(envOverride, AntigravityPromptInjectionAppend); got != AntigravityPromptInjectionRuleFile {
		t.Fatalf("env override lost to config: got %q", got)
	}
	if got := EffectiveAntigravityPromptInjectionMode(nil, "append"); got != AntigravityPromptInjectionAppend {
		t.Fatalf("config alias = %q, want %q", got, AntigravityPromptInjectionAppend)
	}
}
