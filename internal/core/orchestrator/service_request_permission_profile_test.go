package orchestrator

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func TestCodexPermissionProfileGrantAndDeny(t *testing.T) {
	profile := map[string]any{"fileSystem": map[string]any{"entries": []any{map[string]any{"access": "write", "path": map[string]any{"type": "path", "path": "/workspace"}}}}, "network": map[string]any{"enabled": true}}
	request := &state.RequestPromptRecord{Backend: agentproto.BackendCodex, Prompt: &agentproto.RequestPrompt{Permissions: &agentproto.PermissionsRequestPrompt{Profile: profile}}}
	for _, tc := range []struct {
		option, scope string
		want          any
	}{{"accept", "turn", profile}, {"acceptForSession", "session", profile}, {"decline", "turn", map[string]any{}}} {
		response, ok, _ := buildPermissionsRequestResponse(request, control.Action{Request: &control.ActionRequestResponse{RequestOptionID: tc.option}})
		if !ok || response["scope"] != tc.scope || !reflect.DeepEqual(response["permissions"], tc.want) {
			t.Fatalf("%s: %#v", tc.option, response)
		}
	}
	profile["network"].(map[string]any)["unrecognized"] = true
	response, ok, _ := buildPermissionsRequestResponse(request, control.Action{Request: &control.ActionRequestResponse{RequestOptionID: "accept"}})
	if ok || response != nil {
		t.Fatal("unknown permission was granted")
	}
	response, ok, _ = buildPermissionsRequestResponse(request, control.Action{Request: &control.ActionRequestResponse{RequestOptionID: "decline"}})
	if !ok || !reflect.DeepEqual(response["permissions"], map[string]any{}) {
		t.Fatal("invalid request could not be safely declined")
	}
}

func TestNonblockingRequestRemainsPendingWithoutBlockingWork(t *testing.T) {
	no := false
	yes := true
	surface := &state.SurfaceConsoleRecord{PendingRequests: map[string]*state.RequestPromptRecord{"nonblocking": {RequestID: "nonblocking", Prompt: &agentproto.RequestPrompt{Type: agentproto.RequestTypeRequestUserInput, IsBlocking: &no}}}, PendingRequestOrder: []string{"nonblocking"}}
	if activePendingRequest(surface) == nil || blockingPendingRequest(surface) != nil {
		t.Fatal("nonblocking request not retained independently")
	}
	surface.PendingRequests["blocking"] = &state.RequestPromptRecord{RequestID: "blocking", Prompt: &agentproto.RequestPrompt{Type: agentproto.RequestTypeRequestUserInput, IsBlocking: &yes}}
	surface.PendingRequestOrder = append(surface.PendingRequestOrder, "blocking")
	if got := blockingPendingRequest(surface); got == nil || got.RequestID != "blocking" {
		t.Fatal("later blocking request ignored")
	}
}

func TestUserVerificationCannotBeAcceptedWithoutDeviceProof(t *testing.T) {
	prompt := &agentproto.RequestPrompt{Type: agentproto.RequestTypeMCPServerElicitation, MCPElicitation: &agentproto.MCPElicitationPrompt{Mode: "openai/userVerification"}}
	if got := buildMCPElicitationQuestions(prompt, nil); len(got) != 0 {
		t.Fatal("device verification offered a fake input form")
	}
	opts := buildMCPElicitationOptions(prompt, nil, nil)
	if len(opts) != 2 || opts[0].OptionID != "decline" || opts[1].OptionID != "cancel" {
		t.Fatalf("unsupported options: %+v", opts)
	}
	svc, surface, _ := newReviewSessionService(t)
	req := &state.RequestPromptRecord{Prompt: prompt}
	response, ok, _ := svc.buildMCPElicitationResponse(surface, req, control.Action{Request: &control.ActionRequestResponse{RequestOptionID: "accept"}})
	if ok || response != nil {
		t.Fatal("accepted device verification without proof")
	}
	response, ok, _ = svc.buildMCPElicitationResponse(surface, req, control.Action{Request: &control.ActionRequestResponse{RequestOptionID: "decline"}})
	if !ok || response["action"] != "decline" {
		t.Fatal("could not decline unsupported verification")
	}
}

func TestEmptyPermissionProfileKeepsObjectAfterRestart(t *testing.T) {
	original := agentproto.RequestPrompt{Permissions: &agentproto.PermissionsRequestPrompt{ProfilePresent: true, Profile: map[string]any{}}}
	data, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	var restored agentproto.RequestPrompt
	if err = json.Unmarshal(data, &restored); err != nil {
		t.Fatal(err)
	}
	req := &state.RequestPromptRecord{Backend: agentproto.BackendCodex, Prompt: &restored}
	response, ok, _ := buildPermissionsRequestResponse(req, control.Action{Request: &control.ActionRequestResponse{RequestOptionID: "decline"}})
	if !ok || !reflect.DeepEqual(response["permissions"], map[string]any{}) {
		t.Fatalf("lost empty object: %#v", response)
	}
}

func TestCodexMissingOrLegacyPermissionsCannotGrantButCanDecline(t *testing.T) {
	for _, prompt := range []*agentproto.RequestPrompt{nil, {Permissions: &agentproto.PermissionsRequestPrompt{Permissions: []map[string]any{{"name": "unverified"}}}}, {Permissions: &agentproto.PermissionsRequestPrompt{ProfilePresent: true, ProfileInvalid: true}}} {
		req := &state.RequestPromptRecord{Backend: agentproto.BackendCodex, Prompt: prompt}
		for _, option := range []string{"accept", "acceptForSession"} {
			result, ok, _ := buildPermissionsRequestResponse(req, control.Action{Request: &control.ActionRequestResponse{RequestOptionID: option}})
			if ok || result != nil {
				t.Fatalf("unverified grant: %#v", result)
			}
		}
		result, ok, _ := buildPermissionsRequestResponse(req, control.Action{Request: &control.ActionRequestResponse{RequestOptionID: "decline"}})
		if !ok || !reflect.DeepEqual(result["permissions"], map[string]any{}) {
			t.Fatalf("unsafe denial: %#v", result)
		}
	}
}

func TestOnlyExplicitNonblockingToolInputSkipsGate(t *testing.T) {
	no := false
	for _, prompt := range []*agentproto.RequestPrompt{nil, {Type: agentproto.RequestTypeRequestUserInput}, {Type: agentproto.RequestTypeApproval, IsBlocking: &no}, {Type: agentproto.RequestTypeMCPServerElicitation, IsBlocking: &no}} {
		surface := &state.SurfaceConsoleRecord{PendingRequests: map[string]*state.RequestPromptRecord{"request": {RequestID: "request", Prompt: prompt}}, PendingRequestOrder: []string{"request"}}
		if blockingPendingRequest(surface) == nil {
			t.Fatalf("request bypassed gate: %#v", prompt)
		}
	}
}
