package feishu

import (
	"context"
	"fmt"
	"net/http"
	"testing"
)

func TestProjectSurfaceTopNoticeAndDocChatTab(t *testing.T) {
	var seenPaths []string
	var lastPutNotice map[string]any
	var lastTabBody map[string]any

	api := projectChatTestAPI(t, func(w http.ResponseWriter, r *http.Request) {
		seenPaths = append(seenPaths, r.Method+" "+r.URL.Path)
		switch r.Method + " " + r.URL.Path {
		case "POST /open-apis/im/v1/chats/oc_proj/top_notice/put_top_notice":
			lastPutNotice = projectReadJSON(t, r)
			_, _ = fmt.Fprint(w, `{"code":0,"msg":"ok"}`)
		case "POST /open-apis/im/v1/chats/oc_proj/top_notice/delete_top_notice":
			_, _ = fmt.Fprint(w, `{"code":0,"msg":"ok"}`)
		case "POST /open-apis/im/v1/chats/oc_proj/chat_tabs":
			lastTabBody = projectReadJSON(t, r)
			_, _ = fmt.Fprint(w, `{"code":0,"data":{"chat_tabs":[{"tab_id":"tab_doc_1","tab_name":"项目方案","tab_type":"doc","tab_content":{"doc":"https://example.feishu.cn/docx/abc"}}]}}`)
		case "POST /open-apis/im/v1/chats/oc_proj/chat_tabs/update_tabs":
			lastTabBody = projectReadJSON(t, r)
			_, _ = fmt.Fprint(w, `{"code":0,"data":{"chat_tabs":[{"tab_id":"tab_doc_1","tab_name":"项目方案 v2","tab_type":"doc","tab_content":{"doc":"https://example.feishu.cn/docx/abc"}}]}}`)
		case "GET /open-apis/im/v1/chats/oc_proj/chat_tabs/list_tabs":
			_, _ = fmt.Fprint(w, `{"code":0,"data":{"chat_tabs":[{"tab_id":"tab_doc_1","tab_name":"项目方案 v2","tab_type":"doc","tab_content":{"doc":"https://example.feishu.cn/docx/abc"}}]}}`)
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	})

	if err := api.PutTopNotice(context.Background(), "oc_proj", "om_status_1"); err != nil {
		t.Fatalf("PutTopNotice: %v", err)
	}
	items, _ := lastPutNotice["chat_top_notice"].([]any)
	if len(items) != 1 {
		t.Fatalf("chat_top_notice = %#v", lastPutNotice)
	}
	first := items[0].(map[string]any)
	if first["action_type"] != "1" || first["message_id"] != "om_status_1" {
		t.Fatalf("top_notice item = %#v", first)
	}

	if err := api.DeleteTopNotice(context.Background(), "oc_proj"); err != nil {
		t.Fatalf("DeleteTopNotice: %v", err)
	}

	created, err := api.CreateDocChatTab(context.Background(), "oc_proj", "项目方案", "https://example.feishu.cn/docx/abc")
	if err != nil {
		t.Fatalf("CreateDocChatTab: %v", err)
	}
	if created.TabID != "tab_doc_1" || created.DocURL != "https://example.feishu.cn/docx/abc" {
		t.Fatalf("created tab = %#v", created)
	}

	updated, err := api.UpdateDocChatTab(context.Background(), "oc_proj", "tab_doc_1", "项目方案 v2", "https://example.feishu.cn/docx/abc")
	if err != nil {
		t.Fatalf("UpdateDocChatTab: %v", err)
	}
	if updated.TabID != "tab_doc_1" || updated.TabName != "项目方案 v2" {
		t.Fatalf("updated tab = %#v", updated)
	}
	tabList, _ := lastTabBody["chat_tabs"].([]any)
	if len(tabList) != 1 || tabList[0].(map[string]any)["tab_id"] != "tab_doc_1" {
		t.Fatalf("update_tabs body = %#v", lastTabBody)
	}

	listed, err := api.ListChatTabs(context.Background(), "oc_proj")
	if err != nil {
		t.Fatalf("ListChatTabs: %v", err)
	}
	if len(listed) != 1 || listed[0].TabID != "tab_doc_1" {
		t.Fatalf("listed tabs = %#v", listed)
	}
	if len(seenPaths) != 5 {
		t.Fatalf("seenPaths = %#v", seenPaths)
	}
}

func TestProjectSurfacePropagatesPermissionDenied(t *testing.T) {
	api := projectChatTestAPI(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"code":232014,"msg":"only chat owner can pin notice"}`)
	})
	err := api.PutTopNotice(context.Background(), "oc_proj", "om_status_1")
	if err == nil {
		t.Fatal("expected API error on 232014")
	}
}
