package nodehub

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/cgi"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"github.com/kxn/codex-remote-feishu/internal/app/gitworkspace"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
)

const (
	GitRelayPrefix         = "/api/node/v1/git/"
	maxReceivePackInspect  = 256 * 1024
	maxGitRelayBodyBytes   = 256 << 20
	gitRelayMemorySpoolCap = 2 << 20
)

// GitRelay serves bare Git repositories to authenticated Edge Nodes via git-http-backend CGI.
type GitRelay struct {
	baseDir            string
	allowProtectedPush bool

	mu          sync.Mutex
	locks       map[string]*sync.RWMutex
	backendOnce sync.Once
	backendPath string
	backendErr  error
}

// NewGitRelay creates a bare Git Smart HTTP relay rooted at baseDir.
func NewGitRelay(baseDir string, allowProtectedPush bool) *GitRelay {
	return &GitRelay{
		baseDir:            filepath.Clean(strings.TrimSpace(baseDir)),
		allowProtectedPush: allowProtectedPush,
		locks:              map[string]*sync.RWMutex{},
	}
}

func (g *GitRelay) BaseDir() string {
	if g == nil {
		return ""
	}
	return g.baseDir
}

func (g *GitRelay) projectLock(projectKey string) *sync.RWMutex {
	g.mu.Lock()
	defer g.mu.Unlock()
	rw := g.locks[projectKey]
	if rw == nil {
		rw = &sync.RWMutex{}
		g.locks[projectKey] = rw
	}
	return rw
}

// SanitizeProjectRepoName maps a projectID into a path-safe repository directory stem.
func SanitizeProjectRepoName(projectID string) string {
	raw := strings.TrimSpace(projectID)
	if raw == "" {
		return ""
	}
	var b strings.Builder
	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '_' {
			b.WriteByte(ch)
		} else {
			b.WriteByte('_')
		}
	}
	return strings.Trim(b.String(), "_")
}

// ResolveGitHTTPBackend locates git-http-backend dynamically via `git --exec-path`.
func ResolveGitHTTPBackend(ctx context.Context) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cmd := execlaunch.CommandContext(ctx, "git", "--exec-path")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git --exec-path failed: %w (%s)", err, strings.TrimSpace(execlaunch.DecodeConsoleOutput(out)))
	}
	execDir := strings.TrimSpace(execlaunch.DecodeConsoleOutput(out))
	if execDir == "" {
		return "", fmt.Errorf("git --exec-path returned empty path")
	}
	candidates := []string{filepath.Join(execDir, "git-http-backend")}
	if runtime.GOOS == "windows" {
		candidates = append([]string{filepath.Join(execDir, "git-http-backend.exe")}, candidates...)
	}
	for _, cand := range candidates {
		if info, statErr := os.Stat(cand); statErr == nil && !info.IsDir() {
			return cand, nil
		}
	}
	return "", fmt.Errorf("git-http-backend not found under %s", execDir)
}

func (g *GitRelay) resolveBackend(ctx context.Context) (string, error) {
	g.backendOnce.Do(func() {
		g.backendPath, g.backendErr = ResolveGitHTTPBackend(ctx)
	})
	return g.backendPath, g.backendErr
}

// EnsureBareRepo creates `<baseDir>/<sanitized>.git` and enables `http.receivepack`.
func (g *GitRelay) EnsureBareRepo(ctx context.Context, projectID string) (string, error) {
	if g == nil || g.baseDir == "" {
		return "", fmt.Errorf("git relay not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	repoName := SanitizeProjectRepoName(projectID)
	if repoName == "" {
		return "", fmt.Errorf("invalid project id %q for git relay", projectID)
	}
	bareDir := filepath.Join(g.baseDir, repoName+".git")

	rw := g.projectLock(repoName)
	rw.Lock()
	defer rw.Unlock()

	if err := os.MkdirAll(g.baseDir, 0o755); err != nil {
		return "", fmt.Errorf("create git relay base dir: %w", err)
	}
	if _, err := os.Stat(filepath.Join(bareDir, "HEAD")); err != nil {
		if err := os.MkdirAll(bareDir, 0o755); err != nil {
			return "", fmt.Errorf("create bare repo dir: %w", err)
		}
		initCmd := execlaunch.CommandContext(ctx, "git", "init", "--bare", bareDir)
		if out, initErr := initCmd.CombinedOutput(); initErr != nil {
			return "", fmt.Errorf("git init --bare failed: %w (%s)", initErr, strings.TrimSpace(execlaunch.DecodeConsoleOutput(out)))
		}
	}
	cfgCmd := execlaunch.CommandContext(ctx, "git", "--git-dir", bareDir, "config", "http.receivepack", "true")
	if out, cfgErr := cfgCmd.CombinedOutput(); cfgErr != nil {
		return "", fmt.Errorf("git config http.receivepack failed: %w (%s)", cfgErr, strings.TrimSpace(execlaunch.DecodeConsoleOutput(out)))
	}
	return bareDir, nil
}

// SeedLocalRepoToRelay pushes local HEAD into the bare relay at `refs/team/base`.
func (g *GitRelay) SeedLocalRepoToRelay(ctx context.Context, localRepoPath, bareDir string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	revCmd := execlaunch.CommandContext(ctx, "git", "-C", localRepoPath, "rev-parse", "HEAD")
	headRaw, err := revCmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("resolve local HEAD: %w (%s)", err, strings.TrimSpace(execlaunch.DecodeConsoleOutput(headRaw)))
	}
	headSHA := strings.TrimSpace(execlaunch.DecodeConsoleOutput(headRaw))
	rw := g.projectLock(strings.TrimSuffix(filepath.Base(bareDir), ".git"))
	rw.Lock()
	defer rw.Unlock()
	err = gitworkspace.UpdateTeamSource(ctx, bareDir, func() error {
		pushCmd := execlaunch.CommandContext(ctx, "git", "-C", localRepoPath, "push", "--force", bareDir, "HEAD:refs/team/base")
		if out, pushErr := pushCmd.CombinedOutput(); pushErr != nil {
			return fmt.Errorf("seed bare relay from local repo: %w (%s)", pushErr, strings.TrimSpace(execlaunch.DecodeConsoleOutput(out)))
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return headSHA, nil
}

// MountRoutes mounts authenticated Git Smart HTTP endpoints on mux.
func (g *GitRelay) MountRoutes(mux *http.ServeMux, wrapAuth func(http.HandlerFunc) http.HandlerFunc) {
	if g == nil || mux == nil || wrapAuth == nil {
		return
	}
	mux.HandleFunc(GitRelayPrefix, wrapAuth(g.ServeHTTP))
}

func (g *GitRelay) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	repoStem, subPath, ok := parseGitRelayURLPath(r.URL.Path)
	if !ok {
		writeNodeJSON(w, http.StatusBadRequest, map[string]any{
			"error":   "invalid_git_path",
			"message": "expected /api/node/v1/git/<project>.git/...",
		})
		return
	}
	repoDir := filepath.Join(g.baseDir, repoStem+".git")
	if _, err := os.Stat(filepath.Join(repoDir, "HEAD")); err != nil {
		writeNodeJSON(w, http.StatusNotFound, map[string]any{
			"error":   "git_repo_not_found",
			"message": "bare relay repository does not exist",
		})
		return
	}

	backendPath, err := g.resolveBackend(r.Context())
	if err != nil {
		writeNodeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error":   "git_http_backend_unavailable",
			"message": err.Error(),
		})
		return
	}

	if r.Method == http.MethodPost && (r.ContentLength < 0 || len(r.TransferEncoding) > 0) {
		cleanupBody, spoolErr := spoolChunkedGitRelayRequest(r)
		if cleanupBody != nil {
			defer cleanupBody()
		}
		if spoolErr != nil {
			status := http.StatusBadRequest
			errCode := "invalid_git_body"
			if strings.Contains(spoolErr.Error(), "exceeds limit") {
				status = http.StatusRequestEntityTooLarge
				errCode = "git_payload_too_large"
			}
			writeNodeJSON(w, status, map[string]any{
				"error":   errCode,
				"message": spoolErr.Error(),
			})
			return
		}
	}

	isReceivePack := r.Method == http.MethodPost && subPath == "git-receive-pack"
	if isReceivePack && !g.allowProtectedPush {
		restoredBody, refs, inspectErr := inspectReceivePackRefs(r.Body, r.Header.Get("Content-Encoding"))
		r.Body = restoredBody
		if inspectErr != nil {
			writeNodeJSON(w, http.StatusBadRequest, map[string]any{
				"error":   "invalid_receive_pack",
				"message": "malformed git-receive-pack payload",
			})
			return
		}
		for _, ref := range refs {
			if !strings.HasPrefix(ref, "refs/team/") {
				writeNodeJSON(w, http.StatusForbidden, map[string]any{
					"error":   "protected_ref_forbidden",
					"message": fmt.Sprintf("pushing ref %q is forbidden on Hub relay (only refs/team/* allowed)", ref),
				})
				return
			}
		}
	}

	rw := g.projectLock(repoStem)
	if isReceivePack {
		rw.Lock()
		defer rw.Unlock()
	} else {
		rw.RLock()
		defer rw.RUnlock()
	}

	nodeID := strings.TrimSpace(r.Header.Get(HeaderNodeID))
	if nodeID == "" {
		nodeID = "edge-node"
	}

	env := []string{
		"GIT_PROJECT_ROOT=" + g.baseDir,
		"GIT_HTTP_EXPORT_ALL=1",
		"PATH_INFO=/" + repoStem + ".git/" + subPath,
		"REMOTE_USER=" + nodeID,
	}
	var inheritEnv []string
	for _, key := range []string{"PATH", "HOME", "TMPDIR", "TEMP", "TMP", "SystemRoot", "COMSPEC"} {
		if val := os.Getenv(key); val != "" {
			inheritEnv = append(inheritEnv, key)
		}
	}

	h := &cgi.Handler{
		Path:       backendPath,
		Dir:        g.baseDir,
		Env:        env,
		InheritEnv: inheritEnv,
	}
	if isReceivePack {
		serveGitReceiveWithSourceReconciliation(r.Context(), w, r, repoDir, h)
		return
	}
	h.ServeHTTP(w, r)
}

func parseGitRelayURLPath(urlPath string) (repoStem, subPath string, ok bool) {
	if !strings.HasPrefix(urlPath, GitRelayPrefix) {
		return "", "", false
	}
	rest := strings.TrimPrefix(urlPath, GitRelayPrefix)
	slashIdx := strings.IndexByte(rest, '/')
	if slashIdx <= 0 {
		return "", "", false
	}
	repoPart := rest[:slashIdx]
	subPath = rest[slashIdx+1:]
	if !strings.HasSuffix(repoPart, ".git") || subPath == "" || strings.Contains(subPath, "..") {
		return "", "", false
	}
	rawID := strings.TrimSuffix(repoPart, ".git")
	cleanStem := SanitizeProjectRepoName(rawID)
	if cleanStem == "" || cleanStem != rawID {
		return "", "", false
	}
	return cleanStem, subPath, true
}

type readCloser struct {
	io.Reader
	io.Closer
}

// inspectReceivePackRefs reads up to maxReceivePackInspect bytes from the request body
// to parse pkt-line ref updates before reconstructing an identical body stream for CGI.
func inspectReceivePackRefs(body io.ReadCloser, contentEncoding string) (io.ReadCloser, []string, error) {
	if body == nil {
		return nil, nil, nil
	}
	buf := make([]byte, maxReceivePackInspect)
	n, readErr := io.ReadFull(body, buf)
	if readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
		return readCloser{Reader: io.MultiReader(bytes.NewReader(buf[:n]), body), Closer: body}, nil, readErr
	}
	consumed := buf[:n]
	restored := readCloser{
		Reader: io.MultiReader(bytes.NewReader(consumed), body),
		Closer: body,
	}

	parseSlice := consumed
	if strings.EqualFold(strings.TrimSpace(contentEncoding), "gzip") {
		gz, gzErr := gzip.NewReader(bytes.NewReader(consumed))
		if gzErr != nil {
			return restored, nil, gzErr
		}
		decompressed, _ := io.ReadAll(io.LimitReader(gz, maxReceivePackInspect))
		_ = gz.Close()
		parseSlice = decompressed
	}

	refs := parseReceivePackPktLineRefs(parseSlice)
	return restored, refs, nil
}

func parseReceivePackPktLineRefs(data []byte) []string {
	var refs []string
	off := 0
	for off+4 <= len(data) {
		pktLenHex := string(data[off : off+4])
		if pktLenHex == "0000" {
			break
		}
		pktLen, err := strconv.ParseInt(pktLenHex, 16, 32)
		if err != nil || pktLen < 4 || off+int(pktLen) > len(data) {
			break
		}
		payload := data[off+4 : off+int(pktLen)]
		off += int(pktLen)

		if nulIdx := bytes.IndexByte(payload, 0); nulIdx >= 0 {
			payload = payload[:nulIdx]
		}
		fields := strings.Fields(string(payload))
		if len(fields) >= 3 && strings.HasPrefix(fields[2], "refs/") {
			refs = append(refs, fields[2])
		}
	}
	return refs
}

// spoolChunkedGitRelayRequest buffers chunked HTTP POST bodies (which git sends above http.postBuffer)
// and rewrites Content-Length so Go's net/http/cgi handler accepts them without returning HTTP 400.
func spoolChunkedGitRelayRequest(r *http.Request) (func(), error) {
	if r == nil || r.Body == nil {
		return nil, nil
	}
	origBody := r.Body
	defer origBody.Close()

	var memBuf bytes.Buffer
	var tmpFile *os.File
	var totalBytes int64
	buf := make([]byte, 32*1024)
	cleanup := func() {
		if tmpFile != nil {
			name := tmpFile.Name()
			_ = tmpFile.Close()
			_ = os.Remove(name)
		}
	}

	for {
		n, readErr := origBody.Read(buf)
		if n > 0 {
			totalBytes += int64(n)
			if totalBytes > maxGitRelayBodyBytes {
				cleanup()
				return nil, fmt.Errorf("git relay request body exceeds limit (%d bytes)", maxGitRelayBodyBytes)
			}
			chunk := buf[:n]
			if tmpFile == nil && memBuf.Len()+n <= gitRelayMemorySpoolCap {
				_, _ = memBuf.Write(chunk)
			} else {
				if tmpFile == nil {
					f, err := os.CreateTemp("", "git-relay-body-*")
					if err != nil {
						return nil, fmt.Errorf("create git relay spool file: %w", err)
					}
					tmpFile = f
					if memBuf.Len() > 0 {
						if _, wErr := tmpFile.Write(memBuf.Bytes()); wErr != nil {
							cleanup()
							return nil, fmt.Errorf("write git relay spool header: %w", wErr)
						}
						memBuf.Reset()
					}
				}
				if _, wErr := tmpFile.Write(chunk); wErr != nil {
					cleanup()
					return nil, fmt.Errorf("write git relay spool file: %w", wErr)
				}
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			cleanup()
			return nil, fmt.Errorf("read git relay request body: %w", readErr)
		}
	}

	if tmpFile != nil {
		if _, err := tmpFile.Seek(0, io.SeekStart); err != nil {
			cleanup()
			return nil, fmt.Errorf("rewind git relay spool file: %w", err)
		}
		r.Body = io.NopCloser(tmpFile)
	} else {
		data := memBuf.Bytes()
		r.Body = io.NopCloser(bytes.NewReader(data))
	}
	r.ContentLength = totalBytes
	r.TransferEncoding = nil
	r.Header.Del("Transfer-Encoding")
	r.Header.Set("Content-Length", strconv.FormatInt(totalBytes, 10))
	return cleanup, nil
}
