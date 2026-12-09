package control

import "strings"

func nodeCommandSpec() feishuCommandSpec {
	return feishuCommandSpec{
		definition: FeishuCommandDefinition{
			ID:               FeishuCommandNode,
			GroupID:          FeishuCommandGroupSendSettings,
			Title:            "切换执行节点",
			CanonicalSlash:   "/node",
			CanonicalMenuKey: "node",
			ArgumentKind:     FeishuCommandArgumentText,
			ArgumentFormHint: "local",
			ArgumentFormNote: "选择本机 (`local`) 或已配对的远端执行节点 ID。",
			ArgumentSubmit:   "切换",
			Description:      "查看当前单聊目标执行节点，或在空闲时切换到本机/其他在线执行节点。",
			Examples:         []string{"/node", "/node local", "/node mac-01"},
			ShowInHelp:       true,
			ShowInMenu:       true,
		},
		textPrefixes: []feishuCommandPrefixMatch{
			{alias: "/node", kind: ActionNodeCommand},
		},
		menuExact: []feishuCommandMatch{
			{alias: "node", action: Action{Kind: ActionNodeCommand, Text: "/node"}},
		},
	}
}

func nodePageViewFromCommandConfigView(view FeishuCatalogConfigView) FeishuPageView {
	def, _ := FeishuCommandDefinitionByID(FeishuCommandNode)
	bodySections := BuildFeishuCommandConfigBodySections(def, view)
	noticeSections := BuildFeishuCommandConfigNoticeSections(def, view)
	if view.Sealed {
		return sealedCommandPageViewForDefinition(def, view, bodySections, noticeSections)
	}
	if len(view.FormOptions) == 0 {
		return commandConfigPageView(def, view, bodySections, noticeSections, nil)
	}
	defaultValue := strings.TrimSpace(view.FormDefaultValue)
	if !commandCatalogFormOptionExists(view.FormOptions, defaultValue) {
		defaultValue = strings.TrimSpace(view.CurrentValue)
	}
	if !commandCatalogFormOptionExists(view.FormOptions, defaultValue) {
		defaultValue = ""
	}
	return commandConfigPageView(def, view, bodySections, noticeSections, []CommandCatalogSection{{
		Title: "切换执行节点",
		Entries: []CommandCatalogEntry{{
			Form: &CommandCatalogForm{
				CommandID:   FeishuCommandNode,
				CommandText: "/node",
				SubmitLabel: "切换",
				Paginated:   view.FormPagination,
				Cursor:      view.FormCursor,
				Field: CommandCatalogFormField{
					Name:         "command_args",
					Kind:         CommandCatalogFormFieldSelectStatic,
					Placeholder:  "选择执行节点",
					DefaultValue: defaultValue,
					Options:      append([]CommandCatalogFormFieldOption(nil), view.FormOptions...),
				},
			},
		}},
	}})
}
