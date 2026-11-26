package agentproto

import "strings"

const (
	AccessModeFullAccess  = "full_access"
	AccessModeConfirm     = "confirm"
	AccessModeAcceptEdits = "accept_edits"
	AccessModeAuto        = "auto"
)

func NormalizeAccessMode(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "full", "full access", "fullaccess", "full_access", "full-access", "never",
		"danger-full-access", "danger_full_access", "dangerfullaccess":
		return AccessModeFullAccess
	case "accept edits", "acceptedits", "accept_edits", "accept-edits", "auto-edit", "auto_edit":
		return AccessModeAcceptEdits
	case "auto":
		return AccessModeAuto
	case "confirm", "approval", "approve", "ask", "on-request", "on_request",
		"workspace-write", "workspace_write", "workspacewrite":
		return AccessModeConfirm
	default:
		return ""
	}
}

func EffectiveAccessMode(value string) string {
	if normalized := NormalizeAccessMode(value); normalized != "" {
		return normalized
	}
	return AccessModeFullAccess
}

func ApprovalPolicyForAccessMode(value string) string {
	switch EffectiveAccessMode(value) {
	case AccessModeConfirm, AccessModeAcceptEdits, AccessModeAuto:
		return "on-request"
	default:
		return "never"
	}
}

func ThreadSandboxForAccessMode(value string) string {
	switch EffectiveAccessMode(value) {
	case AccessModeConfirm, AccessModeAcceptEdits, AccessModeAuto:
		return "workspace-write"
	default:
		return "danger-full-access"
	}
}

func TurnSandboxPolicyForAccessMode(value string) map[string]any {
	switch EffectiveAccessMode(value) {
	case AccessModeConfirm, AccessModeAcceptEdits, AccessModeAuto:
		return map[string]any{"type": "workspaceWrite"}
	default:
		return map[string]any{"type": "dangerFullAccess"}
	}
}

func DisplayAccessModeShort(value string) string {
	switch EffectiveAccessMode(value) {
	case AccessModeAcceptEdits:
		return "accept-edits"
	case AccessModeAuto:
		return "auto"
	case AccessModeConfirm:
		return "confirm"
	default:
		return "full"
	}
}
