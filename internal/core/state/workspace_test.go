package state

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/testutil"
)

func TestResolveWorkspaceKey(t *testing.T) {
	want := testutil.WorkspacePath("data", "dl", "droid")
	input := " " + testutil.WorkspacePath("data", "dl", "work", "..", "droid") + "/ "
	if got := ResolveWorkspaceKey("", input); got != want {
		t.Fatalf("ResolveWorkspaceKey() = %q, want %q", got, want)
	}
	if got := ResolveWorkspaceKey("   "); got != "" {
		t.Fatalf("ResolveWorkspaceKey() = %q, want empty", got)
	}
}

func TestWorkspaceShortName(t *testing.T) {
	if got := WorkspaceShortName(testutil.WorkspacePath("data", "dl", "work", "..", "droid") + "/"); got != "droid" {
		t.Fatalf("WorkspaceShortName() = %q, want %q", got, "droid")
	}
	root, wantRoot := "/", "/"
	if runtime.GOOS == "windows" {
		root, wantRoot = `C:\`, "C:"
	}
	if got := WorkspaceShortName(root); got != wantRoot {
		t.Fatalf("WorkspaceShortName(root) = %q, want %q", got, wantRoot)
	}
}

func TestResolveWorkspaceRootOnHostResolvesSymlink(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "real")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatalf("mkdir target: %v", err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}

	resolved, err := ResolveWorkspaceRootOnHost(filepath.Join(link, ".", ""))
	if err != nil {
		t.Fatalf("ResolveWorkspaceRootOnHost() error = %v", err)
	}
	if !testutil.SamePath(resolved, target) {
		t.Fatalf("ResolveWorkspaceRootOnHost() = %q, want %q", resolved, target)
	}
}

func TestResolveHeadlessResumeWorkspaceKeyKeepsWorkspaceRootForSubdirectoryCWD(t *testing.T) {
	got := ResolveHeadlessResumeWorkspaceKey(
		testutil.WorkspacePath("data", "dl", "repo"),
		testutil.WorkspacePath("data", "dl", "repo", "pkg"),
	)
	want := testutil.WorkspacePath("data", "dl", "repo")
	if got != want {
		t.Fatalf("ResolveHeadlessResumeWorkspaceKey() = %q, want %q", got, want)
	}
}

func TestResolveHeadlessResumeWorkspaceKeyUsesCWDWhenOutsideWorkspace(t *testing.T) {
	got := ResolveHeadlessResumeWorkspaceKey(
		testutil.WorkspacePath("data", "dl", "repo"),
		testutil.WorkspacePath("data", "dl", "other"),
	)
	want := testutil.WorkspacePath("data", "dl", "other")
	if got != want {
		t.Fatalf("ResolveHeadlessResumeWorkspaceKey() = %q, want %q", got, want)
	}
}

func TestResolveWorkspaceClaimKeyForGOOSWindowsKeepsSlashRootWorkspaceKeysLogical(t *testing.T) {
	if got := ResolveWorkspaceClaimKeyForGOOS("windows", "/data/dl/demo"); got != "/data/dl/demo" {
		t.Fatalf("ResolveWorkspaceClaimKeyForGOOS(windows) = %q, want /data/dl/demo", got)
	}
}

func TestShouldResolveWorkspacePathOnHostWindowsResolvesRelativeDotPaths(t *testing.T) {
	if !ShouldResolveWorkspacePathOnHost("windows", "./demo") {
		t.Fatal("expected relative dot path to resolve on host")
	}
}

func TestShouldResolveWorkspacePathOnHostWindowsResolvesVolumePaths(t *testing.T) {
	if !ShouldResolveWorkspacePathOnHost("windows", `D:\data\dl\demo`) {
		t.Fatal("expected volume path to resolve on host")
	}
}

func TestNormalizeWorkspaceKeyStripsWindowsExtendedPrefix(t *testing.T) {
	cases := []struct {
		name, input, want string
	}{
		{"extended native drive", `\\?\C:\repo`, `C:/repo`},
		{"extended slash drive", `//?/C:/repo`, `C:/repo`},
		{"extended UNC native", `\\?\UNC\server\share\repo`, `//server/share/repo`},
		{"extended UNC slash", `//?/UNC/server/share/repo`, `//server/share/repo`},
		{"plain drive", `C:\repo`, `C:/repo`},
		{"plain UNC", `\\server\share\repo`, `//server/share/repo`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := NormalizeWorkspaceKey(tc.input); got != tc.want {
				t.Fatalf("NormalizeWorkspaceKey(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestShouldResolveWorkspacePathOnHostWindowsRecognizesExtendedPrefixes(t *testing.T) {
	cases := []string{
		`\\?\C:\repo`,
		`//?/C:/repo`,
		`\\?\UNC\server\share`,
		`//?/UNC/server/share`,
	}
	for _, input := range cases {
		if !ShouldResolveWorkspacePathOnHost("windows", input) {
			t.Fatalf("expected extended-length path to resolve on host: %q", input)
		}
	}
}

func TestRemoteWorkspaceKeyPreservesCrossOSPathsAndSkipsHostResolution(t *testing.T) {
	if nodeID, rp, ok := ParseRemoteWorkspaceKey(`node:win-01|D:\repos\my-app\`); !ok || nodeID != "win-01" || rp != `D:\repos\my-app\` {
		t.Fatalf("unexpected ParseRemoteWorkspaceKey result: node=%q path=%q ok=%v", nodeID, rp, ok)
	}
	if _, _, ok := ParseRemoteWorkspaceKey("node:local|/tmp/local"); ok {
		t.Fatal("expected node:local prefix not to parse as remote")
	}

	winKey := NormalizeWorkspaceKey(`node:win-01|D:\repos\my-app\`)
	if winKey != "node:win-01|D:/repos/my-app" {
		t.Fatalf("NormalizeWorkspaceKey remote windows = %q, want node:win-01|D:/repos/my-app", winKey)
	}
	if got := ResolveWorkspaceClaimKey(`node:win-01|D:\repos\my-app\`); got != "node:win-01|D:/repos/my-app" {
		t.Fatalf("ResolveWorkspaceClaimKey remote windows = %q, want node:win-01|D:/repos/my-app", got)
	}
	if ShouldResolveWorkspacePathOnHost("linux", winKey) || ShouldResolveWorkspacePathOnHost("windows", winKey) {
		t.Fatal("remote workspace key must never resolve on host filesystem")
	}
	resolved, err := ResolveWorkspaceRootOnHost(`node:mac-01|/Users/demo/project/../app/`)
	if err != nil || resolved != "node:mac-01|/Users/demo/app" {
		t.Fatalf("ResolveWorkspaceRootOnHost remote = (%q, %v), want node:mac-01|/Users/demo/app", resolved, err)
	}
	if short := WorkspaceShortName(winKey); short != "my-app" {
		t.Fatalf("WorkspaceShortName(remote) = %q, want my-app", short)
	}
}

func TestInstanceNodeIDAndIsRemote(t *testing.T) {
	if got := InstanceNodeID(nil); got != teamLocalNodeID {
		t.Fatalf("InstanceNodeID(nil) = %q, want %q", got, teamLocalNodeID)
	}
	if InstanceIsRemote(nil) {
		t.Fatal("InstanceIsRemote(nil) = true, want false")
	}

	localInst := &InstanceRecord{InstanceID: "loc-1", WorkspaceKey: "/tmp/ws", WorkspaceRoot: "/tmp/ws"}
	if got := InstanceNodeID(localInst); got != teamLocalNodeID || InstanceIsRemote(localInst) {
		t.Fatalf("local inst = (%q, remote=%v), want (%q, false)", got, InstanceIsRemote(localInst), teamLocalNodeID)
	}

	localNodeField := &InstanceRecord{InstanceID: "loc-2", NodeID: "local"}
	if got := InstanceNodeID(localNodeField); got != teamLocalNodeID || InstanceIsRemote(localNodeField) {
		t.Fatalf("local node field inst = (%q, remote=%v), want (%q, false)", got, InstanceIsRemote(localNodeField), teamLocalNodeID)
	}

	byNodeID := &InstanceRecord{InstanceID: "rem-1", NodeID: "mac-01", WorkspaceRoot: "/Users/demo/app"}
	if got := InstanceNodeID(byNodeID); got != "mac-01" || !InstanceIsRemote(byNodeID) {
		t.Fatalf("byNodeID = (%q, remote=%v), want (mac-01, true)", got, InstanceIsRemote(byNodeID))
	}

	byKey := &InstanceRecord{InstanceID: "rem-2", WorkspaceKey: "node:win-02|C:/work/repo", WorkspaceRoot: `C:\work\repo`}
	if got := InstanceNodeID(byKey); got != "win-02" || !InstanceIsRemote(byKey) {
		t.Fatalf("byKey = (%q, remote=%v), want (win-02, true)", got, InstanceIsRemote(byKey))
	}

	byRoot := &InstanceRecord{InstanceID: "rem-3", WorkspaceRoot: "node:edge-3|/srv/app"}
	if got := InstanceNodeID(byRoot); got != "edge-3" || !InstanceIsRemote(byRoot) {
		t.Fatalf("byRoot = (%q, remote=%v), want (edge-3, true)", got, InstanceIsRemote(byRoot))
	}
}

func TestFormatRemoteWorkspaceKeyIdempotentAndContains(t *testing.T) {
	if got := FormatRemoteWorkspaceKey("edge-01", "node:edge-01|/home/demo/app-gateway/"); got != "node:edge-01|/home/demo/app-gateway" {
		t.Fatalf("FormatRemoteWorkspaceKey double wrap = %q", got)
	}

	cases := []struct {
		name string
		root string
		cand string
		want bool
	}{
		{"linux remote exact", "node:edge-01|/home/demo/repo", "node:edge-01|/home/demo/repo/", true},
		{"linux remote child", "node:edge-01|/home/demo/repo", "node:edge-01|/home/demo/repo/web", true},
		{"linux remote root", "node:edge-01|/", "node:edge-01|/home/demo/repo", true},
		{"windows remote case", `node:win-01|C:\work\Demo\Repo`, "node:win-01|c:/work/demo/repo/pkg", true},
		{"windows remote drive root", `node:win-01|C:\`, "node:win-01|c:/repo", true},
		{"cross node mismatch", "node:edge-01|/home/demo/repo", "node:edge-02|/home/demo/repo", false},
		{"remote vs local", "node:edge-01|/home/demo/repo", "/home/demo/repo", false},
		{"local vs remote", "/home/demo/repo", "node:edge-01|/home/demo/repo", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := WorkspaceKeyContains(tc.root, tc.cand); got != tc.want {
				t.Fatalf("WorkspaceKeyContains(%q, %q) = %v, want %v", tc.root, tc.cand, got, tc.want)
			}
		})
	}
}

func TestResolveHeadlessResumeWorkspaceKeyPreservesRemotePrefix(t *testing.T) {
	if got := ResolveHeadlessResumeWorkspaceKey("node:edge-01|/home/demo/app-gateway", "/home/demo/app-gateway/sub"); got != "node:edge-01|/home/demo/app-gateway" {
		t.Fatalf("unwrapped threadCWD stripped remote prefix: got %q", got)
	}
	if got := ResolveHeadlessResumeWorkspaceKey("node:edge-01|/home/demo/app-gateway", "node:edge-02|/home/demo/app-gateway"); got != "node:edge-01|/home/demo/app-gateway" {
		t.Fatalf("cross-node threadCWD overrode workspaceKey: got %q", got)
	}
	if got := ResolveHeadlessResumeWorkspaceKey(`node:win-01|C:\Repo`, "node:win-01|c:/repo/sub"); got != "node:win-01|C:/Repo" {
		t.Fatalf("windows case mismatch lost parent workspaceKey: got %q", got)
	}
}

func TestParseRemoteWorkspaceKeyHealsEmbeddedAndNestedPollution(t *testing.T) {
	cases := []struct {
		name     string
		input    string
		wantNode string
		wantPath string
		wantOK   bool
	}{
		{
			name:     "linux embedded bare path",
			input:    "/home/demo/app-gateway/node:edge-01|/home/demo/app-gateway",
			wantNode: "edge-01",
			wantPath: "/home/demo/app-gateway",
			wantOK:   true,
		},
		{
			name:     "linux wrapped embedded path",
			input:    "node:edge-01|/home/demo/app-gateway/node:edge-01|/home/demo/app-gateway",
			wantNode: "edge-01",
			wantPath: "/home/demo/app-gateway",
			wantOK:   true,
		},
		{
			name:     "windows embedded path",
			input:    `C:\work\Demo\node:win-01|C:\work\Demo`,
			wantNode: "win-01",
			wantPath: `C:\work\Demo`,
			wantOK:   true,
		},
		{
			name:     "windows wrapped embedded path",
			input:    `node:win-01|C:\work\Demo\node:win-01|C:\work\Demo`,
			wantNode: "win-01",
			wantPath: `C:\work\Demo`,
			wantOK:   true,
		},
		{
			name:     "normal path containing node colon without remote signature",
			input:    "/home/demo/node:foo/bar",
			wantNode: "",
			wantPath: "",
			wantOK:   false,
		},
		{
			name:     "normal path with pipe but relative path",
			input:    "/home/demo/node:foo|bar",
			wantNode: "",
			wantPath: "",
			wantOK:   false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotNode, gotPath, gotOK := ParseRemoteWorkspaceKey(tc.input)
			if gotNode != tc.wantNode || gotPath != tc.wantPath || gotOK != tc.wantOK {
				t.Fatalf("ParseRemoteWorkspaceKey(%q) = (%q, %q, %v), want (%q, %q, %v)", tc.input, gotNode, gotPath, gotOK, tc.wantNode, tc.wantPath, tc.wantOK)
			}
		})
	}
	if got := FormatRemoteWorkspaceKey("edge-01", "/home/demo/app-gateway/node:edge-01|/home/demo/app-gateway"); got != "node:edge-01|/home/demo/app-gateway" {
		t.Fatalf("FormatRemoteWorkspaceKey did not heal embedded path: got %q", got)
	}
}
