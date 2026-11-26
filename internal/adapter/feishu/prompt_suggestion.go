package feishu

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu/cardkit"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	frontstagecontract "github.com/kxn/codex-remote-feishu/internal/core/frontstagecontract"
)

const (
	promptSuggestionPreviewHeading    = "**下一步建议**"
	promptSuggestionSendDirectLabel   = "直接发送"
	promptSuggestionEditButtonLabel   = "编辑后发送"
	promptSuggestionFormButtonLabel   = "发送"
	promptSuggestionCancelButtonLabel = "取消"
	promptSuggestionEditInputLabel    = "编辑下一步建议"
	promptSuggestionInputPlaceholder  = "输入要发送的提示词"
	promptSuggestionSendButtonName    = "send_prompt_suggestion"
	promptSuggestionEditButtonName    = "edit_prompt_suggestion"
	promptSuggestionSubmitButtonName  = "submit_prompt_suggestion"
	promptSuggestionCancelButtonName  = "cancel_prompt_suggestion_edit"
)

func sanitizePromptSuggestionFormName(sourceTurnID string) string {
	sourceTurnID = strings.TrimSpace(sourceTurnID)
	if sourceTurnID == "" {
		return "prompt_suggestion_form"
	}
	var b strings.Builder
	b.WriteString("prompt_suggestion_form_")
	for _, r := range sourceTurnID {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}

func promptSuggestionMultilineRows(suggestion string) int {
	runes := utf8.RuneCountInString(strings.TrimSpace(suggestion))
	switch {
	case runes <= 36:
		return 3
	case runes <= 90:
		return 4
	default:
		return 5
	}
}

func promptSuggestionCallbackPayload(instanceID, threadID, sourceTurnID, optionID, fieldName, daemonLifecycleID string) map[string]any {
	payload := map[string]any{
		frontstagecontract.CardActionPayloadKeyKind:       frontstagecontract.CardActionKindPromptSuggestionSubmit,
		frontstagecontract.CardActionPayloadKeyInstanceID: strings.TrimSpace(instanceID),
		frontstagecontract.CardActionPayloadKeyThreadID:   strings.TrimSpace(threadID),
		frontstagecontract.CardActionPayloadKeyTurnID:     strings.TrimSpace(sourceTurnID),
		frontstagecontract.CardActionPayloadKeyOptionID:   strings.TrimSpace(optionID),
	}
	if strings.TrimSpace(fieldName) != "" {
		payload[frontstagecontract.CardActionPayloadKeyFieldName] = strings.TrimSpace(fieldName)
	}
	return frontstagecontract.ActionPayloadWithLifecycle(payload, strings.TrimSpace(daemonLifecycleID))
}

func BuildPromptSuggestionElements(view control.PromptSuggestionView, daemonLifecycleID string) []map[string]any {
	if view.Editing {
		return BuildPromptSuggestionFormElements(view.InstanceID, view.ThreadID, view.SourceTurnID, view.Text, daemonLifecycleID)
	}
	return BuildPromptSuggestionPreviewElements(view.InstanceID, view.ThreadID, view.SourceTurnID, view.Text, daemonLifecycleID)
}

func BuildPromptSuggestionPreviewElements(instanceID, threadID, sourceTurnID, suggestionText, daemonLifecycleID string) []map[string]any {
	suggestion := agentproto.NormalizePromptSuggestionText(suggestionText)
	if suggestion == "" || strings.TrimSpace(threadID) == "" || strings.TrimSpace(sourceTurnID) == "" {
		return nil
	}
	textBlock := cardkit.PlainTextBlockElement(suggestion)
	if len(textBlock) == 0 {
		return nil
	}
	directSendBtn := map[string]any{
		"tag":      "button",
		"name":     promptSuggestionSendButtonName,
		"type":     "primary",
		"text":     cardkit.PlainText(promptSuggestionSendDirectLabel),
		"disabled": false,
		"behaviors": []map[string]any{{
			"type":  "callback",
			"value": cardkit.CloneMap(promptSuggestionCallbackPayload(instanceID, threadID, sourceTurnID, frontstagecontract.PromptSuggestionOptionSend, "", daemonLifecycleID)),
		}},
	}
	editBtn := map[string]any{
		"tag":      "button",
		"name":     promptSuggestionEditButtonName,
		"type":     "default",
		"text":     cardkit.PlainText(promptSuggestionEditButtonLabel),
		"disabled": false,
		"behaviors": []map[string]any{{
			"type":  "callback",
			"value": cardkit.CloneMap(promptSuggestionCallbackPayload(instanceID, threadID, sourceTurnID, frontstagecontract.PromptSuggestionOptionEdit, "", daemonLifecycleID)),
		}},
	}
	buttons := cardkit.ButtonGroupElement([]map[string]any{directSendBtn, editBtn})
	if len(buttons) == 0 {
		return nil
	}
	return []map[string]any{
		{"tag": "hr"},
		{"tag": "markdown", "content": promptSuggestionPreviewHeading},
		textBlock,
		buttons,
	}
}

func BuildPromptSuggestionFormElements(instanceID, threadID, sourceTurnID, suggestionText, daemonLifecycleID string) []map[string]any {
	suggestion := agentproto.NormalizePromptSuggestionText(suggestionText)
	if suggestion == "" || strings.TrimSpace(threadID) == "" || strings.TrimSpace(sourceTurnID) == "" {
		return nil
	}

	input := map[string]any{
		"tag":            "input",
		"name":           frontstagecontract.CardPromptSuggestionInputFieldName,
		"input_type":     "multiline_text",
		"rows":           promptSuggestionMultilineRows(suggestion),
		"auto_resize":    true,
		"max_rows":       6,
		"width":          "fill",
		"label":          cardkit.PlainText(promptSuggestionEditInputLabel),
		"label_position": "top",
		"default_value":  suggestion,
		"placeholder":    cardkit.PlainText(promptSuggestionInputPlaceholder),
	}
	submitBtn := map[string]any{
		"tag":              "button",
		"name":             promptSuggestionSubmitButtonName,
		"type":             "primary",
		"text":             cardkit.PlainText(promptSuggestionFormButtonLabel),
		"disabled":         false,
		"form_action_type": "submit",
		"behaviors": []map[string]any{{
			"type":  "callback",
			"value": cardkit.CloneMap(promptSuggestionCallbackPayload(instanceID, threadID, sourceTurnID, frontstagecontract.PromptSuggestionOptionSubmitEdit, frontstagecontract.CardPromptSuggestionInputFieldName, daemonLifecycleID)),
		}},
	}
	cancelBtn := map[string]any{
		"tag":              "button",
		"name":             promptSuggestionCancelButtonName,
		"type":             "default",
		"text":             cardkit.PlainText(promptSuggestionCancelButtonLabel),
		"disabled":         false,
		"form_action_type": "submit",
		"behaviors": []map[string]any{{
			"type":  "callback",
			"value": cardkit.CloneMap(promptSuggestionCallbackPayload(instanceID, threadID, sourceTurnID, frontstagecontract.PromptSuggestionOptionCancel, "", daemonLifecycleID)),
		}},
	}
	buttonRow := cardkit.ButtonGroupElement([]map[string]any{submitBtn, cancelBtn})
	if len(buttonRow) == 0 {
		return nil
	}
	form := map[string]any{
		"tag":      "form",
		"name":     sanitizePromptSuggestionFormName(sourceTurnID),
		"elements": []map[string]any{input, buttonRow},
	}
	return []map[string]any{
		{"tag": "hr"},
		form,
	}
}

func BuildPromptSuggestionSubmittedFooterElements(submittedText string) []map[string]any {
	preview := singleLinePromptSuggestionPreview(submittedText, 120)
	if preview == "" {
		return nil
	}
	preview = strings.ReplaceAll(preview, "`", "'")
	return []map[string]any{
		{"tag": "hr"},
		{
			"tag":     "markdown",
			"content": fmt.Sprintf("已发送：`%s`", preview),
		},
	}
}

func singleLinePromptSuggestionPreview(text string, maxRunes int) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	var out strings.Builder
	prevSpace := false
	runeCount := 0
	truncated := false
	for _, r := range text {
		if unicode.IsSpace(r) {
			if prevSpace || out.Len() == 0 {
				continue
			}
			prevSpace = true
			r = ' '
		} else {
			prevSpace = false
		}
		if maxRunes > 0 && runeCount >= maxRunes {
			truncated = true
			break
		}
		out.WriteRune(r)
		runeCount++
	}
	res := strings.TrimSpace(out.String())
	if truncated && res != "" {
		res += "..."
	}
	return res
}

func CloneOperationForCardMutation(op Operation) Operation {
	cloned := op
	cloned.card = nil
	if len(op.CardElements) != 0 {
		elems := make([]map[string]any, 0, len(op.CardElements))
		for _, element := range op.CardElements {
			if len(element) == 0 {
				continue
			}
			elems = append(elems, cardkit.CloneMap(element))
		}
		cloned.CardElements = elems
	}
	return cloned
}
