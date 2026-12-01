package relayruntime

import (
	"strings"
	"unicode"
)

func splitWindowsCommandLine(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var args []string
	var cur strings.Builder
	inQuote := false
	hasToken := false
	backslashes := 0

	flushBackslashes := func(n int) {
		for i := 0; i < n; i++ {
			cur.WriteByte('\\')
		}
		if n > 0 {
			hasToken = true
		}
	}

	for _, r := range raw {
		if r == '\\' {
			backslashes++
			hasToken = true
			continue
		}
		if r == '"' {
			flushBackslashes(backslashes / 2)
			odd := backslashes%2 == 1
			backslashes = 0
			if odd {
				cur.WriteByte('"')
				hasToken = true
				continue
			}
			inQuote = !inQuote
			hasToken = true
			continue
		}
		if backslashes > 0 {
			flushBackslashes(backslashes)
			backslashes = 0
		}
		if !inQuote && unicode.IsSpace(r) {
			if hasToken {
				args = append(args, cur.String())
				cur.Reset()
				hasToken = false
			}
			continue
		}
		cur.WriteRune(r)
		hasToken = true
	}
	if backslashes > 0 {
		flushBackslashes(backslashes)
	}
	if hasToken {
		args = append(args, cur.String())
	}
	return args
}
