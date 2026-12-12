package node

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/google/uuid"
	"github.com/kxn/codex-remote-feishu/internal/app/install"
	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/buildinfo"
	"github.com/kxn/codex-remote-feishu/internal/codexdaemon"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

const (
	defaultDiscoveryCacheTTL = 5 * time.Minute
	versionProbeTimeout      = 1500 * time.Millisecond
)

var (
	bootIDOnce    sync.Once
	processBootID string

	binaryIdentityOnce     sync.Once
	cachedBinaryPath       string
	cachedBuildFingerprint string
)

// BootID returns the per-process UUID for this node process. It stays constant
// across WebSocket reconnects and changes only when the process restarts.
func BootID() string {
	bootIDOnce.Do(func() {
		processBootID = uuid.NewString()
	})
	return processBootID
}

// DiscoverOptions controls node capability probing and caching behavior.
type DiscoverOptions struct {
	ForceProbe           bool
	DefaultWorkspaceRoot string
	CacheTTL             time.Duration
}

type cachedFileStat struct {
	path    string
	exists  bool
	size    int64
	modNano int64
}

type discoveryCacheEntry struct {
	envKey    string
	fetchedAt time.Time
	fileStats []cachedFileStat
	summary   team.NodeCapabilitySummary
}

var (
	discoveryCacheMu    sync.Mutex
	discoveryCacheState *discoveryCacheEntry
)

// InvalidateDiscoveryCache clears the cached node capability probe snapshot.
func InvalidateDiscoveryCache() {
	discoveryCacheMu.Lock()
	discoveryCacheState = nil
	discoveryCacheMu.Unlock()
}

// DiscoverCapabilities returns cached or freshly probed node capabilities,
// binary versions, zero-secret profile summaries, and runtime identity telemetry.
func DiscoverCapabilities(ctx context.Context, nodeID, agentVersion string) team.NodeCapabilitySummary {
	return DiscoverCapabilitiesWithOptions(ctx, nodeID, agentVersion, DiscoverOptions{})
}

// DiscoverCapabilitiesWithOptions probes node capabilities using opts.
func DiscoverCapabilitiesWithOptions(ctx context.Context, nodeID, agentVersion string, opts DiscoverOptions) team.NodeCapabilitySummary {
	if ctx == nil {
		ctx = context.Background()
	}
	ttl := opts.CacheTTL
	if ttl <= 0 {
		ttl = defaultDiscoveryCacheTTL
	}
	if opts.ForceProbe {
		config.InvalidateUserShellEnvCache()
	}

	effectiveVersion := strings.TrimSpace(agentVersion)
	if effectiveVersion == "" {
		effectiveVersion = string(buildinfo.CurrentFlavor())
	}
	defaultWorkspace := resolveExistingDefaultWorkspaceRoot(opts.DefaultWorkspaceRoot)
	envKey := discoveryEnvCacheKey(defaultWorkspace)
	now := time.Now().UTC()

	if !opts.ForceProbe {
		discoveryCacheMu.Lock()
		cached := discoveryCacheState
		if cached != nil && cached.envKey == envKey && now.Sub(cached.fetchedAt) < ttl && fileStatsUnchanged(cached.fileStats) {
			out := cloneCapabilitySummary(cached.summary)
			discoveryCacheMu.Unlock()
			out.NodeID = strings.TrimSpace(nodeID)
			out.AgentVersion = effectiveVersion
			out.Online = true
			out.LastHeartbeat = now
			return out
		}
		discoveryCacheMu.Unlock()
	}

	summary, stats := probeNodeCapabilities(ctx, nodeID, effectiveVersion, defaultWorkspace, now)

	discoveryCacheMu.Lock()
	discoveryCacheState = &discoveryCacheEntry{
		envKey:    envKey,
		fetchedAt: now,
		fileStats: stats,
		summary:   cloneCapabilitySummary(summary),
	}
	discoveryCacheMu.Unlock()

	return summary
}

func probeNodeCapabilities(ctx context.Context, nodeID, effectiveVersion, defaultWorkspace string, now time.Time) (team.NodeCapabilitySummary, []cachedFileStat) {
	hostname, _ := os.Hostname()
	exePath, buildFP := currentNodeBinaryIdentity(effectiveVersion)
	installMode := detectNodeInstallMode()

	backendsOrder := []string{"codex", "claude", "opencode", "antigravity", "deepseek"}
	backends := make([]string, 0, len(backendsOrder))
	backendsDetail := make([]team.NodeBackendCapability, len(backendsOrder))
	profiles := map[string][]string{}
	profilesDetail := map[string][]team.NodeLocalProfileSummary{}
	watchedFiles := make([]string, 0, 8)

	loaded, loadErr := config.LoadAppConfig()
	if strings.TrimSpace(loaded.Path) != "" {
		watchedFiles = append(watchedFiles, loaded.Path)
	}
	if codexCfgPath := codexConfigTomlPath(); codexCfgPath != "" {
		watchedFiles = append(watchedFiles, codexCfgPath)
	}
	if sockPath := codexdaemon.DefaultControlSocketPath(); sockPath != "" {
		watchedFiles = append(watchedFiles, sockPath)
	}

	installedMap := make(map[string]team.NodeBackendCapability, len(backendsOrder))
	if loadErr == nil {
		env := config.SupplementDetachedPATH(os.Environ())
		var wg sync.WaitGroup
		for i, backend := range backendsOrder {
			var binPath string
			var binErr error
			if backend == "codex" {
				binPath, binErr = resolveNodeCodexBinary(env, loaded)
			} else {
				binPath, binErr = resolveNodeBackendBinary(backend, env, loaded.Config)
			}
			capEntry := team.NodeBackendCapability{
				Backend:    backend,
				Installed:  binErr == nil && strings.TrimSpace(binPath) != "",
				BinaryPath: strings.TrimSpace(binPath),
			}
			if binErr != nil {
				capEntry.Reason = binErr.Error()
			}
			backendsDetail[i] = capEntry
			if capEntry.Installed {
				watchedFiles = append(watchedFiles, capEntry.BinaryPath)
				idx := i
				pathCopy := capEntry.BinaryPath
				wg.Add(1)
				go func() {
					defer wg.Done()
					probeCtx, cancel := context.WithTimeout(ctx, versionProbeTimeout)
					defer cancel()
					backendsDetail[idx].Version = probeNodeCLIVersion(probeCtx, pathCopy, env)
				}()
			}
		}
		wg.Wait()
	} else {
		for i, backend := range backendsOrder {
			backendsDetail[i] = team.NodeBackendCapability{
				Backend:   backend,
				Installed: false,
				Reason:    loadErr.Error(),
			}
		}
	}

	for _, entry := range backendsDetail {
		installedMap[entry.Backend] = entry
		if entry.Installed {
			backends = append(backends, entry.Backend)
		}
	}

	probeEnv := config.SupplementDetachedPATH(os.Environ())
	liveCtx, liveCancel := context.WithTimeout(ctx, versionProbeTimeout)
	liveInfo, liveErr := codexdaemon.Probe(liveCtx, installedMap["codex"].BinaryPath, probeEnv)
	liveCancel()
	liveCap := team.NodeBackendCapability{
		Backend:    "codex-live",
		Installed:  liveInfo.Running,
		Version:    xutil.FirstNonEmpty(strings.TrimSpace(liveInfo.AppServerVersion), strings.TrimSpace(liveInfo.CLIVersion)),
		BinaryPath: strings.TrimSpace(liveInfo.SocketPath),
		Reason:     strings.TrimSpace(liveInfo.Reason),
	}
	if !liveCap.Installed && liveCap.Reason == "" && liveErr != nil {
		liveCap.Reason = liveErr.Error()
	}
	backendsDetail = append(backendsDetail, liveCap)
	installedMap[liveCap.Backend] = liveCap
	if liveCap.Installed {
		backends = append(backends, liveCap.Backend)
	}

	codexProfs, codexModels := discoverCodexProfilesSafe()
	if len(codexProfs) > 0 {
		profiles["codex"] = codexProfs
	}
	codexCap := installedMap["codex"]
	codexDetail := make([]team.NodeLocalProfileSummary, 0, len(codexProfs)+1)
	codexDetail = append(codexDetail, team.NodeLocalProfileSummary{
		ID:        "default",
		Name:      "本机默认",
		Available: codexCap.Installed,
		Reason:    codexCap.Reason,
	})
	for _, name := range codexProfs {
		codexDetail = append(codexDetail, team.NodeLocalProfileSummary{
			ID:        name,
			Name:      name,
			Model:     codexModels[name],
			Available: codexCap.Installed,
			Reason:    codexCap.Reason,
		})
	}
	if len(codexDetail) > 0 {
		profilesDetail["codex"] = codexDetail
	}

	if loadErr == nil {
		claudeCap := installedMap["claude"]
		for _, profile := range config.ListClaudeProfiles(loaded.Config) {
			profiles["claude"] = append(profiles["claude"], profile.Name)
			status := ""
			if !profile.BuiltIn {
				_, _, status = config.ExpandClaudeProfile(loaded.Config, profile.ClaudeProfileConfig)
			}
			avail := claudeCap.Installed && status == ""
			reason := status
			if !claudeCap.Installed && reason == "" {
				reason = claudeCap.Reason
			}
			profilesDetail["claude"] = append(profilesDetail["claude"], team.NodeLocalProfileSummary{
				ID:        profile.ID,
				Name:      profile.Name,
				Model:     strings.TrimSpace(profile.Model),
				Available: avail,
				Reason:    reason,
			})
		}

		ocCap := installedMap["opencode"]
		for _, profile := range config.ListOpenCodeProfiles(loaded.Config) {
			profiles["opencode"] = append(profiles["opencode"], profile.Name)
			status := ""
			if !profile.BuiltIn {
				_, _, status = config.ExpandOpenCodeProfile(loaded.Config, profile.OpenCodeAPIProfileSecretConfig)
			}
			avail := ocCap.Installed && status == ""
			reason := status
			if !ocCap.Installed && reason == "" {
				reason = ocCap.Reason
			}
			profilesDetail["opencode"] = append(profilesDetail["opencode"], team.NodeLocalProfileSummary{
				ID:        profile.ID,
				Name:      profile.Name,
				Model:     strings.TrimSpace(profile.Model),
				Available: avail,
				Reason:    reason,
			})
		}

		dsCap := installedMap["deepseek"]
		for _, profile := range config.ListDeepSeekProfiles(loaded.Config) {
			profiles["deepseek"] = append(profiles["deepseek"], profile.Name)
			status := ""
			if !profile.BuiltIn {
				_, _, status = config.ExpandDeepSeekProfile(loaded.Config, profile.DeepSeekProfileConfig)
			}
			avail := dsCap.Installed && status == ""
			reason := status
			if !dsCap.Installed && reason == "" {
				reason = dsCap.Reason
			}
			profilesDetail["deepseek"] = append(profilesDetail["deepseek"], team.NodeLocalProfileSummary{
				ID:        profile.ID,
				Name:      profile.Name,
				Model:     strings.TrimSpace(profile.Model),
				Available: avail,
				Reason:    reason,
			})
		}

		agyCap := installedMap["antigravity"]
		for _, profile := range config.ListAntigravityProfiles(loaded.Config) {
			profiles["antigravity"] = append(profiles["antigravity"], profile.Name)
			profilesDetail["antigravity"] = append(profilesDetail["antigravity"], team.NodeLocalProfileSummary{
				ID:        profile.ID,
				Name:      profile.Name,
				Model:     strings.TrimSpace(profile.Model),
				Available: agyCap.Installed,
				Reason:    agyCap.Reason,
			})
		}
	}

	summary := team.NodeCapabilitySummary{
		NodeID:               strings.TrimSpace(nodeID),
		Hostname:             strings.TrimSpace(hostname),
		OS:                   runtime.GOOS,
		Arch:                 runtime.GOARCH,
		AgentVersion:         effectiveVersion,
		BootID:               BootID(),
		BuildFingerprint:     buildFP,
		ProtocolVersion:      nodehub.ProtocolVersion,
		DefaultWorkspaceRoot: defaultWorkspace,
		InstallMode:          installMode,
		ExecutablePath:       exePath,
		Backends:             backends,
		LocalProfiles:        profiles,
		BackendsDetail:       backendsDetail,
		LocalProfilesDetail:  profilesDetail,
		Online:               true,
		LastHeartbeat:        now,
	}
	return summary, captureFileStats(watchedFiles)
}

func currentNodeBinaryIdentity(version string) (string, string) {
	binaryIdentityOnce.Do(func() {
		id, err := relayruntime.CurrentBinaryIdentityWithBranch(version, "")
		if err == nil {
			cachedBinaryPath = strings.TrimSpace(id.BinaryPath)
			cachedBuildFingerprint = strings.TrimSpace(id.BuildFingerprint)
			return
		}
		if exe, exeErr := os.Executable(); exeErr == nil {
			cachedBinaryPath = strings.TrimSpace(exe)
		}
	})
	return cachedBinaryPath, cachedBuildFingerprint
}

func detectNodeInstallMode() string {
	switch runtime.GOOS {
	case "linux":
		if strings.TrimSpace(os.Getenv("INVOCATION_ID")) != "" || strings.TrimSpace(os.Getenv("JOURNAL_STREAM")) != "" {
			return string(install.ServiceManagerSystemdUser)
		}
		if home := userHome(); home != "" {
			unitPath := filepath.Join(home, ".config", "systemd", "user", install.NodeLinuxSystemdUnitName)
			if info, err := os.Stat(unitPath); err == nil && !info.IsDir() {
				return string(install.ServiceManagerSystemdUser)
			}
		}
	case "darwin":
		if strings.Contains(os.Getenv("XPC_SERVICE_NAME"), install.NodeDarwinLaunchdLabel) {
			return string(install.ServiceManagerLaunchdUser)
		}
		if home := userHome(); home != "" {
			plistPath := filepath.Join(home, "Library", "LaunchAgents", install.NodeDarwinLaunchdLabel+".plist")
			if info, err := os.Stat(plistPath); err == nil && !info.IsDir() {
				return string(install.ServiceManagerLaunchdUser)
			}
		}
	case "windows":
		if home := userHome(); home != "" {
			xmlPath := filepath.Join(home, "AppData", "Local", "codex-remote-node", install.NodeWindowsTaskName+".xml")
			if info, err := os.Stat(xmlPath); err == nil && !info.IsDir() {
				return string(install.ServiceManagerTaskSchedulerLogon)
			}
		}
	}
	return string(install.ServiceManagerDetached)
}

func resolveExistingDefaultWorkspaceRoot(configured string) string {
	trimmed := strings.TrimSpace(configured)
	if trimmed != "" {
		clean := filepath.Clean(trimmed)
		if info, err := os.Stat(clean); err == nil && info.IsDir() {
			return clean
		}
	}
	if home := userHome(); home != "" {
		cleanHome := filepath.Clean(home)
		if info, err := os.Stat(cleanHome); err == nil && info.IsDir() {
			return cleanHome
		}
	}
	if wd, err := os.Getwd(); err == nil && strings.TrimSpace(wd) != "" {
		return filepath.Clean(wd)
	}
	if trimmed != "" {
		return filepath.Clean(trimmed)
	}
	return filepath.Clean(DefaultNodeStateDir())
}

func resolveDefaultWorkspaceRoot(configured string) string {
	if trimmed := strings.TrimSpace(configured); trimmed != "" {
		return filepath.Clean(trimmed)
	}
	if home := userHome(); home != "" {
		return filepath.Clean(home)
	}
	if wd, err := os.Getwd(); err == nil && strings.TrimSpace(wd) != "" {
		return filepath.Clean(wd)
	}
	return filepath.Clean(DefaultNodeStateDir())
}

func discoveryEnvCacheKey(defaultWorkspace string) string {
	keys := []string{
		config.UnifiedConfigEnvPath,
		"CODEX_HOME",
		"CLAUDE_CONFIG_DIR",
		"DSH_HOME",
		"HOME",
		"USERPROFILE",
		"PATH",
		config.CodexRealBinaryEnv,
		config.ClaudeBinaryEnv,
		config.OpenCodeBinaryEnv,
		config.AntigravityBinaryEnv,
		config.DeepSeekBinaryEnv,
	}
	var b strings.Builder
	b.WriteString(defaultWorkspace)
	for _, k := range keys {
		b.WriteByte('\x00')
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(os.Getenv(k))
	}
	return b.String()
}

func captureFileStats(paths []string) []cachedFileStat {
	out := make([]cachedFileStat, 0, len(paths))
	seen := make(map[string]struct{}, len(paths))
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		info, err := os.Stat(p)
		if err != nil {
			out = append(out, cachedFileStat{path: p, exists: false})
			continue
		}
		out = append(out, cachedFileStat{
			path:    p,
			exists:  true,
			size:    info.Size(),
			modNano: info.ModTime().UnixNano(),
		})
	}
	return out
}

func fileStatsUnchanged(stats []cachedFileStat) bool {
	for _, st := range stats {
		info, err := os.Stat(st.path)
		if err != nil {
			if st.exists {
				return false
			}
			continue
		}
		if !st.exists || info.Size() != st.size || info.ModTime().UnixNano() != st.modNano {
			return false
		}
	}
	return true
}

func cloneCapabilitySummary(in team.NodeCapabilitySummary) team.NodeCapabilitySummary {
	out := in
	if in.Backends != nil {
		out.Backends = append([]string(nil), in.Backends...)
	}
	if in.BackendsDetail != nil {
		out.BackendsDetail = append([]team.NodeBackendCapability(nil), in.BackendsDetail...)
	}
	if in.LocalProfiles != nil {
		out.LocalProfiles = make(map[string][]string, len(in.LocalProfiles))
		for k, v := range in.LocalProfiles {
			out.LocalProfiles[k] = append([]string(nil), v...)
		}
	}
	if in.LocalProfilesDetail != nil {
		out.LocalProfilesDetail = make(map[string][]team.NodeLocalProfileSummary, len(in.LocalProfilesDetail))
		for k, v := range in.LocalProfilesDetail {
			out.LocalProfilesDetail[k] = append([]team.NodeLocalProfileSummary(nil), v...)
		}
	}
	return out
}

func probeNodeCLIVersion(ctx context.Context, binaryPath string, baseEnv []string) string {
	binaryPath = strings.TrimSpace(binaryPath)
	if binaryPath == "" {
		return ""
	}
	cmd := execlaunch.CommandContextWithEnv(ctx, binaryPath, baseEnv, "--version")
	cmd.Stdin = nil
	stdout := xutil.NewLimitedUTF8Buffer(512)
	stderr := xutil.NewLimitedUTF8Buffer(512)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		return ""
	}
	return parseNodeCLIVersionString(stdout.String() + "\n" + stderr.String())
}

func parseNodeCLIVersionString(raw string) string {
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		for _, field := range strings.Fields(line) {
			candidate := strings.TrimPrefix(strings.Trim(field, "(),[]"), "v")
			if len(candidate) >= 3 && candidate[0] >= '0' && candidate[0] <= '9' && strings.Count(candidate, ".") >= 1 {
				return candidate
			}
		}
		return line
	}
	return ""
}

func userHome() string {
	home, _ := os.UserHomeDir()
	return home
}

func codexConfigTomlPath() string {
	codexHome := strings.TrimSpace(os.Getenv("CODEX_HOME"))
	if codexHome == "" {
		home := userHome()
		if home == "" {
			return ""
		}
		codexHome = filepath.Join(home, ".codex")
	}
	return filepath.Join(codexHome, "config.toml")
}

// discoverCodexProfileNamesOnly extracts ONLY profile names from $CODEX_HOME/config.toml
// (falling back to ~/.codex/config.toml), never secret values.
func discoverCodexProfileNamesOnly() []string {
	names, _ := discoverCodexProfilesSafe()
	return names
}

func discoverCodexProfilesSafe() ([]string, map[string]string) {
	cfgPath := codexConfigTomlPath()
	if cfgPath == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		return nil, nil
	}
	var parsed struct {
		Profiles map[string]struct {
			Model string `toml:"model"`
		} `toml:"profiles"`
	}
	if _, err := toml.Decode(string(raw), &parsed); err != nil || len(parsed.Profiles) == 0 {
		return nil, nil
	}
	names := make([]string, 0, len(parsed.Profiles))
	models := make(map[string]string, len(parsed.Profiles))
	for k, v := range parsed.Profiles {
		if trimmed := strings.TrimSpace(k); trimmed != "" {
			names = append(names, trimmed)
			if m := strings.TrimSpace(v.Model); m != "" {
				models[trimmed] = m
			}
		}
	}
	sort.Strings(names)
	return names, models
}

func RunDoctor(ctx context.Context, cfg NodeConfig, agentVersion string) team.NodeDoctorReport {
	caps := DiscoverCapabilitiesWithOptions(ctx, cfg.NodeID, agentVersion, DiscoverOptions{
		ForceProbe:           true,
		DefaultWorkspaceRoot: cfg.WorkspaceRootDir,
	})
	rep := team.NodeDoctorReport{
		NodeID:           cfg.NodeID,
		OS:               caps.OS,
		Arch:             caps.Arch,
		Hostname:         caps.Hostname,
		AgentVersion:     caps.AgentVersion,
		StateDir:         cfg.StateDir,
		Backends:         caps.Backends,
		LocalProfiles:    caps.LocalProfiles,
		CodexWriterLocks: inspectCodexThreadWriterLocks(),
		CheckedAt:        time.Now().UTC(),
	}
	if out, err := runCmdOutput(ctx, "", "git", "--version"); err == nil {
		rep.GitVersion = strings.TrimSpace(out)
	} else {
		rep.Warnings = append(rep.Warnings, "git binary unavailable: "+err.Error())
	}
	if out, err := runCmdOutput(ctx, "", "git", "--exec-path"); err == nil {
		rep.GitExecPath = strings.TrimSpace(out)
	}
	if cfg.StateDir != "" {
		if err := os.MkdirAll(cfg.StateDir, 0o755); err == nil {
			probe, err := os.CreateTemp(cfg.StateDir, ".doctor-write-*")
			if err == nil {
				_ = probe.Close()
				_ = os.Remove(probe.Name())
				rep.StateWritable = true
			} else {
				rep.Warnings = append(rep.Warnings, "stateDir not writable: "+err.Error())
			}
		} else {
			rep.Warnings = append(rep.Warnings, "stateDir mkdir failed: "+err.Error())
		}
	}
	return rep
}

func ValidateWorkspaceLocal(ctx context.Context, path string) (*team.WorkspaceProbeResult, error) {
	path = strings.TrimSpace(path)
	res := &team.WorkspaceProbeResult{Path: path}
	if path == "" {
		res.Error = "workspace path is empty"
		return res, nil
	}
	info, err := os.Stat(path)
	if err != nil {
		res.Error = err.Error()
		return res, nil
	}
	res.Exists = true
	res.IsDir = info.IsDir()
	if !res.IsDir {
		res.Error = "workspace path is not a directory"
		return res, nil
	}

	root, err := runCmdOutput(ctx, path, "git", "rev-parse", "--show-toplevel")
	if err != nil {
		return res, nil
	}
	res.IsGit = true
	res.RepoRoot = strings.TrimSpace(root)
	if sha, err := runCmdOutput(ctx, path, "git", "rev-parse", "HEAD"); err == nil {
		res.HeadSHA = strings.TrimSpace(sha)
	}
	if branch, err := runCmdOutput(ctx, path, "git", "rev-parse", "--abbrev-ref", "HEAD"); err == nil {
		res.Branch = strings.TrimSpace(branch)
	}
	if statusOut, err := runCmdOutput(ctx, path, "git", "status", "--porcelain"); err == nil && strings.TrimSpace(statusOut) != "" {
		res.IsDirty = true
		lines := strings.Split(strings.TrimSpace(statusOut), "\n")
		if len(lines) > 20 {
			lines = lines[:20]
		}
		res.DirtyFiles = lines
	}
	return res, nil
}

func runCmdOutput(ctx context.Context, workDir, name string, args ...string) (string, error) {
	cmd := execlaunch.CommandContext(ctx, name, args...)
	if workDir != "" {
		cmd.Dir = workDir
	}
	raw, err := cmd.CombinedOutput()
	out := execlaunch.DecodeConsoleOutput(raw)
	if err != nil {
		return out, err
	}
	return out, nil
}
