package team

import (
	"fmt"
	"sort"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/control"
)

// FormatMessageEnvelope formats a TeamMessage in compact Raft RFC-5424 structured XML-like form.
func FormatMessageEnvelope(m TeamMessage) string {
	sender := m.SenderType + ":" + m.SenderID
	if strings.TrimSpace(m.SenderType) == "" {
		sender = m.SenderID
	}
	var attrs []string
	if m.Seq > 0 {
		attrs = append(attrs, fmt.Sprintf(`seq="%d"`, m.Seq))
	}
	if m.ShortID != "" {
		attrs = append(attrs, fmt.Sprintf(`id="%s"`, m.ShortID))
	}
	attrs = append(attrs,
		fmt.Sprintf(`target="%s"`, m.Target),
		fmt.Sprintf(`from="%s"`, sender),
	)
	if name := strings.TrimSpace(m.SenderName); name != "" {
		attrs = append(attrs, fmt.Sprintf(`name="%s"`, strings.ReplaceAll(name, `"`, `'`)))
	}
	if !m.CreatedAt.IsZero() {
		attrs = append(attrs, fmt.Sprintf(`ts="%s"`, m.CreatedAt.UTC().Format("2006-01-02T15:04:05Z")))
	}
	kind := m.Kind
	if kind == "" {
		kind = "chat"
	}
	attrs = append(attrs, fmt.Sprintf(`kind="%s"`, kind))
	if m.FeishuMsgID != "" {
		attrs = append(attrs, fmt.Sprintf(`feishu="%s"`, m.FeishuMsgID))
	}
	if m.TaskID != "" {
		attrs = append(attrs, fmt.Sprintf(`task="%s"`, m.TaskID))
	}
	return fmt.Sprintf("<msg %s>\n%s\n</msg>", strings.Join(attrs, " "), strings.TrimSpace(m.Body))
}

func FormatUnreadDigest(summaries []UnreadTargetSummary) string {
	if len(summaries) == 0 {
		return "(当前没有未读消息)"
	}
	var b strings.Builder
	for _, s := range summaries {
		followTag := "following"
		if !s.Following {
			followTag = "unfollowed"
		}
		fmt.Fprintf(&b, "- %s: %d 条未读 (chat=%d, system=%d, latest=%s, %s) -> `teamctl msg read --target %s`\n",
			s.Target, s.UnreadCount, s.ChatCount, s.SystemCount, s.LatestShortID, followTag, s.Target)
	}
	return strings.TrimSpace(b.String())
}

// MentionedRoleIDs extracts explicitly mentioned role IDs (@role_id or @RoleName)
// sorted deterministically, preferring longer role names first.
func MentionedRoleIDs(text string, roles []Role) []string {
	text = strings.TrimSpace(text)
	if text == "" || len(roles) == 0 {
		return nil
	}
	lowerText := strings.ToLower(text)
	candidates := append([]Role(nil), roles...)
	sort.SliceStable(candidates, func(i, j int) bool {
		li := len([]rune(candidates[i].Name)) + len(candidates[i].ID)
		lj := len([]rune(candidates[j].Name)) + len(candidates[j].ID)
		return li > lj
	})
	seen := map[string]bool{}
	var out []string
	for _, r := range candidates {
		if seen[r.ID] {
			continue
		}
		if hasMentionToken(lowerText, strings.ToLower(r.ID)) ||
			(strings.TrimSpace(r.Name) != "" && hasMentionToken(lowerText, strings.ToLower(strings.TrimSpace(r.Name)))) {
			seen[r.ID] = true
			out = append(out, r.ID)
		}
	}
	return out
}

func hasMentionToken(lowerText, token string) bool {
	if token == "" {
		return false
	}
	needle := "@" + token
	idx := 0
	for {
		pos := strings.Index(lowerText[idx:], needle)
		if pos < 0 {
			return false
		}
		end := idx + pos + len(needle)
		if end == len(lowerText) {
			return true
		}
		next := lowerText[end]
		if !((next >= 'a' && next <= 'z') || (next >= '0' && next <= '9') || next == '_' || next == '-') {
			return true
		}
		idx = end
	}
}

func stripLeadingMentionLabelsForAction(text string, inbound *control.ActionInboundMeta) string {
	rest := strings.TrimSpace(text)
	var labels []string
	if inbound != nil && len(inbound.MentionedLabels) > 0 {
		seen := map[string]struct{}{}
		for _, raw := range inbound.MentionedLabels {
			label := strings.TrimSpace(raw)
			if label == "" {
				continue
			}
			if !strings.HasPrefix(label, "@") {
				label = "@" + label
			}
			lower := strings.ToLower(label)
			if _, ok := seen[lower]; ok {
				continue
			}
			seen[lower] = struct{}{}
			labels = append(labels, label)
		}
		sort.SliceStable(labels, func(i, j int) bool {
			return len([]rune(labels[i])) > len([]rune(labels[j]))
		})
	}
	for strings.HasPrefix(rest, "@") {
		matched := false
		for _, label := range labels {
			if len(rest) >= len(label) && strings.EqualFold(rest[:len(label)], label) {
				if len(rest) == len(label) || strings.IndexAny(rest[len(label):len(label)+1], " \t\r\n") == 0 {
					rest = strings.TrimSpace(rest[len(label):])
					matched = true
					break
				}
			}
		}
		if matched {
			continue
		}
		idx := strings.IndexAny(rest, " \t\r\n")
		if idx < 0 {
			return ""
		}
		rest = strings.TrimSpace(rest[idx+1:])
	}
	return rest
}
