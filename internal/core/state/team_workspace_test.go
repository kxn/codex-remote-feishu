package state

import "testing"

func TestIsInternalTeamWorkspacePath(t *testing.T) {
	tests := []struct {
		name string
		path string
		want bool
	}{
		{name: "empty", path: "", want: false},
		{name: "normal unix", path: "/tmp/workspace/demo", want: false},
		{name: "team workspace unix", path: "/var/lib/codex-remote/team-workspaces/proj_1/role_1", want: true},
		{name: "team worktree unix", path: "/var/lib/codex-remote/team-worktrees/proj_1/role_1", want: true},
		{name: "team workspace root", path: "/var/lib/codex-remote/team-workspaces", want: true},
		{name: "team workspace windows", path: `C:\Users\alice\AppData\Local\codex-remote\team-workspaces\proj_1\role_1`, want: true},
		{name: "team worktree mixed case", path: `D:\State\Team-Worktrees\proj_1\role_1`, want: true},
		{name: "unrelated substring", path: "/data/dl/my-team-workspaces-notes", want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsInternalTeamWorkspacePath(tc.path); got != tc.want {
				t.Fatalf("IsInternalTeamWorkspacePath(%q) = %v, want %v", tc.path, got, tc.want)
			}
		})
	}
}

func TestIsInternalProbeWorkspacePath(t *testing.T) {
	tests := []struct {
		name string
		path string
		want bool
	}{
		{name: "empty", path: "", want: false},
		{name: "normal workspace", path: "/tmp/workspace/demo", want: false},
		{name: "catalog probe dir", path: "/tmp/codex-remote-catalog-probe", want: true},
		{name: "catalog probe subdir", path: "/tmp/codex-remote-catalog-probe/sub", want: true},
		{name: "catalog probe windows", path: `C:\Users\alice\AppData\Local\Temp\Codex-Remote-Catalog-Probe`, want: true},
		{name: "probe prefix", path: "/tmp/codex-remote-probe-1234", want: true},
		{name: "unrelated substring", path: "/tmp/my-codex-remote-catalog-probe-notes", want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsInternalProbeWorkspacePath(tc.path); got != tc.want {
				t.Fatalf("IsInternalProbeWorkspacePath(%q) = %v, want %v", tc.path, got, tc.want)
			}
		})
	}
}
