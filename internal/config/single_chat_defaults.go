package config

import (
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

// SingleChatDefaultsSettings defines global default preferences for unbound single-chat bots.
// Empty values mean following each backend/model's native default unless overridden per bot.
type SingleChatDefaultsSettings struct {
	DefaultAccessMode      string `json:"defaultAccessMode,omitempty"`
	DefaultReasoningEffort string `json:"defaultReasoningEffort,omitempty"`
}

func NormalizeSingleChatDefaultAccessMode(value string) string {
	trimmed := strings.ToLower(strings.TrimSpace(value))
	if trimmed == "" || trimmed == "default" || trimmed == "backend_default" || trimmed == "clear" {
		return ""
	}
	if trimmed == "plan" {
		return "plan"
	}
	return agentproto.NormalizeAccessMode(trimmed)
}

func NormalizeSingleChatDefaultReasoningEffort(value string) string {
	trimmed := strings.ToLower(strings.TrimSpace(value))
	switch trimmed {
	case "", "default", "model_default", "clear":
		return ""
	case "off", "minimal", "low", "medium", "high", "xhigh", "max":
		return trimmed
	default:
		return ""
	}
}

func (s SingleChatDefaultsSettings) normalized() SingleChatDefaultsSettings {
	return SingleChatDefaultsSettings{
		DefaultAccessMode:      NormalizeSingleChatDefaultAccessMode(s.DefaultAccessMode),
		DefaultReasoningEffort: NormalizeSingleChatDefaultReasoningEffort(s.DefaultReasoningEffort),
	}
}
