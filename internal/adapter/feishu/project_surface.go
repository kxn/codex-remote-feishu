package feishu

import (
	"context"
	"fmt"
	"strings"

	lark "github.com/larksuite/oapi-sdk-go/v3"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
)

// ProjectChatTab represents a custom tab attached to a Feishu group chat.
type ProjectChatTab struct {
	TabID   string `json:"tabId"`
	TabName string `json:"tabName"`
	TabType string `json:"tabType"`
	DocURL  string `json:"docUrl,omitempty"`
	URL     string `json:"url,omitempty"`
}

// PutTopNotice pins the specified message to the top bar of a Feishu group chat.
func (a *ProjectChatAPI) PutTopNotice(ctx context.Context, chatID, messageID string) error {
	if a == nil || a.broker == nil {
		return fmt.Errorf("project chat api not configured")
	}
	chatID = strings.TrimSpace(chatID)
	messageID = strings.TrimSpace(messageID)
	if err := projectChatID(chatID); err != nil {
		return err
	}
	if messageID == "" {
		return fmt.Errorf("missing message id")
	}
	const api = "im.v1.chat.top_notice.put"
	actionType := "1"
	_, err := DoSDK(ctx, a.broker, a.callSpec(api, chatID, false), func(callCtx context.Context, c *lark.Client) (*larkim.PutTopNoticeChatTopNoticeResp, error) {
		resp, err := c.Im.V1.ChatTopNotice.PutTopNotice(callCtx, larkim.NewPutTopNoticeChatTopNoticeReqBuilder().
			ChatId(chatID).
			Body(&larkim.PutTopNoticeChatTopNoticeReqBody{
				ChatTopNotice: []*larkim.ChatTopNotice{{
					ActionType: &actionType,
					MessageId:  &messageID,
				}},
			}).
			Build())
		return checkSDKResp(api, resp, err)
	})
	return err
}

// DeleteTopNotice removes the pinned top notice from a Feishu group chat.
func (a *ProjectChatAPI) DeleteTopNotice(ctx context.Context, chatID string) error {
	if a == nil || a.broker == nil {
		return fmt.Errorf("project chat api not configured")
	}
	chatID = strings.TrimSpace(chatID)
	if err := projectChatID(chatID); err != nil {
		return err
	}
	const api = "im.v1.chat.top_notice.delete"
	_, err := DoSDK(ctx, a.broker, a.callSpec(api, chatID, false), func(callCtx context.Context, c *lark.Client) (*larkim.DeleteTopNoticeChatTopNoticeResp, error) {
		resp, err := c.Im.V1.ChatTopNotice.DeleteTopNotice(callCtx, larkim.NewDeleteTopNoticeChatTopNoticeReqBuilder().
			ChatId(chatID).
			Build())
		return checkSDKResp(api, resp, err)
	})
	return err
}

// ListChatTabs lists the current custom tabs configured on a Feishu group chat.
func (a *ProjectChatAPI) ListChatTabs(ctx context.Context, chatID string) ([]ProjectChatTab, error) {
	if a == nil || a.broker == nil {
		return nil, fmt.Errorf("project chat api not configured")
	}
	chatID = strings.TrimSpace(chatID)
	if err := projectChatID(chatID); err != nil {
		return nil, err
	}
	const api = "im.v1.chat.tab.list_tabs"
	resp, err := DoSDK(ctx, a.broker, a.callSpec(api, chatID, true), func(callCtx context.Context, c *lark.Client) (*larkim.ListTabsChatTabResp, error) {
		resp, err := c.Im.V1.ChatTab.ListTabs(callCtx, larkim.NewListTabsChatTabReqBuilder().
			ChatId(chatID).
			Build())
		return checkSDKResp(api, resp, err)
	})
	if err != nil {
		return nil, err
	}
	if resp.Data == nil {
		return nil, nil
	}
	return convertProjectChatTabs(resp.Data.ChatTabs), nil
}

// CreateDocChatTab attaches a Feishu cloud document URL as a group chat tab.
func (a *ProjectChatAPI) CreateDocChatTab(ctx context.Context, chatID, tabName, docURL string) (ProjectChatTab, error) {
	if a == nil || a.broker == nil {
		return ProjectChatTab{}, fmt.Errorf("project chat api not configured")
	}
	chatID = strings.TrimSpace(chatID)
	tabName = strings.TrimSpace(tabName)
	docURL = strings.TrimSpace(docURL)
	if err := projectChatID(chatID); err != nil {
		return ProjectChatTab{}, err
	}
	if tabName == "" || docURL == "" {
		return ProjectChatTab{}, fmt.Errorf("missing tab name or doc url")
	}
	const api = "im.v1.chat.tab.create"
	tab := buildDocChatTabPayload("", tabName, docURL)
	resp, err := DoSDK(ctx, a.broker, a.callSpec(api, chatID, false), func(callCtx context.Context, c *lark.Client) (*larkim.CreateChatTabResp, error) {
		resp, err := c.Im.V1.ChatTab.Create(callCtx, larkim.NewCreateChatTabReqBuilder().
			ChatId(chatID).
			Body(&larkim.CreateChatTabReqBody{
				ChatTabs: []*larkim.ChatTab{tab},
			}).
			Build())
		return checkSDKResp(api, resp, err)
	})
	if err != nil {
		return ProjectChatTab{}, err
	}
	if resp.Data == nil {
		return ProjectChatTab{TabName: tabName, TabType: "doc", DocURL: docURL}, nil
	}
	tabs := convertProjectChatTabs(resp.Data.ChatTabs)
	if len(tabs) > 0 {
		for _, item := range tabs {
			if item.DocURL == docURL || item.TabName == tabName {
				return item, nil
			}
		}
		return tabs[len(tabs)-1], nil
	}
	return ProjectChatTab{TabName: tabName, TabType: "doc", DocURL: docURL}, nil
}

// UpdateDocChatTab updates an existing group doc tab name and/or target URL.
func (a *ProjectChatAPI) UpdateDocChatTab(ctx context.Context, chatID, tabID, tabName, docURL string) (ProjectChatTab, error) {
	if a == nil || a.broker == nil {
		return ProjectChatTab{}, fmt.Errorf("project chat api not configured")
	}
	chatID = strings.TrimSpace(chatID)
	tabID = strings.TrimSpace(tabID)
	tabName = strings.TrimSpace(tabName)
	docURL = strings.TrimSpace(docURL)
	if err := projectChatID(chatID); err != nil {
		return ProjectChatTab{}, err
	}
	if tabID == "" || tabName == "" || docURL == "" {
		return ProjectChatTab{}, fmt.Errorf("missing tab id, tab name, or doc url")
	}
	const api = "im.v1.chat.tab.update_tabs"
	tab := buildDocChatTabPayload(tabID, tabName, docURL)
	resp, err := DoSDK(ctx, a.broker, a.callSpec(api, chatID, false), func(callCtx context.Context, c *lark.Client) (*larkim.UpdateTabsChatTabResp, error) {
		resp, err := c.Im.V1.ChatTab.UpdateTabs(callCtx, larkim.NewUpdateTabsChatTabReqBuilder().
			ChatId(chatID).
			Body(&larkim.UpdateTabsChatTabReqBody{
				ChatTabs: []*larkim.ChatTab{tab},
			}).
			Build())
		return checkSDKResp(api, resp, err)
	})
	if err != nil {
		return ProjectChatTab{}, err
	}
	if resp.Data == nil {
		return ProjectChatTab{TabID: tabID, TabName: tabName, TabType: "doc", DocURL: docURL}, nil
	}
	tabs := convertProjectChatTabs(resp.Data.ChatTabs)
	for _, item := range tabs {
		if item.TabID == tabID {
			return item, nil
		}
	}
	if len(tabs) > 0 {
		return tabs[0], nil
	}
	return ProjectChatTab{TabID: tabID, TabName: tabName, TabType: "doc", DocURL: docURL}, nil
}

func buildDocChatTabPayload(tabID, tabName, docURL string) *larkim.ChatTab {
	tabType := "doc"
	tab := &larkim.ChatTab{
		TabName: &tabName,
		TabType: &tabType,
		TabContent: &larkim.ChatTabContent{
			Doc: &docURL,
		},
	}
	if tabID != "" {
		tab.TabId = &tabID
	}
	return tab
}

func convertProjectChatTabs(items []*larkim.ChatTab) []ProjectChatTab {
	out := make([]ProjectChatTab, 0, len(items))
	for _, item := range items {
		if item == nil {
			continue
		}
		tab := ProjectChatTab{
			TabID:   strings.TrimSpace(scopeStringValue(item.TabId)),
			TabName: strings.TrimSpace(scopeStringValue(item.TabName)),
			TabType: strings.TrimSpace(scopeStringValue(item.TabType)),
		}
		if item.TabContent != nil {
			tab.DocURL = strings.TrimSpace(scopeStringValue(item.TabContent.Doc))
			tab.URL = strings.TrimSpace(scopeStringValue(item.TabContent.Url))
		}
		out = append(out, tab)
	}
	return out
}
