package node

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/gitworkspace"
	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/core/gitmeta"
	"github.com/kxn/codex-remote-feishu/internal/core/workspaceimport"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

const defaultExportMaxBytes int64 = 64 * 1024 * 1024

// FSService executes host filesystem browsing, git workspace/worktree setup,
// and Exchange file staging/export RPCs on behalf of the Node Hub.
type FSService struct {
	cfg                  NodeConfig
	goos                 string
	homeDir              string
	defaultWorkspaceRoot string
	statFn               func(string) (os.FileInfo, error)
}

// NewFSService constructs an FSService bound to cfg.
func NewFSService(cfg NodeConfig) *FSService {
	return &FSService{
		cfg:    cfg.Normalized(""),
		goos:   runtime.GOOS,
		statFn: os.Stat,
	}
}

// FSList lists directory entries and OS roots on this Edge Node.
func (s *FSService) FSList(_ context.Context, req nodehub.FSListRequest) (nodehub.FSListResponse, error) {
	goos := s.effectiveGOOS()
	home := s.effectiveHome()
	roots := s.platformRoots(goos)

	resp := nodehub.FSListResponse{
		OS:       goos,
		HomePath: home,
		Roots:    roots,
	}

	reqPath := strings.TrimSpace(req.Path)
	if req.RootsOnly {
		resp.Entries = append([]nodehub.FSEntry(nil), roots...)
		return resp, nil
	}
	if reqPath == "" {
		if goos == "windows" {
			resp.Path = ""
			resp.Entries = append([]nodehub.FSEntry(nil), roots...)
			return resp, nil
		}
		reqPath = s.defaultBrowseDir(home)
	}

	cleanPath := normalizeFSPathForGOOS(goos, reqPath)
	stat := s.statFunc()
	info, err := stat(cleanPath)
	if err != nil {
		return nodehub.FSListResponse{}, fmt.Errorf("stat %q: %w", cleanPath, err)
	}
	if !info.IsDir() {
		return nodehub.FSListResponse{}, fmt.Errorf("path %q is not a directory", cleanPath)
	}

	dirEntries, err := os.ReadDir(cleanPath)
	if err != nil {
		return nodehub.FSListResponse{}, fmt.Errorf("read dir %q: %w", cleanPath, err)
	}

	entries := make([]nodehub.FSEntry, 0, len(dirEntries))
	for _, d := range dirEntries {
		name := d.Name()
		full := joinPathForGOOS(goos, cleanPath, name)
		isDir := d.IsDir()
		if d.Type()&os.ModeSymlink != 0 {
			if targetInfo, sErr := stat(full); sErr == nil {
				isDir = targetInfo.IsDir()
			}
		}
		entries = append(entries, nodehub.FSEntry{
			Name:  name,
			Path:  full,
			IsDir: isDir,
		})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		li := strings.ToLower(entries[i].Name)
		lj := strings.ToLower(entries[j].Name)
		if li != lj {
			return li < lj
		}
		return entries[i].Name < entries[j].Name
	})

	resp.Path = cleanPath
	resp.ParentPath = parentPathForGOOS(goos, cleanPath)
	resp.Entries = entries
	return resp, nil
}

// GitImport clones req.RepoURL onto this Edge Node using internal/execlaunch.
func (s *FSService) GitImport(ctx context.Context, req nodehub.GitImportRequest) (nodehub.GitImportResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	repoURL := strings.TrimSpace(req.RepoURL)
	if repoURL == "" {
		return nodehub.GitImportResponse{}, fmt.Errorf("repo_url is required")
	}

	parentDir, dirName, err := s.resolveGitImportTarget(strings.TrimSpace(req.TargetDir))
	if err != nil {
		return nodehub.GitImportResponse{}, err
	}
	if err := os.MkdirAll(parentDir, 0o755); err != nil {
		return nodehub.GitImportResponse{}, fmt.Errorf("prepare import parent dir %q: %w", parentDir, err)
	}

	res, err := gitworkspace.Import(ctx, gitworkspace.ImportRequest{
		RepoURL:       repoURL,
		ParentDir:     parentDir,
		DirectoryName: dirName,
	})
	if err != nil {
		return nodehub.GitImportResponse{}, err
	}

	branch, _ := readGitBranch(ctx, res.WorkspacePath)
	return nodehub.GitImportResponse{
		WorkspacePath: res.WorkspacePath,
		Branch:        branch,
	}, nil
}

// GitWorktreeCreate creates a git worktree on this Edge Node using internal/execlaunch.
func (s *FSService) GitWorktreeCreate(ctx context.Context, req nodehub.GitWorktreeCreateRequest) (nodehub.GitWorktreeCreateResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	repoDir := strings.TrimSpace(req.RepoDir)
	if repoDir == "" {
		return nodehub.GitWorktreeCreateResponse{}, fmt.Errorf("repo_dir is required")
	}
	info, err := gitmeta.InspectWorkspace(repoDir, gitmeta.InspectOptions{})
	if err != nil {
		return nodehub.GitWorktreeCreateResponse{}, fmt.Errorf("inspect repo %q: %w", repoDir, err)
	}
	if !info.InRepo() || strings.TrimSpace(info.RepoRoot) == "" {
		return nodehub.GitWorktreeCreateResponse{}, fmt.Errorf("repo_dir %q is not a git repository", repoDir)
	}

	branch := strings.TrimSpace(req.Branch)
	if err := gitmeta.ValidateBranchName(branch); err != nil {
		return nodehub.GitWorktreeCreateResponse{}, fmt.Errorf("invalid branch %q: %w", branch, err)
	}

	worktreeDir := strings.TrimSpace(req.WorktreeDir)
	if worktreeDir == "" {
		sanitized := workspaceimport.SanitizeDirectoryName(branch)
		if sanitized == "" {
			sanitized = "worktree"
		}
		worktreeDir = filepath.Join(filepath.Dir(info.RepoRoot), sanitized)
	} else if !isAbsAnyOS(worktreeDir) {
		worktreeDir = filepath.Join(filepath.Dir(info.RepoRoot), worktreeDir)
	}
	worktreeDir = filepath.Clean(worktreeDir)
	if _, statErr := os.Stat(worktreeDir); statErr == nil {
		return nodehub.GitWorktreeCreateResponse{}, fmt.Errorf("worktree_dir %q already exists", worktreeDir)
	} else if !os.IsNotExist(statErr) {
		return nodehub.GitWorktreeCreateResponse{}, statErr
	}
	if err := os.MkdirAll(filepath.Dir(worktreeDir), 0o755); err != nil {
		return nodehub.GitWorktreeCreateResponse{}, fmt.Errorf("create worktree parent dir: %w", err)
	}

	startPoint := strings.TrimSpace(req.StartPoint)
	if startPoint == "" {
		startPoint = "HEAD"
	}
	args := []string{"worktree", "add", "-b", branch, worktreeDir, startPoint}
	cmd := execlaunch.CommandContext(ctx, "git", args...)
	cmd.Dir = info.RepoRoot
	gitworkspace.PrepareCommand(cmd)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return nodehub.GitWorktreeCreateResponse{}, fmt.Errorf("git worktree add failed: %s: %w", msg, err)
		}
		return nodehub.GitWorktreeCreateResponse{}, fmt.Errorf("git worktree add failed: %w", err)
	}

	return nodehub.GitWorktreeCreateResponse{
		WorktreePath: worktreeDir,
		Branch:       branch,
	}, nil
}

// FileStage downloads an Exchange object onto this Edge Node's staging directory.
func (s *FSService) FileStage(ctx context.Context, req nodehub.FileStageRequest) (nodehub.FileStageResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	exchangeID := strings.TrimSpace(req.ExchangeID)
	if exchangeID == "" {
		return nodehub.FileStageResponse{}, fmt.Errorf("exchange_id is required")
	}

	objectKey := sanitizeNodeToken(strings.TrimPrefix(exchangeID, "exchange://"), "object")
	requestedName := sanitizeStageFilename(req.Filename)
	stageDir := filepath.Join(s.effectiveStateDir(), "staged-files", objectKey)
	dstName := requestedName
	if dstName == "" {
		dstName = "file"
	}
	dstPath := filepath.Join(stageDir, dstName)

	headerName, err := DownloadFromExchange(ctx, s.cfg, exchangeID, dstPath)
	if err != nil {
		return nodehub.FileStageResponse{}, err
	}
	if requestedName == "" {
		if sanitizedHeader := sanitizeStageFilename(headerName); sanitizedHeader != "" && sanitizedHeader != dstName {
			betterPath := filepath.Join(stageDir, sanitizedHeader)
			if rErr := os.Rename(dstPath, betterPath); rErr == nil {
				dstPath = betterPath
			}
		}
	}

	info, err := os.Stat(dstPath)
	if err != nil {
		return nodehub.FileStageResponse{}, err
	}
	return nodehub.FileStageResponse{
		LocalPath: dstPath,
		SizeBytes: info.Size(),
	}, nil
}

// FileExport uploads a file from this Edge Node to the Hub's Exchange service.
func (s *FSService) FileExport(ctx context.Context, req nodehub.FileExportRequest) (nodehub.FileExportResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	rawPath := strings.TrimSpace(req.Path)
	if rawPath == "" {
		return nodehub.FileExportResponse{}, fmt.Errorf("path is required")
	}
	cleanPath := filepath.Clean(rawPath)
	info, err := os.Stat(cleanPath)
	if err != nil {
		return nodehub.FileExportResponse{}, fmt.Errorf("stat %q: %w", cleanPath, err)
	}
	if info.IsDir() {
		return nodehub.FileExportResponse{}, fmt.Errorf("cannot export directory %q", cleanPath)
	}
	maxBytes := req.MaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultExportMaxBytes
	}
	if info.Size() > maxBytes {
		return nodehub.FileExportResponse{}, fmt.Errorf("file %q exceeds max_bytes limit (%d > %d)", cleanPath, info.Size(), maxBytes)
	}

	f, err := os.Open(cleanPath)
	if err != nil {
		return nodehub.FileExportResponse{}, err
	}
	defer f.Close()

	sample := make([]byte, 512)
	n, _ := io.ReadFull(f, sample)
	mimeType := detectFileMIME(cleanPath, sample[:n])
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nodehub.FileExportResponse{}, err
	}

	baseName := filepath.Base(cleanPath)
	res, err := UploadToExchange(ctx, s.cfg, ExchangePutHeaders{
		RoleID:   strings.TrimSpace(req.InstanceID),
		Filename: baseName,
		MimeType: mimeType,
		Scope:    "session",
	}, f)
	if err != nil {
		return nodehub.FileExportResponse{}, err
	}
	return nodehub.FileExportResponse{
		ExchangeID: res.ID,
		URI:        res.URI,
		Filename:   xutil.FirstNonEmpty(strings.TrimSpace(res.Filename), baseName),
		MimeType:   xutil.FirstNonEmpty(strings.TrimSpace(res.MimeType), mimeType),
		SizeBytes:  res.SizeBytes,
	}, nil
}

// HandleFSListRPC decodes and executes MethodFSList.
func (s *FSService) HandleFSListRPC(ctx context.Context, payload json.RawMessage) (any, *nodehub.RPCError) {
	var req nodehub.FSListRequest
	if len(payload) > 0 {
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, &nodehub.RPCError{Code: "INVALID_PAYLOAD", Message: err.Error()}
		}
	}
	res, err := s.FSList(ctx, req)
	if err != nil {
		return nil, &nodehub.RPCError{Code: "FS_LIST_FAILED", Message: err.Error()}
	}
	return res, nil
}

// HandleGitImportRPC decodes and executes MethodGitImport.
func (s *FSService) HandleGitImportRPC(ctx context.Context, payload json.RawMessage) (any, *nodehub.RPCError) {
	var req nodehub.GitImportRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, &nodehub.RPCError{Code: "INVALID_PAYLOAD", Message: err.Error()}
	}
	res, err := s.GitImport(ctx, req)
	if err != nil {
		return nil, &nodehub.RPCError{Code: "GIT_IMPORT_FAILED", Message: err.Error()}
	}
	return res, nil
}

// HandleGitWorktreeCreateRPC decodes and executes MethodGitWorktreeCreate.
func (s *FSService) HandleGitWorktreeCreateRPC(ctx context.Context, payload json.RawMessage) (any, *nodehub.RPCError) {
	var req nodehub.GitWorktreeCreateRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, &nodehub.RPCError{Code: "INVALID_PAYLOAD", Message: err.Error()}
	}
	res, err := s.GitWorktreeCreate(ctx, req)
	if err != nil {
		return nil, &nodehub.RPCError{Code: "GIT_WORKTREE_FAILED", Message: err.Error()}
	}
	return res, nil
}

// HandleFileStageRPC decodes and executes MethodFileStage.
func (s *FSService) HandleFileStageRPC(ctx context.Context, payload json.RawMessage) (any, *nodehub.RPCError) {
	var req nodehub.FileStageRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, &nodehub.RPCError{Code: "INVALID_PAYLOAD", Message: err.Error()}
	}
	res, err := s.FileStage(ctx, req)
	if err != nil {
		return nil, &nodehub.RPCError{Code: "FILE_STAGE_FAILED", Message: err.Error()}
	}
	return res, nil
}

// HandleFileExportRPC decodes and executes MethodFileExport.
func (s *FSService) HandleFileExportRPC(ctx context.Context, payload json.RawMessage) (any, *nodehub.RPCError) {
	var req nodehub.FileExportRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, &nodehub.RPCError{Code: "INVALID_PAYLOAD", Message: err.Error()}
	}
	res, err := s.FileExport(ctx, req)
	if err != nil {
		return nil, &nodehub.RPCError{Code: "FILE_EXPORT_FAILED", Message: err.Error()}
	}
	return res, nil
}

func (s *FSService) effectiveGOOS() string {
	if s != nil && strings.TrimSpace(s.goos) != "" {
		return strings.ToLower(strings.TrimSpace(s.goos))
	}
	return runtime.GOOS
}

func (s *FSService) effectiveHome() string {
	if s != nil && strings.TrimSpace(s.homeDir) != "" {
		return strings.TrimSpace(s.homeDir)
	}
	return userHome()
}

func (s *FSService) effectiveStateDir() string {
	if s != nil && strings.TrimSpace(s.cfg.StateDir) != "" {
		return s.cfg.StateDir
	}
	return DefaultNodeStateDir()
}

func (s *FSService) statFunc() func(string) (os.FileInfo, error) {
	if s != nil && s.statFn != nil {
		return s.statFn
	}
	return os.Stat
}

func (s *FSService) defaultBrowseDir(home string) string {
	if s != nil && strings.TrimSpace(s.defaultWorkspaceRoot) != "" {
		if info, err := s.statFunc()(s.defaultWorkspaceRoot); err == nil && info.IsDir() {
			return s.defaultWorkspaceRoot
		}
	}
	if root := resolveDefaultWorkspaceRoot(s.cfg.WorkspaceRootDir); root != "" {
		if info, err := s.statFunc()(root); err == nil && info.IsDir() {
			return root
		}
	}
	if home != "" {
		if info, err := s.statFunc()(home); err == nil && info.IsDir() {
			return home
		}
	}
	return "/"
}

func (s *FSService) platformRoots(goos string) []nodehub.FSEntry {
	if goos == "windows" {
		return enumerateWindowsDriveRoots(s.statFunc())
	}
	return []nodehub.FSEntry{{
		Name:  "/",
		Path:  "/",
		IsDir: true,
	}}
}

func enumerateWindowsDriveRoots(statFn func(string) (os.FileInfo, error)) []nodehub.FSEntry {
	if statFn == nil {
		statFn = os.Stat
	}
	roots := make([]nodehub.FSEntry, 0, 8)
	for drive := byte('C'); drive <= byte('Z'); drive++ {
		root := string(drive) + `:\`
		if info, err := statFn(root); err == nil && info.IsDir() {
			roots = append(roots, nodehub.FSEntry{
				Name:  root,
				Path:  root,
				IsDir: true,
			})
		}
	}
	return roots
}

func normalizeFSPathForGOOS(goos, raw string) string {
	trimmed := strings.TrimSpace(raw)
	if goos == "windows" {
		replaced := strings.ReplaceAll(trimmed, "/", `\`)
		if len(replaced) == 2 && isASCIIAlpha(replaced[0]) && replaced[1] == ':' {
			return strings.ToUpper(replaced[:1]) + `:\`
		}
		if len(replaced) >= 3 && isASCIIAlpha(replaced[0]) && replaced[1] == ':' && replaced[2] == '\\' {
			cleaned := filepath.Clean(replaced)
			if len(cleaned) == 2 && cleaned[1] == ':' {
				cleaned += `\`
			}
			return strings.ToUpper(cleaned[:1]) + cleaned[1:]
		}
		return filepath.Clean(replaced)
	}
	return filepath.Clean(trimmed)
}

func joinPathForGOOS(goos, base, name string) string {
	if goos == "windows" {
		if strings.HasSuffix(base, `\`) {
			return base + name
		}
		return base + `\` + name
	}
	return filepath.Join(base, name)
}

func parentPathForGOOS(goos, cleanPath string) string {
	if goos == "windows" {
		if len(cleanPath) == 3 && isASCIIAlpha(cleanPath[0]) && cleanPath[1] == ':' && cleanPath[2] == '\\' {
			return ""
		}
		if idx := strings.LastIndexByte(cleanPath, '\\'); idx >= 0 {
			parent := cleanPath[:idx]
			if len(parent) == 2 && isASCIIAlpha(parent[0]) && parent[1] == ':' {
				return parent + `\`
			}
			if parent == "" {
				return ""
			}
			return parent
		}
		return ""
	}
	if cleanPath == "/" {
		return ""
	}
	return filepath.Dir(cleanPath)
}

func (s *FSService) resolveGitImportTarget(targetDir string) (parentDir string, dirName string, err error) {
	baseRoot := ""
	if s != nil && strings.TrimSpace(s.defaultWorkspaceRoot) != "" {
		baseRoot = strings.TrimSpace(s.defaultWorkspaceRoot)
	} else {
		baseRoot = resolveDefaultWorkspaceRoot(s.cfg.WorkspaceRootDir)
	}
	if baseRoot == "" {
		baseRoot = filepath.Join(s.effectiveStateDir(), "workspaces")
	}

	if targetDir == "" {
		return baseRoot, "", nil
	}
	if isAbsAnyOS(targetDir) {
		clean := filepath.Clean(targetDir)
		parent := filepath.Dir(clean)
		base := filepath.Base(clean)
		if parent == "" || base == "" || base == "." || base == string(filepath.Separator) {
			return "", "", fmt.Errorf("invalid target_dir %q", targetDir)
		}
		return parent, base, nil
	}
	cleanRel := filepath.Clean(targetDir)
	if cleanRel == "." || cleanRel == ".." || strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("target_dir %q escapes workspace root", targetDir)
	}
	full := filepath.Join(baseRoot, cleanRel)
	return filepath.Dir(full), filepath.Base(full), nil
}

func readGitBranch(ctx context.Context, repoDir string) (string, error) {
	cmd := execlaunch.CommandContext(ctx, "git", "rev-parse", "--abbrev-ref", "HEAD")
	cmd.Dir = repoDir
	gitworkspace.PrepareCommand(cmd)
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func sanitizeStageFilename(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	trimmed = strings.ReplaceAll(trimmed, `\`, "/")
	base := filepath.Base(trimmed)
	if base == "" || base == "." || base == ".." || base == "/" {
		return ""
	}
	return base
}

func isAbsAnyOS(p string) bool {
	if filepath.IsAbs(p) {
		return true
	}
	return len(p) >= 3 && isASCIIAlpha(p[0]) && p[1] == ':' && (p[2] == '\\' || p[2] == '/')
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}
