package team

import (
	"context"
	"fmt"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	larkdocx "github.com/larksuite/oapi-sdk-go/v3/service/docx/v1"
)

type DocPublishRequest struct {
	GatewayID        string
	WikiSpaceID      string
	DocHomeToken     string
	ExistingDocToken string
	Title            string
	Content          string
}

type DocPublishResult struct {
	DocToken    string
	ExternalURL string
}

type DocDeliverer interface {
	PublishDoc(ctx context.Context, req DocPublishRequest) (DocPublishResult, error)
}

type projectDocumentClient interface {
	CreateWikiNode(ctx context.Context, req feishu.ProjectCreateWikiNodeRequest) (feishu.ProjectWikiNode, error)
	CreateDocument(ctx context.Context, req feishu.ProjectCreateDocumentRequest) (feishu.ProjectDocumentMetadata, error)
	ListDocumentBlocksPage(ctx context.Context, req feishu.ProjectDocumentBlocksRequest) (feishu.ProjectDocumentBlocksPage, error)
	UpdateDocumentBlocks(ctx context.Context, req feishu.ProjectUpdateDocumentBlocksRequest) (feishu.ProjectDocumentBlocksMutation, error)
	AppendDocumentBlocks(ctx context.Context, req feishu.ProjectAppendDocumentBlocksRequest) (feishu.ProjectDocumentBlocksMutation, error)
}

type documentURLResolver interface {
	ResolveDocumentURL(ctx context.Context, id feishu.ProjectDocumentID) (string, error)
}

func resolveDocumentExternalURL(ctx context.Context, api projectDocumentClient, docID feishu.ProjectDocumentID) string {
	token := strings.TrimSpace(string(docID))
	if token == "" {
		return ""
	}
	if resolver, ok := api.(documentURLResolver); ok && resolver != nil {
		if resolved, err := resolver.ResolveDocumentURL(ctx, docID); err == nil && strings.TrimSpace(resolved) != "" {
			return strings.TrimSpace(resolved)
		}
	}
	return fmt.Sprintf("https://feishu.cn/docx/%s", token)
}

type FeishuDocDeliverer struct {
	lookupAPI func(gatewayID string) (projectDocumentClient, error)
}

func NewFeishuDocDeliverer(lookupAPI func(gatewayID string) (*feishu.ProjectDocumentAPI, error)) *FeishuDocDeliverer {
	return &FeishuDocDeliverer{
		lookupAPI: func(gatewayID string) (projectDocumentClient, error) {
			if lookupAPI == nil {
				return nil, fmt.Errorf("feishu doc deliverer is not configured")
			}
			api, err := lookupAPI(gatewayID)
			if err != nil {
				return nil, err
			}
			if api == nil {
				return nil, fmt.Errorf("project document api unavailable for gateway %q", gatewayID)
			}
			return api, nil
		},
	}
}

func newFeishuDocDelivererClient(lookup func(gatewayID string) (projectDocumentClient, error)) *FeishuDocDeliverer {
	return &FeishuDocDeliverer{lookupAPI: lookup}
}

func (d *FeishuDocDeliverer) PublishDoc(ctx context.Context, req DocPublishRequest) (DocPublishResult, error) {
	if d == nil || d.lookupAPI == nil {
		return DocPublishResult{}, fmt.Errorf("feishu doc deliverer is not configured")
	}
	api, err := d.lookupAPI(req.GatewayID)
	if err != nil {
		return DocPublishResult{}, err
	}
	if api == nil {
		return DocPublishResult{}, fmt.Errorf("project document api unavailable for gateway %q", req.GatewayID)
	}

	var docID feishu.ProjectDocumentID
	var externalURL string
	existingToken := strings.TrimSpace(req.ExistingDocToken)
	wikiSpaceID := strings.TrimSpace(req.WikiSpaceID)
	folderToken := strings.TrimSpace(req.DocHomeToken)
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = "团队交付文档"
	}

	switch {
	case existingToken != "":
		docID = feishu.ProjectDocumentID(existingToken)
		if err := syncExistingDocBlocks(ctx, api, docID, req.Content); err != nil {
			return DocPublishResult{}, err
		}
		externalURL = resolveDocumentExternalURL(ctx, api, docID)
		return DocPublishResult{
			DocToken:    string(docID),
			ExternalURL: externalURL,
		}, nil

	case wikiSpaceID != "":
		node, err := api.CreateWikiNode(ctx, feishu.ProjectCreateWikiNodeRequest{
			SpaceID:     wikiSpaceID,
			AtSpaceRoot: true,
			ObjType:     "docx",
			Title:       title,
		})
		if err != nil {
			return DocPublishResult{}, err
		}
		resolvedID, err := node.DocxDocumentID()
		if err != nil {
			return DocPublishResult{}, err
		}
		docID = resolvedID
		externalURL = strings.TrimSpace(node.URL)

	default:
		meta, err := api.CreateDocument(ctx, feishu.ProjectCreateDocumentRequest{
			Title:       title,
			FolderToken: folderToken,
		})
		if err != nil {
			return DocPublishResult{}, err
		}
		docID = meta.DocumentID
	}

	if blocks := buildDocxParagraphBlocks(req.Content); len(blocks) > 0 {
		if err := appendDocxBlocksBatched(ctx, api, docID, blocks); err != nil {
			return DocPublishResult{}, err
		}
	}

	if externalURL == "" {
		externalURL = resolveDocumentExternalURL(ctx, api, docID)
	}

	return DocPublishResult{
		DocToken:    string(docID),
		ExternalURL: externalURL,
	}, nil
}

func syncExistingDocBlocks(ctx context.Context, api projectDocumentClient, docID feishu.ProjectDocumentID, content string) error {
	paragraphs := splitDocParagraphs(content)
	if len(paragraphs) == 0 {
		return nil
	}

	existingTextIDs, err := listEditableDocTextBlockIDs(ctx, api, docID)
	if err != nil || len(existingTextIDs) == 0 {
		// Graceful fallback: append updated section rather than failing delivery when
		// block-list permission is missing or the existing document has no text blocks yet.
		fallbackParas := append([]string{"--- 更新版本 ---"}, paragraphs...)
		return appendDocxBlocksBatched(ctx, api, docID, buildDocxBlocksFromParagraphs(fallbackParas))
	}

	updateCount := min(len(existingTextIDs), len(paragraphs))
	var updateReqs []*larkdocx.UpdateBlockRequest
	for i := 0; i < updateCount; i++ {
		id := existingTextIDs[i]
		line := paragraphs[i]
		updateReqs = append(updateReqs, &larkdocx.UpdateBlockRequest{
			BlockId: &id,
			UpdateTextElements: &larkdocx.UpdateTextElementsRequest{
				Elements: []*larkdocx.TextElement{{
					TextRun: &larkdocx.TextRun{Content: &line},
				}},
			},
		})
	}
	for i := updateCount; i < len(existingTextIDs); i++ {
		id := existingTextIDs[i]
		empty := ""
		updateReqs = append(updateReqs, &larkdocx.UpdateBlockRequest{
			BlockId: &id,
			UpdateTextElements: &larkdocx.UpdateTextElementsRequest{
				Elements: []*larkdocx.TextElement{{
					TextRun: &larkdocx.TextRun{Content: &empty},
				}},
			},
		})
	}

	for start := 0; start < len(updateReqs); start += maxDocxBlocksPerBatch {
		end := min(start+maxDocxBlocksPerBatch, len(updateReqs))
		if _, uErr := api.UpdateDocumentBlocks(ctx, feishu.ProjectUpdateDocumentBlocksRequest{
			DocumentID:  docID,
			RevisionID:  -1,
			ClientToken: NewID("docupd"),
			Requests:    updateReqs[start:end],
		}); uErr != nil {
			fallbackParas := append([]string{"--- 更新版本 ---"}, paragraphs...)
			return appendDocxBlocksBatched(ctx, api, docID, buildDocxBlocksFromParagraphs(fallbackParas))
		}
	}

	if len(paragraphs) > len(existingTextIDs) {
		extra := buildDocxBlocksFromParagraphs(paragraphs[len(existingTextIDs):])
		if aErr := appendDocxBlocksBatched(ctx, api, docID, extra); aErr != nil {
			return aErr
		}
	}
	return nil
}

func listEditableDocTextBlockIDs(ctx context.Context, api projectDocumentClient, docID feishu.ProjectDocumentID) ([]string, error) {
	var ids []string
	pageToken := ""
	for page := 0; page < 10; page++ {
		res, err := api.ListDocumentBlocksPage(ctx, feishu.ProjectDocumentBlocksRequest{
			DocumentID: docID,
			RevisionID: -1,
			PageToken:  pageToken,
			PageSize:   200,
		})
		if err != nil {
			return nil, err
		}
		for _, blk := range res.Blocks {
			if blk == nil || blk.BlockId == nil || blk.BlockType == nil {
				continue
			}
			id := strings.TrimSpace(*blk.BlockId)
			if id == "" || id == string(docID) {
				continue
			}
			if *blk.BlockType == 2 {
				ids = append(ids, id)
			}
		}
		if !res.HasMore || strings.TrimSpace(res.NextPageToken) == "" {
			break
		}
		pageToken = res.NextPageToken
	}
	return ids, nil
}

const (
	maxDocxBlocksPerBatch = 50
	maxDocxTextRunRunes   = 4000
)

func appendDocxBlocksBatched(ctx context.Context, api projectDocumentClient, docID feishu.ProjectDocumentID, blocks []*larkdocx.Block) error {
	for start := 0; start < len(blocks); start += maxDocxBlocksPerBatch {
		end := min(start+maxDocxBlocksPerBatch, len(blocks))
		if _, err := api.AppendDocumentBlocks(ctx, feishu.ProjectAppendDocumentBlocksRequest{
			DocumentID:    docID,
			ParentBlockID: string(docID),
			RevisionID:    -1,
			Index:         -1,
			ClientToken:   NewID("docblk"),
			Blocks:        blocks[start:end],
		}); err != nil {
			return err
		}
	}
	return nil
}

func splitDocParagraphs(content string) []string {
	content = strings.TrimSpace(content)
	if content == "" {
		return nil
	}
	raw := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n\n")
	out := make([]string, 0, len(raw))
	for _, p := range raw {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		for _, chunk := range splitParagraphByMaxRunes(p, maxDocxTextRunRunes) {
			out = append(out, chunk)
		}
	}
	return out
}

func splitParagraphByMaxRunes(p string, maxRunes int) []string {
	runes := []rune(p)
	if maxRunes <= 0 || len(runes) <= maxRunes {
		return []string{p}
	}
	var parts []string
	for len(runes) > maxRunes {
		cut := maxRunes
		for i := maxRunes; i > maxRunes*3/4; i-- {
			if runes[i-1] == '\n' {
				cut = i
				break
			}
		}
		if chunk := strings.TrimSpace(string(runes[:cut])); chunk != "" {
			parts = append(parts, chunk)
		}
		runes = []rune(strings.TrimLeft(string(runes[cut:]), "\n"))
	}
	if tail := strings.TrimSpace(string(runes)); tail != "" {
		parts = append(parts, tail)
	}
	return parts
}

func buildDocxParagraphBlocks(content string) []*larkdocx.Block {
	return buildDocxBlocksFromParagraphs(splitDocParagraphs(content))
}

func buildDocxBlocksFromParagraphs(paragraphs []string) []*larkdocx.Block {
	if len(paragraphs) == 0 {
		return nil
	}
	blocks := make([]*larkdocx.Block, 0, len(paragraphs))
	textBlockType := 2
	for _, p := range paragraphs {
		line := strings.TrimSpace(p)
		if line == "" {
			continue
		}
		blocks = append(blocks, &larkdocx.Block{
			BlockType: &textBlockType,
			Text: &larkdocx.Text{
				Elements: []*larkdocx.TextElement{{
					TextRun: &larkdocx.TextRun{
						Content: &line,
					},
				}},
			},
		})
	}
	return blocks
}
