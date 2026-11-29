package codexupgrade

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/envutil"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

const (
	defaultNPMRegistryURL   = "https://registry.npmjs.org"
	maxRegistryResponseSize = 4 << 20
	registryLookupTimeout   = 15 * time.Second
)

func LookupLatestVersion(ctx context.Context, opts LatestVersionOptions) (string, error) {
	packageName := xutil.FirstNonEmpty(strings.TrimSpace(opts.PackageName), defaultPackageName)
	registryURL := resolveNPMRegistryURL(opts.RegistryURL, packageName, opts.Env)
	client := opts.HTTPClient
	if client == nil {
		client = httpClientFromEnv(opts.Env)
	}
	rawURL := strings.TrimRight(registryURL, "/") + "/" + url.PathEscape(packageName)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.npm.install-v1+json, application/json")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return "", fmt.Errorf("registry lookup failed: http %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var payload struct {
		DistTags map[string]string `json:"dist-tags"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxRegistryResponseSize)).Decode(&payload); err != nil {
		return "", err
	}
	latest := strings.TrimSpace(payload.DistTags["latest"])
	if latest == "" {
		return "", fmt.Errorf("registry response missing latest dist-tag for %s", packageName)
	}
	return latest, nil
}

func resolveNPMRegistryURL(explicit, packageName string, env []string) string {
	if trimmed := strings.TrimSpace(explicit); trimmed != "" {
		return trimmed
	}
	for _, key := range []string{"npm_config_registry", "NPM_CONFIG_REGISTRY"} {
		if val := strings.TrimSpace(lookupCaseInsensitiveEnv(env, key)); val != "" {
			return val
		}
	}
	scope := ""
	if strings.HasPrefix(packageName, "@") {
		if idx := strings.Index(packageName, "/"); idx > 1 {
			scope = packageName[:idx]
		}
	}
	for _, rcPath := range npmrcCandidatePaths(env) {
		if reg := readRegistryFromNPMRC(rcPath, scope); reg != "" {
			return reg
		}
	}
	return defaultNPMRegistryURL
}

func npmrcCandidatePaths(env []string) []string {
	var paths []string
	if custom := strings.TrimSpace(lookupCaseInsensitiveEnv(env, "npm_config_userconfig")); custom != "" {
		paths = append(paths, custom)
	}
	home := xutil.FirstNonEmpty(
		strings.TrimSpace(lookupCaseInsensitiveEnv(env, "HOME")),
		strings.TrimSpace(lookupCaseInsensitiveEnv(env, "USERPROFILE")),
	)
	if home == "" {
		if h, err := os.UserHomeDir(); err == nil {
			home = strings.TrimSpace(h)
		}
	}
	if home != "" {
		paths = append(paths, filepath.Join(home, ".npmrc"))
	}
	return paths
}

func readRegistryFromNPMRC(path, scope string) string {
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	scopedKey := ""
	if scope != "" {
		scopedKey = strings.ToLower(scope) + ":registry"
	}
	unscoped := ""
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		if v == "" {
			continue
		}
		if scopedKey != "" && k == scopedKey {
			return v
		}
		if k == "registry" && unscoped == "" {
			unscoped = v
		}
	}
	return unscoped
}

func InstallGlobal(ctx context.Context, version string, opts InstallOptions) error {
	_, err := InstallGlobalOutput(ctx, version, opts)
	return err
}

func InstallGlobalOutput(ctx context.Context, version string, opts InstallOptions) (string, error) {
	version = strings.TrimSpace(version)
	if version == "" {
		return "", fmt.Errorf("missing target version")
	}
	npmCommand := xutil.FirstNonEmpty(strings.TrimSpace(opts.NPMCommand), defaultNPMCommand)
	packageName := xutil.FirstNonEmpty(strings.TrimSpace(opts.PackageName), defaultPackageName)
	packageSpec := packageName + "@" + version
	out, err := runCommandWithEnv(ctx, opts.Env, npmCommand, "install", "-g", packageSpec)
	if err != nil {
		return cleanCommandOutput(out), fmt.Errorf("npm install %s failed: %w", packageSpec, err)
	}
	return cleanCommandOutput(out), nil
}

func runCommandWithEnv(ctx context.Context, env []string, name string, args ...string) (string, error) {
	if strings.TrimSpace(name) == "" {
		return "", exec.ErrNotFound
	}
	execName, execArgs, execEnv, resolveErr := npmInvocationWithEnv(env, name, args)
	if resolveErr != nil {
		return "", resolveErr
	}
	cmd := execlaunch.CommandContext(ctx, execName, execArgs...)
	cmd.Stdin = nil
	cmd.Env = execEnv
	prepareSubprocessPGID(cmd)
	output, err := cmd.CombinedOutput()
	if err == nil {
		return string(output), nil
	}
	text := cleanCommandOutput(string(output))
	if text == "" {
		return "", err
	}
	return text, fmt.Errorf("%w: %s", err, text)
}

func runCommandStdoutWithEnv(ctx context.Context, env []string, name string, args ...string) (string, error) {
	if strings.TrimSpace(name) == "" {
		return "", exec.ErrNotFound
	}
	execName, execArgs, execEnv, resolveErr := npmInvocationWithEnv(env, name, args)
	if resolveErr != nil {
		return "", resolveErr
	}
	cmd := execlaunch.CommandContext(ctx, execName, execArgs...)
	cmd.Stdin = nil
	cmd.Env = execEnv
	prepareSubprocessPGID(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return stdout.String(), nil
	}
	errText := cleanCommandOutput(stderr.String())
	if errText == "" {
		errText = cleanCommandOutput(stdout.String())
	}
	if errText == "" {
		return stdout.String(), err
	}
	return stdout.String(), fmt.Errorf("%w: %s", err, errText)
}

func httpClientFromEnv(env []string) *http.Client {
	if len(env) == 0 {
		return &http.Client{Timeout: registryLookupTimeout}
	}
	httpsProxy := parseOptionalProxyURL(xutil.FirstNonEmpty(
		strings.TrimSpace(lookupExactOrFoldEnv(env, "HTTPS_PROXY")),
		strings.TrimSpace(lookupExactOrFoldEnv(env, "https_proxy")),
	))
	httpProxy := parseOptionalProxyURL(xutil.FirstNonEmpty(
		strings.TrimSpace(lookupExactOrFoldEnv(env, "HTTP_PROXY")),
		strings.TrimSpace(lookupExactOrFoldEnv(env, "http_proxy")),
	))
	noProxy := xutil.FirstNonEmpty(
		strings.TrimSpace(lookupExactOrFoldEnv(env, "NO_PROXY")),
		strings.TrimSpace(lookupExactOrFoldEnv(env, "no_proxy")),
	)
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = func(req *http.Request) (*url.URL, error) {
		if req == nil || req.URL == nil {
			return nil, nil
		}
		if shouldBypassProxy(req.URL.Hostname(), noProxy) {
			return nil, nil
		}
		if strings.EqualFold(req.URL.Scheme, "https") && httpsProxy != nil {
			return httpsProxy, nil
		}
		if httpProxy != nil {
			return httpProxy, nil
		}
		return httpsProxy, nil
	}
	return &http.Client{
		Transport: transport,
		Timeout:   registryLookupTimeout,
	}
}

func parseOptionalProxyURL(raw string) *url.URL {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed == nil || strings.TrimSpace(parsed.Scheme) == "" || strings.TrimSpace(parsed.Host) == "" {
		return nil
	}
	return parsed
}

func shouldBypassProxy(host, noProxy string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	noProxy = strings.TrimSpace(noProxy)
	if host == "" || noProxy == "" {
		return false
	}
	for _, entry := range strings.Split(noProxy, ",") {
		item := strings.ToLower(strings.TrimSpace(entry))
		if item == "" {
			continue
		}
		if item == "*" {
			return true
		}
		if h, _, err := net.SplitHostPort(item); err == nil {
			item = h
		}
		if item == host {
			return true
		}
		trimmed := strings.TrimPrefix(item, ".")
		if trimmed != "" && (host == trimmed || strings.HasSuffix(host, "."+trimmed)) {
			return true
		}
	}
	return false
}

func lookupCaseInsensitiveEnv(env []string, key string) string {
	if val, ok := envutil.LookupFold(env, key); ok {
		return val
	}
	return ""
}

func lookupExactOrFoldEnv(env []string, key string) string {
	if runtime.GOOS == "windows" {
		return envutil.LookupFoldOrEmpty(env, key)
	}
	return envutil.LookupOrEmpty(env, key)
}

func cleanCommandOutput(value string) string {
	return strings.TrimSpace(strings.ReplaceAll(value, "\r\n", "\n"))
}
