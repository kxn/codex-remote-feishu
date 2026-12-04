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
	"github.com/kxn/codex-remote-feishu/internal/atomicfile"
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
	roleWorkspace := filepath.Join(roleHome, "workspace")
	roleBinDir := filepath.Join(roleHome, "bin")
	memoryDir := filepath.Join(roleHome, "memory")

	for _, dir := range []string{roleHome, teamHome, roleWorkspace, roleBinDir, memoryDir, filepath.Join(roleHome, "skills")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create role directory %s: %w", dir, err)
		}
	}

	if err := materializeRoleKit(roleHome, req.RoleKitSyncManifest); err != nil {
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

	if prompt := strings.TrimSpace(req.StandingPrompt); prompt != "" {
		promptPath := filepath.Join(roleHome, "standing-prompt.md")
		hashPath := filepath.Join(roleHome, "standing-prompt.sha256")
		wantHash := strings.TrimSpace(req.StandingPromptSHA256)
		if wantHash == "" {
			sum := sha256.Sum256([]byte(prompt))
			wantHash = hex.EncodeToString(sum[:])
		}
		existingHash, _ := os.ReadFile(hashPath)
		if strings.TrimSpace(string(existingHash)) != wantHash {
			if err := atomicfile.Write(promptPath, []byte(prompt+"\n"), 0o644); err != nil {
				return nil, fmt.Errorf("write standing prompt: %w", err)
			}
			_ = atomicfile.Write(hashPath, []byte(wantHash+"\n"), 0o644)
		}
	}

	tokenVal := strings.TrimSpace(req.TaskToken)
	tokenName := "role.token"
	if tokenVal == "" {
		tokenVal = strings.TrimSpace(req.RoleToken)
	} else if strings.TrimSpace(req.TaskID) != "" {
		tokenName = "task_" + sanitizeNodeToken(req.TaskID, "task") + ".token"
	}
	tokenFilePath := filepath.Join(teamHome, tokenName)
	if tokenVal != "" {
		if err := atomicfile.Write(tokenFilePath, []byte(tokenVal+"\n"), 0o600); err != nil {
			return nil, fmt.Errorf("write token file: %w", err)
		}
	}

	if !strings.EqualFold(strings.TrimSpace(req.Mode), "dm") {
		if err := writeTeamctlWrapperShim(roleBinDir, cfg, req.HubTeamAPIURL, tokenFilePath); err != nil {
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
			unpackedDir, seedErr := UnpackSeedSnapshot(ctx, cfg, req.ProjectID, req.RoleID, req.TaskID, seedRef)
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

	var attachmentPaths map[string]string
	if len(req.InboundAttachments) > 0 && strings.TrimSpace(cfg.HubBaseURL) != "" {
		attDir := filepath.Join(workDir, ".team-attachments")
		_ = os.MkdirAll(attDir, 0o755)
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

	return &team.PrepareRunResult{
		WorkDir:             workDir,
		RoleHome:            roleHome,
		TokenFilePath:       tokenFilePath,
		EffectiveSessionID:  effectiveSession,
		GitStatusBefore:     gitStatus,
		StartupMemoryDigest: memDigest,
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
	if provider == nil || strings.TrimSpace(provider.APIKey) == "" {
		return fmt.Errorf("%w: hub_dispatch requires a configured API-key provider (OAuth dispatch forbidden)", ErrOAuthDispatchForbidden)
	}
	return nil
}

func materializeRoleKit(roleHome string, items []team.RoleKitSyncItem) error {
	cleanHome := filepath.Clean(roleHome)
	for _, item := range items {
		rel := strings.TrimSpace(item.RelPath)
		if rel == "" {
			continue
		}
		target := filepath.Clean(filepath.Join(cleanHome, filepath.FromSlash(rel)))
		if !strings.HasPrefix(target, cleanHome+string(filepath.Separator)) {
			return fmt.Errorf("invalid role kit relPath %q escapes roleHome", rel)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		perm := os.FileMode(0o644)
		if item.Mode != 0 {
			perm = os.FileMode(item.Mode)
		}
		if err := atomicfile.Write(target, item.Content, perm); err != nil {
			return err
		}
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
	body := fmt.Sprintf("#!/bin/sh\n: \"${TEAMCTL_URL:=%s}\"\n: \"${TEAMCTL_TOKEN_FILE:=%s}\"\n: \"${TEAMCTL_NODE_ID:=%s}\"\n: \"${TEAMCTL_NODE_SECRET:=%s}\"\nexport TEAMCTL_URL TEAMCTL_TOKEN_FILE TEAMCTL_NODE_ID TEAMCTL_NODE_SECRET\nexec %q teamctl \"$@\"\n",
		effectiveURL, tokenFilePath, cfg.NodeID, cfg.NodeSecret, exe)
	return atomicfile.Write(shPath, []byte(body), 0o700)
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
