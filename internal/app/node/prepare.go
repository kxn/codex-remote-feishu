package node

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/app/workspacestatus"
	"github.com/kxn/codex-remote-feishu/internal/atomicfile"
	"github.com/kxn/codex-remote-feishu/internal/config"
)

var ErrOAuthDispatchForbidden = errors.New("ERR_OAUTH_DISPATCH_FORBIDDEN")

func PrepareRunContext(ctx context.Context, cfg NodeConfig, req team.PrepareRunRequest) (*team.PrepareRunResult, error) {
	if err := validateModelDispatchPolicy(req.Backend, req.ModelSource, req.HubProvider); err != nil {
		return nil, err
	}
	cfg = cfg.Normalized("")
	roleID := sanitizeNodeToken(req.RoleID, "role")
	projectID := sanitizeNodeToken(req.ProjectID, "default")

	roleHome := filepath.Join(cfg.StateDir, "roles", roleID)
	teamHome := filepath.Join(cfg.StateDir, "projects", projectID, roleID)
	runID := strings.TrimSpace(req.RunID)
	if runID == "" {
		runID = team.NewID("prepare")
	}
	runtimeDir := filepath.Join(cfg.StateDir, "runs", sanitizeNodeToken(runID, "run"))
	prepared := false
	defer func() {
		if !prepared {
			_ = os.RemoveAll(runtimeDir)
		}
	}()
	roleWorkspace := filepath.Join(roleHome, "workspace")
	roleBinDir := filepath.Join(roleHome, "bin")
	memoryDir := filepath.Join(runtimeDir, "memory")

	for _, dir := range []string{roleHome, teamHome, roleWorkspace, roleBinDir, memoryDir, filepath.Join(roleHome, "skills")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create role directory %s: %w", dir, err)
		}
	}
	if _, err := team.EnsureRoleKitHome(roleHome); err != nil {
		return nil, err
	}
	if _, err := team.EnsureProjectMemoryHome(teamHome); err != nil {
		return nil, err
	}

	if err := team.ReconcileRoleKit(roleHome, req.RoleKitSyncManifest, req.RoleKitSyncPartial, req.RoleKitSyncWarnings); err != nil {
		return nil, err
	}

	var digestSrc strings.Builder
	for _, mem := range req.MemorySyncDelta {
		digestSrc.WriteString(mem.Scope)
		digestSrc.WriteByte(':')
		digestSrc.WriteString(mem.Key)
		digestSrc.WriteByte(':')
		digestSrc.WriteString(mem.Content)
		digestSrc.WriteByte('\n')
	}
	if digestSrc.Len() > 0 {
		memPath := filepath.Join(memoryDir, "startup.md")
		if err := atomicfile.Write(memPath, []byte(digestSrc.String()), 0o644); err != nil {
			return nil, fmt.Errorf("write startup memory: %w", err)
		}
	}

	promptPath := filepath.Join(runtimeDir, "standing-prompt.md")
	if prompt := strings.TrimSpace(req.StandingPrompt); prompt != "" {
		prompt = strings.ReplaceAll(prompt, "$CODEX_REMOTE_TEAM_HOME", teamHome)
		prompt += "\n\n## 执行节点实际工具箱（以此处实际安装内容为准）\n" + team.FormatRoleKitPromptSectionForNode(roleHome, strings.EqualFold(req.Mode, "dm"), true)
		if warnings := team.ReadRoleKitSyncWarnings(roleHome); len(warnings) > 0 {
			prompt += "\n\n## 工具同步与恢复提示\n" + team.FormatRoleKitSyncWarnings(roleHome, warnings)
		}
		hashPath := filepath.Join(runtimeDir, "standing-prompt.sha256")
		sum := sha256.Sum256([]byte(prompt))
		wantHash := hex.EncodeToString(sum[:])
		existingHash, _ := os.ReadFile(hashPath)
		if strings.TrimSpace(string(existingHash)) != wantHash {
			if err := atomicfile.Write(promptPath, []byte(prompt+"\n"), 0o644); err != nil {
				return nil, fmt.Errorf("write standing prompt: %w", err)
			}
			_ = atomicfile.Write(hashPath, []byte(wantHash+"\n"), 0o644)
		}
	}
	if strings.TrimSpace(req.StandingPrompt) == "" {
		promptPath = ""
	}

	tokenVal := strings.TrimSpace(req.TaskToken)
	tokenName := "role.token"
	if tokenVal == "" {
		tokenVal = strings.TrimSpace(req.RoleToken)
	} else if strings.TrimSpace(req.TaskID) != "" {
		tokenName = "task_" + sanitizeNodeToken(req.TaskID, "task") + ".token"
	}
	tokenFilePath := filepath.Join(runtimeDir, tokenName)
	if tokenVal != "" {
		if err := atomicfile.Write(tokenFilePath, []byte(tokenVal+"\n"), 0o600); err != nil {
			return nil, fmt.Errorf("write token file: %w", err)
		}
	}

	if !strings.EqualFold(strings.TrimSpace(req.Mode), "dm") {
		runBinDir := filepath.Join(runtimeDir, "bin")
		if err := os.MkdirAll(runBinDir, 0o700); err != nil {
			return nil, err
		}
		if err := writeTeamctlWrapperShim(runBinDir, cfg, req.HubTeamAPIURL, tokenFilePath); err != nil {
			return nil, err
		}
	}

	workDir := roleWorkspace
	var resolvedWorktreeSHA string
	seedRef := strings.TrimSpace(req.SeedObjectID)
	if seedRef == "" {
		seedRef = strings.TrimSpace(req.SeedObjectSHA256)
	}
	switch strings.ToLower(strings.TrimSpace(req.WorkspaceKind)) {
	case "git":
		if strings.TrimSpace(cfg.HubBaseURL) != "" && strings.TrimSpace(req.ProjectID) != "" {
			syncedDir, sha, syncErr := SyncProjectGitWorktree(ctx, cfg, req)
			if syncErr != nil {
				return nil, fmt.Errorf("sync git worktree: %w", syncErr)
			}
			workDir = syncedDir
			resolvedWorktreeSHA = sha
		} else if ws := strings.TrimSpace(req.WorkspacePath); ws != "" {
			if info, err := os.Stat(ws); err == nil && info.IsDir() {
				workDir = ws
			}
		}
	case "non_git":
		if seedRef != "" && strings.TrimSpace(cfg.HubBaseURL) != "" {
			unpackedDir, seedErr := UnpackSeedSnapshot(ctx, cfg, req.ProjectID, req.RoleID, team.ExecutionWorkspaceTaskID(req.TaskID, req.TaskIsolated), seedRef)
			if seedErr != nil {
				return nil, fmt.Errorf("unpack workspace seed: %w", seedErr)
			}
			workDir = unpackedDir
		} else if ws := strings.TrimSpace(req.WorkspacePath); ws != "" {
			if info, err := os.Stat(ws); err == nil && info.IsDir() {
				workDir = ws
			}
		}
	default:
		if ws := strings.TrimSpace(req.WorkspacePath); ws != "" {
			if info, err := os.Stat(ws); err == nil && info.IsDir() {
				workDir = ws
			}
		}
	}

	var defaultNotice string
	if sameDefaultWorkspace(workDir, roleWorkspace) {
		dir, _, notice, defaultErr := PrepareDefaultWorkspace(ctx, cfg, req, roleWorkspace)
		if defaultErr != nil {
			return nil, fmt.Errorf("prepare project default workspace: %w", defaultErr)
		}
		workDir, defaultNotice = dir, notice
	}

	var attachmentPaths map[string]string
	if len(req.InboundAttachments) > 0 && strings.TrimSpace(cfg.HubBaseURL) != "" {
		attDir := filepath.Join(workDir, ".team-attachments", sanitizeNodeToken(runID, "run"))
		if err := os.MkdirAll(attDir, 0o755); err != nil {
			return nil, err
		}
		attachmentPaths = make(map[string]string, len(req.InboundAttachments)*2)
		for idx, att := range req.InboundAttachments {
			exchID := strings.TrimPrefix(strings.TrimSpace(att.ExchangeID), "exchange://")
			if exchID == "" {
				continue
			}
			baseName := filepath.Base(strings.TrimSpace(att.Filename))
			if baseName == "" || baseName == "." || baseName == string(filepath.Separator) {
				baseName = fmt.Sprintf("attachment-%d.bin", idx+1)
			}
			dst := filepath.Join(attDir, fmt.Sprintf("%02d-%s", idx+1, sanitizeNodeToken(baseName, "file")))
			if ext := filepath.Ext(baseName); ext != "" && !strings.HasSuffix(dst, ext) {
				dst += ext
			}
			if _, dlErr := DownloadFromExchange(ctx, cfg, exchID, dst); dlErr != nil {
				return nil, fmt.Errorf("download inbound attachment %s: %w", exchID, dlErr)
			}
			if orig := strings.TrimSpace(att.OriginalPath); orig != "" {
				attachmentPaths[orig] = dst
			}
			attachmentPaths["exchange://"+exchID] = dst
		}
	}

	// Never resume a session originally created on a different machine.
	effectiveSession := strings.TrimSpace(req.PreviousSessionID)
	prevNode := strings.TrimSpace(req.PreviousSessionNode)
	if prevNode != "" && prevNode != cfg.NodeID {
		effectiveSession = ""
	}

	if req.ProjectWorkspace && strings.TrimSpace(req.PreviousWorktreePath) != "" && !sameDefaultWorkspace(req.PreviousWorktreePath, workDir) {
		// Native sessions can retain absolute paths from their original cwd. Keep
		// the copied files and durable notes, but start a fresh native context in
		// the new workspace rather than silently writing back into the old one.
		if effectiveSession != "" {
			defaultNotice = joinDefaultNotice(defaultNotice, "工作目录已迁移，已保留原生会话历史和业务文件；本轮在新目录启动新会话，避免沿用旧会话中的绝对路径。")
		}
		effectiveSession = ""
	}

	var gitStatus string
	if _, err := os.Stat(filepath.Join(workDir, ".git")); err == nil {
		if st, sErr := runCmdOutput(ctx, workDir, "git", "status", "--porcelain"); sErr == nil {
			gitStatus = strings.TrimSpace(st)
		}
		if resolvedWorktreeSHA == "" {
			if sha, rErr := runCmdOutput(ctx, workDir, "git", "rev-parse", "HEAD"); rErr == nil {
				resolvedWorktreeSHA = strings.TrimSpace(sha)
			}
		}
	}

	var memDigest string
	if digestSrc.Len() > 0 {
		sum := sha256.Sum256([]byte(digestSrc.String()))
		memDigest = hex.EncodeToString(sum[:8])
	}

	if err := writePreparedRunContext(cfg, req, runID, team.PrepareRunResult{RuntimeDir: runtimeDir, RoleHome: roleHome, TeamHome: teamHome, StandingPromptPath: promptPath, TokenFilePath: tokenFilePath}); err != nil {
		return nil, fmt.Errorf("write prepared run context: %w", err)
	}
	prepared = true
	return &team.PrepareRunResult{
		WorkDir:             workDir,
		RoleHome:            roleHome,
		TeamHome:            teamHome,
		RuntimeDir:          runtimeDir,
		StandingPromptPath:  promptPath,
		TokenFilePath:       tokenFilePath,
		EffectiveSessionID:  effectiveSession,
		GitStatusBefore:     gitStatus,
		StartupMemoryDigest: memDigest,
		StartupMemory:       strings.Join([]string{team.ReadRoleStartupMemoryIndex(roleHome), team.ReadStartupMemoryIndex(teamHome), digestSrc.String()}, "\n\n"),
		WorkspaceNotice:     joinDefaultNotice(defaultNotice, workspacestatus.Read(workDir)),
		ResolvedWorktreeSHA: resolvedWorktreeSHA,
		AttachmentPaths:     attachmentPaths,
	}, nil
}

func validateModelDispatchPolicy(backend, modelSource string, provider *team.DispatchedModel) error {
	if team.NormalizeModelSource(modelSource) != team.ModelSourceHubDispatch {
		return nil
	}
	if strings.EqualFold(strings.TrimSpace(backend), "antigravity") {
		return fmt.Errorf("%w: antigravity forbids hub credential dispatch (node_local only)", ErrOAuthDispatchForbidden)
	}
	if strings.EqualFold(strings.TrimSpace(backend), "codex-live") {
		return fmt.Errorf("%w: codex-live forbids hub credential dispatch (node_local only)", ErrOAuthDispatchForbidden)
	}
	if provider == nil || strings.TrimSpace(provider.APIKey) == "" {
		return fmt.Errorf("%w: hub_dispatch requires a configured API-key provider (OAuth dispatch forbidden)", ErrOAuthDispatchForbidden)
	}
	protocol := strings.TrimSpace(provider.Protocol)
	if strings.Contains(strings.ToLower(protocol), "oauth") {
		return fmt.Errorf("%w: hub_dispatch forbids OAuth credential dispatch (API-key only)", ErrOAuthDispatchForbidden)
	}
	if protocol == "" {
		return fmt.Errorf("provider_protocol_missing: hub_dispatch requires an explicit provider protocol for %s", backend)
	}
	if !config.ModelProviderSupportsBackend(protocol, backend) {
		return fmt.Errorf("provider_protocol_incompatible: %s cannot consume %s", backend, protocol)
	}
	return nil
}

func resolveEffectiveHubTeamAPIURL(nodeHubBaseURL, reqTeamAPIURL string) string {
	raw := strings.TrimSpace(reqTeamAPIURL)
	hub := strings.TrimSpace(nodeHubBaseURL)
	if raw == "" {
		return hub
	}
	u, err := url.Parse(raw)
	if err != nil || strings.TrimSpace(u.Hostname()) == "" {
		if hub != "" {
			return hub
		}
		return raw
	}
	if ip := net.ParseIP(u.Hostname()); ip != nil && ip.IsUnspecified() && hub != "" {
		return hub
	}
	return raw
}

func writeTeamctlWrapperShim(binDir string, cfg NodeConfig, hubTeamAPIURL, tokenFilePath string) error {
	exe, err := os.Executable()
	if err != nil || strings.TrimSpace(exe) == "" {
		exe = "codex-remote"
	}
	effectiveURL := resolveEffectiveHubTeamAPIURL(cfg.HubBaseURL, hubTeamAPIURL)
	if runtime.GOOS == "windows" {
		// Remove legacy .cmd wrapper so cmd.exe CP936 never mangles Chinese argv;
		// launch a native teamctl.exe binary instead (recognized via argv0).
		_ = os.Remove(filepath.Join(binDir, "teamctl.cmd"))
		exePath := filepath.Join(binDir, "teamctl.exe")
		if err := installTeamctlBinary(exe, exePath); err != nil {
			return err
		}
		return nil
	}
	shPath := filepath.Join(binDir, "teamctl")
	shellQuote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'" }
	var body strings.Builder
	body.WriteString("#!/bin/sh\nTEAMCTL_TOKEN_FILE=${TEAMCTL_TOKEN_FILE:-${TEAMCTL_AUTH_FILE:-}}\n")
	for _, pair := range [][2]string{{"TEAMCTL_URL", effectiveURL}, {"TEAMCTL_TOKEN_FILE", tokenFilePath}, {"TEAMCTL_NODE_ID", cfg.NodeID}, {"TEAMCTL_NODE_SECRET", cfg.NodeSecret}} {
		fmt.Fprintf(&body, "[ -n \"${%s:-}\" ] || %s=%s\n", pair[0], pair[0], shellQuote(pair[1]))
	}
	body.WriteString("TEAMCTL_AUTH_FILE=${TEAMCTL_AUTH_FILE:-$TEAMCTL_TOKEN_FILE}\nexport TEAMCTL_URL TEAMCTL_TOKEN_FILE TEAMCTL_AUTH_FILE TEAMCTL_NODE_ID TEAMCTL_NODE_SECRET\n")
	fmt.Fprintf(&body, "exec %s teamctl \"$@\"\n", shellQuote(exe))
	return atomicfile.Write(shPath, []byte(body.String()), 0o700)
}

func installTeamctlBinary(srcExe, dstExe string) error {
	srcInfo, err := os.Stat(srcExe)
	if err != nil {
		return fmt.Errorf("stat codex-remote executable for teamctl: %w", err)
	}
	if dstInfo, err := os.Stat(dstExe); err == nil {
		if os.SameFile(srcInfo, dstInfo) {
			return nil
		}
		if dstInfo.Size() == srcInfo.Size() && dstInfo.ModTime().Equal(srcInfo.ModTime()) {
			return nil
		}
	}
	_ = os.Remove(dstExe)
	if err := os.Link(srcExe, dstExe); err == nil {
		return nil
	}
	data, err := os.ReadFile(srcExe)
	if err != nil {
		return fmt.Errorf("read codex-remote executable for teamctl: %w", err)
	}
	return atomicfile.Write(dstExe, data, 0o755)
}

func sanitizeNodeToken(raw, fallback string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback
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
	out := strings.Trim(b.String(), "_")
	if out == "" {
		return fallback
	}
	return out
}
