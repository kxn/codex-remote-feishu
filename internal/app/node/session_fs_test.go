package node

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/gitworkspace"
	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
)

type fakeDirFileInfo struct{}

func (fakeDirFileInfo) Name() string       { return "drive" }
func (fakeDirFileInfo) Size() int64        { return 0 }
func (fakeDirFileInfo) Mode() os.FileMode  { return os.ModeDir | 0o755 }
func (fakeDirFileInfo) ModTime() time.Time { return time.Unix(0, 0) }
func (fakeDirFileInfo) IsDir() bool        { return true }
func (fakeDirFileInfo) Sys() any           { return nil }

func TestFSListDirectoriesAndWindowsDriveRoots(t *testing.T) {
	root := t.TempDir()
	subAlpha := filepath.Join(root, "alpha")
	subBeta := filepath.Join(root, "Beta")
	fileA := filepath.Join(root, "notes.txt")
	if err := os.MkdirAll(subAlpha, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(subBeta, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileA, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	svc := NewFSService(NodeConfig{
		StateDir:         t.TempDir(),
		WorkspaceRootDir: root,
	})
	svc.goos = "linux"
	svc.homeDir = root

	// Default browse path resolves WorkspaceRootDir and sorts dirs before files case-insensitively.
	resRaw, rpcErr := svc.HandleFSListRPC(context.Background(), nil)
	if rpcErr != nil {
		t.Fatalf("HandleFSListRPC failed: %+v", rpcErr)
	}
	res := resRaw.(nodehub.FSListResponse)
	if res.Path != root || res.ParentPath != filepath.Dir(root) {
		t.Fatalf("unexpected FSList paths: %+v", res)
	}
	if len(res.Entries) != 3 || !res.Entries[0].IsDir || res.Entries[0].Name != "alpha" ||
		!res.Entries[1].IsDir || res.Entries[1].Name != "Beta" || res.Entries[2].IsDir || res.Entries[2].Name != "notes.txt" {
		t.Fatalf("unexpected sorted entries: %+v", res.Entries)
	}

	// Windows drive root enumeration C:\..Z:\ when path is empty on Windows.
	winSvc := &FSService{
		goos:    "windows",
		homeDir: `C:\Users\dev`,
		statFn: func(p string) (os.FileInfo, error) {
			if p == `C:\` || p == `D:\` || p == `Z:\` {
				return fakeDirFileInfo{}, nil
			}
			return nil, os.ErrNotExist
		},
	}
	winRes, err := winSvc.FSList(context.Background(), nodehub.FSListRequest{})
	if err != nil {
		t.Fatalf("Windows FSList empty path: %v", err)
	}
	wantRoots := []nodehub.FSEntry{
		{Name: `C:\`, Path: `C:\`, IsDir: true},
		{Name: `D:\`, Path: `D:\`, IsDir: true},
		{Name: `Z:\`, Path: `Z:\`, IsDir: true},
	}
	if winRes.OS != "windows" || !reflect.DeepEqual(winRes.Roots, wantRoots) || !reflect.DeepEqual(winRes.Entries, wantRoots) {
		t.Fatalf("unexpected Windows roots response: %+v", winRes)
	}
	if got := parentPathForGOOS("windows", `C:\Users\dev`); got != `C:\Users` {
		t.Fatalf("parentPathForGOOS(C:\\Users\\dev) = %q", got)
	}
	if got := parentPathForGOOS("windows", `C:\Users`); got != `C:\` {
		t.Fatalf("parentPathForGOOS(C:\\Users) = %q", got)
	}
	if got := parentPathForGOOS("windows", `C:\`); got != "" {
		t.Fatalf("parentPathForGOOS(C:\\) = %q", got)
	}
}

func TestFSServiceGitImportAndWorktreeCreate(t *testing.T) {
	runGit := func(dir string, args ...string) string {
		t.Helper()
		cmd := execlaunch.CommandContext(context.Background(), "git", args...)
		cmd.Dir = dir
		gitworkspace.PrepareCommand(cmd)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	tmp := t.TempDir()
	originWork := filepath.Join(tmp, "origin-work")
	if err := os.MkdirAll(originWork, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(originWork, "init", "-b", "main")
	runGit(originWork, "config", "user.name", "Test")
	runGit(originWork, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(originWork, "README.md"), []byte("seed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(originWork, "add", "README.md")
	runGit(originWork, "commit", "-m", "initial")

	bareOrigin := filepath.Join(tmp, "origin.git")
	runGit(tmp, "clone", "--bare", originWork, bareOrigin)

	wsRoot := filepath.Join(tmp, "workspaces")
	svc := NewFSService(NodeConfig{
		StateDir:         filepath.Join(tmp, "node-state"),
		WorkspaceRootDir: wsRoot,
	})

	// 1. GitImport with relative TargetDir clones under WorkspaceRootDir.
	impRaw, rpcErr := svc.HandleGitImportRPC(context.Background(), mustMarshalFS(t, nodehub.GitImportRequest{
		RepoURL:   bareOrigin,
		TargetDir: "app-repo",
	}))
	if rpcErr != nil {
		t.Fatalf("HandleGitImportRPC failed: %+v", rpcErr)
	}
	impRes := impRaw.(nodehub.GitImportResponse)
	wantClonePath := filepath.Join(wsRoot, "app-repo")
	if impRes.WorkspacePath != wantClonePath || impRes.Branch != "main" {
		t.Fatalf("unexpected GitImportResponse: %+v wantPath=%s", impRes, wantClonePath)
	}
	if _, err := os.Stat(filepath.Join(wantClonePath, "README.md")); err != nil {
		t.Fatalf("cloned README missing: %v", err)
	}

	// 2. GitWorktreeCreate creates linked worktree on new branch.
	wtPath := filepath.Join(wsRoot, "app-repo-wt")
	wtRaw, rpcErr := svc.HandleGitWorktreeCreateRPC(context.Background(), mustMarshalFS(t, nodehub.GitWorktreeCreateRequest{
		RepoDir:     wantClonePath,
		WorktreeDir: wtPath,
		Branch:      "feat/remote-wt",
		StartPoint:  "HEAD",
	}))
	if rpcErr != nil {
		t.Fatalf("HandleGitWorktreeCreateRPC failed: %+v", rpcErr)
	}
	wtRes := wtRaw.(nodehub.GitWorktreeCreateResponse)
	if wtRes.WorktreePath != wtPath || wtRes.Branch != "feat/remote-wt" {
		t.Fatalf("unexpected GitWorktreeCreateResponse: %+v", wtRes)
	}
	if gotBranch := runGit(wtPath, "rev-parse", "--abbrev-ref", "HEAD"); gotBranch != "feat/remote-wt" {
		t.Fatalf("worktree HEAD branch = %q, want feat/remote-wt", gotBranch)
	}
}

func TestFSServiceFileExportAndStageWithExchange(t *testing.T) {
	stored := map[string][]byte{}
	storedNames := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(nodehub.HeaderNodeID) != "node-fs" || r.Header.Get(nodehub.HeaderAuthorization) != "Bearer sec-fs" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodPut && r.URL.Path == "/api/node/v1/exchange/objects" {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			id := "ex-obj-1"
			stored[id] = body
			storedNames[id] = r.Header.Get("X-Filename")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(ExchangePutResult{
				ID:        id,
				URI:       "exchange://" + id,
				SHA256:    "deadbeef",
				SizeBytes: int64(len(body)),
				Filename:  r.Header.Get("X-Filename"),
				MimeType:  r.Header.Get("Content-Type"),
			})
			return
		}
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/node/v1/exchange/objects/") {
			id := strings.TrimPrefix(r.URL.Path, "/api/node/v1/exchange/objects/")
			data, ok := stored[id]
			if !ok {
				http.NotFound(w, r)
				return
			}
			if name := storedNames[id]; name != "" {
				w.Header().Set("X-Filename", name)
			}
			_, _ = w.Write(data)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	stateDir := t.TempDir()
	svc := NewFSService(NodeConfig{
		NodeID:     "node-fs",
		HubBaseURL: srv.URL,
		NodeSecret: "sec-fs",
		StateDir:   stateDir,
	})

	srcFile := filepath.Join(t.TempDir(), "report.txt")
	if err := os.WriteFile(srcFile, []byte("exchange payload"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Enforce MaxBytes limit before network upload.
	if _, rpcErr := svc.HandleFileExportRPC(context.Background(), mustMarshalFS(t, nodehub.FileExportRequest{
		Path:     srcFile,
		MaxBytes: 4,
	})); rpcErr == nil {
		t.Fatal("expected MaxBytes guard error")
	}

	expRaw, rpcErr := svc.HandleFileExportRPC(context.Background(), mustMarshalFS(t, nodehub.FileExportRequest{
		Path:       srcFile,
		InstanceID: "sess-9",
	}))
	if rpcErr != nil {
		t.Fatalf("HandleFileExportRPC failed: %+v", rpcErr)
	}
	expRes := expRaw.(nodehub.FileExportResponse)
	if expRes.ExchangeID != "ex-obj-1" || expRes.Filename != "report.txt" || expRes.SizeBytes != int64(len("exchange payload")) {
		t.Fatalf("unexpected FileExportResponse: %+v", expRes)
	}

	// Stage back with traversal attempt in Filename -> safely constrained under staged-files.
	stgRaw, rpcErr := svc.HandleFileStageRPC(context.Background(), mustMarshalFS(t, nodehub.FileStageRequest{
		ExchangeID: "exchange://ex-obj-1",
		Filename:   `../../nested/staged.txt`,
	}))
	if rpcErr != nil {
		t.Fatalf("HandleFileStageRPC failed: %+v", rpcErr)
	}
	stgRes := stgRaw.(nodehub.FileStageResponse)
	if !strings.HasPrefix(stgRes.LocalPath, filepath.Join(stateDir, "staged-files")) || filepath.Base(stgRes.LocalPath) != "staged.txt" {
		t.Fatalf("staged path escaped sandbox: %+v", stgRes)
	}
	gotBytes, err := os.ReadFile(stgRes.LocalPath)
	if err != nil || string(gotBytes) != "exchange payload" {
		t.Fatalf("staged file mismatch: %q err=%v", string(gotBytes), err)
	}
}

func mustMarshalFS(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
