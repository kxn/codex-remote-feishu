package team

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestRolePersistenceSystemPromptDirectChatAnd12Tables(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()

	created, err := store.UpsertRole(ctx, Role{
		ID:                "role-re",
		Name:              "逆向工程师",
		Specialties:       "APK 反编译、SO 符号分析、Frida Hook",
		Responsibilities:  "负责二进制与移动端逆向分析",
		SystemPrompt:      "  优先静默扫描导出表，再验证动态 Hook 点。  ",
		DirectChatEnabled: true,
		Backend:           "claude",
		ModelProfile:      "sonnet",
		GatewayID:         "gw-re",
	})
	if err != nil {
		t.Fatalf("upsert role: %v", err)
	}
	if created.SystemPrompt != "优先静默扫描导出表，再验证动态 Hook 点。" || !created.DirectChatEnabled {
		t.Fatalf("unexpected created role: %+v", created)
	}

	loaded, err := store.GetRole(ctx, "role-re")
	if err != nil {
		t.Fatalf("get role: %v", err)
	}
	if loaded.SystemPrompt != "优先静默扫描导出表，再验证动态 Hook 点。" || !loaded.DirectChatEnabled {
		t.Fatalf("loaded role mismatch: %+v", loaded)
	}
}

func TestRoleKitDirsInspectDeleteAndPromptIsolation(t *testing.T) {
	stateDir := t.TempDir()
	roleHome, err := EnsureRoleKitDirs(stateDir, "role-re")
	if err != nil {
		t.Fatalf("EnsureRoleKitDirs: %v", err)
	}
	for _, sub := range []string{"skills", "bin", "tools", "workspace"} {
		info, sErr := os.Stat(filepath.Join(roleHome, sub))
		if sErr != nil || !info.IsDir() {
			t.Fatalf("expected dir %s inside %s (err=%v)", sub, roleHome, sErr)
		}
	}
	for _, compat := range []string{".claude/skills", ".agents/skills"} {
		target, rErr := os.Readlink(filepath.Join(roleHome, compat))
		if rErr != nil || target != filepath.Join("..", "skills") {
			t.Fatalf("compat symlink %s -> %q err=%v", compat, target, rErr)
		}
	}

	// Create venv bin + two skills + two tools (one executable, one symlink).
	venvBin := filepath.Join(roleHome, "venv", "bin")
	if err := os.MkdirAll(venvBin, 0o755); err != nil {
		t.Fatal(err)
	}
	entries := RoleKitPathEntries(roleHome)
	if !slices.Equal(entries, []string{filepath.Join(roleHome, "bin"), venvBin}) {
		t.Fatalf("unexpected path entries: %#v", entries)
	}

	apkSkillDir := filepath.Join(roleHome, "skills", "apk-unpack")
	if err := os.MkdirAll(apkSkillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(apkSkillDir, "SKILL.md"), []byte("---\nname: \"apk-unpack\"\ndescription: '使用 apktool 与 jadx 解包并提取 Manifest'\n---\n\n# Steps\n1. Run jadx\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fallbackSkillDir := filepath.Join(roleHome, "skills", "elf-scan")
	if err := os.MkdirAll(fallbackSkillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fallbackSkillDir, "SKILL.md"), []byte("# ELF Scanner\n\n检查 JNI_OnLoad 与字符串表。\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	toolPath := filepath.Join(roleHome, "bin", "frida-wrap")
	if err := os.WriteFile(toolPath, []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	snap := InspectRoleKit(stateDir, "role-re")
	if len(snap.Skills) != 2 {
		t.Fatalf("expected 2 skills, got %+v", snap.Skills)
	}
	if snap.Skills[0].DirName != "apk-unpack" || snap.Skills[0].Name != "apk-unpack" || !strings.Contains(snap.Skills[0].Description, "apktool") {
		t.Fatalf("unexpected first skill: %+v", snap.Skills[0])
	}
	if snap.Skills[1].DirName != "elf-scan" || snap.Skills[1].Name != "elf-scan" || !strings.Contains(snap.Skills[1].Description, "JNI_OnLoad") {
		t.Fatalf("unexpected second skill: %+v", snap.Skills[1])
	}
	if len(snap.Tools) != 1 || snap.Tools[0].Name != "frida-wrap" || !snap.Tools[0].Executable {
		t.Fatalf("unexpected tools snapshot: %+v", snap.Tools)
	}

	// Untouched MEMORY.md stays empty for startup injection; once written, ReadRoleStartupMemoryIndex surfaces it.
	if mem := ReadRoleStartupMemoryIndex(roleHome); mem != "" {
		t.Fatalf("expected untouched role MEMORY.md to return empty, got %q", mem)
	}
	if err := os.WriteFile(filepath.Join(roleHome, "MEMORY.md"), []byte("# MEMORY.md\n\n- IDA scripts live in tools/ida/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if mem := ReadRoleStartupMemoryIndex(roleHome); !strings.Contains(mem, "tools/ida/") {
		t.Fatalf("expected role MEMORY.md content, got %q", mem)
	}

	// StandingPrompt for self vs teammate must never leak SystemPrompt or Role Kit into teammate's roster.
	secretPrompt := "SECRET_RE_SYSTEM_PROMPT_DO_NOT_LEAK"
	reRole := Role{
		ID: "role-re", Name: "逆向专家", Specialties: "逆向", Responsibilities: "分析",
		SystemPrompt: secretPrompt, DirectChatEnabled: true, Backend: "claude",
	}
	leadRole := Role{
		ID: "role-lead", Name: "负责人", IsLeader: true, Responsibilities: "协调",
		Backend: "codex",
	}
	proj := Project{ID: "proj-1", Name: "Demo", WorkspaceRoot: stateDir}
	roster := []RosterMemberInfo{{Role: leadRole, MemberStatus: MemberActive}, {Role: reRole, MemberStatus: MemberActive}}

	selfStanding := BuildStandingPromptWithRoleKit(proj, reRole, roster, nil, "", roleHome)
	if !strings.Contains(selfStanding, secretPrompt) || !strings.Contains(selfStanding, "apk-unpack") || !strings.Contains(selfStanding, "frida-wrap") {
		t.Fatalf("expected self standing prompt to include SystemPrompt and Role Kit, got:\n%s", selfStanding)
	}
	leadStanding := BuildStandingPromptWithRoleKit(proj, leadRole, roster, []Role{reRole}, "", "")
	if strings.Contains(leadStanding, secretPrompt) || strings.Contains(leadStanding, "frida-wrap") {
		t.Fatalf("expected teammate/leader standing prompt NOT to include specialist SystemPrompt or Role Kit, got:\n%s", leadStanding)
	}

	// Role DM system prompt forbids teamctl, includes preview guidance, system prompt, and Role Kit.
	dmPrompt := BuildRoleDMSystemPrompt(reRole, roleHome, filepath.Join(roleHome, "workspace"))
	if !strings.Contains(dmPrompt, secretPrompt) || !strings.Contains(dmPrompt, "严禁调用或提及 `teamctl`") || !strings.Contains(dmPrompt, "apk-unpack") || !strings.Contains(dmPrompt, "预览链接与文件交付铁律") {
		t.Fatalf("unexpected BuildRoleDMSystemPrompt:\n%s", dmPrompt)
	}

	// Remote specialist standing prompt & DM prompt must surface synced Role Kit items
	// using $CODEX_REMOTE_ROLE_HOME instead of leaking Hub's local roleHome path.
	remoteRole := reRole
	remoteRole.NodeID = "win-10-12"
	remoteStanding := BuildStandingPromptWithRoleKit(proj, remoteRole, roster, nil, "", roleHome)
	if !strings.Contains(remoteStanding, "apk-unpack") || !strings.Contains(remoteStanding, "frida-wrap") || !strings.Contains(remoteStanding, "$CODEX_REMOTE_ROLE_HOME/skills/") || strings.Contains(remoteStanding, roleHome) {
		t.Fatalf("unexpected remote standing prompt:\n%s", remoteStanding)
	}
	remoteDM := BuildRoleDMSystemPromptForNode(remoteRole, roleHome, "", true)
	if !strings.Contains(remoteDM, "apk-unpack") || !strings.Contains(remoteDM, "frida-wrap") || !strings.Contains(remoteDM, "$CODEX_REMOTE_ROLE_HOME/skills/") || strings.Contains(remoteDM, roleHome) {
		t.Fatalf("unexpected remote DM prompt:\n%s", remoteDM)
	}

	// Path-traversal / hidden deletes must be rejected.
	for _, bad := range []string{"", ".", "..", "../other", "a/b", ".hidden", `a\b`} {
		if err := DeleteRoleSkill(stateDir, "role-re", bad); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("DeleteRoleSkill(%q) err=%v, want ErrInvalidArgument", bad, err)
		}
		if err := DeleteRoleTool(stateDir, "role-re", bad); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("DeleteRoleTool(%q) err=%v, want ErrInvalidArgument", bad, err)
		}
	}
	if err := DeleteRoleSkill(stateDir, "role-re", "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing skill, got %v", err)
	}
	if err := DeleteRoleSkill(stateDir, "role-re", "apk-unpack"); err != nil {
		t.Fatalf("DeleteRoleSkill: %v", err)
	}
	if err := DeleteRoleTool(stateDir, "role-re", "frida-wrap"); err != nil {
		t.Fatalf("DeleteRoleTool: %v", err)
	}
	snapAfter := InspectRoleKit(stateDir, "role-re")
	if len(snapAfter.Skills) != 1 || len(snapAfter.Tools) != 0 {
		t.Fatalf("unexpected snapshot after delete: %+v", snapAfter)
	}
}
