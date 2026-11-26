package team

import (
	"fmt"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu/cardkit"
	frontstagecontract "github.com/kxn/codex-remote-feishu/internal/core/frontstagecontract"
)

type ArtifactCardSpec struct {
	GatewayID        string
	SurfaceSessionID string
	ChatID           string
	ArtifactID       string
	DecisionID       string
	TaskID           string
	RoleID           string
	Title            string
	Kind             string
	Version          int
	Summary          string
	URL              string
	DocToken         string
}

func BuildArtifactCardOperation(spec ArtifactCardSpec) feishu.Operation {
	surfaceID := strings.TrimSpace(spec.SurfaceSessionID)
	if surfaceID == "" {
		surfaceID = groupSurfaceSessionID(spec.GatewayID, spec.ChatID)
	}
	title := strings.TrimSpace(spec.Title)
	if title == "" {
		title = strings.TrimSpace(spec.ArtifactID)
	}
	if title == "" {
		title = "团队交付物"
	}
	cardTitle := fmt.Sprintf("📄 交付物：%s", title)
	if spec.Version > 0 {
		cardTitle = fmt.Sprintf("📄 交付物：%s (v%d)", title, spec.Version)
	}

	var meta []string
	if strings.TrimSpace(spec.Kind) != "" {
		meta = append(meta, "类型：`"+strings.TrimSpace(spec.Kind)+"`")
	}
	if strings.TrimSpace(spec.RoleID) != "" {
		meta = append(meta, "作者：`"+strings.TrimSpace(spec.RoleID)+"`")
	}
	if strings.TrimSpace(spec.TaskID) != "" {
		meta = append(meta, "关联任务：`"+strings.TrimSpace(spec.TaskID)+"`")
	}
	subtitle := strings.Join(meta, "  |  ")

	var bodyLines []string
	if summary := strings.TrimSpace(spec.Summary); summary != "" {
		bodyLines = append(bodyLines, "**摘要说明**\n"+summary)
	}
	if u := strings.TrimSpace(spec.URL); u != "" {
		bodyLines = append(bodyLines, fmt.Sprintf("**文档链接**：[点击查看交付文档](%s)\n`%s`", u, u))
	} else if tok := strings.TrimSpace(spec.DocToken); tok != "" {
		bodyLines = append(bodyLines, fmt.Sprintf("**文档 Token**：`%s`", tok))
	}
	if len(bodyLines) == 0 {
		bodyLines = append(bodyLines, "已完成交付物归档，点击下方按钮验收通过或回复提出修改意见。")
	}

	var elements []map[string]any
	if decID := strings.TrimSpace(spec.DecisionID); decID != "" {
		var buttons []map[string]any
		for i, opt := range []string{"验收通过", "提修改意见"} {
			btnType := "default"
			if i == 0 {
				btnType = "primary"
			}
			buttons = append(buttons, map[string]any{
				"tag":  "button",
				"type": btnType,
				"text": cardkit.PlainText(opt),
				"behaviors": []map[string]any{{
					"type": "callback",
					"value": map[string]any{
						frontstagecontract.CardActionPayloadKeyKind:             frontstagecontract.CardActionKindTeamDecision,
						frontstagecontract.CardActionPayloadKeyDecisionID:       decID,
						frontstagecontract.CardActionPayloadKeyOptionID:         opt,
						frontstagecontract.CardActionPayloadKeySurfaceSessionID: surfaceID,
					},
				}},
			})
		}
		if group := cardkit.ButtonGroupElement(buttons); len(group) > 0 {
			elements = append(elements, group)
		}
	}

	return feishu.Operation{
		Kind:             feishu.OperationSendCard,
		GatewayID:        spec.GatewayID,
		SurfaceSessionID: surfaceID,
		ReceiveID:        spec.ChatID,
		ReceiveIDType:    "chat_id",
		ChatID:           spec.ChatID,
		CardTitle:        cardTitle,
		CardSubtitle:     subtitle,
		CardBody:         strings.Join(bodyLines, "\n\n"),
		CardThemeKey:     "info",
		CardElements:     elements,
		CardUpdateMulti:  true,
	}
}

func BuildTasksDashboardCardOperation(project Project, tasks []Task, roleNames map[string]string, gatewayID, chatID string) feishu.Operation {
	surfaceID := groupSurfaceSessionID(gatewayID, chatID)
	var runningLines, waitingLines, pendingLines, doneLines []string

	formatTaskLine := func(t Task) string {
		owner := strings.TrimSpace(t.OwnerRoleID)
		if name := strings.TrimSpace(roleNames[owner]); name != "" {
			owner = name
		}
		if owner == "" {
			owner = "未指派"
		}
		return fmt.Sprintf("- **#%d** %s — `%s` · 负责人：%s", t.TaskNumber, strings.TrimSpace(t.Title), string(t.Status), owner)
	}

	for _, t := range tasks {
		switch t.Status {
		case TaskRunning, TaskReview:
			runningLines = append(runningLines, formatTaskLine(t))
		case TaskWaitingHuman:
			waitingLines = append(waitingLines, formatTaskLine(t))
		case TaskPending:
			pendingLines = append(pendingLines, formatTaskLine(t))
		case TaskDone, TaskFailed:
			if len(doneLines) < 8 {
				doneLines = append(doneLines, formatTaskLine(t))
			}
		}
	}

	var sections []string
	appendSec := func(header string, items []string) {
		if len(items) == 0 {
			return
		}
		sections = append(sections, header+"\n"+strings.Join(items, "\n"))
	}
	appendSec("**🔥 进行中 / 待评审**", runningLines)
	appendSec("**⏸ 等待人类确认**", waitingLines)
	appendSec("**🕒 待开始**", pendingLines)
	appendSec("**✅ 近期已结束**", doneLines)
	if len(sections) == 0 {
		sections = append(sections, "当前项目下暂无任务记录。直接在群里描述目标或 `@Leader` 即可新建并分派任务。")
	}

	projName := strings.TrimSpace(project.Name)
	if projName == "" {
		projName = strings.TrimSpace(project.ID)
	}
	return feishu.Operation{
		Kind:             feishu.OperationSendCard,
		GatewayID:        gatewayID,
		SurfaceSessionID: surfaceID,
		ReceiveID:        chatID,
		ReceiveIDType:    "chat_id",
		ChatID:           chatID,
		CardTitle:        fmt.Sprintf("📋 项目任务看板 · %s", projName),
		CardSubtitle:     fmt.Sprintf("共 %d 项任务 · 进行中 %d · 待确认 %d · 待开始 %d", len(tasks), len(runningLines), len(waitingLines), len(pendingLines)),
		CardBody:         strings.Join(sections, "\n\n"),
		CardThemeKey:     "info",
		CardUpdateMulti:  true,
	}
}
