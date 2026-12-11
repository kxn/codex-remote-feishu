package debuglog

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

var (
	rawBearerTokenRe = regexp.MustCompile(`(?i)(Bearer\s+)[A-Za-z0-9._\-]{8,}`)
	rawNodeSecretRe  = regexp.MustCompile(`(?i)(X-Node-Secret\s*:\s*)[^\s"']+`)
)

func redactBearerTokens(s string) string {
	out := rawBearerTokenRe.ReplaceAllString(s, "${1}[REDACTED]")
	out = rawNodeSecretRe.ReplaceAllString(out, "${1}[REDACTED]")
	return out
}

type RawRecord struct {
	Timestamp    time.Time       `json:"ts"`
	Component    string          `json:"component"`
	PID          int             `json:"pid,omitempty"`
	InstanceID   string          `json:"instanceId,omitempty"`
	Channel      string          `json:"channel"`
	Direction    string          `json:"direction"`
	EnvelopeType string          `json:"envelopeType,omitempty"`
	CommandID    string          `json:"commandId,omitempty"`
	Frame        json.RawMessage `json:"frame,omitempty"`
	Text         string          `json:"text,omitempty"`
}

type RawEntry struct {
	InstanceID   string
	Channel      string
	Direction    string
	EnvelopeType string
	CommandID    string
	Frame        []byte
}

const DefaultRawLogMaxBytes int64 = 50 * 1024 * 1024

type RawLogger struct {
	component  string
	instanceID string
	pid        int
	path       string
	maxBytes   int64

	mu      sync.Mutex
	file    *os.File
	written int64
}

func OpenRaw(path, component, instanceID string, pid int) (*RawLogger, error) {
	return OpenRawWithMaxBytes(path, component, instanceID, pid, DefaultRawLogMaxBytes)
}

// OpenRawWithMaxBytes opens a RawLogger that rotates `path` to `path + ".1"` once maxBytes is reached.
func OpenRawWithMaxBytes(path, component, instanceID string, pid int, maxBytes int64) (*RawLogger, error) {
	if strings.TrimSpace(path) == "" {
		return nil, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	var size int64
	if info, statErr := file.Stat(); statErr == nil {
		size = info.Size()
	}
	return &RawLogger{
		component:  component,
		instanceID: instanceID,
		pid:        pid,
		path:       path,
		maxBytes:   maxBytes,
		file:       file,
		written:    size,
	}, nil
}

func (l *RawLogger) Close() error {
	if l == nil || l.file == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	err := l.file.Close()
	l.file = nil
	return err
}

func (l *RawLogger) Log(entry RawEntry) {
	if l == nil || l.file == nil {
		return
	}
	record := RawRecord{
		Timestamp:    time.Now().UTC(),
		Component:    l.component,
		PID:          l.pid,
		InstanceID:   chooseFirstNonEmpty(entry.InstanceID, l.instanceID),
		Channel:      entry.Channel,
		Direction:    entry.Direction,
		EnvelopeType: entry.EnvelopeType,
		CommandID:    entry.CommandID,
	}
	frame := bytesTrimSpace(entry.Frame)
	if len(frame) > 0 {
		if json.Valid(frame) {
			record.Frame = redactRawJSONFrame(frame)
		} else {
			record.Text = redactBearerTokens(string(frame))
		}
	}

	payload, err := json.Marshal(record)
	if err != nil {
		return
	}
	payload = append(payload, '\n')

	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return
	}
	if l.maxBytes > 0 && l.written+int64(len(payload)) > l.maxBytes && l.written > 0 && l.path != "" {
		l.rotateLocked()
	}
	if l.file == nil {
		return
	}
	if n, writeErr := l.file.Write(payload); writeErr == nil {
		l.written += int64(n)
	}
}

func (l *RawLogger) rotateLocked() {
	_ = l.file.Close()
	l.file = nil
	_ = os.Rename(l.path, l.path+".1")
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	l.file = f
	l.written = 0
}

func bytesTrimSpace(raw []byte) []byte {
	start := 0
	for start < len(raw) {
		switch raw[start] {
		case ' ', '\t', '\r', '\n':
			start++
		default:
			goto trimEnd
		}
	}
trimEnd:
	end := len(raw)
	for end > start {
		switch raw[end-1] {
		case ' ', '\t', '\r', '\n':
			end--
		default:
			return raw[start:end]
		}
	}
	return raw[start:end]
}

func redactRawJSONFrame(frame []byte) json.RawMessage {
	var payload any
	if err := json.Unmarshal(frame, &payload); err != nil {
		return json.RawMessage(frame)
	}
	redacted, err := json.Marshal(redactRawJSONValue(payload))
	if err != nil {
		return json.RawMessage(frame)
	}
	return json.RawMessage(redacted)
}

func redactRawJSONValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		name := ""
		if rawName, ok := typed["name"].(string); ok {
			name = rawName
		}
		for key, item := range typed {
			if key == "value" && isSensitiveRawField(name) {
				out[key] = "<redacted>"
				continue
			}
			if isSensitiveRawField(key) {
				out[key] = "<redacted>"
				continue
			}
			out[key] = redactRawJSONValue(item)
		}
		return out
	case []any:
		out := make([]any, 0, len(typed))
		for _, item := range typed {
			out = append(out, redactRawJSONValue(item))
		}
		return out
	case string:
		return redactBearerTokens(typed)
	default:
		return value
	}
}

func isTokenUsageMetricField(normalized string) bool {
	switch normalized {
	case "inputtokens", "outputtokens", "cachedinputtokens", "cachedreadtokens",
		"cachedwritetokens", "cachewriteinputtokens", "thoughttokens", "reasoningoutputtokens",
		"totaltokens", "tokenusage", "totaltokenusage", "lasttokenusage", "tokencount",
		"contexttokens", "maxoutputtokens", "modelautocompacttokenlimit", "autocompacttokenlimit",
		"prompttokens", "completiontokens":
		return true
	default:
		return false
	}
}

func isSensitiveRawField(name string) bool {
	normalized := strings.ToLower(strings.TrimSpace(name))
	normalized = strings.NewReplacer("_", "", "-", "", " ", "", ".", "").Replace(normalized)
	if isTokenUsageMetricField(normalized) {
		return false
	}
	if normalized == "key" || normalized == "authorization" || normalized == "proxyauthorization" {
		return true
	}
	for _, marker := range []string{"token", "secret", "password", "credential", "apikey", "bearer"} {
		if strings.Contains(normalized, marker) {
			return true
		}
	}
	return false
}

func chooseFirstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}
