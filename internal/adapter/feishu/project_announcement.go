package feishu

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
	lark "github.com/larksuite/oapi-sdk-go/v3"
	larkdocx "github.com/larksuite/oapi-sdk-go/v3/service/docx/v1"
)

const maxChatAnnouncementBlocksPerBatch = 50

// ProjectChatAnnouncementMeta holds version metadata for a Feishu group's docx announcement.
type ProjectChatAnnouncementMeta struct {
	RevisionID       int    `json:"revisionId"`
	UpdateTime       int64  `json:"updateTime"`
	AnnouncementType string `json:"announcementType,omitempty"`
}

// ProjectChatAnnouncement holds metadata and rendered Markdown text for a group announcement.
type ProjectChatAnnouncement struct {
	RevisionID int    `json:"revisionId"`
	UpdateTime int64  `json:"updateTime"`
	Content    string `json:"content"`
	BlockCount int    `json:"blockCount"`
}

// GetChatAnnouncement reads revision and metadata for a Feishu group's announcement.
func (a *ProjectChatAPI) GetChatAnnouncement(ctx context.Context, chatID string) (ProjectChatAnnouncementMeta, error) {
	if a == nil || a.broker == nil {
		return ProjectChatAnnouncementMeta{}, fmt.Errorf("project chat api not configured")
	}
	chatID = strings.TrimSpace(chatID)
	if err := projectChatID(chatID); err != nil {
		return ProjectChatAnnouncementMeta{}, err
	}
	const api = "docx.v1.chat.announcement.get"
	resp, err := DoSDK(ctx, a.broker, a.callSpec(api, chatID, true), func(callCtx context.Context, c *lark.Client) (*larkdocx.GetChatAnnouncementResp, error) {
		resp, err := c.Docx.V1.ChatAnnouncement.Get(callCtx, larkdocx.NewGetChatAnnouncementReqBuilder().
			ChatId(chatID).
			Build())
		return checkSDKResp(api, resp, err)
	})
	if err != nil {
		return ProjectChatAnnouncementMeta{}, err
	}
	var out ProjectChatAnnouncementMeta
	if resp != nil && resp.Data != nil {
		if resp.Data.RevisionId != nil {
			out.RevisionID = *resp.Data.RevisionId
		}
		if resp.Data.UpdateTime != nil {
			out.UpdateTime = *resp.Data.UpdateTime
		}
		out.AnnouncementType = strings.TrimSpace(scopeStringValue(resp.Data.AnnouncementType))
	}
	return out, nil
}

// ReadChatAnnouncementText fetches and renders the group's docx announcement as readable Markdown text.
func (a *ProjectChatAPI) ReadChatAnnouncementText(ctx context.Context, chatID string) (ProjectChatAnnouncement, error) {
	meta, err := a.GetChatAnnouncement(ctx, chatID)
	if err != nil {
		return ProjectChatAnnouncement{}, err
	}
	chatID = strings.TrimSpace(chatID)
	const api = "docx.v1.chat.announcement.block.list"
	var blocks []*larkdocx.Block
	pageToken := ""
	for page := 0; page < 10; page++ {
		resp, err := DoSDK(ctx, a.broker, a.callSpec(api, chatID, true), func(callCtx context.Context, c *lark.Client) (*larkdocx.ListChatAnnouncementBlockResp, error) {
			builder := larkdocx.NewListChatAnnouncementBlockReqBuilder().
				ChatId(chatID).
				RevisionId(-1).
				PageSize(500)
			if pageToken != "" {
				builder.PageToken(pageToken)
			}
			resp, err := c.Docx.V1.ChatAnnouncementBlock.List(callCtx, builder.Build())
			return checkSDKResp(api, resp, err)
		})
		if err != nil {
			return ProjectChatAnnouncement{}, err
		}
		if resp == nil || resp.Data == nil {
			break
		}
		blocks = append(blocks, resp.Data.Items...)
		if resp.Data.HasMore == nil || !*resp.Data.HasMore || strings.TrimSpace(scopeStringValue(resp.Data.PageToken)) == "" {
			break
		}
		pageToken = strings.TrimSpace(scopeStringValue(resp.Data.PageToken))
	}
	content, count := renderAnnouncementBlocksMarkdown(chatID, blocks)
	return ProjectChatAnnouncement{
		RevisionID: meta.RevisionID,
		UpdateTime: meta.UpdateTime,
		Content:    content,
		BlockCount: count,
	}, nil
}

// ReplaceChatAnnouncement replaces the body of a Feishu group's docx announcement
// with the rendered Markdown lines and returns the resulting announcement revision.
func (a *ProjectChatAPI) ReplaceChatAnnouncement(ctx context.Context, chatID, markdown string) (int, error) {
	meta, err := a.GetChatAnnouncement(ctx, chatID)
	if err != nil {
		return 0, err
	}
	chatID = strings.TrimSpace(chatID)
	existingCount, err := a.countChatAnnouncementRootChildren(ctx, chatID)
	if err != nil {
		return 0, err
	}
	rev := meta.RevisionID
	if rev <= 0 {
		rev = -1
	}
	if existingCount > 0 {
		const delAPI = "docx.v1.chat.announcement.block.children.batch_delete"
		startIdx := 0
		endIdx := existingCount
		token := "anndel-" + uuid.NewString()
		resp, err := DoSDK(ctx, a.broker, a.callSpec(delAPI, chatID, false), func(callCtx context.Context, c *lark.Client) (*larkdocx.BatchDeleteChatAnnouncementBlockChildrenResp, error) {
			resp, err := c.Docx.V1.ChatAnnouncementBlockChildren.BatchDelete(callCtx, larkdocx.NewBatchDeleteChatAnnouncementBlockChildrenReqBuilder().
				ChatId(chatID).
				BlockId(chatID).
				RevisionId(rev).
				ClientToken(token).
				Body(&larkdocx.BatchDeleteChatAnnouncementBlockChildrenReqBody{
					StartIndex: &startIdx,
					EndIndex:   &endIdx,
				}).
				Build())
			return checkSDKResp(delAPI, resp, err)
		})
		if err != nil {
			return 0, err
		}
		if resp != nil && resp.Data != nil && resp.Data.RevisionId != nil && *resp.Data.RevisionId > 0 {
			rev = *resp.Data.RevisionId
		} else {
			rev = -1
		}
	}

	blocks := buildAnnouncementBlocksFromMarkdown(markdown)
	if len(blocks) == 0 {
		if latest, err := a.GetChatAnnouncement(ctx, chatID); err == nil && latest.RevisionID > 0 {
			return latest.RevisionID, nil
		}
		return maxInt(rev, 0), nil
	}

	const createAPI = "docx.v1.chat.announcement.block.children.create"
	insertIdx := 0
	for start := 0; start < len(blocks); start += maxChatAnnouncementBlocksPerBatch {
		end := start + maxChatAnnouncementBlocksPerBatch
		if end > len(blocks) {
			end = len(blocks)
		}
		batch := blocks[start:end]
		idx := insertIdx
		batchRev := rev
		if batchRev <= 0 {
			batchRev = -1
		}
		token := "annadd-" + uuid.NewString()
		resp, err := DoSDK(ctx, a.broker, a.callSpec(createAPI, chatID, false), func(callCtx context.Context, c *lark.Client) (*larkdocx.CreateChatAnnouncementBlockChildrenResp, error) {
			resp, err := c.Docx.V1.ChatAnnouncementBlockChildren.Create(callCtx, larkdocx.NewCreateChatAnnouncementBlockChildrenReqBuilder().
				ChatId(chatID).
				BlockId(chatID).
				RevisionId(batchRev).
				ClientToken(token).
				Body(&larkdocx.CreateChatAnnouncementBlockChildrenReqBody{
					Children: batch,
					Index:    &idx,
				}).
				Build())
			return checkSDKResp(createAPI, resp, err)
		})
		if err != nil {
			return 0, err
		}
		insertIdx += len(batch)
		if resp != nil && resp.Data != nil && resp.Data.RevisionId != nil && *resp.Data.RevisionId > 0 {
			rev = *resp.Data.RevisionId
		} else {
			rev = -1
		}
	}
	if rev <= 0 {
		if latest, err := a.GetChatAnnouncement(ctx, chatID); err == nil && latest.RevisionID > 0 {
			return latest.RevisionID, nil
		}
		return 0, nil
	}
	return rev, nil
}

func (a *ProjectChatAPI) countChatAnnouncementRootChildren(ctx context.Context, chatID string) (int, error) {
	const api = "docx.v1.chat.announcement.block.children.get"
	total := 0
	pageToken := ""
	for page := 0; page < 10; page++ {
		resp, err := DoSDK(ctx, a.broker, a.callSpec(api, chatID, true), func(callCtx context.Context, c *lark.Client) (*larkdocx.GetChatAnnouncementBlockChildrenResp, error) {
			builder := larkdocx.NewGetChatAnnouncementBlockChildrenReqBuilder().
				ChatId(chatID).
				BlockId(chatID).
				RevisionId(-1).
				PageSize(500)
			if pageToken != "" {
				builder.PageToken(pageToken)
			}
			resp, err := c.Docx.V1.ChatAnnouncementBlockChildren.Get(callCtx, builder.Build())
			return checkSDKResp(api, resp, err)
		})
		if err != nil {
			return 0, err
		}
		if resp == nil || resp.Data == nil {
			break
		}
		total += len(resp.Data.Items)
		if resp.Data.HasMore == nil || !*resp.Data.HasMore || strings.TrimSpace(scopeStringValue(resp.Data.PageToken)) == "" {
			break
		}
		pageToken = strings.TrimSpace(scopeStringValue(resp.Data.PageToken))
	}
	return total, nil
}

func renderAnnouncementBlocksMarkdown(chatID string, blocks []*larkdocx.Block) (string, int) {
	var lines []string
	count := 0
	for _, blk := range blocks {
		if blk == nil || blk.BlockType == nil {
			continue
		}
		if blk.BlockId != nil && strings.TrimSpace(*blk.BlockId) == chatID {
			continue
		}
		if *blk.BlockType == 1 {
			continue
		}
		line := renderSingleAnnouncementBlock(*blk)
		if line == "" {
			continue
		}
		count++
		lines = append(lines, line)
	}
	return strings.TrimSpace(strings.Join(lines, "\n")), count
}

func renderSingleAnnouncementBlock(blk larkdocx.Block) string {
	if blk.BlockType == nil {
		return ""
	}
	switch *blk.BlockType {
	case 2:
		return extractAnnouncementText(blk.Text)
	case 3:
		return prefixNonEmpty("# ", extractAnnouncementText(blk.Heading1))
	case 4:
		return prefixNonEmpty("## ", extractAnnouncementText(blk.Heading2))
	case 5:
		return prefixNonEmpty("### ", extractAnnouncementText(blk.Heading3))
	case 6:
		return prefixNonEmpty("#### ", extractAnnouncementText(blk.Heading4))
	case 7:
		return prefixNonEmpty("##### ", extractAnnouncementText(blk.Heading5))
	case 8:
		return prefixNonEmpty("###### ", extractAnnouncementText(blk.Heading6))
	case 9:
		return prefixNonEmpty("###### ", extractAnnouncementText(blk.Heading7))
	case 10:
		return prefixNonEmpty("###### ", extractAnnouncementText(blk.Heading8))
	case 11:
		return prefixNonEmpty("###### ", extractAnnouncementText(blk.Heading9))
	case 12:
		return prefixNonEmpty("- ", extractAnnouncementText(blk.Bullet))
	case 13:
		return prefixNonEmpty("1. ", extractAnnouncementText(blk.Ordered))
	case 14:
		body := extractAnnouncementText(blk.Code)
		if body == "" {
			return ""
		}
		return "```\n" + body + "\n```"
	case 15:
		return prefixNonEmpty("> ", extractAnnouncementText(blk.Quote))
	case 17:
		body := extractAnnouncementText(blk.Todo)
		if body == "" {
			return ""
		}
		if blk.Todo != nil && blk.Todo.Style != nil && blk.Todo.Style.Done != nil && *blk.Todo.Style.Done {
			return "- [x] " + body
		}
		return "- [ ] " + body
	case 22:
		return "---"
	default:
		return ""
	}
}

func prefixNonEmpty(prefix, body string) string {
	if body == "" {
		return ""
	}
	return prefix + body
}

func extractAnnouncementText(t *larkdocx.Text) string {
	if t == nil {
		return ""
	}
	var b strings.Builder
	for _, el := range t.Elements {
		if el == nil {
			continue
		}
		switch {
		case el.TextRun != nil && el.TextRun.Content != nil:
			b.WriteString(*el.TextRun.Content)
		case el.MentionDoc != nil && el.MentionDoc.Title != nil:
			b.WriteString(*el.MentionDoc.Title)
		case el.Equation != nil && el.Equation.Content != nil:
			b.WriteString(*el.Equation.Content)
		}
	}
	return strings.TrimSpace(b.String())
}

func buildAnnouncementBlocksFromMarkdown(markdown string) []*larkdocx.Block {
	normalized := strings.ReplaceAll(strings.TrimSpace(markdown), "\r\n", "\n")
	if normalized == "" {
		return nil
	}
	lines := strings.Split(normalized, "\n")
	blocks := make([]*larkdocx.Block, 0, len(lines))
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		switch {
		case strings.HasPrefix(line, "### "):
			body := strings.TrimSpace(strings.TrimPrefix(line, "### "))
			if body != "" {
				bt := 5
				blocks = append(blocks, &larkdocx.Block{BlockType: &bt, Heading3: announcementTextPayload(body)})
			}
		case strings.HasPrefix(line, "## "):
			body := strings.TrimSpace(strings.TrimPrefix(line, "## "))
			if body != "" {
				bt := 4
				blocks = append(blocks, &larkdocx.Block{BlockType: &bt, Heading2: announcementTextPayload(body)})
			}
		case strings.HasPrefix(line, "# "):
			body := strings.TrimSpace(strings.TrimPrefix(line, "# "))
			if body != "" {
				bt := 3
				blocks = append(blocks, &larkdocx.Block{BlockType: &bt, Heading1: announcementTextPayload(body)})
			}
		case strings.HasPrefix(line, "- ") || strings.HasPrefix(line, "* "):
			body := strings.TrimSpace(line[2:])
			if body != "" {
				bt := 12
				blocks = append(blocks, &larkdocx.Block{BlockType: &bt, Bullet: announcementTextPayload(body)})
			}
		default:
			bt := 2
			blocks = append(blocks, &larkdocx.Block{BlockType: &bt, Text: announcementTextPayload(line)})
		}
	}
	return blocks
}

func announcementTextPayload(text string) *larkdocx.Text {
	return &larkdocx.Text{
		Elements: []*larkdocx.TextElement{{
			TextRun: &larkdocx.TextRun{Content: &text},
		}},
	}
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
