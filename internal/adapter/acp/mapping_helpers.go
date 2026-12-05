package acp

import (
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

func upsertConfigOption(options []map[string]any, option map[string]any) []map[string]any {
	id := strings.TrimSpace(xutil.LookupStringFromAny(option["id"]))
	if id == "" {
		return options
	}
	cloned := xutil.CloneMap(option)
	for i := range options {
		if strings.TrimSpace(xutil.LookupStringFromAny(options[i]["id"])) == id {
			options[i] = cloned
			return options
		}
	}
	return append(options, cloned)
}

func permissionOptionStyle(option permissionOption) string {
	if strings.Contains(option.Kind, "reject") || strings.EqualFold(option.ID, "reject") {
		return "danger"
	}
	return "primary"
}

func resolvePermissionOptionID(response map[string]any) string {
	return resolvePermissionOptionIDWithOptions(response, nil)
}

func resolvePermissionOptionIDWithOptions(response map[string]any, options []permissionOption) string {
	if id := strings.TrimSpace(xutil.LookupStringFromAny(response["optionId"])); id != "" {
		return id
	}
	if decision := strings.TrimSpace(xutil.LookupStringFromAny(response["decision"])); decision != "" {
		switch strings.ToLower(decision) {
		case "accept", "approved", "allow", "once":
			return deepseekPermissionFallbackOptionID(options, true)
		case "acceptforsession", "allow_always", "always":
			for _, opt := range options {
				kind := strings.ToLower(strings.TrimSpace(opt.Kind))
				id := strings.ToLower(strings.TrimSpace(opt.ID))
				if strings.Contains(kind, "reject") || strings.Contains(kind, "deny") {
					continue
				}
				if strings.Contains(kind, "allow") && (strings.Contains(kind, "always") || strings.Contains(kind, "session")) {
					return opt.ID
				}
				if kind == "" && (strings.Contains(id, "always") || strings.Contains(id, "session")) {
					return opt.ID
				}
			}
			return deepseekPermissionFallbackOptionID(options, true)
		case "decline", "reject", "denied":
			return deepseekPermissionFallbackOptionID(options, false)
		default:
			return decision
		}
	}
	if approved, ok := response["approved"].(bool); ok {
		return deepseekPermissionFallbackOptionID(options, approved)
	}
	return ""
}

func isPermissionCancelResponse(response map[string]any) bool {
	if strings.TrimSpace(xutil.LookupStringFromAny(response["optionId"])) != "" {
		return false
	}
	decision := strings.ToLower(strings.TrimSpace(xutil.LookupStringFromAny(response["decision"])))
	return decision == "cancel" || decision == "cancelled"
}

func permissionApprovalGrant(optionID string, options []permissionOption) string {
	normalizedID := strings.ToLower(strings.TrimSpace(optionID))
	for _, option := range options {
		if strings.TrimSpace(option.ID) != strings.TrimSpace(optionID) {
			continue
		}
		kind := strings.ToLower(strings.TrimSpace(option.Kind))
		switch {
		case strings.Contains(kind, "reject") || strings.Contains(kind, "deny"):
			return ""
		case strings.Contains(kind, "allow") && (strings.Contains(kind, "always") || strings.Contains(kind, "session")):
			return "always"
		case strings.Contains(kind, "allow"):
			return "once"
		}
		// Older peers may omit kind; keep their conventional ids compatible.
		if kind == "" {
			switch {
			case strings.Contains(normalizedID, "always") || strings.Contains(normalizedID, "session"):
				return "always"
			case normalizedID == "once" || strings.Contains(normalizedID, "allow") || strings.Contains(normalizedID, "approve") || strings.Contains(normalizedID, "accept"):
				return "once"
			}
		}
		return ""
	}
	if len(options) == 0 {
		switch normalizedID {
		case "once":
			return "once"
		case "always":
			return "always"
		}
	}
	return ""
}

func toolItemKind(update map[string]any) string {
	effKind, mcpServer, mcpTool := effectiveToolKind(update, nil)
	switch effKind {
	case "bash", "execute", "shell", "terminal":
		return "command_execution"
	case "edit", "write", "apply_patch", "patch":
		return "file_change"
	case "fetch", "web_fetch", "websearch", "web_search":
		return "web_search"
	case "task":
		return "delegated_task"
	case "todowrite", "todo_write", "todo":
		return ""
	case "mcp", "mcp_tool", "mcp_tool_call":
		return "mcp_tool_call"
	default:
		if mcpServer != "" && mcpTool != "" {
			return "mcp_tool_call"
		}
		if rawInput, _ := update["rawInput"].(map[string]any); rawInput != nil {
			if xutil.LookupStringFromAny(rawInput["server"]) != "" && xutil.LookupStringFromAny(rawInput["tool"]) != "" {
				return "mcp_tool_call"
			}
		}
		return "dynamic_tool_call"
	}
}

func opencodeToolMetadata(update map[string]any, previous map[string]any) map[string]any {
	metadata := xutil.CloneMap(previous)
	toolID := strings.TrimSpace(xutil.LookupStringFromAny(update["toolCallId"]))
	if toolID != "" {
		metadata["toolCallId"] = toolID
	}
	kind := strings.TrimSpace(xutil.LookupStringFromAny(update["kind"]))
	if kind != "" {
		metadata["kind"] = kind
	}
	effectiveKind := xutil.FirstNonEmpty(kind, xutil.MetadataString(metadata, "kind"))
	if normalizeToolKind(effectiveKind) == "other" || effectiveKind == "" {
		if title := strings.TrimSpace(xutil.LookupStringFromAny(update["title"])); title != "" {
			metadata["title"] = title
		}
	}
	effectiveTitle := xutil.FirstNonEmpty(xutil.LookupStringFromAny(update["title"]), xutil.MetadataString(metadata, "title"))
	rawInput := opencodeRawInput(update, metadata)
	if rawInput != nil {
		metadata["rawInput"] = xutil.CloneMap(rawInput)
		metadata["arguments"] = xutil.CloneMap(rawInput)
	}
	probeUpdate := map[string]any{"kind": effectiveKind, "title": effectiveTitle, "rawInput": rawInput}
	itemKind := toolItemKind(probeUpdate)
	if itemKind == "" && effectiveKind == "" && effectiveTitle == "" {
		itemKind = toolItemKind(update)
	}
	effKind, mcpServer, mcpTool := effectiveToolKind(probeUpdate, metadata)
	opencodeToolName := opencodeToolIdentity(update, metadata, effectiveKind, itemKind)
	if opencodeToolName != "" {
		metadata["opencodeToolName"] = opencodeToolName
	} else if normalizeToolKind(effectiveKind) == "other" && isExplorationToolKind(effKind) {
		metadata["opencodeToolName"] = effKind
		opencodeToolName = effKind
	}
	toolName := opencodeToolDisplayName(update, effectiveKind, opencodeToolName, rawInput)
	if toolName != "" {
		metadata["tool"] = toolName
	}
	switch itemKind {
	case "command_execution":
		if command := firstMapString(rawInput, "cmd", "command", "CommandLine", "command_line"); command != "" {
			metadata["command"] = command
		}
		if cwd := firstMapString(rawInput, "cwd", "workdir"); cwd != "" {
			metadata["cwd"] = cwd
		}
	case "file_change":
		metadata["semanticKind"] = "file_change_request"
		metadata["suppressFinalText"] = true
		if path := firstMapString(rawInput, "path", "filePath", "file_path", "Path", "AbsolutePath", "TargetFile"); path != "" {
			metadata["filePath"] = path
		}
	case "delegated_task":
		if description := firstMapString(rawInput, "description", "summary"); description != "" {
			metadata["description"] = description
		}
		if subagentType := firstMapString(rawInput, "subagentType", "subagent_type"); subagentType != "" {
			metadata["subagentType"] = subagentType
		}
	case "mcp_tool_call":
		if server := xutil.FirstNonEmpty(firstMapString(rawInput, "server", "serverName", "mcpServer"), mcpServer); server != "" {
			metadata["server"] = server
		}
		if tool := xutil.FirstNonEmpty(firstMapString(rawInput, "tool", "toolName", "name"), mcpTool); tool != "" {
			metadata["tool"] = tool
		}
	case "dynamic_tool_call":
		metadata["suppressFinalText"] = true
		if isExplorationToolKind(xutil.FirstNonEmpty(opencodeToolName, effKind, effectiveKind)) {
			metadata["semanticKind"] = "exploration"
		} else {
			metadata["semanticKind"] = "generic_tool"
		}
	}
	return metadata
}

func opencodeToolCompletionMetadata(metadata map[string]any, update map[string]any) map[string]any {
	out := opencodeToolMetadata(update, metadata)
	effectiveKind := xutil.FirstNonEmpty(xutil.LookupStringFromAny(update["kind"]), xutil.MetadataString(out, "kind"))
	effectiveTitle := xutil.FirstNonEmpty(xutil.LookupStringFromAny(update["title"]), xutil.MetadataString(out, "title"))
	rawInput := opencodeRawInput(update, out)
	itemKind := toolItemKind(map[string]any{"kind": effectiveKind, "title": effectiveTitle, "rawInput": rawInput})
	if itemKind == "" && effectiveKind == "" && effectiveTitle == "" {
		itemKind = toolItemKind(update)
	}
	if rawOutput := xutil.CloneJSONValue(update["rawOutput"]); rawOutput != nil {
		out["rawOutput"] = rawOutput
		if output, _ := rawOutput.(map[string]any); output != nil {
			if errorMessage := firstMapString(output, "error", "errorMessage", "message"); errorMessage != "" {
				out["errorMessage"] = errorMessage
			}
			if _, ok := output["exitCode"]; ok {
				out["exitCode"] = xutil.LookupIntFromAny(output["exitCode"])
			}
			if itemKind == "mcp_tool_call" {
				mergeOpenCodeMCPResultMetadata(out, output)
			}
		}
	}
	if contentText := strings.TrimSpace(historyContentText(update["content"])); contentText != "" {
		if xutil.MetadataString(out, "output") == "" {
			out["output"] = contentText
		}
		if strings.EqualFold(strings.TrimSpace(xutil.LookupStringFromAny(update["status"])), "failed") &&
			xutil.MetadataString(out, "error") == "" && xutil.MetadataString(out, "errorMessage") == "" {
			out["error"] = contentText
		}
	}
	if errorMessage := firstMapString(update, "error", "errorMessage", "message"); errorMessage != "" {
		out["errorMessage"] = errorMessage
	}
	return out
}

func opencodeToolStartStatus(update map[string]any, fallback string) string {
	status := strings.TrimSpace(xutil.LookupStringFromAny(update["status"]))
	switch status {
	case "":
		return fallback
	case "completed", "failed":
		return "in_progress"
	default:
		return status
	}
}

func opencodeToolDisplayable(itemKind string, metadata map[string]any) bool {
	if metadata == nil {
		return false
	}
	switch itemKind {
	case "command_execution":
		return strings.TrimSpace(xutil.MetadataString(metadata, "command")) != ""
	case "file_change":
		return strings.TrimSpace(xutil.MetadataString(metadata, "filePath")) != ""
	case "mcp_tool_call":
		return strings.TrimSpace(xutil.MetadataString(metadata, "server")) != "" && strings.TrimSpace(xutil.MetadataString(metadata, "tool")) != ""
	case "dynamic_tool_call":
		if exploration := opencodeToolExploration(metadata); exploration != nil {
			return opencodeExplorationDisplayable(exploration)
		}
		return strings.TrimSpace(xutil.MetadataString(metadata, "tool")) != ""
	default:
		return strings.TrimSpace(xutil.MetadataString(metadata, "tool")) != ""
	}
}

func opencodeExplorationDisplayable(exploration *agentproto.ExplorationActions) bool {
	if exploration == nil || len(exploration.Actions) == 0 {
		return false
	}
	for _, action := range exploration.Actions {
		switch action.Kind {
		case agentproto.ExplorationActionRead:
			if len(action.Items) == 0 {
				return false
			}
		case agentproto.ExplorationActionList, agentproto.ExplorationActionSearch:
			if strings.TrimSpace(action.Summary) == "" {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func acpToolFallbackMetadata(label string, metadata map[string]any) map[string]any {
	label = xutil.FirstNonEmpty(label, "OpenCode")
	out := xutil.CloneMap(metadata)
	if out == nil {
		out = map[string]any{}
	}
	tool := xutil.FirstNonEmpty(xutil.MetadataString(out, "opencodeToolName"), xutil.MetadataString(out, "tool"), label)
	out["tool"] = tool
	out["semanticKind"] = "generic_tool"
	out["suppressFinalText"] = false
	out["text"] = label + " tool call"
	if rawInput, _ := out["rawInput"].(map[string]any); len(rawInput) == 0 {
		delete(out, "rawInput")
	}
	if arguments, _ := out["arguments"].(map[string]any); len(arguments) == 0 {
		delete(out, "arguments")
	}
	return out
}

func acpToolEventName(label string, metadata map[string]any) string {
	label = xutil.FirstNonEmpty(label, "OpenCode")
	return xutil.FirstNonEmpty(
		xutil.MetadataString(metadata, "opencodeToolName"),
		xutil.MetadataString(metadata, "tool"),
		label+" tool",
	)
}

func opencodeToolExploration(metadata map[string]any) *agentproto.ExplorationActions {
	if metadata == nil {
		return nil
	}
	kind := xutil.MetadataString(metadata, "kind")
	title := xutil.MetadataString(metadata, "title")
	rawInput := opencodeRawInput(nil, metadata)
	if toolItemKind(map[string]any{"kind": kind, "title": title, "rawInput": rawInput}) != "dynamic_tool_call" {
		return nil
	}
	effKind, _, _ := effectiveToolKind(nil, metadata)
	explorationKind := xutil.FirstNonEmpty(xutil.MetadataString(metadata, "opencodeToolName"), effKind, kind)
	if !isExplorationToolKind(explorationKind) {
		return nil
	}
	action, ok := opencodeExplorationAction(explorationKind, rawInput)
	if !ok {
		return nil
	}
	return &agentproto.ExplorationActions{Actions: []agentproto.ExplorationAction{action}}
}

func opencodeExplorationAction(kind string, rawInput map[string]any) (agentproto.ExplorationAction, bool) {
	switch normalizeToolKind(kind) {
	case "read":
		action := agentproto.ExplorationAction{Kind: agentproto.ExplorationActionRead}
		if path := firstMapString(rawInput, "filePath", "file_path", "path", "Path", "AbsolutePath", "TargetFile"); path != "" {
			action.Items = []string{path}
		}
		return action, true
	case "glob":
		action := agentproto.ExplorationAction{Kind: agentproto.ExplorationActionList}
		action.Summary = firstMapString(rawInput, "pattern", "glob", "query", "Pattern", "Query", "path", "Path")
		if path := firstMapString(rawInput, "path", "Path", "cwd", "directory", "dir", "SearchDirectory"); path != "" && path != action.Summary {
			action.Secondary = path
		}
		return action, true
	case "list", "ls":
		action := agentproto.ExplorationAction{Kind: agentproto.ExplorationActionList}
		action.Summary = firstMapString(rawInput, "path", "Path", "directory", "dir", "SearchPath", "cwd", "pattern", "Pattern")
		return action, true
	case "grep", "search":
		action := agentproto.ExplorationAction{Kind: agentproto.ExplorationActionSearch}
		action.Summary = firstMapString(rawInput, "pattern", "query", "Query", "Pattern", "regex", "needle")
		action.Secondary = firstMapString(rawInput, "path", "Path", "directory", "dir", "SearchPath", "cwd", "include", "glob")
		return action, true
	default:
		return agentproto.ExplorationAction{}, false
	}
}

func mergeOpenCodeMCPResultMetadata(metadata map[string]any, output map[string]any) {
	if metadata == nil || output == nil {
		return
	}
	if _, ok := output["durationMs"]; ok {
		metadata["durationMs"] = xutil.LookupIntFromAny(output["durationMs"])
	} else if _, ok := output["duration_ms"]; ok {
		metadata["durationMs"] = xutil.LookupIntFromAny(output["duration_ms"])
	}
	if result := xutil.CloneJSONValue(output["result"]); result != nil {
		metadata["result"] = result
	}
	result, _ := output["result"].(map[string]any)
	if result == nil {
		if output["content"] != nil || output["structuredContent"] != nil || output["_meta"] != nil {
			result = output
		}
	}
	if result == nil {
		return
	}
	if content := xutil.CloneJSONValue(result["content"]); content != nil {
		metadata["resultContent"] = content
	}
	if structuredContent := xutil.CloneJSONValue(result["structuredContent"]); structuredContent != nil {
		metadata["resultStructuredContent"] = structuredContent
	}
	if meta, _ := result["_meta"].(map[string]any); len(meta) != 0 {
		metadata["resultMeta"] = xutil.CloneMap(meta)
	}
}

func opencodeRawInput(update map[string]any, metadata map[string]any) map[string]any {
	if rawInput, _ := update["rawInput"].(map[string]any); rawInput != nil {
		return xutil.CloneMap(rawInput)
	}
	if rawInput, _ := metadata["rawInput"].(map[string]any); rawInput != nil {
		return xutil.CloneMap(rawInput)
	}
	if rawInput, _ := metadata["arguments"].(map[string]any); rawInput != nil {
		return xutil.CloneMap(rawInput)
	}
	return nil
}

func opencodeToolIdentity(update, metadata map[string]any, effectiveKind, itemKind string) string {
	if itemKind == "mcp_tool_call" {
		return ""
	}
	if existing := normalizeToolKind(xutil.MetadataString(metadata, "opencodeToolName")); existing != "" {
		return existing
	}
	kind := normalizeToolKind(effectiveKind)
	if kind != "search" {
		return ""
	}
	status := strings.ToLower(strings.TrimSpace(xutil.LookupStringFromAny(update["status"])))
	if status != "pending" && status != "in_progress" {
		return ""
	}
	title := normalizeToolKind(xutil.LookupStringFromAny(update["title"]))
	switch title {
	case "grep", "glob":
		return title
	}
	return ""
}

func opencodeToolDisplayName(update map[string]any, kind, opencodeToolName string, rawInput map[string]any) string {
	kind = strings.TrimSpace(kind)
	if tool := firstMapString(rawInput, "tool", "toolName", "name"); tool != "" && strings.HasPrefix(normalizeToolKind(kind), "mcp") {
		return tool
	}
	if opencodeToolName != "" {
		return opencodeToolName
	}
	if normalizeToolKind(kind) == "other" || kind == "" {
		if named := xutil.FirstNonEmpty(
			xutil.LookupStringFromAny(update["title"]),
			xutil.LookupStringFromAny(update["name"]),
		); named != "" {
			return named
		}
	}
	if kind != "" {
		return kind
	}
	return firstMapString(rawInput, "tool", "toolName", "name")
}

func normalizeToolKind(value string) string {
	normalized := strings.ToLower(strings.TrimSpace(value))
	normalized = strings.ReplaceAll(normalized, "-", "_")
	return normalized
}

func isExplorationToolKind(kind string) bool {
	switch normalizeToolKind(kind) {
	case "read", "grep", "glob", "list", "ls", "search":
		return true
	default:
		return false
	}
}

func firstMapString(values map[string]any, keys ...string) string {
	if values == nil {
		return ""
	}
	for _, key := range keys {
		if text := strings.TrimSpace(xutil.LookupStringFromAny(values[key])); text != "" {
			return text
		}
	}
	return ""
}

func (t *Translator) trackedPermissionToolCall(sessionID, toolID string) map[string]any {
	if toolID == "" {
		return nil
	}
	if item := t.messageItems[sessionID+"\x00tool\x00"+toolID]; item != nil {
		return xutil.CloneMap(item.Metadata)
	}
	return nil
}

func mergePermissionToolCall(fallback, tracked map[string]any) map[string]any {
	merged := xutil.CloneMap(tracked)
	if merged == nil {
		merged = map[string]any{}
	}
	for key, value := range fallback {
		if _, exists := merged[key]; !exists {
			merged[key] = value
		}
		if key == "rawInput" {
			rawMerged, _ := merged["rawInput"].(map[string]any)
			rawFallback, _ := value.(map[string]any)
			if rawMerged == nil && rawFallback != nil {
				rawMerged = map[string]any{}
				merged["rawInput"] = rawMerged
			}
			for fallbackKey, fallbackValue := range rawFallback {
				if _, exists := rawMerged[fallbackKey]; !exists {
					rawMerged[fallbackKey] = fallbackValue
				}
			}
		}
	}
	if _, exists := merged["toolCallId"]; !exists {
		merged["toolCallId"] = xutil.LookupStringFromAny(fallback["toolCallId"])
	}
	return merged
}

func permissionRawInputMap(toolCall map[string]any) map[string]any {
	if rawInput, _ := toolCall["rawInput"].(map[string]any); rawInput != nil {
		return rawInput
	}
	if arguments, _ := toolCall["arguments"].(map[string]any); arguments != nil {
		return arguments
	}
	return nil
}

func permissionLocationPath(toolCall map[string]any) string {
	locations, _ := toolCall["locations"].([]any)
	for _, location := range locations {
		record, _ := location.(map[string]any)
		if path := firstMapString(record, "path", "filePath"); path != "" {
			return path
		}
	}
	return ""
}

func opencodePermissionRequestKind(kind string) string {
	switch normalizeToolKind(kind) {
	case "bash", "execute", "shell", "terminal":
		return "approval_command"
	case "edit", "write", "apply_patch", "patch":
		return "approval_file_change"
	case "fetch", "web_fetch", "websearch", "web_search":
		return "approval_network"
	default:
		return "approval_can_use_tool"
	}
}

func acpPermissionRequestBody(backendLabel string, toolCall map[string]any) string {
	if strings.TrimSpace(backendLabel) == "" {
		backendLabel = "OpenCode"
	}
	kind, _, _ := effectiveToolKind(toolCall, nil)
	rawInput := permissionRawInputMap(toolCall)
	title := strings.TrimSpace(xutil.LookupStringFromAny(toolCall["title"]))
	var body string
	switch kind {
	case "bash", "execute", "shell", "terminal":
		command := firstMapString(rawInput, "cmd", "command", "CommandLine", "command_line")
		if command == "" {
			command = title
		}
		lines := []string{backendLabel + " 请求执行命令："}
		if command != "" {
			lines = append(lines, command)
		}
		if cwd := firstMapString(rawInput, "cwd"); cwd != "" {
			lines = append(lines, "工作目录："+cwd)
		}
		body = strings.Join(lines, "\n")
	case "read":
		path := firstMapString(rawInput, "filePath", "file_path", "path", "Path", "AbsolutePath", "TargetFile")
		if path == "" {
			path = permissionLocationPath(toolCall)
		}
		if path != "" {
			body = backendLabel + " 请求读取文件：\n" + path
		} else {
			body = backendLabel + " 请求读取文件。"
		}
	case "grep", "glob", "list", "ls", "search":
		pattern := firstMapString(rawInput, "pattern", "glob", "query", "Pattern", "Query")
		if pattern == "" {
			pattern = title
		}
		if pattern != "" {
			body = backendLabel + " 请求搜索：\n" + pattern
		} else {
			body = backendLabel + " 请求搜索。"
		}
	case "edit", "write", "apply_patch", "patch":
		path := firstMapString(rawInput, "filePath", "file_path", "path", "Path", "AbsolutePath", "TargetFile")
		if path == "" {
			path = permissionLocationPath(toolCall)
		}
		lines := []string{backendLabel + " 请求修改文件："}
		if path != "" {
			lines = append(lines, path)
		} else {
			lines = []string{backendLabel + " 请求修改文件。"}
		}
		if diff := strings.TrimSpace(firstMapString(rawInput, "diff")); diff != "" {
			if len(diff) > 2000 {
				diff = xutil.TruncateUTF8Bytes(diff, 2000) + "\n…（diff 已截断）"
			}
			lines = append(lines, "", "改动内容：", diff)
		}
		body = strings.Join(lines, "\n")
	case "fetch", "web_fetch", "websearch", "web_search":
		url := firstMapString(rawInput, "url", "uri")
		if url != "" {
			body = backendLabel + " 请求访问网络：\n" + url
		} else {
			body = backendLabel + " 请求访问网络。"
		}
	default:
		toolName := xutil.FirstNonEmpty(
			xutil.LookupStringFromAny(toolCall["tool"]),
			xutil.LookupStringFromAny(toolCall["opencodeToolName"]),
			title,
			xutil.LookupStringFromAny(toolCall["name"]),
			kind,
		)
		if toolName == "" {
			toolName = backendLabel + " tool"
		}
		if len(rawInput) != 0 {
			body = backendLabel + " 请求调用工具：" + toolName + "\n" + xutil.CompactJSON(rawInput)
		} else {
			body = backendLabel + " 请求调用工具：" + toolName
		}
	}
	if justification := firstMapString(rawInput, "justification"); justification != "" {
		body += "\n原因：" + justification
	}
	return body
}

func opencodePermissionRequestMetadata(toolCall map[string]any, prompt *agentproto.RequestPrompt) map[string]any {
	kind, _, _ := effectiveToolKind(toolCall, nil)
	rawInput := permissionRawInputMap(toolCall)
	metadata := map[string]any{
		"requestType":   "approval",
		"requestKind":   opencodePermissionRequestKind(kind),
		"requestMethod": "session/request_permission",
		"body":          strings.TrimSpace(prompt.Body),
	}
	if toolName := xutil.FirstNonEmpty(
		xutil.LookupStringFromAny(toolCall["tool"]),
		xutil.LookupStringFromAny(toolCall["opencodeToolName"]),
		xutil.LookupStringFromAny(toolCall["title"]),
		xutil.LookupStringFromAny(toolCall["name"]),
		kind,
	); toolName != "" {
		metadata["toolName"] = toolName
	}
	if command := firstMapString(rawInput, "cmd", "command", "CommandLine", "command_line"); command != "" {
		metadata["command"] = command
	}
	if cwd := firstMapString(rawInput, "cwd"); cwd != "" {
		metadata["cwd"] = cwd
	}
	path := firstMapString(rawInput, "filePath", "file_path", "path", "Path", "AbsolutePath", "TargetFile")
	if path == "" {
		path = permissionLocationPath(toolCall)
	}
	if path != "" {
		metadata["filePath"] = path
		metadata["blockedPath"] = path
	}
	if pattern := firstMapString(rawInput, "pattern", "glob", "query", "Pattern", "Query"); pattern != "" {
		metadata["pattern"] = pattern
	}
	return metadata
}

func (t *Translator) todoPlanEvent(turn *turnState, sessionID string, item *itemState, update map[string]any) (agentproto.Event, bool) {
	status := strings.TrimSpace(xutil.LookupStringFromAny(update["status"]))
	if status != "completed" && status != "failed" {
		return agentproto.Event{}, false
	}
	if item != nil && item.Completed {
		return agentproto.Event{}, false
	}
	if item != nil {
		item.Completed = true
	}
	metadata := map[string]any{}
	if item != nil {
		metadata = item.Metadata
	}
	metadata = opencodeToolMetadata(update, metadata)
	snapshot := agentproto.BuildTodoPlanSnapshot(opencodeRawInput(update, metadata))
	if snapshot == nil {
		return agentproto.Event{}, false
	}
	event := agentproto.Event{
		Kind:         agentproto.EventTurnPlanUpdated,
		ThreadID:     sessionID,
		TurnID:       turn.TurnID,
		PlanSnapshot: snapshot,
	}
	return t.annotateTurnEvent(turn, event), true
}

func normalizeACPRPCError(dialect Dialect, errorPayload any, defaults agentproto.ErrorInfo) agentproto.ErrorInfo {
	prefix := "opencode"
	label := "OpenCode"
	switch normalizeDialect(dialect) {
	case DialectAntigravity:
		prefix = "antigravity"
		label = "Antigravity"
	case DialectDeepSeek:
		prefix = "deepseek"
		label = "DeepSeek Harness"
	}
	payload, _ := errorPayload.(map[string]any)
	message := strings.TrimSpace(xutil.LookupStringFromAny(payload["message"]))
	if message == "" {
		message = label + " ACP request failed."
	}
	rpcCode := xutil.LookupIntFromAny(payload["code"])
	lower := strings.ToLower(message)
	code := prefix + "_acp_request_failed"
	switch {
	case rpcCode == -32000 && (strings.Contains(lower, "auth") || strings.Contains(lower, "login") || strings.Contains(lower, "sign")):
		code = prefix + "_auth_required"
		if normalizeDialect(dialect) == DialectAntigravity {
			message = "Antigravity CLI 尚未登录（Authentication required）。请先在宿主机执行 `agy acp --login` 或交互运行 `agy` 完成登录后重试。"
		} else if normalizeDialect(dialect) == DialectDeepSeek {
			message = "DeepSeek Harness 尚未完成凭据鉴权（Authentication required）。请检查 Profile API Key 或在宿主机执行 `dsh` 完成登录后重试。"
		}
	case normalizeDialect(dialect) == DialectDeepSeek &&
		(strings.Contains(lower, "already owned") || strings.Contains(lower, "writer-held") || strings.Contains(lower, "session.lock")):
		code = "deepseek_session_busy"
		message = "该 DeepSeek 会话正被本机另一个 dsh 进程（例如 dsh --profile web）占用写锁，无法同时从此模式写入。请先在另一端停止/关闭该会话，或新建会话后重试。"
	case normalizeDialect(dialect) == DialectDeepSeek &&
		strings.Contains(lower, "image") && (strings.Contains(lower, "not support") || strings.Contains(lower, "unsupported") || strings.Contains(lower, "does not support") || strings.Contains(lower, "not advertised") || strings.Contains(lower, "does not declare")):
		code = "deepseek_image_not_supported"
		message = "当前 DeepSeek 模型未声明支持图片输入（请切换支持视觉的模型，或启用视觉辅助后再试）。"
	case strings.Contains(lower, "unknown session") || (strings.Contains(lower, "session") && (strings.Contains(lower, "not found") || strings.Contains(lower, "missing") || strings.Contains(lower, "not resumable") || strings.Contains(lower, "already active"))):
		code = prefix + "_session_not_found"
	case strings.Contains(lower, "invalid model") || strings.Contains(lower, "unknown model") || strings.Contains(lower, "model") && strings.Contains(lower, "not found"):
		code = prefix + "_invalid_model"
	case strings.Contains(lower, "mcp"):
		code = prefix + "_mcp_failure"
	case strings.Contains(lower, "auth") || strings.Contains(lower, "api key") || strings.Contains(lower, "oauth") || strings.Contains(lower, "login"):
		code = prefix + "_auth_required"
	case strings.Contains(lower, "permission denied") || strings.Contains(lower, "denied by policy") || strings.Contains(lower, "not allowed"):
		code = prefix + "_permission_denied"
	}
	return agentproto.ErrorInfo{
		Severity:         agentproto.ErrorSeverityError,
		Code:             code,
		Layer:            defaults.Layer,
		Stage:            defaults.Stage,
		Operation:        defaults.Operation,
		Message:          message,
		Details:          xutil.CompactJSON(errorPayload),
		SurfaceSessionID: defaults.SurfaceSessionID,
		CommandID:        defaults.CommandID,
		ThreadID:         defaults.ThreadID,
		TurnID:           defaults.TurnID,
		Retryable:        false,
	}.Normalize()
}
