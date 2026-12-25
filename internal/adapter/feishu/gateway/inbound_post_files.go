package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
)

var (
	errPostFolder    = errors.New("post contains a folder")
	errPostNeedsText = errors.New("post mixes attachments without text")
)

func (w *QueuedMessageWork) downloadPostFiles(ctx context.Context, env InboundEnv, inputs []agentproto.Input, text string) ([]control.ActionFileAttachment, error) {
	if len(w.postFiles) == 0 {
		return nil, nil
	}
	var files []struct {
		FileKey  string `json:"file_key"`
		FileName string `json:"file_name"`
		IsFolder bool   `json:"is_folder"`
	}
	// Only this message's new temporary downloads are owned here. Quoted
	// attachments and previously staged files have separate lifetimes.
	var downloaded []control.ActionFileAttachment
	fail := func(err error) ([]control.ActionFileAttachment, error) {
		for _, f := range downloaded {
			_ = os.Remove(f.LocalPath)
		}
		for _, input := range inputs {
			if input.Type == agentproto.InputLocalImage {
				_ = os.Remove(input.Path)
			}
		}
		return nil, err
	}
	if err := json.Unmarshal(w.postFiles, &files); err != nil {
		return fail(err)
	}
	if len(files) > 0 && strings.TrimSpace(text) == "" && (len(files) > 1 || len(inputs) > 0) {
		return fail(errPostNeedsText)
	}
	for _, file := range files {
		if file.IsFolder {
			return fail(errPostFolder)
		}
		if strings.TrimSpace(file.FileKey) == "" {
			return fail(errors.New("missing post file_key"))
		}
	}
	for _, file := range files {
		key, name := strings.TrimSpace(file.FileKey), strings.TrimSpace(file.FileName)
		path, err := env.DownloadFile(ctx, w.messageID, key, name)
		if err != nil {
			return fail(err)
		}
		if strings.TrimSpace(path) == "" {
			return fail(errors.New("missing post file path"))
		}
		downloaded = append(downloaded, control.ActionFileAttachment{
			SourceMessageID: w.messageID,
			LocalPath:       path,
			FileName:        name,
		})
	}
	return downloaded, nil
}
