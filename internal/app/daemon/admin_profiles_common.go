package daemon

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

type profileReference struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

type profileReferencesResponse struct {
	ProfileID  string             `json:"profileID"`
	References []profileReference `json:"references"`
}

type profileInUseError struct {
	Code       string
	Message    string
	ProfileID  string
	References []profileReference
}

func (e *profileInUseError) Error() string {
	return "profile_in_use"
}

type profileServiceErrorSpec struct {
	NotFoundCode  string
	NotFoundMsg   string
	DuplicateCode string
	DuplicateMsg  string
	LimitCode     string
	LimitMsg      string
	ReadOnlyCode  string
	ReadOnlyMsg   string
	InUseCode     string
	InUseMsg      string
	DegradedCode  string
	DegradedMsg   string
	WriteFailCode string
	WriteFailMsg  string
	DefaultCode   string
	DefaultMsg    string
}

func (a *App) teamRoleProfileReferences(backend agentproto.Backend, profileID string) []profileReference {
	if a == nil {
		return nil
	}
	tr := a.activeTeamRuntime()
	if tr == nil || tr.Store == nil {
		return nil
	}
	roles, err := tr.Store.ListRoles(context.Background())
	if err != nil {
		return nil
	}
	backend = agentproto.NormalizeBackend(backend)
	target := state.NormalizeBackendProfileID(backend, profileID)
	if target == "" {
		return nil
	}
	var refs []profileReference
	for _, role := range roles {
		if agentproto.NormalizeBackend(agentproto.Backend(role.Backend)) != backend {
			continue
		}
		if state.NormalizeBackendProfileID(backend, role.ModelProfile) != target {
			continue
		}
		refs = append(refs, profileReference{
			Kind:   "team_role",
			Name:   xutil.FirstNonEmpty(strings.TrimSpace(role.Name), strings.TrimSpace(role.ID)),
			Reason: "assigned to AI team role",
		})
	}
	return refs
}

func writeProfileInUseError(w http.ResponseWriter, code, message, profileID string, references []profileReference) {
	if references == nil {
		references = []profileReference{}
	}
	writeAPIError(w, http.StatusConflict, apiError{
		Code:    code,
		Message: message,
		Details: profileReferencesResponse{
			ProfileID:  strings.TrimSpace(profileID),
			References: references,
		},
	})
}

func writeProfileServiceError(w http.ResponseWriter, spec profileServiceErrorSpec, err error) {
	if err == nil {
		return
	}
	var inUse *profileInUseError
	if errors.As(err, &inUse) {
		code := xutil.FirstNonEmpty(inUse.Code, spec.InUseCode)
		msg := xutil.FirstNonEmpty(inUse.Message, spec.InUseMsg)
		writeProfileInUseError(w, code, msg, inUse.ProfileID, inUse.References)
		return
	}
	message := err.Error()
	switch {
	case strings.Contains(message, "profile_not_found"):
		writeAPIError(w, http.StatusNotFound, apiError{Code: spec.NotFoundCode, Message: spec.NotFoundMsg})
	case strings.Contains(message, "model_provider_not_found"):
		writeAPIError(w, http.StatusNotFound, apiError{Code: "model_provider_not_found", Message: "model provider not found", Details: message})
	case strings.Contains(message, "model_provider_protocol_incompatible"):
		writeAPIError(w, http.StatusBadRequest, apiError{Code: "model_provider_protocol_incompatible", Message: "model provider protocol is incompatible", Details: message})
	case spec.DuplicateCode != "" && strings.Contains(message, "already exists"):
		writeAPIError(w, http.StatusConflict, apiError{Code: spec.DuplicateCode, Message: spec.DuplicateMsg})
	case spec.LimitCode != "" && strings.Contains(message, "catalog limit"):
		writeAPIError(w, http.StatusConflict, apiError{Code: spec.LimitCode, Message: spec.LimitMsg})
	case spec.ReadOnlyCode != "" && strings.Contains(message, "read_only"):
		writeAPIError(w, http.StatusConflict, apiError{Code: spec.ReadOnlyCode, Message: spec.ReadOnlyMsg})
	case strings.Contains(message, "profile_in_use"):
		writeAPIError(w, http.StatusConflict, apiError{Code: spec.InUseCode, Message: spec.InUseMsg})
	case strings.Contains(message, "config_unavailable"), strings.Contains(message, "profile_catalog_degraded"):
		if spec.DegradedCode != "" {
			writeAPIError(w, http.StatusServiceUnavailable, apiError{Code: spec.DegradedCode, Message: spec.DegradedMsg, Details: message})
		} else {
			writeAPIError(w, http.StatusInternalServerError, apiError{Code: xutil.FirstNonEmpty(spec.WriteFailCode, "config_unavailable"), Message: xutil.FirstNonEmpty(spec.WriteFailMsg, message), Details: message})
		}
	case strings.Contains(message, "write_failed"), strings.Contains(message, "config_write_failed"):
		writeAPIError(w, http.StatusInternalServerError, apiError{Code: xutil.FirstNonEmpty(spec.WriteFailCode, "profile_write_failed"), Message: xutil.FirstNonEmpty(spec.WriteFailMsg, "failed to save profile"), Details: message})
	default:
		writeAPIError(w, http.StatusBadRequest, apiError{Code: spec.DefaultCode, Message: spec.DefaultMsg, Details: message})
	}
}
