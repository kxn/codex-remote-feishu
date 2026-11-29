package modelcard

import (
	"regexp"
	"strings"
)

var (
	trailingTagSuffixes = []string{":thinking", ":free", ":beta", ":extended", ":online", ":latest"}
	dateStampSuffixRe   = regexp.MustCompile(`[-_]\d{8}$`)
)

// NormalizeSlug extracts the canonical model identifier for Model Card matching
// by stripping reverse-proxy group/channel prefixes (e.g. "group/", "vip:"),
// routing tags (e.g. ":thinking", "[1m]"), and 8-digit release date stamps.
// Callers must never mutate the original user-configured model name sent upstream.
func NormalizeSlug(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	if slash := strings.LastIndex(s, "/"); slash >= 0 {
		s = strings.TrimSpace(s[slash+1:])
	}
	for {
		trimmed := strings.TrimSpace(strings.TrimSuffix(s, "[1m]"))
		changed := trimmed != s
		s = trimmed
		for _, suffix := range trailingTagSuffixes {
			if strings.HasSuffix(s, suffix) {
				s = strings.TrimSpace(strings.TrimSuffix(s, suffix))
				changed = true
			}
		}
		if !changed {
			break
		}
	}
	if colon := strings.LastIndex(s, ":"); colon >= 0 {
		s = strings.TrimSpace(s[colon+1:])
	}
	s = strings.TrimSpace(dateStampSuffixRe.ReplaceAllString(s, ""))
	return s
}

// LookupInSnapshot matches rawModel against snap using exact ID -> alias ->
// longest family prefix order.
func LookupInSnapshot(snap Snapshot, rawModel string) LookupResult {
	norm := NormalizeSlug(rawModel)
	if norm == "" {
		return LookupResult{}
	}

	for _, card := range snap.Cards {
		if strings.ToLower(strings.TrimSpace(card.ID)) == norm {
			return LookupResult{
				Matched:        true,
				MatchKind:      "exact",
				NormalizedSlug: norm,
				Card:           cloneCard(card),
			}
		}
	}

	for _, card := range snap.Cards {
		for _, alias := range card.Aliases {
			if strings.ToLower(strings.TrimSpace(alias)) == norm {
				return LookupResult{
					Matched:        true,
					MatchKind:      "alias",
					NormalizedSlug: norm,
					Card:           cloneCard(card),
				}
			}
		}
	}

	bestLen := -1
	var bestCard Card
	found := false
	for _, card := range snap.Cards {
		for _, prefix := range card.Prefixes {
			p := strings.ToLower(strings.TrimSpace(prefix))
			if p == "" {
				continue
			}
			if strings.HasPrefix(norm, p) && len(p) > bestLen {
				bestLen = len(p)
				bestCard = card
				found = true
			}
		}
	}
	if found {
		return LookupResult{
			Matched:        true,
			MatchKind:      "family",
			NormalizedSlug: norm,
			Card:           cloneCard(bestCard),
		}
	}

	return LookupResult{
		Matched:        false,
		NormalizedSlug: norm,
	}
}

func cloneCard(c Card) Card {
	c.Aliases = append([]string(nil), c.Aliases...)
	c.Prefixes = append([]string(nil), c.Prefixes...)
	c.ReasoningEfforts = append([]string(nil), c.ReasoningEfforts...)
	return c
}
