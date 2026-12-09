package backendquota

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
)

type antigravityQuotaProvider struct{}

// NewAntigravityProvider constructs the Antigravity official subscription quota provider.
func NewAntigravityProvider() Provider {
	return antigravityQuotaProvider{}
}

func (antigravityQuotaProvider) Backend() agentproto.Backend {
	return agentproto.BackendAntigravity
}

func (antigravityQuotaProvider) RefreshMode() RefreshMode {
	return RefreshModeActiveOnly
}

func (antigravityQuotaProvider) CacheKey(_ Target, _ ProbeContext) string {
	return "antigravity"
}

func (antigravityQuotaProvider) Fetch(ctx context.Context, _ Target, pctx ProbeContext) (*agentproto.AccountQuotaSnapshot, error) {
	if pctx.ResolveAntigravityLaunch == nil {
		return nil, nil
	}
	binaryPath, env, ok := pctx.ResolveAntigravityLaunch(ctx)
	binaryPath = strings.TrimSpace(binaryPath)
	if !ok || binaryPath == "" {
		return nil, nil
	}

	workDir, err := os.MkdirTemp("", "codex-remote-agy-quota-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(workDir)

	cmd := execlaunch.CommandContextWithEnv(ctx, binaryPath, env, "usage", "--json")
	cmd.Dir = workDir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		combined := strings.ToLower(stdout.String() + "\n" + stderr.String() + "\n" + err.Error())
		if isUnsupportedOrUnauthenticatedAntigravityUsageOutput(combined) {
			return nil, nil
		}
		return nil, err
	}

	return ParseAntigravityUsageJSON(stdout.Bytes(), time.Now().UTC())
}

func isUnsupportedOrUnauthenticatedAntigravityUsageOutput(lowered string) bool {
	for _, needle := range []string{
		"unknown command",
		"unrecognized",
		"not logged in",
		"login required",
		"authentication required",
		"not authenticated",
		"api key",
	} {
		if strings.Contains(lowered, needle) {
			return true
		}
	}
	return false
}

type agyUsagePayload struct {
	Status  string `json:"status"`
	Command struct {
		Name string `json:"name"`
		Data struct {
			Groups []struct {
				Name    string `json:"name"`
				Buckets []struct {
					ID                string   `json:"id"`
					Name              string   `json:"name"`
					Window            string   `json:"window"`
					RemainingFraction *float64 `json:"remaining_fraction"`
					ResetTime         string   `json:"reset_time"`
				} `json:"buckets"`
			} `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

// ParseAntigravityUsageJSON parses `agy usage --json` output into the canonical quota snapshot.
func ParseAntigravityUsageJSON(raw []byte, observedAt time.Time) (*agentproto.AccountQuotaSnapshot, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil
	}
	var payload agyUsagePayload
	if err := json.Unmarshal(trimmed, &payload); err != nil {
		return nil, err
	}
	if !strings.EqualFold(strings.TrimSpace(payload.Status), "SUCCESS") {
		return nil, nil
	}
	if len(payload.Command.Data.Groups) == 0 {
		return nil, nil
	}

	groups := make([]agentproto.AccountQuotaGroup, 0, len(payload.Command.Data.Groups))
	for _, rawGrp := range payload.Command.Data.Groups {
		rawName := strings.TrimSpace(rawGrp.Name)
		groupID := compactAntigravityGroupID(rawName)
		groupName := compactAntigravityGroupName(rawName)
		windows := make([]agentproto.AccountQuotaWindow, 0, len(rawGrp.Buckets))
		for _, bucket := range rawGrp.Buckets {
			if bucket.RemainingFraction == nil {
				continue
			}
			winID, label, durationMins := antigravityWindowSpec(bucket.Window, bucket.ID)
			rem := (*bucket.RemainingFraction) * 100
			var resetsAt *time.Time
			if resetStr := strings.TrimSpace(bucket.ResetTime); resetStr != "" {
				if parsed, err := time.Parse(time.RFC3339, resetStr); err == nil {
					utc := parsed.UTC()
					resetsAt = &utc
				}
			}
			windows = append(windows, agentproto.AccountQuotaWindow{
				ID:                 winID,
				Label:              label,
				WindowDurationMins: durationMins,
				RemainingPercent:   &rem,
				ResetsAt:           resetsAt,
			})
		}
		if len(windows) == 0 {
			continue
		}
		sort.Slice(windows, func(i, j int) bool {
			if windows[i].WindowDurationMins != windows[j].WindowDurationMins {
				if windows[i].WindowDurationMins == 0 {
					return false
				}
				if windows[j].WindowDurationMins == 0 {
					return true
				}
				return windows[i].WindowDurationMins < windows[j].WindowDurationMins
			}
			return windows[i].ID < windows[j].ID
		})
		groups = append(groups, agentproto.AccountQuotaGroup{
			ID:      groupID,
			Name:    groupName,
			Windows: windows,
		})
	}
	if len(groups) == 0 {
		return nil, nil
	}

	return agentproto.NormalizeAccountQuotaSnapshot(&agentproto.AccountQuotaSnapshot{
		Backend:      agentproto.BackendAntigravity,
		OfficialPlan: true,
		AuthMode:     "google_oauth",
		Source:       agentproto.AccountQuotaSourceActive,
		ObservedAt:   observedAt,
		Groups:       groups,
	}), nil
}

func compactAntigravityGroupName(name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "gemini models":
		return "Gemini"
	case "claude and gpt models":
		return "Claude/GPT"
	default:
		return strings.TrimSpace(name)
	}
}

func compactAntigravityGroupID(name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "gemini models":
		return "gemini"
	case "claude and gpt models":
		return "claude_gpt"
	default:
		lower := strings.ToLower(strings.TrimSpace(name))
		return strings.ReplaceAll(lower, " ", "_")
	}
}

func antigravityWindowSpec(window, bucketID string) (string, string, int64) {
	norm := strings.ToLower(strings.TrimSpace(window))
	switch norm {
	case "5h", "five_hour":
		return "5h", "5h", 300
	case "weekly", "7d", "seven_day":
		return "weekly", "周", 10080
	case "":
		id := strings.ToLower(strings.TrimSpace(bucketID))
		return id, id, 0
	default:
		return norm, norm, 0
	}
}
