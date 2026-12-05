package feishu

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestProjectChatAnnouncementReadAndReplace(t *testing.T) {
	var seen []string
	var lastDelete map[string]any
	var lastCreate map[string]any

	api := projectChatTestAPI(t, func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path)
		switch r.Method + " " + r.URL.Path {
		case "GET /open-apis/docx/v1/chats/oc_proj/announcement":
			_, _ = fmt.Fprint(w, `{"code":0,"data":{"revision_id":7,"update_time":1700000100,"announcement_type":"docx"}}`)
		case "GET /open-apis/docx/v1/chats/oc_proj/announcement/blocks":
			_, _ = fmt.Fprint(w, `{"code":0,"data":{"has_more":false,"items":[{"block_id":"oc_proj","block_type":1},{"block_id":"b1","block_type":4,"heading2":{"elements":[{"text_run":{"content":"协作原则"}}]}},{"block_id":"b2","block_type":12,"bullet":{"elements":[{"text_run":{"content":"小改动直接做完交付"}}]}},{"block_id":"b3","block_type":2,"text":{"elements":[{"text_run":{"content":"Git: repo/main"}}]}}]}}`)
		case "GET /open-apis/docx/v1/chats/oc_proj/announcement/blocks/oc_proj/children":
			_, _ = fmt.Fprint(w, `{"code":0,"data":{"has_more":false,"items":[{"block_id":"b1"},{"block_id":"b2"}]}}`)
		case "DELETE /open-apis/docx/v1/chats/oc_proj/announcement/blocks/oc_proj/children/batch_delete":
			lastDelete = projectReadJSON(t, r)
			_, _ = fmt.Fprint(w, `{"code":0,"data":{"revision_id":8}}`)
		case "POST /open-apis/docx/v1/chats/oc_proj/announcement/blocks/oc_proj/children":
			lastCreate = projectReadJSON(t, r)
			_, _ = fmt.Fprint(w, `{"code":0,"data":{"revision_id":9,"children":[{"block_id":"n1"}]}}`)
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	})

	ann, err := api.ReadChatAnnouncementText(context.Background(), "oc_proj")
	if err != nil {
		t.Fatalf("ReadChatAnnouncementText: %v", err)
	}
	if ann.RevisionID != 7 || ann.BlockCount != 3 {
		t.Fatalf("unexpected announcement meta: %+v", ann)
	}
	wantText := "## 协作原则\n- 小改动直接做完交付\nGit: repo/main"
	if ann.Content != wantText {
		t.Fatalf("content = %q, want %q", ann.Content, wantText)
	}

	newRev, err := api.ReplaceChatAnnouncement(context.Background(), "oc_proj", "# 项目手册\n## 协作原则\n- 仅最终交付发卡")
	if err != nil {
		t.Fatalf("ReplaceChatAnnouncement: %v", err)
	}
	if newRev != 9 {
		t.Fatalf("newRev = %d, want 9", newRev)
	}
	if lastDelete["start_index"] != float64(0) || lastDelete["end_index"] != float64(2) {
		t.Fatalf("unexpected batch_delete body: %#v", lastDelete)
	}
	children, _ := lastCreate["children"].([]any)
	if len(children) != 3 {
		t.Fatalf("created children count = %d, want 3 (%#v)", len(children), lastCreate)
	}
	if !strings.Contains(strings.Join(seen, ","), "batch_delete") {
		t.Fatalf("expected batch_delete call, seen=%v", seen)
	}
}

func TestProjectChatAnnouncementSkipsDeleteWhenEmpty(t *testing.T) {
	var seen []string
	api := projectChatTestAPI(t, func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path)
		switch r.Method + " " + r.URL.Path {
		case "GET /open-apis/docx/v1/chats/oc_proj/announcement":
			_, _ = fmt.Fprint(w, `{"code":0,"data":{"revision_id":1,"announcement_type":"docx"}}`)
		case "GET /open-apis/docx/v1/chats/oc_proj/announcement/blocks/oc_proj/children":
			_, _ = fmt.Fprint(w, `{"code":0,"data":{"has_more":false,"items":[]}}`)
		case "POST /open-apis/docx/v1/chats/oc_proj/announcement/blocks/oc_proj/children":
			_, _ = fmt.Fprint(w, `{"code":0,"data":{"revision_id":2,"children":[]}}`)
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	})

	rev, err := api.ReplaceChatAnnouncement(context.Background(), "oc_proj", "hello")
	if err != nil || rev != 2 {
		t.Fatalf("ReplaceChatAnnouncement empty: rev=%d err=%v", rev, err)
	}
	for _, s := range seen {
		if strings.Contains(s, "batch_delete") {
			t.Fatalf("should not call batch_delete when empty: %v", seen)
		}
	}
}
