package codexupgrade

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/envutil"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

func LookupLatestVersion(ctx context.Context, opts LatestVersionOptions) (string, error) {
	packageName := xutil.FirstNonEmpty(strings.TrimSpace(opts.PackageName), defaultPackageName)
	registryURL := xutil.FirstNonEmpty(strings.TrimSpace(opts.RegistryURL), "https://registry.npmjs.org")
	client := opts.HTTPClient
	if client == nil {
		client = httpClientFromEnv(opts.Env)
	}
	rawURL := strings.TrimRight(registryURL, "/") + "/" + url.PathEscape(packageName)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json")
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
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return "", err
	}
	latest := strings.TrimSpace(payload.DistTags["latest"])
	if latest == "" {
		return "", fmt.Errorf("registry response missing latest dist-tag for %s", packageName)
	}
	return latest, nil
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
	name, args, resolveErr := npmInvocationWithEnv(env, name, args)
	if resolveErr != nil {
		return "", resolveErr
	}
	cmd := execlaunch.CommandContext(ctx, name, args...)
	cmd.Stdin = nil
	if len(env) > 0 {
		cmd.Env = append([]string{}, env...)
	}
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

func httpClientFromEnv(env []string) *http.Client {
	if len(env) == 0 {
		return &http.Client{}
	}
	proxyRaw := xutil.FirstNonEmpty(
		strings.TrimSpace(envutil.LookupOrEmpty(env, "HTTPS_PROXY")),
		strings.TrimSpace(envutil.LookupOrEmpty(env, "https_proxy")),
		strings.TrimSpace(envutil.LookupOrEmpty(env, "HTTP_PROXY")),
		strings.TrimSpace(envutil.LookupOrEmpty(env, "http_proxy")),
	)
	if proxyRaw == "" {
		return &http.Client{}
	}
	parsed, err := url.Parse(proxyRaw)
	if err != nil || parsed == nil || strings.TrimSpace(parsed.Scheme) == "" || strings.TrimSpace(parsed.Host) == "" {
		return &http.Client{}
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = http.ProxyURL(parsed)
	return &http.Client{Transport: transport}
}

func cleanCommandOutput(value string) string {
	return strings.TrimSpace(strings.ReplaceAll(value, "\r\n", "\n"))
}
