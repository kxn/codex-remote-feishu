package control

func deepSeekProfileCommandSpec() feishuCommandSpec {
	return feishuCommandSpec{
		definition: FeishuCommandDefinition{
			ID:               FeishuCommandDeepSeekProfile,
			GroupID:          FeishuCommandGroupSendSettings,
			Title:            "切换 DeepSeek Profile",
			CanonicalSlash:   "/deepseekprofile",
			CanonicalMenuKey: "deepseek_profile",
			ArgumentKind:     FeishuCommandArgumentText,
			ArgumentFormHint: "default",
			ArgumentFormNote: "输入已存在的 DeepSeek Profile ID，或 `default` 使用本机默认配置。",
			ArgumentSubmit:   "切换",
			Description:      "查看当前 DeepSeek Profile；bare `/deepseekprofile` 会返回可切换的 Profile 下拉卡片。",
			Examples:         []string{"/deepseekprofile default"},
			ShowInHelp:       true,
			ShowInMenu:       true,
		},
		textPrefixes: []feishuCommandPrefixMatch{
			{alias: "/deepseekprofile", kind: ActionDeepSeekProfileCommand},
		},
		menuExact: []feishuCommandMatch{
			{alias: "deepseek_profile", action: Action{Kind: ActionDeepSeekProfileCommand, Text: "/deepseekprofile"}},
		},
	}
}
