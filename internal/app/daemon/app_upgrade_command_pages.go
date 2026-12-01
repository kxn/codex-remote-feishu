package daemon

import (
	"fmt"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/install"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

func buildDebugRootPageView(stateValue install.InstallState, checkInFlight bool, formDefault, statusKind, statusText string) control.FeishuPageView {
	return control.NormalizeFeishuPageView(control.FeishuPageView{
		CommandID:  control.FeishuCommandDebug,
		Title:      "调试",
		StatusKind: strings.TrimSpace(statusKind),
		StatusText: strings.TrimSpace(statusText),
		SummarySections: control.CommandCatalogSummarySections(
			"管理页相关入口已迁移到 `/admin`。",
			"如需管理页链接，请使用 `/admin web`；如需切换访问方式，请使用 `/admin network`。",
		),
		Interactive:  true,
		DisplayStyle: control.CommandCatalogDisplayCompactButtons,
		Sections: []control.CommandCatalogSection{
			{
				Title: "调试",
				Entries: []control.CommandCatalogEntry{
					{
						Title:       "系统管理",
						Description: "返回新的系统管理入口。",
						Buttons:     []control.CommandCatalogButton{control.FeishuLocalPageCommandButton("打开系统管理", "/admin", "primary", false)},
					},
					{
						Title:       "管理页",
						Description: "按当前网络模式生成管理页链接。",
						Buttons:     []control.CommandCatalogButton{control.FeishuLocalPageCommandButton("打开管理页", "/admin web", "", false)},
					},
					{
						Title:       "网络模式",
						Description: "查看或切换 WAN、LAN、本机访问模式。",
						Buttons:     []control.CommandCatalogButton{control.FeishuLocalPageCommandButton("查看网络模式", "/admin network", "", false)},
					},
				},
			},
		},
		RelatedButtons: control.FeishuCommandBackToRootButtons(control.FeishuCommandAdmin),
	})
}

type upgradeRootBackendButton struct {
	Label       string
	CommandText string
}

func (a *App) visibleUpgradeRootBackendButtonsLocked() []upgradeRootBackendButton {
	var out []upgradeRootBackendButton
	if a.cachedUpgradeVisibleLocked(agentproto.BackendCodex) {
		out = append(out, upgradeRootBackendButton{Label: "Codex 升级", CommandText: "/upgrade codex"})
	}
	if a.cachedUpgradeVisibleLocked(agentproto.BackendClaude) {
		out = append(out, upgradeRootBackendButton{Label: "Claude 升级", CommandText: "/upgrade claude"})
	}
	if a.cachedUpgradeVisibleLocked(agentproto.BackendOpenCode) {
		out = append(out, upgradeRootBackendButton{Label: "OpenCode 升级", CommandText: "/upgrade opencode"})
	}
	if a.cachedUpgradeVisibleLocked(agentproto.BackendAntigravity) {
		out = append(out, upgradeRootBackendButton{Label: "Antigravity 升级", CommandText: "/upgrade agy"})
	}
	if a.cachedUpgradeVisibleLocked(agentproto.BackendDeepSeek) {
		out = append(out, upgradeRootBackendButton{Label: "DeepSeek 升级", CommandText: "/upgrade dsh"})
	}
	return out
}

func buildUpgradeRootPageView(stateValue install.InstallState, showCodexUpgrade bool, formDefault, statusKind, statusText string) control.FeishuPageView {
	var cliButtons []upgradeRootBackendButton
	if showCodexUpgrade {
		cliButtons = append(cliButtons, upgradeRootBackendButton{Label: "Codex 升级", CommandText: "/upgrade codex"})
	}
	return buildUpgradeRootPageViewForBackends(stateValue, cliButtons, formDefault, statusKind, statusText)
}

func buildUpgradeRootPageViewForBackends(stateValue install.InstallState, cliButtons []upgradeRootBackendButton, formDefault, statusKind, statusText string) control.FeishuPageView {
	return control.FeishuPageView{
		CommandID:    control.FeishuCommandUpgrade,
		StatusKind:   strings.TrimSpace(statusKind),
		StatusText:   strings.TrimSpace(statusText),
		Interactive:  true,
		DisplayStyle: control.CommandCatalogDisplayCompactButtons,
		Sections: []control.CommandCatalogSection{
			{
				Title: "升级系统",
				Entries: []control.CommandCatalogEntry{{
					Buttons: buildUpgradeRootButtonsForBackends(cliButtons),
				}},
			},
		},
		RelatedButtons: control.FeishuCommandBackToRootButtons(control.FeishuCommandAdmin),
	}
}

func buildUpgradeTrackPageView(stateValue install.InstallState) control.FeishuPageView {
	currentTrack := strings.TrimSpace(string(stateValue.CurrentTrack))
	return control.FeishuPageView{
		CommandID:       control.FeishuCommandUpgrade,
		Title:           "Upgrade Track",
		Breadcrumbs:     control.FeishuCommandBreadcrumbsForCommand(control.FeishuCommandUpgrade, "Track"),
		SummarySections: control.CommandCatalogSummarySections(buildTrackSummaryLines(stateValue)...),
		Interactive:     true,
		DisplayStyle:    control.CommandCatalogDisplayCompactButtons,
		Sections: []control.CommandCatalogSection{
			{
				Title: "切换 Track",
				Entries: []control.CommandCatalogEntry{{
					Buttons: buildUpgradeTrackButtons(currentTrack),
				}},
			},
		},
		RelatedButtons: control.FeishuCommandBackToRootButtons(control.FeishuCommandUpgrade),
	}
}

func buildTrackSummaryLines(stateValue install.InstallState) []string {
	return []string{
		fmt.Sprintf("当前 Track：%s", xutil.FirstNonEmpty(string(stateValue.CurrentTrack), "unknown")),
	}
}

func buildUpgradeRootButtons(showCodexUpgrade bool) []control.CommandCatalogButton {
	var cliButtons []upgradeRootBackendButton
	if showCodexUpgrade {
		cliButtons = append(cliButtons, upgradeRootBackendButton{Label: "Codex 升级", CommandText: "/upgrade codex"})
	}
	return buildUpgradeRootButtonsForBackends(cliButtons)
}

func buildUpgradeRootButtonsForBackends(cliButtons []upgradeRootBackendButton) []control.CommandCatalogButton {
	def, _ := control.FeishuCommandDefinitionByID(control.FeishuCommandUpgrade)
	buttons := directSubcommandButtons(def, def.CanonicalSlash, "/upgrade latest", "")
	for _, b := range cliButtons {
		buttons = append(buttons, control.FeishuLocalPageCommandButton(b.Label, b.CommandText, "", false))
	}
	return buttons
}

func buildUpgradeTrackButtons(currentTrack string) []control.CommandCatalogButton {
	disabledCommand := "/upgrade track " + strings.ToLower(strings.TrimSpace(currentTrack))
	def, _ := control.FeishuCommandDefinitionByID(control.FeishuCommandUpgrade)
	return directSubcommandButtons(def, "/upgrade track", "", disabledCommand)
}

func directSubcommandButtons(def control.FeishuCommandDefinition, prefix, primaryCommand, disabledCommand string) []control.CommandCatalogButton {
	prefixFields := strings.Fields(strings.ToLower(strings.TrimSpace(prefix)))
	if len(prefixFields) == 0 {
		return nil
	}
	buttons := make([]control.CommandCatalogButton, 0, len(def.Options))
	for _, option := range def.Options {
		commandText := strings.TrimSpace(option.CommandText)
		fields := strings.Fields(strings.ToLower(commandText))
		if len(fields) != len(prefixFields)+1 {
			continue
		}
		match := true
		for i, field := range prefixFields {
			if fields[i] != field {
				match = false
				break
			}
		}
		if !match {
			continue
		}
		label := strings.TrimSpace(option.Label)
		if label == "" {
			label = commandText
		}
		style := ""
		if commandText == strings.TrimSpace(primaryCommand) {
			style = "primary"
		}
		buttons = append(buttons, control.FeishuLocalPageCommandButton(label, commandText, style, commandText == strings.TrimSpace(disabledCommand)))
	}
	return buttons
}
