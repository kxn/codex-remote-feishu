package team

import (
	"fmt"
	"unicode/utf8"
)

const (
	// DefaultMsgReadMaxBytes caps `teamctl msg read` compact output so bulk
	// channel reads cannot flood a model's context window with >100 KB dumps.
	DefaultMsgReadMaxBytes = 16 * 1024
	maxSingleEnvelopeBytes = 4096
)

func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func formatTruncatedEnvelope(m TeamMessage, limitBytes int) string {
	env := FormatMessageEnvelope(m)
	if limitBytes <= 0 || len(env) <= limitBytes {
		return env
	}
	ref := m.ShortID
	if ref == "" {
		ref = m.ID
	}
	suffix := fmt.Sprintf("\n... [内容过长已截断，完整正文请查 `teamctl msg read --around %s --full`]", ref)
	budget := limitBytes - len(suffix)
	if budget < 64 {
		budget = limitBytes
		suffix = "..."
	}
	return truncateUTF8Bytes(env, budget) + suffix
}

// applyMsgReadEnvelopeBudget caps serialized envelopes to maxBytes. Passing
// maxBytes <= 0 disables truncation (--full or --max-bytes 0).
func applyMsgReadEnvelopeBudget(msgs []TeamMessage, maxBytes int) (envelopes []string, truncated bool, omittedCount int) {
	envelopes = make([]string, 0, len(msgs))
	if len(msgs) == 0 {
		return envelopes, false, 0
	}
	if maxBytes <= 0 {
		for _, m := range msgs {
			envelopes = append(envelopes, FormatMessageEnvelope(m))
		}
		return envelopes, false, 0
	}
	used := 0
	for i, m := range msgs {
		remaining := maxBytes - used
		var env string
		if len(msgs) > 1 {
			perCap := maxSingleEnvelopeBytes
			if perCap > maxBytes {
				perCap = maxBytes
			}
			raw := FormatMessageEnvelope(m)
			if len(raw) > perCap {
				env = formatTruncatedEnvelope(m, perCap)
				truncated = true
			} else {
				env = raw
			}
		} else {
			env = FormatMessageEnvelope(m)
		}
		if i == 0 && len(env) > remaining {
			env = formatTruncatedEnvelope(m, remaining)
			truncated = true
		} else if i > 0 && len(env) > remaining {
			truncated = true
			omittedCount = len(msgs) - i
			break
		}
		envelopes = append(envelopes, env)
		used += len(env)
	}
	return envelopes, truncated, omittedCount
}
