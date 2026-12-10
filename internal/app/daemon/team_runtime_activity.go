package daemon

import (
	"path/filepath"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

func (r *TeamCarrierRuntime) recordCompactActivity(coord *team.Coordinator, runID string, ev agentproto.Event) {
	if coord == nil || strings.TrimSpace(runID) == "" || isCompactionItemKind(ev.ItemKind) {
		return
	}
	summary := summarizeTeamEventAction(ev)
	if summary == "" {
		return
	}
	coord.RecordRunActionSummary(runID, summary)
}

func summarizeTeamEventAction(ev agentproto.Event) string {
	kind := strings.ToLower(strings.TrimSpace(ev.ItemKind))
	name := strings.TrimSpace(ev.Name)
	cmd := strings.TrimSpace(xutil.MetadataString(ev.Metadata, "command"))
	file := strings.TrimSpace(xutil.MetadataString(ev.Metadata, "path"))
	if file == "" {
		file = strings.TrimSpace(xutil.MetadataString(ev.Metadata, "file"))
	}
	combined := strings.ToLower(name + " " + cmd + " " + ev.Preview)

	switch {
	case strings.Contains(combined, "teamctl decision ask"):
		return "发起拍板确认"
	case strings.Contains(combined, "teamctl task assign"):
		return "委派交棒任务"
	case strings.Contains(combined, "teamctl task update"):
		return "更新任务状态"
	case strings.Contains(combined, "teamctl msg send"), strings.Contains(combined, "teamctl task reply"):
		return "发送协作消息"
	case strings.Contains(combined, "teamctl msg read"), strings.Contains(combined, "teamctl inbox check"):
		return "查看未读消息"
	case strings.Contains(combined, "teamctl workspace enable-git"):
		return "启用Git中继"
	case strings.Contains(combined, "git commit"):
		return "提交代码变更"
	case strings.Contains(combined, "git push"), strings.Contains(combined, "teamctl git sync"):
		return "同步Git分支"
	case strings.Contains(combined, "go test"), strings.Contains(combined, "pytest"), strings.Contains(combined, "npm test"), strings.Contains(combined, "vitest"):
		return "执行测试验证"
	case strings.Contains(combined, "go build"), strings.Contains(combined, "npm run build"), strings.Contains(combined, "cargo build"), strings.Contains(combined, "gradle"):
		return "执行构建检查"
	case strings.Contains(kind, "file") || strings.Contains(strings.ToLower(name), "edit") || strings.Contains(strings.ToLower(name), "write"):
		if file != "" {
			return "修改 " + filepath.Base(file)
		}
		return "编辑代码文件"
	case strings.Contains(kind, "web") || strings.Contains(strings.ToLower(name), "web"):
		return "联网查阅资料"
	case cmd != "":
		fields := strings.Fields(cmd)
		if len(fields) > 0 {
			bin := filepath.Base(fields[0])
			if len(fields) > 1 && !strings.HasPrefix(fields[1], "-") && !strings.Contains(fields[1], "/") && !strings.Contains(fields[1], "\\") {
				return "运行 " + bin + " " + fields[1]
			}
			return "运行 " + bin
		}
		return "执行命令"
	case isTrackableToolItemKind(ev.ItemKind) && name != "":
		return "调用 " + name
	default:
		return ""
	}
}
