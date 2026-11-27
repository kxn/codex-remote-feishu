package orchestrator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInternalMapsStayBehindFacade(t *testing.T) {
	type facadeRule struct {
		name    string
		needles []string
		allowed map[string]bool
	}
	rules := []facadeRule{
		{
			name:    "catalog runtime fields",
			needles: []string{".catalog.persistedThreads", ".catalog.persistedThreadsLast", ".catalog.persistedWorkspaces"},
			allowed: map[string]bool{"service_runtime_clusters.go": true},
		},
		{
			name:    "compact turn binding map",
			needles: []string{".turns.compactTurns"},
			allowed: map[string]bool{"service_runtime_clusters.go": true, "service_compact.go": true},
		},
		{
			name:    "item buffer map",
			needles: []string{".itemBuffers"},
			allowed: map[string]bool{"service.go": true, "service_helpers_items.go": true},
		},
		{
			name:    "pending steer binding map",
			needles: []string{".turns.pendingSteers"},
			allowed: map[string]bool{"service_pending_steer_binding.go": true, "service_runtime_clusters.go": true},
		},
		{
			name:    "progress file change map",
			needles: []string{".turnFileChanges"},
			allowed: map[string]bool{"service_progress_file_change.go": true, "service_runtime_clusters.go": true},
		},
		{
			name:    "progress mcp tool call map",
			needles: []string{".progress.mcpToolCallProgress"},
			allowed: map[string]bool{"service_progress_mcp_tool_call.go": true, "service_runtime_clusters.go": true},
		},
		{
			name:    "progress pending text maps",
			needles: []string{".progress.pendingTurnText", ".progress.pendingPlanProposal"},
			allowed: map[string]bool{"service_progress_pending_text.go": true, "service_runtime_clusters.go": true},
		},
		{
			name:    "progress plan snapshot map",
			needles: []string{".progress.turnPlanSnapshots"},
			allowed: map[string]bool{"service_progress_plan_snapshot.go": true, "service_runtime_clusters.go": true},
		},
		{
			name:    "progress turn diff map",
			needles: []string{".turnDiffSnapshots"},
			allowed: map[string]bool{"service_progress_turn_diff.go": true, "service_runtime_clusters.go": true},
		},
		{
			name:    "remote turn binding maps",
			needles: []string{"s.turns.pendingRemote", "s.turns.activeRemote"},
			allowed: map[string]bool{"service_runtime_clusters.go": true, "service_queue_binding.go": true},
		},
		{
			name:    "route claim maps",
			needles: []string{".workspaceClaims", ".instanceClaims", ".threadClaims"},
			allowed: map[string]bool{"service.go": true, "service_routing_claims.go": true},
		},
	}

	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("glob orchestrator sources: %v", err)
	}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		source := string(data)
		for _, rule := range rules {
			if rule.allowed[file] {
				continue
			}
			for _, needle := range rule.needles {
				if strings.Contains(source, needle) {
					t.Errorf("%s accesses %s (%s) directly instead of through its facade", file, rule.name, needle)
					break
				}
			}
		}
	}
}
