package codex

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

func TestTranslatePromptSendAppliesOverridesToExistingThreadTurnStart(t *testing.T) {
	tr := NewTranslator("inst-1")
	if _, err := tr.ObserveClient([]byte(`{"method":"turn/start","params":{"threadId":"thread-1","cwd":"/tmp/project","collaborationMode":{"mode":"custom","settings":{"model":"gpt-5.3-codex","reasoning_effort":"medium"}}}}`)); err != nil {
		t.Fatalf("observe client turn start: %v", err)
	}

	commands, err := tr.TranslateCommand(agentproto.Command{
		Kind:      agentproto.CommandPromptSend,
		Origin:    agentproto.Origin{ChatID: "surface-1"},
		Target:    agentproto.Target{ThreadID: "thread-1", CWD: "/tmp/project"},
		Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "hello"}}},
		Overrides: agentproto.PromptOverrides{Model: "gpt-5.5", ReasoningEffort: "high", AccessMode: agentproto.AccessModeFullAccess},
	})
	if err != nil {
		t.Fatalf("translate command: %v", err)
	}
	if len(commands) != 1 {
		t.Fatalf("expected one native command, got %d", len(commands))
	}
	var turnStart map[string]any
	if err := json.Unmarshal(commands[0], &turnStart); err != nil {
		t.Fatalf("unmarshal turn/start: %v", err)
	}
	params, _ := turnStart["params"].(map[string]any)
	if params["model"] != "gpt-5.5" || params["effort"] != "high" {
		t.Fatalf("expected top-level overrides in turn/start, got %#v", params)
	}
	if params["approvalPolicy"] != "never" || !reflect.DeepEqual(params["sandboxPolicy"], map[string]any{"type": "dangerFullAccess"}) {
		t.Fatalf("expected default full access in turn/start, got %#v", params)
	}
	settings, _ := params["collaborationMode"].(map[string]any)
	settingsMap, _ := settings["settings"].(map[string]any)
	if settingsMap["model"] != "gpt-5.5" || settingsMap["reasoning_effort"] != "high" {
		t.Fatalf("expected collaborationMode settings override, got %#v", params["collaborationMode"])
	}
}

func TestTranslatePromptSendAppliesOverridesToNewThreadStartAndFollowupTurn(t *testing.T) {
	tr := NewTranslator("inst-1")

	commands, err := tr.TranslateCommand(agentproto.Command{
		Kind:      agentproto.CommandPromptSend,
		Origin:    agentproto.Origin{ChatID: "surface-1"},
		Target:    agentproto.Target{CWD: "/tmp/project"},
		Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "hello"}}},
		Overrides: agentproto.PromptOverrides{Model: "gpt-5.5", ReasoningEffort: "high", AccessMode: agentproto.AccessModeFullAccess},
	})
	if err != nil {
		t.Fatalf("translate command: %v", err)
	}
	if len(commands) != 1 {
		t.Fatalf("expected one thread/start command, got %d", len(commands))
	}
	var threadStart map[string]any
	if err := json.Unmarshal(commands[0], &threadStart); err != nil {
		t.Fatalf("unmarshal thread/start: %v", err)
	}
	params, _ := threadStart["params"].(map[string]any)
	if params["model"] != "gpt-5.5" {
		t.Fatalf("expected thread/start override model, got %#v", params)
	}
	if params["approvalPolicy"] != "never" || params["sandbox"] != "danger-full-access" {
		t.Fatalf("expected default full access in thread/start, got %#v", params)
	}
	config, _ := params["config"].(map[string]any)
	if config["model_reasoning_effort"] != "high" {
		t.Fatalf("expected thread/start reasoning override in config, got %#v", params)
	}

	result, err := tr.ObserveServer([]byte(`{"id":"relay-thread-start-0","result":{"thread":{"id":"thread-created"}}}`))
	if err != nil {
		t.Fatalf("observe server response: %v", err)
	}
	if len(result.OutboundToCodex) != 1 {
		t.Fatalf("expected followup turn/start, got %#v", result)
	}
	var turnStart map[string]any
	if err := json.Unmarshal(result.OutboundToCodex[0], &turnStart); err != nil {
		t.Fatalf("unmarshal followup turn/start: %v", err)
	}
	turnParams, _ := turnStart["params"].(map[string]any)
	if turnParams["model"] != "gpt-5.5" || turnParams["effort"] != "high" {
		t.Fatalf("expected followup turn/start overrides, got %#v", turnParams)
	}
	if turnParams["approvalPolicy"] != "never" || !reflect.DeepEqual(turnParams["sandboxPolicy"], map[string]any{"type": "dangerFullAccess"}) {
		t.Fatalf("expected default full access in followup turn/start, got %#v", turnParams)
	}
}

func TestTranslatePromptSendConfirmAccessModeOverridesPolicies(t *testing.T) {
	tr := NewTranslator("inst-1")

	commands, err := tr.TranslateCommand(agentproto.Command{
		Kind:      agentproto.CommandPromptSend,
		Origin:    agentproto.Origin{ChatID: "surface-1"},
		Target:    agentproto.Target{CWD: "/tmp/project"},
		Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "hello"}}},
		Overrides: agentproto.PromptOverrides{AccessMode: agentproto.AccessModeConfirm},
	})
	if err != nil {
		t.Fatalf("translate command: %v", err)
	}
	if len(commands) != 1 {
		t.Fatalf("expected one thread/start command, got %d", len(commands))
	}

	var threadStart map[string]any
	if err := json.Unmarshal(commands[0], &threadStart); err != nil {
		t.Fatalf("unmarshal thread/start: %v", err)
	}
	params, _ := threadStart["params"].(map[string]any)
	if params["approvalPolicy"] != "on-request" || params["sandbox"] != "workspace-write" {
		t.Fatalf("expected confirm mode on thread/start, got %#v", params)
	}

	result, err := tr.ObserveServer([]byte(`{"id":"relay-thread-start-0","result":{"thread":{"id":"thread-created"}}}`))
	if err != nil {
		t.Fatalf("observe server response: %v", err)
	}
	if len(result.OutboundToCodex) != 1 {
		t.Fatalf("expected followup turn/start, got %#v", result)
	}
	var turnStart map[string]any
	if err := json.Unmarshal(result.OutboundToCodex[0], &turnStart); err != nil {
		t.Fatalf("unmarshal followup turn/start: %v", err)
	}
	turnParams, _ := turnStart["params"].(map[string]any)
	if turnParams["approvalPolicy"] != "on-request" || !reflect.DeepEqual(turnParams["sandboxPolicy"], map[string]any{"type": "workspaceWrite"}) {
		t.Fatalf("expected confirm mode on followup turn/start, got %#v", turnParams)
	}
}

func TestTranslatePromptSendEmptyAccessPreservesObservedPolicies(t *testing.T) {
	tr := NewTranslator("inst-1")
	if _, err := tr.ObserveClient([]byte(`{"method":"turn/start","params":{"threadId":"thread-1","cwd":"/tmp/project","approvalPolicy":"on-request","sandboxPolicy":{"type":"workspaceWrite"}}}`)); err != nil {
		t.Fatalf("observe current thread turn start: %v", err)
	}

	commands, err := tr.TranslateCommand(agentproto.Command{
		Kind:      agentproto.CommandPromptSend,
		Origin:    agentproto.Origin{ChatID: "surface-1"},
		Target:    agentproto.Target{ThreadID: "thread-1", CWD: "/tmp/project"},
		Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "hello"}}},
		Overrides: agentproto.PromptOverrides{Model: "gpt-5.5"},
	})
	if err != nil {
		t.Fatalf("translate command: %v", err)
	}
	if len(commands) != 1 {
		t.Fatalf("expected one turn/start command, got %d", len(commands))
	}

	var turnStart map[string]any
	if err := json.Unmarshal(commands[0], &turnStart); err != nil {
		t.Fatalf("unmarshal turn/start: %v", err)
	}
	params, _ := turnStart["params"].(map[string]any)
	if params["approvalPolicy"] != "on-request" || !reflect.DeepEqual(params["sandboxPolicy"], map[string]any{"type": "workspaceWrite"}) {
		t.Fatalf("expected empty access override to preserve observed policies, got %#v", params)
	}
}

func TestTranslatePromptSendPlanModeOnMapsToUpstreamPlanMode(t *testing.T) {
	tr := NewTranslator("inst-1")
	if _, err := tr.ObserveClient([]byte(`{"method":"turn/start","params":{"threadId":"thread-1","cwd":"/tmp/project"}}`)); err != nil {
		t.Fatalf("observe current thread turn start: %v", err)
	}

	commands, err := tr.TranslateCommand(agentproto.Command{
		Kind:      agentproto.CommandPromptSend,
		Origin:    agentproto.Origin{ChatID: "surface-1"},
		Target:    agentproto.Target{ThreadID: "thread-1", CWD: "/tmp/project"},
		Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "hello"}}},
		Overrides: agentproto.PromptOverrides{PlanMode: "on"},
	})
	if err != nil {
		t.Fatalf("translate command: %v", err)
	}
	if len(commands) != 1 {
		t.Fatalf("expected one turn/start command, got %d", len(commands))
	}

	var turnStart map[string]any
	if err := json.Unmarshal(commands[0], &turnStart); err != nil {
		t.Fatalf("unmarshal turn/start: %v", err)
	}
	params, _ := turnStart["params"].(map[string]any)
	collaborationMode, _ := params["collaborationMode"].(map[string]any)
	if collaborationMode["mode"] != "plan" {
		t.Fatalf("expected plan mode override in turn/start, got %#v", params["collaborationMode"])
	}
}

func TestTranslatePromptSendPlanModeOffMapsToUpstreamDefaultMode(t *testing.T) {
	tr := NewTranslator("inst-1")
	if _, err := tr.ObserveClient([]byte(`{"method":"turn/start","params":{"threadId":"thread-1","cwd":"/tmp/project"}}`)); err != nil {
		t.Fatalf("observe current thread turn start: %v", err)
	}

	commands, err := tr.TranslateCommand(agentproto.Command{
		Kind:      agentproto.CommandPromptSend,
		Origin:    agentproto.Origin{ChatID: "surface-1"},
		Target:    agentproto.Target{ThreadID: "thread-1", CWD: "/tmp/project"},
		Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "hello"}}},
		Overrides: agentproto.PromptOverrides{PlanMode: "off"},
	})
	if err != nil {
		t.Fatalf("translate command: %v", err)
	}
	if len(commands) != 1 {
		t.Fatalf("expected one turn/start command, got %d", len(commands))
	}

	var turnStart map[string]any
	if err := json.Unmarshal(commands[0], &turnStart); err != nil {
		t.Fatalf("unmarshal turn/start: %v", err)
	}
	params, _ := turnStart["params"].(map[string]any)
	collaborationMode, _ := params["collaborationMode"].(map[string]any)
	if collaborationMode["mode"] != "default" {
		t.Fatalf("expected default mode override in turn/start, got %#v", params["collaborationMode"])
	}
}

func TestTranslatePromptSendPopulatesCollaborationModeFromThreadStartAndResumeResponses(t *testing.T) {
	t.Run("thread/start response populates collaborationMode.settings.model without forcing top-level model", func(t *testing.T) {
		tr := NewTranslator("inst-1")
		commands, err := tr.TranslateCommand(agentproto.Command{
			Kind:      agentproto.CommandPromptSend,
			Origin:    agentproto.Origin{ChatID: "surface-1"},
			Target:    agentproto.Target{CWD: "/tmp/project"},
			Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "hello"}}},
			Overrides: agentproto.PromptOverrides{PlanMode: "off", AccessMode: agentproto.AccessModeFullAccess},
		})
		if err != nil || len(commands) != 1 {
			t.Fatalf("translate thread/start: len=%d err=%v", len(commands), err)
		}
		var threadStart map[string]any
		if err := json.Unmarshal(commands[0], &threadStart); err != nil {
			t.Fatal(err)
		}
		startParams, _ := threadStart["params"].(map[string]any)
		if startParams["model"] != nil {
			t.Fatalf("expected thread/start model to stay null when unconfigured, got %#v", startParams["model"])
		}

		res, err := tr.ObserveServer([]byte(`{"id":"relay-thread-start-0","result":{"thread":{"id":"thread-created"},"model":"gpt-5.6","modelProvider":"openai","reasoningEffort":"high"}}`))
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Events) != 1 || res.Events[0].Kind != agentproto.EventConfigObserved || res.Events[0].Model != "gpt-5.6" || res.Events[0].ReasoningEffort != "high" {
			t.Fatalf("expected EventConfigObserved from thread/start result, got %#v", res.Events)
		}
		if len(res.OutboundToCodex) != 1 {
			t.Fatalf("expected followup turn/start, got %d", len(res.OutboundToCodex))
		}
		var turnStart map[string]any
		if err := json.Unmarshal(res.OutboundToCodex[0], &turnStart); err != nil {
			t.Fatal(err)
		}
		params, _ := turnStart["params"].(map[string]any)
		if params["model"] != nil {
			t.Fatalf("expected top-level turn/start model to remain nil, got %#v", params["model"])
		}
		collab, _ := params["collaborationMode"].(map[string]any)
		settings, _ := collab["settings"].(map[string]any)
		if collab["mode"] != "default" || settings["model"] != "gpt-5.6" || settings["reasoning_effort"] != "high" {
			t.Fatalf("expected collaborationMode settings populated from thread/start response, got %#v", params["collaborationMode"])
		}
	})

	t.Run("thread/resume response populates plan collaborationMode and honors explicit override precedence", func(t *testing.T) {
		tr := NewTranslator("inst-1")
		if _, err := tr.TranslateCommand(agentproto.Command{
			Kind:      agentproto.CommandPromptSend,
			Origin:    agentproto.Origin{ChatID: "surface-1"},
			Target:    agentproto.Target{ThreadID: "thread-2", CWD: "/tmp/project"},
			Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "plan this"}}},
			Overrides: agentproto.PromptOverrides{PlanMode: "on"},
		}); err != nil {
			t.Fatal(err)
		}
		res, err := tr.ObserveServer([]byte(`{"id":"relay-thread-resume-0","result":{"thread":{"id":"thread-2"},"model":"gpt-5.6","modelProvider":"openai","reasoningEffort":"medium"}}`))
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Events) != 1 || res.Events[0].Kind != agentproto.EventConfigObserved || res.Events[0].Model != "gpt-5.6" {
			t.Fatalf("expected EventConfigObserved from thread/resume result, got %#v", res.Events)
		}
		var turnStart map[string]any
		if err := json.Unmarshal(res.OutboundToCodex[0], &turnStart); err != nil {
			t.Fatal(err)
		}
		params, _ := turnStart["params"].(map[string]any)
		if params["model"] != nil {
			t.Fatalf("expected top-level turn/start model to remain nil, got %#v", params["model"])
		}
		collab, _ := params["collaborationMode"].(map[string]any)
		settings, _ := collab["settings"].(map[string]any)
		if collab["mode"] != "plan" || settings["model"] != "gpt-5.6" || settings["reasoning_effort"] != "medium" {
			t.Fatalf("expected collaborationMode settings populated from thread/resume response, got %#v", params["collaborationMode"])
		}

		// Explicit model override takes precedence over observed thread model.
		cmds, err := tr.TranslateCommand(agentproto.Command{
			Kind:      agentproto.CommandPromptSend,
			Origin:    agentproto.Origin{ChatID: "surface-1"},
			Target:    agentproto.Target{ThreadID: "thread-2", CWD: "/tmp/project"},
			Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "explicit"}}},
			Overrides: agentproto.PromptOverrides{Model: "gpt-5.7", PlanMode: "on"},
		})
		if err != nil || len(cmds) != 1 {
			t.Fatalf("translate explicit override: len=%d err=%v", len(cmds), err)
		}
		var explicitTurn map[string]any
		if err := json.Unmarshal(cmds[0], &explicitTurn); err != nil {
			t.Fatal(err)
		}
		explicitParams, _ := explicitTurn["params"].(map[string]any)
		explicitCollab, _ := explicitParams["collaborationMode"].(map[string]any)
		explicitSettings, _ := explicitCollab["settings"].(map[string]any)
		if explicitParams["model"] != "gpt-5.7" || explicitSettings["model"] != "gpt-5.7" {
			t.Fatalf("expected explicit override model to win, got params=%#v", explicitParams)
		}
	})
}

func TestObserveClientTurnStartReportsObservedAccessMode(t *testing.T) {
	tr := NewTranslator("inst-1")

	result, err := tr.ObserveClient([]byte(`{"method":"turn/start","params":{"threadId":"thread-1","cwd":"/tmp/project","approvalPolicy":"on-request","sandboxPolicy":{"type":"workspaceWrite"}}}`))
	if err != nil {
		t.Fatalf("observe client turn/start: %v", err)
	}

	var observed *agentproto.Event
	for i := range result.Events {
		if result.Events[i].Kind == agentproto.EventConfigObserved {
			observed = &result.Events[i]
			break
		}
	}
	if observed == nil {
		t.Fatalf("expected config observed event, got %#v", result.Events)
	}
	if observed.AccessMode != agentproto.AccessModeConfirm || observed.ConfigScope != "thread" {
		t.Fatalf("expected confirm access in config observed event, got %#v", observed)
	}
}

func TestStructuredLocalTurnStartDoesNotOverwriteReusableTurnTemplate(t *testing.T) {
	tr := NewTranslator("inst-1")
	if _, err := tr.ObserveClient([]byte(`{"method":"turn/start","params":{"threadId":"thread-1","cwd":"/tmp/project","collaborationMode":{"mode":"custom","settings":{"model":"gpt-5.3-codex","reasoning_effort":"medium"}}}}`)); err != nil {
		t.Fatalf("observe baseline turn start: %v", err)
	}
	if _, err := tr.ObserveClient([]byte(`{"method":"turn/start","params":{"threadId":"thread-1","cwd":"/tmp/project","outputSchema":{"type":"object","properties":{"title":{"type":"string"},"body":{"type":"string"}}},"collaborationMode":{"mode":"custom","settings":{"model":"gpt-5.3-codex","reasoning_effort":"low"}}}}`)); err != nil {
		t.Fatalf("observe structured helper turn start: %v", err)
	}

	commands, err := tr.TranslateCommand(agentproto.Command{
		Kind:   agentproto.CommandPromptSend,
		Origin: agentproto.Origin{ChatID: "surface-1"},
		Target: agentproto.Target{ThreadID: "thread-1", CWD: "/tmp/project"},
		Prompt: agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "hello"}}},
	})
	if err != nil {
		t.Fatalf("translate command: %v", err)
	}
	if len(commands) != 1 {
		t.Fatalf("expected one turn/start command, got %d", len(commands))
	}

	var turnStart map[string]any
	if err := json.Unmarshal(commands[0], &turnStart); err != nil {
		t.Fatalf("unmarshal turn/start: %v", err)
	}
	params, _ := turnStart["params"].(map[string]any)
	if _, exists := params["outputSchema"]; exists {
		t.Fatalf("structured helper output schema leaked into remote turn/start: %#v", params)
	}
	collaborationMode, _ := params["collaborationMode"].(map[string]any)
	settings, _ := collaborationMode["settings"].(map[string]any)
	if settings["reasoning_effort"] != "medium" {
		t.Fatalf("structured helper turn overwrote reusable reasoning config, got %#v", params["collaborationMode"])
	}
}

func TestInternalHelperThreadStartDoesNotPoisonRemoteThreadStart(t *testing.T) {
	tr := NewTranslator("inst-1")
	if _, err := tr.ObserveClient([]byte(`{"id":"helper-thread-1","method":"thread/start","params":{"cwd":"/tmp/project","approvalPolicy":"never","sandbox":"read-only","ephemeral":true,"persistExtendedHistory":false,"model":"gpt-5.5","config":{"model_reasoning_effort":"low"}}}`)); err != nil {
		t.Fatalf("observe helper thread start: %v", err)
	}

	commands, err := tr.TranslateCommand(agentproto.Command{
		Kind:   agentproto.CommandPromptSend,
		Origin: agentproto.Origin{ChatID: "surface-1"},
		Target: agentproto.Target{CWD: "/tmp/project"},
		Prompt: agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "hello"}}},
	})
	if err != nil {
		t.Fatalf("translate command: %v", err)
	}
	if len(commands) != 1 {
		t.Fatalf("expected one thread/start command, got %d", len(commands))
	}

	var threadStart map[string]any
	if err := json.Unmarshal(commands[0], &threadStart); err != nil {
		t.Fatalf("unmarshal thread/start: %v", err)
	}
	params, _ := threadStart["params"].(map[string]any)
	if params["approvalPolicy"] != "on-request" {
		t.Fatalf("expected thread/start default approval policy without access override, got %#v", params)
	}
	if params["sandbox"] != "read-only" {
		t.Fatalf("expected thread/start default sandbox without access override, got %#v", params)
	}
	if _, exists := params["ephemeral"]; exists {
		t.Fatalf("helper thread start leaked ephemeral flag into remote thread/start: %#v", params)
	}
	if params["model"] != nil {
		t.Fatalf("helper thread start leaked model into remote thread/start: %#v", params)
	}
}
