package control

import (
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

func ReasoningOptionsForBackend(backend agentproto.Backend) []FeishuCommandOption {
	switch agentproto.NormalizeBackend(backend) {
	case agentproto.BackendClaude:
		return []FeishuCommandOption{
			commandOption("/reasoning", "reasoning", "low", "low", "把后续飞书消息切到 low 推理，直到 clear 或接管清理。"),
			commandOption("/reasoning", "reasoning", "medium", "medium", "把后续飞书消息切到 medium 推理，直到 clear 或接管清理。"),
			commandOption("/reasoning", "reasoning", "high", "high", "把后续飞书消息切到 high 推理，直到 clear 或接管清理。"),
			commandOption("/reasoning", "reasoning", "max", "max", "把后续飞书消息切到 max 推理，直到 clear 或接管清理。"),
			commandOption("/reasoning", "reasoning", "clear", "clear", "清除飞书临时推理强度覆盖。"),
		}
	case agentproto.BackendOpenCode:
		return []FeishuCommandOption{
			commandOption("/reasoning", "reasoning", "low", "low", "把后续飞书消息切到 low 推理，直到 clear 或接管清理。"),
			commandOption("/reasoning", "reasoning", "medium", "medium", "把后续飞书消息切到 medium 推理，直到 clear 或接管清理。"),
			commandOption("/reasoning", "reasoning", "high", "high", "把后续飞书消息切到 high 推理，直到 clear 或接管清理。"),
			commandOption("/reasoning", "reasoning", "xhigh", "xhigh", "把后续飞书消息切到 xhigh 推理，直到 clear 或接管清理。"),
			commandOption("/reasoning", "reasoning", "max", "max", "把后续飞书消息切到 max 推理，直到 clear 或接管清理。"),
			commandOption("/reasoning", "reasoning", "clear", "clear", "清除飞书临时推理强度覆盖。"),
		}
	case agentproto.BackendAntigravity:
		return []FeishuCommandOption{
			commandOption("/reasoning", "reasoning", "minimal", "minimal", "把后续飞书消息切到 minimal 推理，直到 clear 或接管清理。"),
			commandOption("/reasoning", "reasoning", "low", "low", "把后续飞书消息切到 low 推理，直到 clear 或接管清理。"),
			commandOption("/reasoning", "reasoning", "medium", "medium", "把后续飞书消息切到 medium 推理，直到 clear 或接管清理。"),
			commandOption("/reasoning", "reasoning", "high", "high", "把后续飞书消息切到 high 推理，直到 clear 或接管清理。"),
			commandOption("/reasoning", "reasoning", "xhigh", "xhigh", "把后续飞书消息切到 xhigh 推理，直到 clear 或接管清理。"),
			commandOption("/reasoning", "reasoning", "max", "max", "把后续飞书消息切到 max 推理，直到 clear 或接管清理。"),
			commandOption("/reasoning", "reasoning", "clear", "clear", "清除飞书临时推理强度覆盖。"),
		}
	case agentproto.BackendDeepSeek:
		return []FeishuCommandOption{
			commandOption("/reasoning", "reasoning", "off", "off", "把后续飞书消息切到 off 推理，直到 clear 或接管清理。"),
			commandOption("/reasoning", "reasoning", "low", "low", "把后续飞书消息切到 low 推理，直到 clear 或接管清理。"),
			commandOption("/reasoning", "reasoning", "medium", "medium", "把后续飞书消息切到 medium 推理，直到 clear 或接管清理。"),
			commandOption("/reasoning", "reasoning", "high", "high", "把后续飞书消息切到 high 推理，直到 clear 或接管清理。"),
			commandOption("/reasoning", "reasoning", "xhigh", "xhigh", "把后续飞书消息切到 xhigh 推理，直到 clear 或接管清理。"),
			commandOption("/reasoning", "reasoning", "max", "max", "把后续飞书消息切到 max 推理，直到 clear 或接管清理。"),
			commandOption("/reasoning", "reasoning", "clear", "clear", "清除飞书临时推理强度覆盖。"),
		}
	}
	return []FeishuCommandOption{
		commandOption("/reasoning", "reasoning", "low", "low", "把后续飞书消息切到 low 推理，直到 clear 或接管清理。"),
		commandOption("/reasoning", "reasoning", "medium", "medium", "把后续飞书消息切到 medium 推理，直到 clear 或接管清理。"),
		commandOption("/reasoning", "reasoning", "high", "high", "把后续飞书消息切到 high 推理，直到 clear 或接管清理。"),
		commandOption("/reasoning", "reasoning", "xhigh", "xhigh", "把后续飞书消息切到 xhigh 推理，直到 clear 或接管清理。"),
		commandOption("/reasoning", "reasoning", "clear", "clear", "清除飞书临时推理强度覆盖。"),
	}
}

func NormalizeReasoningEffortForBackend(backend agentproto.Backend, value string) (string, bool) {
	effort := strings.ToLower(strings.TrimSpace(value))
	switch agentproto.NormalizeBackend(backend) {
	case agentproto.BackendClaude:
		switch effort {
		case "low", "medium", "high", "max":
			return effort, true
		default:
			return "", false
		}
	case agentproto.BackendOpenCode:
		switch effort {
		case "low", "medium", "high", "xhigh", "max":
			return effort, true
		default:
			return "", false
		}
	case agentproto.BackendAntigravity:
		switch effort {
		case "minimal", "low", "medium", "high", "xhigh", "max":
			return effort, true
		default:
			return "", false
		}
	case agentproto.BackendDeepSeek:
		switch effort {
		case "off", "low", "medium", "high", "xhigh", "max":
			return effort, true
		default:
			return "", false
		}
	default:
		switch effort {
		case "low", "medium", "high", "xhigh":
			return effort, true
		default:
			return "", false
		}
	}
}

func ReasoningEffortHintForBackend(backend agentproto.Backend) string {
	switch agentproto.NormalizeBackend(backend) {
	case agentproto.BackendClaude:
		return "`low`、`medium`、`high` 或 `max`"
	case agentproto.BackendOpenCode:
		return "`low`、`medium`、`high`、`xhigh` 或 `max`"
	case agentproto.BackendAntigravity:
		return "`minimal`、`low`、`medium`、`high`、`xhigh` 或 `max`"
	case agentproto.BackendDeepSeek:
		return "`off`、`low`、`medium`、`high`、`xhigh` 或 `max`"
	default:
		return "`low`、`medium`、`high` 或 `xhigh`"
	}
}
