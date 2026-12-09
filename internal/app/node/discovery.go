package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
)

func DiscoverCapabilities(ctx context.Context, nodeID, agentVersion string) team.NodeCapabilitySummary {
	hostname, _ := os.Hostname()
	backends := make([]string, 0, 5)
	profiles := map[string][]string{}

	// Advertise exactly the executable contract used by dispatch. The node
	// agent itself is not evidence that a DeepSeek harness is installed.
	loaded, err := config.LoadAppConfig()
	if err == nil {
		env := config.SupplementDetachedPATH(os.Environ())
		for _, backend := range []string{"codex", "claude", "opencode", "antigravity", "deepseek"} {
			if backend == "codex" {
				if _, err := resolveNodeCodexBinary(env, loaded); err == nil {
					backends = append(backends, backend)
				}
			} else if _, err := resolveNodeBackendBinary(backend, env, loaded.Config); err == nil {
				backends = append(backends, backend)
			}
		}
	}

	if codexProfs := discoverCodexProfileNamesOnly(); len(codexProfs) > 0 {
		profiles["codex"] = codexProfs
	}
	if err == nil {
		for _, profile := range config.ListClaudeProfiles(loaded.Config) {
			profiles["claude"] = append(profiles["claude"], profile.Name)
		}
		for _, profile := range config.ListOpenCodeProfiles(loaded.Config) {
			profiles["opencode"] = append(profiles["opencode"], profile.Name)
		}
		for _, profile := range config.ListDeepSeekProfiles(loaded.Config) {
			profiles["deepseek"] = append(profiles["deepseek"], profile.Name)
		}
		for _, profile := range config.ListAntigravityProfiles(loaded.Config) {
			profiles["antigravity"] = append(profiles["antigravity"], profile.Name)
		}
	}

	return team.NodeCapabilitySummary{
		NodeID:        strings.TrimSpace(nodeID),
		Hostname:      strings.TrimSpace(hostname),
		OS:            runtime.GOOS,
		Arch:          runtime.GOARCH,
		AgentVersion:  strings.TrimSpace(agentVersion),
		Backends:      backends,
		LocalProfiles: profiles,
		Online:        true,
		LastHeartbeat: time.Now().UTC(),
	}
}

func userHome() string {
	home, _ := os.UserHomeDir()
	return home
}

// discoverCodexProfileNamesOnly extracts ONLY profile names from $CODEX_HOME/config.toml
// (falling back to ~/.codex/config.toml), never secret values.
func discoverCodexProfileNamesOnly() []string {
	codexHome := strings.TrimSpace(os.Getenv("CODEX_HOME"))
	if codexHome == "" {
		home := userHome()
		if home == "" {
			return nil
		}
		codexHome = filepath.Join(home, ".codex")
	}
	raw, err := os.ReadFile(filepath.Join(codexHome, "config.toml"))
	if err != nil {
		return nil
	}
	var parsed struct {
		Profiles map[string]any `toml:"profiles"`
	}
	if _, err := toml.Decode(string(raw), &parsed); err != nil || len(parsed.Profiles) == 0 {
		return nil
	}
	names := make([]string, 0, len(parsed.Profiles))
	for k := range parsed.Profiles {
		if trimmed := strings.TrimSpace(k); trimmed != "" {
			names = append(names, trimmed)
		}
	}
	sort.Strings(names)
	return names
}

func discoverJSONProfileKeysOnly(path string) []string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || len(obj) == 0 {
		return nil
	}
	names := make([]string, 0, len(obj))
	for k := range obj {
		if trimmed := strings.TrimSpace(k); trimmed != "" {
			names = append(names, trimmed)
		}
	}
	sort.Strings(names)
	return names
}

func RunDoctor(ctx context.Context, cfg NodeConfig, agentVersion string) team.NodeDoctorReport {
	caps := DiscoverCapabilities(ctx, cfg.NodeID, agentVersion)
	rep := team.NodeDoctorReport{
		NodeID:        cfg.NodeID,
		OS:            caps.OS,
		Arch:          caps.Arch,
		Hostname:      caps.Hostname,
		AgentVersion:  agentVersion,
		StateDir:      cfg.StateDir,
		Backends:      caps.Backends,
		LocalProfiles: caps.LocalProfiles,
		CheckedAt:     time.Now().UTC(),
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
