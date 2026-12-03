package team

import "testing"

func TestParseAndFormatNodeWorkspaceSpec(t *testing.T) {
	tests := []struct {
		raw      string
		wantNode string
		wantPath string
	}{
		{raw: "", wantNode: LocalNodeID, wantPath: ""},
		{raw: "/home/dev/repo", wantNode: LocalNodeID, wantPath: "/home/dev/repo"},
		{raw: `D:\repos\app`, wantNode: LocalNodeID, wantPath: `D:\repos\app`},
		{raw: "C:/work/proj", wantNode: LocalNodeID, wantPath: "C:/work/proj"},
		{raw: "node:local:/opt/work", wantNode: LocalNodeID, wantPath: "/opt/work"},
		{raw: `win-dev-01:D:\repos\app`, wantNode: "win-dev-01", wantPath: `D:\repos\app`},
		{raw: "mac-studio:/Users/dev/app", wantNode: "mac-studio", wantPath: "/Users/dev/app"},
		{raw: "https://github.com/org/repo.git", wantNode: LocalNodeID, wantPath: "https://github.com/org/repo.git"},
	}
	for _, tc := range tests {
		gotNode, gotPath := ParseNodeWorkspaceSpec(tc.raw)
		if gotNode != tc.wantNode || gotPath != tc.wantPath {
			t.Errorf("ParseNodeWorkspaceSpec(%q) = (%q, %q), want (%q, %q)", tc.raw, gotNode, gotPath, tc.wantNode, tc.wantPath)
		}
	}

	if got := FormatNodeWorkspaceSpec(LocalNodeID, "/home/dev/repo"); got != "/home/dev/repo" {
		t.Fatalf("FormatNodeWorkspaceSpec local = %q", got)
	}
	if got := FormatNodeWorkspaceSpec("win-dev-01", `D:\repos\app`); got != `win-dev-01:D:\repos\app` {
		t.Fatalf("FormatNodeWorkspaceSpec remote = %q", got)
	}
}
