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

type FeishuDocDeliverer struct {
	lookupAPI func(gatewayID string) (*feishu.ProjectDocumentAPI, error)
}

func NewFeishuDocDeliverer(lookupAPI func(gatewayID string) (*feishu.ProjectDocumentAPI, error)) *FeishuDocDeliverer {
	return &FeishuDocDeliverer{lookupAPI: lookupAPI}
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
		if _, err := api.AppendDocumentBlocks(ctx, feishu.ProjectAppendDocumentBlocksRequest{
			DocumentID:    docID,
			ParentBlockID: string(docID),
			RevisionID:    -1,
			Index:         -1,
			ClientToken:   NewID("docblk"),
			Blocks:        blocks,
		}); err != nil {
			return DocPublishResult{}, err
		}
	}

	return DocPublishResult{
		DocToken:    string(docID),
		ExternalURL: externalURL,
	}, nil
}

func buildDocxParagraphBlocks(content string) []*larkdocx.Block {
	content = strings.TrimSpace(content)
	if content == "" {
		return nil
	}
	paragraphs := strings.Split(content, "\n\n")
	blocks := make([]*larkdocx.Block, 0, len(paragraphs))
	textBlockType := 2
	for _, p := range paragraphs {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		line := p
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
