package control

import (
	"path/filepath"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

var fileNameLineBreaks = strings.NewReplacer("\r", "-", "\n", "-", "\t", "-")

// FileReferenceInput keeps the model's file references separate from the
// names shown in the chat. Never identify a reference by matching user text.
func FileReferenceInput(files []ActionFileAttachment) agentproto.Input {
	var prompt strings.Builder
	prompt.WriteString("附带参考文件（内容未直接注入上下文，可按需读取以下本地路径）：")
	names := make([]string, 0, len(files))
	for _, f := range files {
		name := strings.TrimSpace(f.FileName)
		if name == "" {
			name = filepath.Base(f.LocalPath)
		}
		name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
		name = fileNameLineBreaks.Replace(name)
		names = append(names, name)
		prompt.WriteString("\n- " + name + ": " + f.LocalPath)
	}
	return agentproto.Input{Type: agentproto.InputText, Text: prompt.String(), LocalFileNames: names}
}
