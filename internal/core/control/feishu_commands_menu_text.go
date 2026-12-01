package control

import (
	"regexp"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/upgradecontract"
)

var nonNegativeIntegerMenuArgument = regexp.MustCompile(`^[0-9]+$`)

func normalizeCoworkersMenuArgument(value string) (string, bool) {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "status" || nonNegativeIntegerMenuArgument.MatchString(value) {
		return value, true
	}
	return "", false
}

func normalizeModelMenuArgument(value string) (string, bool) {
	model := strings.TrimSpace(value)
	if model == "" {
		return "", false
	}
	return model, true
}

func normalizeReasoningMenuArgument(value string) (string, bool) {
	effort := strings.ToLower(strings.TrimSpace(value))
	switch effort {
	case "off", "minimal", "low", "medium", "high", "xhigh", "max", "clear":
		return effort, true
	default:
		return "", false
	}
}

func normalizeAccessMenuArgument(value string) (string, bool) {
	mode := strings.ToLower(strings.TrimSpace(value))
	if mode == "clear" {
		return "clear", true
	}
	if agentproto.NormalizeAccessMode(mode) != "" {
		return mode, true
	}
	return "", false
}

func normalizeModeMenuArgument(value string) (string, bool) {
	mode := strings.ToLower(strings.TrimSpace(value))
	switch mode {
	case "normal", "codex", "claude", "opencode", "vscode":
		return mode, true
	case "antigravity", "agy":
		return "antigravity", true
	case "deepseek", "dsh":
		return "deepseek", true
	default:
		return "", false
	}
}

func normalizeAutoWhipMenuArgument(value string) (string, bool) {
	mode := strings.ToLower(strings.TrimSpace(value))
	switch mode {
	case "on", "off":
		return mode, true
	default:
		return "", false
	}
}

func normalizeAutoContinueMenuArgument(value string) (string, bool) {
	mode := strings.ToLower(strings.TrimSpace(value))
	switch mode {
	case "on", "off":
		return mode, true
	default:
		return "", false
	}
}

func normalizeUpgradeMenuArgument(value string) (string, bool) {
	return upgradecontract.NormalizeMenuArgument(strings.TrimSpace(value))
}
