package control

func antigravityProfileCommandSpec() feishuCommandSpec {
	return feishuCommandSpec{
		definition: FeishuCommandDefinition{
			ID:               FeishuCommandAntigravityProfile,
			GroupID:          FeishuCommandGroupSendSettings,
			Title:            "切换 Antigravity Profile",
			CanonicalSlash:   "/antigravityprofile",
			CanonicalMenuKey: "antigravity_profile",
			ArgumentKind:     FeishuCommandArgumentText,
			ArgumentFormHint: "default",
			ArgumentFormNote: "输入已存在的 Antigravity Profile ID，或 `default` 使用宿主机默认配置。",
			ArgumentSubmit:   "切换",
			Description:      "查看当前 Antigravity Profile；bare `/antigravityprofile` 会返回可切换的 Profile 下拉卡片。",
			Examples:         []string{"/antigravityprofile default"},
			ShowInHelp:       true,
			ShowInMenu:       true,
		},
		textPrefixes: []feishuCommandPrefixMatch{
			{alias: "/antigravityprofile", kind: ActionAntigravityProfileCommand},
		},
		menuExact: []feishuCommandMatch{
			{alias: "antigravity_profile", action: Action{Kind: ActionAntigravityProfileCommand, Text: "/antigravityprofile"}},
		},
	}
}
