package agentproto

import (
	"errors"
	"strings"
)

const (
	ErrorSeverityWarning = "warning"
	ErrorSeverityError   = "error"
)

type ErrorInfo struct {
	Severity         string `json:"severity,omitempty"`
	Code             string `json:"code,omitempty"`
	Layer            string `json:"layer,omitempty"`
	Stage            string `json:"stage,omitempty"`
	Operation        string `json:"operation,omitempty"`
	Message          string `json:"message,omitempty"`
	Details          string `json:"details,omitempty"`
	SurfaceSessionID string `json:"surfaceSessionId,omitempty"`
	CommandID        string `json:"commandId,omitempty"`
	ThreadID         string `json:"threadId,omitempty"`
	TurnID           string `json:"turnId,omitempty"`
	ItemID           string `json:"itemId,omitempty"`
	RequestID        string `json:"requestId,omitempty"`
	Retryable        bool   `json:"retryable,omitempty"`
}

func (e ErrorInfo) Error() string {
	return firstNonEmptyErrorString(e.Message, e.Details, e.Code, "relay error")
}

func (e ErrorInfo) WithDefaults(defaults ErrorInfo) ErrorInfo {
	if strings.TrimSpace(e.Severity) == "" {
		e.Severity = defaults.Severity
	}
	if strings.TrimSpace(e.Code) == "" {
		e.Code = defaults.Code
	}
	if strings.TrimSpace(e.Layer) == "" {
		e.Layer = defaults.Layer
	}
	if strings.TrimSpace(e.Stage) == "" {
		e.Stage = defaults.Stage
	}
	if strings.TrimSpace(e.Operation) == "" {
		e.Operation = defaults.Operation
	}
	if strings.TrimSpace(e.Message) == "" {
		e.Message = defaults.Message
	}
	if strings.TrimSpace(e.Details) == "" {
		e.Details = defaults.Details
	}
	if strings.TrimSpace(e.SurfaceSessionID) == "" {
		e.SurfaceSessionID = defaults.SurfaceSessionID
	}
	if strings.TrimSpace(e.CommandID) == "" {
		e.CommandID = defaults.CommandID
	}
	if strings.TrimSpace(e.ThreadID) == "" {
		e.ThreadID = defaults.ThreadID
	}
	if strings.TrimSpace(e.TurnID) == "" {
		e.TurnID = defaults.TurnID
	}
	if strings.TrimSpace(e.ItemID) == "" {
		e.ItemID = defaults.ItemID
	}
	if strings.TrimSpace(e.RequestID) == "" {
		e.RequestID = defaults.RequestID
	}
	if !e.Retryable && defaults.Retryable {
		e.Retryable = true
	}
	return e.Normalize()
}

func (e ErrorInfo) Normalize() ErrorInfo {
	e.Severity = normalizeSeverity(e.Severity)
	e.Code = strings.TrimSpace(e.Code)
	e.Layer = strings.TrimSpace(e.Layer)
	e.Stage = strings.TrimSpace(e.Stage)
	e.Operation = strings.TrimSpace(e.Operation)
	e.Message = strings.TrimSpace(e.Message)
	e.Details = strings.TrimSpace(e.Details)
	e.SurfaceSessionID = strings.TrimSpace(e.SurfaceSessionID)
	e.CommandID = strings.TrimSpace(e.CommandID)
	e.ThreadID = strings.TrimSpace(e.ThreadID)
	e.TurnID = strings.TrimSpace(e.TurnID)
	e.ItemID = strings.TrimSpace(e.ItemID)
	e.RequestID = strings.TrimSpace(e.RequestID)
	if e.Message == "" {
		e.Message = firstNonEmptyErrorString(e.Details, e.Code, "relay error")
	}
	return e
}

func ErrorInfoFromError(err error, defaults ErrorInfo) ErrorInfo {
	if err == nil {
		return defaults.Normalize()
	}

	var info ErrorInfo
	if errors.As(err, &info) {
		return info.WithDefaults(defaults)
	}

	var infoPtr *ErrorInfo
	if errors.As(err, &infoPtr) && infoPtr != nil {
		return infoPtr.WithDefaults(defaults)
	}

	info = defaults
	if strings.TrimSpace(info.Message) == "" {
		info.Message = err.Error()
	}
	if strings.TrimSpace(info.Details) == "" {
		info.Details = err.Error()
	}
	return info.Normalize()
}

func NewSystemErrorEvent(problem ErrorInfo) Event {
	problem = problem.Normalize()
	return Event{
		Kind:         EventSystemError,
		CommandID:    problem.CommandID,
		ThreadID:     problem.ThreadID,
		TurnID:       problem.TurnID,
		ItemID:       problem.ItemID,
		RequestID:    problem.RequestID,
		Status:       problem.Severity,
		ErrorMessage: problem.Message,
		Problem:      &problem,
	}
}

func normalizeSeverity(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", ErrorSeverityError:
		return ErrorSeverityError
	case ErrorSeverityWarning:
		return ErrorSeverityWarning
	default:
		return ErrorSeverityError
	}
}

func firstNonEmptyErrorString(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

const (
	ErrCodeAntigravityBinaryNotFound   = "antigravity_binary_not_found"
	ErrCodeAntigravityModelUnavailable = "antigravity_model_unavailable"
	ErrCodeAntigravityInvalidModel     = "antigravity_invalid_model"
	ErrCodeAntigravityAuthRequired     = "antigravity_auth_required"

	ErrCodeDeepSeekBinaryNotFound   = "deepseek_binary_not_found"
	ErrCodeDeepSeekModelUnavailable = "deepseek_model_unavailable"
	ErrCodeDeepSeekInvalidModel     = "deepseek_invalid_model"
	ErrCodeDeepSeekAuthRequired     = "deepseek_auth_required"

	ErrCodeOpenCodeBinaryNotFound = "opencode_binary_not_found"
	ErrCodeOpenCodeInvalidModel   = "opencode_invalid_model"
	ErrCodeOpenCodeAuthRequired   = "opencode_auth_required"

	ErrCodeClaudeBinaryNotFound = "claude_binary_not_found"
	ErrCodeCodexBinaryNotFound  = "codex_binary_not_found"
)

// IsFatalBootErrorCode reports whether a structured error code indicates a
// deterministic startup/boot configuration or credential failure that should
// immediately trip crash-loop breakers without blind retries.
func IsFatalBootErrorCode(code string) bool {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case ErrCodeAntigravityBinaryNotFound,
		ErrCodeAntigravityModelUnavailable,
		ErrCodeAntigravityInvalidModel,
		ErrCodeAntigravityAuthRequired,
		ErrCodeDeepSeekBinaryNotFound,
		ErrCodeDeepSeekModelUnavailable,
		ErrCodeDeepSeekInvalidModel,
		ErrCodeDeepSeekAuthRequired,
		ErrCodeOpenCodeBinaryNotFound,
		ErrCodeOpenCodeInvalidModel,
		ErrCodeOpenCodeAuthRequired,
		ErrCodeClaudeBinaryNotFound,
		ErrCodeCodexBinaryNotFound:
		return true
	default:
		return false
	}
}

// IsFatalBootErrorText reports whether an error text or structured error code
// represents a deterministic boot failure across backends.
func IsFatalBootErrorText(errText string) bool {
	lower := strings.ToLower(strings.TrimSpace(errText))
	if lower == "" {
		return false
	}
	if IsFatalBootErrorCode(lower) {
		return true
	}
	for _, needle := range []string{
		"prepare codex team profile",
		"prepare claude team profile",
		"prepare opencode team profile",
		"prepare antigravity team",
		"prepare deepseek team",
		"claude binary not found",
		"claude executable not found",
		"codex binary not found",
		"codex executable not found",
		"opencode binary not found",
		"opencode executable not found",
		"antigravity (agy) executable not found",
		"deepseek harness (dsh) executable not found",
		"deepseek binary not found",
		"deepseek executable not found",
		ErrCodeAntigravityBinaryNotFound,
		ErrCodeAntigravityModelUnavailable,
		ErrCodeAntigravityInvalidModel,
		ErrCodeAntigravityAuthRequired,
		ErrCodeDeepSeekBinaryNotFound,
		ErrCodeDeepSeekModelUnavailable,
		ErrCodeDeepSeekInvalidModel,
		ErrCodeDeepSeekAuthRequired,
		ErrCodeOpenCodeBinaryNotFound,
		ErrCodeOpenCodeInvalidModel,
		ErrCodeOpenCodeAuthRequired,
		ErrCodeClaudeBinaryNotFound,
		ErrCodeCodexBinaryNotFound,
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}
