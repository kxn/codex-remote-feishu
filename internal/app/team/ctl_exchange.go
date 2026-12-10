package team

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/netutil"
)

type teamctlNodeAuthKey struct{}

type teamctlNodeAuth struct {
	NodeID     string
	NodeSecret string
}

func withTeamctlNodeAuth(ctx context.Context, env []string) context.Context {
	nodeID := strings.TrimSpace(lookupTeamCTLEnv(env, "TEAMCTL_NODE_ID"))
	nodeSecret := strings.TrimSpace(lookupTeamCTLEnv(env, "TEAMCTL_NODE_SECRET"))
	if nodeID == "" && nodeSecret == "" {
		return ctx
	}
	return context.WithValue(ctx, teamctlNodeAuthKey{}, teamctlNodeAuth{
		NodeID:     nodeID,
		NodeSecret: nodeSecret,
	})
}

func applyTeamctlNodeHeaders(ctx context.Context, req *http.Request) {
	if req == nil || ctx == nil {
		return
	}
	if auth, ok := ctx.Value(teamctlNodeAuthKey{}).(teamctlNodeAuth); ok {
		if auth.NodeID != "" {
			req.Header.Set("X-Node-ID", auth.NodeID)
		}
		if auth.NodeSecret != "" {
			req.Header.Set("X-Node-Secret", auth.NodeSecret)
		}
	}
}

func isRemoteTeamctlContext(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	auth, ok := ctx.Value(teamctlNodeAuthKey{}).(teamctlNodeAuth)
	if !ok {
		return false
	}
	return auth.NodeID != "" && NormalizeNodeID(auth.NodeID) != LocalNodeID
}

func uploadFileViaTeamExchange(ctx context.Context, baseURL, token, filePath, scope string, ttlHours int, pinned bool) ([]byte, error) {
	return uploadFileViaTeamExchangeWithMeta(ctx, baseURL, token, filePath, "", "", scope, ttlHours, pinned)
}

func uploadFileViaTeamExchangeWithMeta(ctx context.Context, baseURL, token, filePath, displayName, declaredMIME, scope string, ttlHours int, pinned bool) ([]byte, error) {
	resolved := resolveCLIMediaPath(filePath)
	f, err := os.Open(resolved)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var sniff [512]byte
	n, _ := io.ReadFull(f, sniff[:])
	_, _ = f.Seek(0, io.SeekStart)

	baseName, detectedMIME := DetectExchangeMeta(filepath.Base(resolved), declaredMIME, sniff[:n])
	relSource := sanitizeExchangeUploadSourcePath(filePath)

	q := url.Values{}
	q.Set("filename", baseName)
	if strings.TrimSpace(displayName) != "" {
		q.Set("display_name", strings.TrimSpace(displayName))
	}
	if relSource != "" {
		q.Set("source_path", relSource)
	}
	if strings.TrimSpace(scope) != "" {
		q.Set("scope", strings.TrimSpace(scope))
	}
	if ttlHours > 0 {
		q.Set("ttl_hours", fmt.Sprintf("%d", ttlHours))
	}
	if pinned {
		q.Set("pinned", "true")
	}

	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" || strings.TrimSpace(token) == "" {
		return nil, fmt.Errorf("TEAMCTL_URL and TEAMCTL_TOKEN are required")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/team/v1/exchange/put?"+q.Encode(), f)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(token))
	req.Header.Set("Content-Type", detectedMIME)
	if strings.TrimSpace(displayName) != "" {
		req.Header.Set("X-Display-Name", strings.TrimSpace(displayName))
	}
	if relSource != "" {
		req.Header.Set("X-Source-Path", relSource)
	}
	applyTeamctlNodeHeaders(ctx, req)

	client, cleanup := newExchangeHTTPClient()
	defer cleanup()
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("team tool API HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(bodyBytes)))
	}
	return bodyBytes, nil
}

func sanitizeExchangeUploadSourcePath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || filepath.IsAbs(trimmed) || (len(trimmed) >= 2 && trimmed[1] == ':') {
		return ""
	}
	return SanitizeExchangeSourcePath(trimmed)
}

func uploadLocalFileForTeamctl(ctx context.Context, baseURL, token, localPath, scope string) (string, error) {
	raw, err := uploadFileViaTeamExchange(ctx, baseURL, token, localPath, scope, 168, false)
	if err != nil {
		return "", err
	}
	var res struct {
		ID     string `json:"id"`
		URI    string `json:"uri"`
		Object *struct {
			ID  string `json:"id"`
			URI string `json:"uri"`
		} `json:"object"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return "", fmt.Errorf("decode exchange upload response: %w", err)
	}
	for _, uri := range []string{
		func() string {
			if res.Object != nil {
				return res.Object.URI
			}
			return ""
		}(),
		res.URI,
	} {
		if trimmed := strings.TrimSpace(uri); trimmed != "" {
			return trimmed, nil
		}
	}
	for _, id := range []string{
		func() string {
			if res.Object != nil {
				return res.Object.ID
			}
			return ""
		}(),
		res.ID,
	} {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			return "exchange://" + trimmed, nil
		}
	}
	return "", fmt.Errorf("exchange upload returned empty URI")
}

func dispatchExchangeCLI(ctx context.Context, group, action string, args []string, baseURL, token string, stdout, stderr io.Writer) (bool, error) {
	if group != "exchange" {
		return false, nil
	}
	switch action {
	case "put":
		return true, runExchangePut(ctx, args, baseURL, token, stdout, stderr)
	case "get":
		return true, runExchangeGet(ctx, args, baseURL, token, stdout, stderr)
	case "ls", "list":
		return true, runExchangeList(ctx, args, baseURL, token, stdout, stderr)
	case "rm", "delete":
		return true, runExchangeDelete(ctx, args, baseURL, token, stdout, stderr)
	case "pin":
		return true, runExchangePin(ctx, args, baseURL, token, stdout, stderr)
	case "stats":
		return true, runExchangeStats(ctx, args, baseURL, token, stdout, stderr)
	default:
		return true, fmt.Errorf("unknown exchange subcommand %q (want put|get|ls|rm|pin|stats)", action)
	}
}

func parseExchangeIDArg(raw string) string {
	trimmed := strings.TrimSpace(raw)
	return strings.TrimSpace(strings.TrimPrefix(trimmed, "exchange://"))
}

func newExchangeHTTPClient() (*http.Client, func()) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = func(r *http.Request) (*url.URL, error) {
		if r != nil && netutil.IsLoopbackHost(r.URL.Hostname()) {
			return nil, nil
		}
		return http.ProxyFromEnvironment(r)
	}
	return &http.Client{Timeout: 5 * time.Minute, Transport: transport}, transport.CloseIdleConnections
}

func parseFlagsInterspersed(fs *flag.FlagSet, args []string) error {
	var flagsPart, posPart []string
	boolFlags := map[string]bool{}
	fs.VisitAll(func(f *flag.Flag) {
		if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && bf.IsBoolFlag() {
			boolFlags[f.Name] = true
		}
	})
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") || a == "-" {
			posPart = append(posPart, a)
			continue
		}
		if a == "--" {
			posPart = append(posPart, args[i+1:]...)
			break
		}
		flagsPart = append(flagsPart, a)
		name := strings.TrimLeft(a, "-")
		if eqIdx := strings.IndexByte(name, '='); eqIdx >= 0 {
			continue
		}
		if !boolFlags[name] && i+1 < len(args) {
			i++
			flagsPart = append(flagsPart, args[i])
		}
	}
	return fs.Parse(append(flagsPart, posPart...))
}

func runExchangePut(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl exchange put", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	scope := fs.String("scope", "artifact", "artifact | seed | pinned")
	ttlStr := fs.String("ttl", "168h", "Object retention duration (e.g. 24h, 168h)")
	pinned := fs.Bool("pin", false, "Pin object to exempt from TTL GC")
	fileFlag := fs.String("file", "", "File path to upload")
	nameFlag := fs.String("name", "", "Optional readable display name for Feishu preview links")
	mimeFlag := fs.String("mime", "", "Optional explicit MIME content type")
	if err := parseFlagsInterspersed(fs, args); err != nil {
		return err
	}
	filePath := strings.TrimSpace(*fileFlag)
	if filePath == "" && fs.NArg() > 0 {
		filePath = strings.TrimSpace(fs.Arg(0))
	}
	if filePath == "" {
		return fmt.Errorf("usage: teamctl exchange put <path> [--name <label>] [--mime <type>] [--scope artifact|seed|pinned] [--ttl 168h] [--pin]")
	}
	ttlHours := 168
	if parsed, err := time.ParseDuration(strings.TrimSpace(*ttlStr)); err == nil && parsed > 0 {
		ttlHours = int(parsed.Hours())
		if ttlHours <= 0 {
			ttlHours = 1
		}
	}

	bodyBytes, err := uploadFileViaTeamExchangeWithMeta(ctx, baseURL, token, filePath, *nameFlag, *mimeFlag, *scope, ttlHours, *pinned)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintln(stdout, strings.TrimSpace(string(bodyBytes)))
	return nil
}

func runExchangeGet(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl exchange get", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	outPath := fs.String("out", "", "Output file or directory path")
	idFlag := fs.String("id", "", "Object ID or exchange:// URI")
	pathOnly := fs.Bool("path-only", false, "Return local CAS file path directly on same-node calls without copying")
	if err := parseFlagsInterspersed(fs, args); err != nil {
		return err
	}
	rawID := strings.TrimSpace(*idFlag)
	if rawID == "" && fs.NArg() > 0 {
		rawID = strings.TrimSpace(fs.Arg(0))
	}
	id := parseExchangeIDArg(rawID)
	if id == "" {
		return fmt.Errorf("usage: teamctl exchange get <exchange://obj_...|obj_...> [--out <path>] [--path-only]")
	}

	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" || strings.TrimSpace(token) == "" {
		return fmt.Errorf("TEAMCTL_URL and TEAMCTL_TOKEN are required")
	}

	if !isRemoteTeamctlContext(ctx) {
		if resolved, ok := tryResolveExchangeLocalPath(ctx, baseURL, token, id); ok {
			if *pathOnly {
				resJSON, _ := json.Marshal(map[string]any{
					"ok":        true,
					"id":        id,
					"path":      resolved.localPath,
					"transport": "local_direct",
					"readOnly":  true,
					"sizeBytes": resolved.sizeBytes,
				})
				_, _ = fmt.Fprintln(stdout, string(resJSON))
				return nil
			}
			target := resolveExchangeOutputTarget(strings.TrimSpace(*outPath), id)
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			n, copyErr := copyLocalRegularFileNoHardlink(resolved.localPath, target)
			if copyErr == nil {
				resJSON, _ := json.Marshal(map[string]any{
					"ok":        true,
					"id":        id,
					"path":      target,
					"transport": "local_copy",
					"sizeBytes": n,
				})
				_, _ = fmt.Fprintln(stdout, string(resJSON))
				return nil
			}
		} else if *pathOnly {
			return fmt.Errorf("local CAS path unavailable on this node; omit --path-only to download via HTTP")
		}
	} else if *pathOnly {
		return fmt.Errorf("--path-only is only available when running on the Hub node")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/team/v1/exchange/get/"+url.PathEscape(id), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(token))
	applyTeamctlNodeHeaders(ctx, req)

	client, cleanup := newExchangeHTTPClient()
	defer cleanup()
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		return fmt.Errorf("team tool API HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(errBytes)))
	}

	target := resolveExchangeOutputTarget(strings.TrimSpace(*outPath), id)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	outFile, err := os.Create(target)
	if err != nil {
		return err
	}
	n, cpErr := io.Copy(outFile, resp.Body)
	closeErr := outFile.Close()
	if cpErr != nil {
		return cpErr
	}
	if closeErr != nil {
		return closeErr
	}
	resJSON, _ := json.Marshal(map[string]any{"ok": true, "id": id, "path": target, "transport": "http_stream", "sizeBytes": n})
	_, _ = fmt.Fprintln(stdout, string(resJSON))
	return nil
}

type resolvedExchangeLocal struct {
	localPath string
	sizeBytes int64
}

func resolveExchangeOutputTarget(outPath, id string) string {
	target := strings.TrimSpace(outPath)
	if target == "" {
		target = id
	}
	if info, sErr := os.Stat(target); sErr == nil && info.IsDir() {
		target = filepath.Join(target, id)
	}
	return target
}

func tryResolveExchangeLocalPath(ctx context.Context, baseURL, token, id string) (resolvedExchangeLocal, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/team/v1/exchange/resolve/"+url.PathEscape(id), nil)
	if err != nil {
		return resolvedExchangeLocal{}, false
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(token))
	applyTeamctlNodeHeaders(ctx, req)
	client, cleanup := newExchangeHTTPClient()
	defer cleanup()
	resp, err := client.Do(req)
	if err != nil {
		return resolvedExchangeLocal{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resolvedExchangeLocal{}, false
	}
	var body struct {
		OK        bool                `json:"ok"`
		LocalPath string              `json:"localPath"`
		Object    *ExchangeObjectView `json:"object"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 128*1024)).Decode(&body); err != nil {
		return resolvedExchangeLocal{}, false
	}
	localPath := strings.TrimSpace(body.LocalPath)
	if !body.OK || localPath == "" {
		return resolvedExchangeLocal{}, false
	}
	info, err := os.Stat(localPath)
	if err != nil || !info.Mode().IsRegular() {
		return resolvedExchangeLocal{}, false
	}
	if body.Object != nil && info.Size() != body.Object.SizeBytes {
		return resolvedExchangeLocal{}, false
	}
	return resolvedExchangeLocal{localPath: localPath, sizeBytes: info.Size()}, true
}

func copyLocalRegularFileNoHardlink(srcPath, dstPath string) (int64, error) {
	src, err := os.Open(srcPath)
	if err != nil {
		return 0, err
	}
	defer src.Close()
	dst, err := os.Create(dstPath)
	if err != nil {
		return 0, err
	}
	n, cpErr := io.Copy(dst, src)
	closeErr := dst.Close()
	if cpErr != nil {
		return n, cpErr
	}
	if closeErr != nil {
		return n, closeErr
	}
	return n, nil
}

func runExchangeList(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl exchange ls", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	scope := fs.String("scope", "", "Filter by scope")
	limit := fs.Int("limit", 100, "Max objects")
	if err := parseFlagsInterspersed(fs, args); err != nil {
		return err
	}
	q := url.Values{}
	if strings.TrimSpace(*scope) != "" {
		q.Set("scope", strings.TrimSpace(*scope))
	}
	if *limit > 0 {
		q.Set("limit", fmt.Sprintf("%d", *limit))
	}
	path := "/api/team/v1/exchange/ls"
	if encoded := q.Encode(); encoded != "" {
		path += "?" + encoded
	}
	return callToolJSON(ctx, http.MethodGet, baseURL, token, path, nil, stdout)
}

func runExchangeDelete(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl exchange rm", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	idFlag := fs.String("id", "", "Object ID or exchange:// URI")
	if err := parseFlagsInterspersed(fs, args); err != nil {
		return err
	}
	rawID := strings.TrimSpace(*idFlag)
	if rawID == "" && fs.NArg() > 0 {
		rawID = strings.TrimSpace(fs.Arg(0))
	}
	id := parseExchangeIDArg(rawID)
	if id == "" {
		return fmt.Errorf("usage: teamctl exchange rm <exchange://obj_...|obj_...>")
	}
	return callToolJSON(ctx, http.MethodDelete, baseURL, token, "/api/team/v1/exchange/rm/"+url.PathEscape(id), nil, stdout)
}

func runExchangePin(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl exchange pin", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	unpin := fs.Bool("unpin", false, "Unpin object")
	idFlag := fs.String("id", "", "Object ID or exchange:// URI")
	if err := parseFlagsInterspersed(fs, args); err != nil {
		return err
	}
	rawID := strings.TrimSpace(*idFlag)
	if rawID == "" && fs.NArg() > 0 {
		rawID = strings.TrimSpace(fs.Arg(0))
	}
	id := parseExchangeIDArg(rawID)
	if id == "" {
		return fmt.Errorf("usage: teamctl exchange pin <exchange://obj_...|obj_...> [--unpin]")
	}
	return callToolJSON(ctx, http.MethodPost, baseURL, token, "/api/team/v1/exchange/pin/"+url.PathEscape(id), map[string]any{
		"pinned": !*unpin,
	}, stdout)
}

func runExchangeStats(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl exchange stats", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	if err := fs.Parse(args); err != nil {
		return err
	}
	return callToolJSON(ctx, http.MethodGet, baseURL, token, "/api/team/v1/exchange/stats", nil, stdout)
}

var _ = bytes.NewReader
