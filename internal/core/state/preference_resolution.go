package state

import (
	"fmt"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

const AccessModeReadOnly = "read_only"

var reasoningEffortRanks = map[string]int{
	"off":     0,
	"minimal": 1,
	"low":     2,
	"medium":  3,
	"high":    4,
	"xhigh":   5,
	"max":     6,
}

// NormalizeDesiredAccessMode normalizes a single-chat desired access preference.
// Empty/default/clear values return "". Supported explicit values are
// "full_access", "confirm", "accept_edits", "auto", "read_only", and "plan".
func NormalizeDesiredAccessMode(value string) string {
	trimmed := strings.ToLower(strings.TrimSpace(value))
	switch trimmed {
	case "", "default", "backend_default", "clear":
		return ""
	case "plan":
		return "plan"
	case AccessModeReadOnly, "read-only", "readonly":
		return AccessModeReadOnly
	default:
		return agentproto.NormalizeAccessMode(trimmed)
	}
}

// NormalizePreferredReasoningEffort normalizes a preferred reasoning effort into
// the canonical rank table ("off", "minimal", "low", "medium", "high", "xhigh", "max"),
// or "" when unset/default.
func NormalizePreferredReasoningEffort(value string) string {
	trimmed := strings.ToLower(strings.TrimSpace(value))
	switch trimmed {
	case "", "default", "model_default", "clear":
		return ""
	}
	if _, ok := reasoningEffortRanks[trimmed]; ok {
		return trimmed
	}
	return ""
}

// SupportedReasoningEffortsForBackend returns the baseline reasoning effort levels
// supported by backend when a more specific model card is unavailable.
func SupportedReasoningEffortsForBackend(backend agentproto.Backend) []string {
	switch agentproto.NormalizeBackend(backend) {
	case agentproto.BackendClaude:
		return []string{"low", "medium", "high", "max"}
	case agentproto.BackendOpenCode:
		return []string{"low", "medium", "high", "xhigh", "max"}
	case agentproto.BackendAntigravity:
		return []string{"minimal", "low", "medium", "high", "xhigh", "max"}
	case agentproto.BackendDeepSeek:
		return []string{"off", "low", "medium", "high", "xhigh", "max"}
	default:
		return []string{"low", "medium", "high", "xhigh"}
	}
}

func isUnsetPreferenceToken(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "default", "backend_default", "model_default", "clear":
		return true
	default:
		return false
	}
}

func backendDisplayNameForPreferenceNote(backend agentproto.Backend) string {
	switch agentproto.NormalizeBackend(backend) {
	case agentproto.BackendCodexLive:
		return "Codex Live"
	case agentproto.BackendClaude:
		return "Claude Code"
	case agentproto.BackendOpenCode:
		return "OpenCode"
	case agentproto.BackendAntigravity:
		return "Antigravity"
	case agentproto.BackendDeepSeek:
		return "DeepSeek"
	default:
		return "Codex"
	}
}

func backendSupportsPlanMode(backend agentproto.Backend) bool {
	switch agentproto.NormalizeBackend(backend) {
	case agentproto.BackendDeepSeek:
		return false
	default:
		return true
	}
}

func backendSupportsAccessMode(backend agentproto.Backend, mode string) bool {
	normalizedBackend := agentproto.NormalizeBackend(backend)
	switch mode {
	case agentproto.AccessModeFullAccess, agentproto.AccessModeConfirm, AccessModeReadOnly:
		return true
	case agentproto.AccessModeAcceptEdits:
		return normalizedBackend == agentproto.BackendClaude || normalizedBackend == agentproto.BackendAntigravity
	case agentproto.AccessModeAuto:
		return normalizedBackend == agentproto.BackendAntigravity
	default:
		return false
	}
}

// ResolveEffectiveAccessMode resolves desired and global default access preferences
// against backend capabilities, deterministically mapping unsupported modes to the
// closest supported mode with a concise Chinese explanation note.
func ResolveEffectiveAccessMode(backend agentproto.Backend, desired, globalDefault string) (effectiveAccessMode string, effectivePlanMode bool, note string) {
	normalizedBackend := agentproto.NormalizeBackend(backend)
	backendLabel := backendDisplayNameForPreferenceNote(normalizedBackend)

	rawTarget := strings.TrimSpace(desired)
	target := NormalizeDesiredAccessMode(desired)
	if isUnsetPreferenceToken(desired) {
		rawTarget = strings.TrimSpace(globalDefault)
		target = NormalizeDesiredAccessMode(globalDefault)
		if isUnsetPreferenceToken(globalDefault) {
			return agentproto.AccessModeConfirm, false, ""
		}
	}

	if target == "" {
		return agentproto.AccessModeConfirm, false, fmt.Sprintf(
			"%s 不支持权限模式「%s」，已自动切换为确认执行（confirm）。",
			backendLabel,
			rawTarget,
		)
	}

	if target == "plan" {
		if backendSupportsPlanMode(normalizedBackend) {
			return agentproto.AccessModeConfirm, true, ""
		}
		return agentproto.AccessModeConfirm, false, fmt.Sprintf(
			"%s 不支持仅规划模式（plan），已自动切换为确认执行（confirm）。",
			backendLabel,
		)
	}

	if backendSupportsAccessMode(normalizedBackend, target) {
		return target, false, ""
	}

	switch target {
	case agentproto.AccessModeAcceptEdits:
		return agentproto.AccessModeConfirm, false, fmt.Sprintf(
			"%s 不支持自动接受编辑（accept_edits），已自动切换为确认执行（confirm）。",
			backendLabel,
		)
	case agentproto.AccessModeAuto:
		return agentproto.AccessModeConfirm, false, fmt.Sprintf(
			"%s 不支持自动决策（auto），已自动切换为确认执行（confirm）。",
			backendLabel,
		)
	default:
		return agentproto.AccessModeConfirm, false, fmt.Sprintf(
			"%s 不支持权限模式「%s」，已自动切换为确认执行（confirm）。",
			backendLabel,
			target,
		)
	}
}

// ResolveEffectiveReasoningEffort resolves desired and global default reasoning
// preferences against supported model/backend levels using the canonical rank table,
// breaking distance ties toward the lower rank.
func ResolveEffectiveReasoningEffort(supported []string, desired, globalDefault string) (effective string, note string) {
	rawDesired := strings.TrimSpace(desired)
	target := NormalizePreferredReasoningEffort(desired)
	fromDesired := target != ""
	if isUnsetPreferenceToken(desired) {
		target = NormalizePreferredReasoningEffort(globalDefault)
	} else if !fromDesired {
		return "", fmt.Sprintf("不支持的推理强度「%s」，已自动改用模型默认。", rawDesired)
	}
	if target == "" {
		return "", ""
	}

	normalizedSupported := make([]string, 0, len(supported))
	seen := make(map[string]bool, len(supported))
	for _, item := range supported {
		norm := NormalizePreferredReasoningEffort(item)
		if norm == "" || seen[norm] {
			continue
		}
		seen[norm] = true
		normalizedSupported = append(normalizedSupported, norm)
	}

	if len(normalizedSupported) == 0 {
		if fromDesired {
			return "", "当前后端或模型不支持自定义推理强度，已自动改用模型默认。"
		}
		return "", ""
	}

	if seen[target] {
		return target, ""
	}

	targetRank := reasoningEffortRanks[target]
	best := normalizedSupported[0]
	bestRank := reasoningEffortRanks[best]
	bestDist := absInt(bestRank - targetRank)

	for _, candidate := range normalizedSupported[1:] {
		candRank := reasoningEffortRanks[candidate]
		candDist := absInt(candRank - targetRank)
		if candDist < bestDist || (candDist == bestDist && candRank < bestRank) {
			best = candidate
			bestRank = candRank
			bestDist = candDist
		}
	}

	return best, fmt.Sprintf("当前模型不支持推理强度「%s」，已自动匹配最接近的「%s」。", target, best)
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
