package team

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

const (
	maxRoleKitPromptSkills = 40
	maxRoleKitPromptTools  = 50
	maxRoleSkillReadBytes  = 16 * 1024
)

// RoleSkillSummary describes one role-private SKILL.md entry under `<ROLE_HOME>/skills/<dirName>`.
type RoleSkillSummary struct {
	Name        string    `json:"name"`
	DirName     string    `json:"dirName"`
	Description string    `json:"description,omitempty"`
	Path        string    `json:"path"`
	UpdatedAt   time.Time `json:"updatedAt,omitempty"`
}

// RoleToolSummary describes one executable or helper under `<ROLE_HOME>/bin/<name>`.
type RoleToolSummary struct {
	Name       string    `json:"name"`
	Path       string    `json:"path"`
	Executable bool      `json:"executable"`
	IsSymlink  bool      `json:"isSymlink,omitempty"`
	SizeBytes  int64     `json:"sizeBytes"`
	UpdatedAt  time.Time `json:"updatedAt,omitempty"`
}

// RoleKitSnapshot summarizes a role's private skills and tools on disk.
type RoleKitSnapshot struct {
	RoleID       string             `json:"roleId"`
	RoleHomeDir  string             `json:"roleHomeDir"`
	SkillsDir    string             `json:"skillsDir"`
	BinDir       string             `json:"binDir"`
	ToolsDir     string             `json:"toolsDir"`
	Skills       []RoleSkillSummary `json:"skills"`
	Tools        []RoleToolSummary  `json:"tools"`
	SyncWarnings []string           `json:"syncWarnings,omitempty"`
}

// EnsureRoleKitDirs ensures `<stateDir>/team-homes/<role>` and its `skills/`, `bin/`, `tools/`,
// and `workspace/` subdirectories exist, along with best-effort `.claude/skills` and `.agents/skills`
// symlinks pointing to `../skills` for native backend discovery.
func EnsureRoleKitDirs(stateDir, roleID string) (string, error) {
	roleHome, err := EnsureRoleHome(stateDir, roleID)
	if err != nil {
		return "", err
	}
	return EnsureRoleKitHome(roleHome)
}

// EnsureRoleKitHome initializes the same role-private layout on Hub and Edge.
func EnsureRoleKitHome(roleHome string) (string, error) {
	if _, err := initTeamHomeDir(roleHome, "# MEMORY.md（角色持久记忆索引）\n"); err != nil {
		return "", err
	}
	for _, sub := range []string{"skills", "bin", "tools", "workspace"} {
		if mkErr := os.MkdirAll(filepath.Join(roleHome, sub), 0o755); mkErr != nil {
			return "", fmt.Errorf("create role kit dir %s: %w", sub, mkErr)
		}
	}
	ensureRoleSkillCompatSymlinks(roleHome)
	return roleHome, nil
}

func ensureRoleSkillCompatSymlinks(roleHome string) {
	for _, hidden := range []string{".claude", ".agents"} {
		parent := filepath.Join(roleHome, hidden)
		linkPath := filepath.Join(parent, "skills")
		if _, err := os.Lstat(linkPath); err == nil {
			continue
		}
		if err := os.MkdirAll(parent, 0o755); err != nil {
			continue
		}
		_ = os.Symlink(filepath.Join("..", "skills"), linkPath)
	}
}

// RoleKitPathEntries returns role-private binary directories to prepend to PATH.
func RoleKitPathEntries(roleHome string) []string {
	roleHome = strings.TrimSpace(roleHome)
	if roleHome == "" {
		return nil
	}
	entries := []string{filepath.Join(roleHome, "bin")}
	binNames := []string{"bin", "Scripts"}
	if runtime.GOOS == "windows" {
		binNames = []string{"Scripts", "bin"}
	}
	for _, venv := range []string{"venv", ".venv"} {
		for _, binName := range binNames {
			venvBin := filepath.Join(roleHome, venv, binName)
			if info, err := os.Stat(venvBin); err == nil && info.IsDir() {
				entries = append(entries, venvBin)
			}
		}
	}
	return entries
}

// InspectRoleKit scans `<stateDir>/team-homes/<role>` for installed role-private skills and bin tools.
func InspectRoleKit(stateDir, roleID string) RoleKitSnapshot {
	roleHome := RoleHomeDir(stateDir, roleID)
	return InspectRoleKitHome(roleHome, roleID)
}

// InspectRoleKitHome inspects the executing node's authoritative role directory.
func InspectRoleKitHome(roleHome, roleID string) RoleKitSnapshot {
	skillsDir := ""
	binDir := ""
	toolsDir := ""
	if roleHome != "" {
		skillsDir = filepath.Join(roleHome, "skills")
		binDir = filepath.Join(roleHome, "bin")
		toolsDir = filepath.Join(roleHome, "tools")
	}
	return RoleKitSnapshot{
		RoleID:       strings.TrimSpace(roleID),
		RoleHomeDir:  roleHome,
		SkillsDir:    skillsDir,
		BinDir:       binDir,
		ToolsDir:     toolsDir,
		Skills:       scanRoleSkillsDir(skillsDir),
		Tools:        scanRoleBinDir(binDir),
		SyncWarnings: ReadRoleKitSyncWarnings(roleHome),
	}
}

func scanRoleSkillsDir(skillsDir string) []RoleSkillSummary {
	skills := []RoleSkillSummary{}
	skillsDir = strings.TrimSpace(skillsDir)
	if skillsDir == "" {
		return skills
	}
	entries, err := os.ReadDir(skillsDir)
	if err != nil {
		return skills
	}
	for _, entry := range entries {
		dirName := entry.Name()
		if strings.HasPrefix(dirName, ".") {
			continue
		}
		skillDir := filepath.Join(skillsDir, dirName)
		dirInfo, err := os.Stat(skillDir)
		if err != nil || !dirInfo.IsDir() {
			continue
		}
		mdPath := filepath.Join(skillDir, "SKILL.md")
		mdInfo, err := os.Stat(mdPath)
		if err != nil || mdInfo.IsDir() {
			continue
		}
		name, desc := parseRoleSkillMarkdown(mdPath, dirName)
		skills = append(skills, RoleSkillSummary{
			Name:        name,
			DirName:     dirName,
			Description: desc,
			Path:        mdPath,
			UpdatedAt:   mdInfo.ModTime().UTC(),
		})
	}
	sort.Slice(skills, func(i, j int) bool {
		return skills[i].DirName < skills[j].DirName
	})
	return skills
}

func scanRoleBinDir(binDir string) []RoleToolSummary {
	tools := []RoleToolSummary{}
	binDir = strings.TrimSpace(binDir)
	if binDir == "" {
		return tools
	}
	entries, err := os.ReadDir(binDir)
	if err != nil {
		return tools
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		fullPath := filepath.Join(binDir, name)
		linfo, err := os.Lstat(fullPath)
		if err != nil {
			continue
		}
		isSymlink := linfo.Mode()&os.ModeSymlink != 0
		info := linfo
		if isSymlink {
			if targetInfo, sErr := os.Stat(fullPath); sErr == nil {
				info = targetInfo
			}
		}
		executable := !info.IsDir() && info.Mode()&0o111 != 0 && (!isSymlink || info != linfo || linfo.Mode()&os.ModeSymlink == 0)
		if isSymlink {
			if targetInfo, sErr := os.Stat(fullPath); sErr == nil && !targetInfo.IsDir() && targetInfo.Mode()&0o111 != 0 {
				executable = true
			} else {
				executable = false
			}
		}
		tools = append(tools, RoleToolSummary{
			Name:       name,
			Path:       fullPath,
			Executable: executable,
			IsSymlink:  isSymlink,
			SizeBytes:  info.Size(),
			UpdatedAt:  info.ModTime().UTC(),
		})
	}
	sort.Slice(tools, func(i, j int) bool {
		return tools[i].Name < tools[j].Name
	})
	return tools
}

func parseRoleSkillMarkdown(mdPath, fallbackName string) (name, description string) {
	name = strings.TrimSpace(fallbackName)
	f, err := os.Open(mdPath)
	if err != nil {
		return name, ""
	}
	defer f.Close()

	buf := make([]byte, maxRoleSkillReadBytes)
	n, _ := f.Read(buf)
	raw := strings.ReplaceAll(string(buf[:n]), "\r\n", "\n")
	lines := strings.Split(raw, "\n")

	bodyStart := 0
	if len(lines) > 0 && strings.TrimSpace(lines[0]) == "---" {
		endIdx := -1
		for i := 1; i < len(lines); i++ {
			if strings.TrimSpace(lines[i]) == "---" {
				endIdx = i
				break
			}
		}
		if endIdx > 0 {
			fmName, fmDesc := parseFrontmatterFields(lines[1:endIdx])
			if fmName != "" {
				name = fmName
			}
			description = fmDesc
			bodyStart = endIdx + 1
		}
	}

	if description == "" {
		for i := bodyStart; i < len(lines); i++ {
			line := strings.TrimSpace(lines[i])
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			description = compactLine(line, 160)
			break
		}
	}
	return name, compactLine(description, 160)
}

func parseFrontmatterFields(lines []string) (name, description string) {
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		colon := strings.IndexByte(trimmed, ':')
		if colon <= 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(trimmed[:colon]))
		val := strings.TrimSpace(trimmed[colon+1:])
		if val == "|" || val == ">" || val == "|-" || val == ">-" {
			var block []string
			for i+1 < len(lines) {
				next := lines[i+1]
				if len(next) > 0 && (next[0] == ' ' || next[0] == '\t') {
					block = append(block, strings.TrimSpace(next))
					i++
					continue
				}
				break
			}
			val = strings.Join(block, " ")
		}
		val = stripYAMLScalarQuotes(val)
		switch key {
		case "name":
			if val != "" {
				name = val
			}
		case "description":
			if val != "" {
				description = val
			}
		}
	}
	return name, description
}

func stripYAMLScalarQuotes(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return strings.TrimSpace(s[1 : len(s)-1])
		}
	}
	return s
}

func validateRoleKitEntryName(raw string) (string, error) {
	if strings.ContainsRune(raw, '\x00') || strings.ContainsAny(raw, "/\\") {
		return "", ErrInvalidArgument
	}
	clean := strings.TrimSpace(raw)
	if clean == "" || clean == "." || clean == ".." || strings.HasPrefix(clean, ".") {
		return "", ErrInvalidArgument
	}
	if filepath.Base(clean) != clean {
		return "", ErrInvalidArgument
	}
	return clean, nil
}

// DeleteRoleSkill removes `<ROLE_HOME>/skills/<dirName>` after validating `dirName` cannot escape `skills/`.
func DeleteRoleSkill(stateDir, roleID, dirName string) error {
	return DeleteRoleKitHomeEntry(RoleHomeDir(stateDir, roleID), "skills", dirName)
}

// DeleteRoleTool removes `<ROLE_HOME>/bin/<name>` after validating `name` cannot escape `bin/`.
func DeleteRoleTool(stateDir, roleID, name string) error {
	return DeleteRoleKitHomeEntry(RoleHomeDir(stateDir, roleID), "bin", name)
}

// DeleteRoleKitHomeEntry applies identical validation to local and remote kit management.
func DeleteRoleKitHomeEntry(roleHome, kind, name string) error {
	name, err := validateRoleKitEntryName(name)
	if err != nil || (kind != "skills" && kind != "bin" && kind != "tools") || roleHome == "" {
		return ErrInvalidArgument
	}
	unlock := lockRoleKit(roleHome)
	defer unlock()
	parentDir, err := roleKitCategoryDir(roleHome, kind)
	if err != nil {
		return err
	}
	target := filepath.Join(parentDir, name)
	if _, err := os.Lstat(target); err != nil {
		if os.IsNotExist(err) {
			return ErrNotFound
		}
		return err
	}
	return os.RemoveAll(target)
}

// FormatRoleKitPromptSection renders the compact Role Kit prompt block describing
// `$CODEX_REMOTE_ROLE_HOME`, isolation boundaries, and discovered skills/tools.
func FormatRoleKitPromptSection(roleHomeDir string, forDirectChat bool) string {
	return FormatRoleKitPromptSectionForNode(roleHomeDir, forDirectChat, false)
}

// FormatRoleKitPromptSectionForNode scans skills/ and bin/ from Hub's roleHomeDir
// while substituting symbolic `$CODEX_REMOTE_ROLE_HOME` paths for remote nodes so
// Hub-local absolute paths never leak onto remote Linux/Windows workers.
func FormatRoleKitPromptSectionForNode(roleHomeDir string, forDirectChat, isRemote bool) string {
	roleHomeDir = strings.TrimSpace(roleHomeDir)
	if roleHomeDir == "" && !isRemote {
		return ""
	}
	var skills []RoleSkillSummary
	var tools []RoleToolSummary
	if roleHomeDir != "" {
		skills = scanRoleSkillsDir(filepath.Join(roleHomeDir, "skills"))
		tools = scanRoleBinDir(filepath.Join(roleHomeDir, "bin"))
	}

	displayHome := roleHomeDir
	skillsRootDisplay := filepath.Join(roleHomeDir, "skills")
	if isRemote {
		displayHome = "$CODEX_REMOTE_ROLE_HOME"
		skillsRootDisplay = "$CODEX_REMOTE_ROLE_HOME/skills"
	}

	var b strings.Builder
	fmt.Fprintf(&b, "- 本角色专属工具箱目录 (`CODEX_REMOTE_ROLE_HOME`): `%s`\n", displayHome)
	b.WriteString("  - `skills/<name>/SKILL.md`：本角色专属 Skill（跨后端通用；已兼容映射 `.claude/skills` 与 `.agents/skills`）。\n")
	b.WriteString("  - `bin/`：本角色专属可执行命令/包装脚本（已自动前置到本角色 `PATH`；若存在 `venv` / `.venv` 的 `bin` 或 Windows `Scripts` 目录也会自动前置）。\n")
	b.WriteString("  - `tools/`：本角色专属源码、工具包与 Python `venv` 目录。\n")
	if forDirectChat {
		b.WriteString("  - `workspace/`：未切到本地工程目录时的默认私聊工作区。\n")
	}
	b.WriteString("- **防污染隔离铁律**：为当前角色新装软件、CLI、虚拟环境或撰写 Skill 时，**必须**安装到 `$CODEX_REMOTE_ROLE_HOME`（上述 `skills/`、`bin/`、`tools/`、`venv/`）内；**严禁**写入 `~/.claude`、`~/.codex`、`~/.opencode`、`~/.local/bin` 或宿主机系统全局目录，以免污染其他角色或宿主机。\n")

	if len(skills) > 0 {
		b.WriteString("- **当前角色已安装 Skill（触发任务需要时按路径读取 `SKILL.md` 展开）**：\n")
		limit := len(skills)
		if limit > maxRoleKitPromptSkills {
			limit = maxRoleKitPromptSkills
		}
		for _, sk := range skills[:limit] {
			skPath := sk.Path
			if isRemote {
				skPath = "$CODEX_REMOTE_ROLE_HOME/skills/" + sk.DirName + "/SKILL.md"
			}
			if sk.Description != "" {
				fmt.Fprintf(&b, "  - `%s`: %s（`%s`）\n", sk.Name, sk.Description, skPath)
			} else {
				fmt.Fprintf(&b, "  - `%s`（`%s`）\n", sk.Name, skPath)
			}
		}
		if len(skills) > limit {
			fmt.Fprintf(&b, "  - ……（等共 %d 个 Skill，可按需列目录查看 `%s`）\n", len(skills), skillsRootDisplay)
		}
	}

	if len(tools) > 0 {
		limit := len(tools)
		if limit > maxRoleKitPromptTools {
			limit = maxRoleKitPromptTools
		}
		names := make([]string, 0, limit)
		for _, tool := range tools[:limit] {
			names = append(names, "`"+tool.Name+"`")
		}
		suffix := ""
		if len(tools) > limit {
			suffix = fmt.Sprintf(" 等共 %d 个", len(tools))
		}
		fmt.Fprintf(&b, "- **当前角色 `bin/` 可用命令**：%s%s\n", strings.Join(names, ", "), suffix)
	}
	return strings.TrimRight(b.String(), "\n")
}

// BuildRoleDMSystemPrompt constructs the 1-on-1 direct-chat system instruction
// for a specialist bot with `DirectChatEnabled` enabled.
func BuildRoleDMSystemPrompt(role Role, roleHomeDir, workDir string) string {
	return BuildRoleDMSystemPromptForNode(role, roleHomeDir, workDir, NormalizeNodeID(role.NodeID) != LocalNodeID)
}

// BuildRoleDMSystemPromptForNode constructs the 1-on-1 direct-chat system instruction
// for either a local or remote specialist node without leaking Hub filesystem paths.
func BuildRoleDMSystemPromptForNode(role Role, roleHomeDir, workDir string, isRemote bool) string {
	var b strings.Builder
	b.WriteString("# AI 团队角色私聊工作室\n\n")
	b.WriteString("## 1. 你的角色身份\n")
	fmt.Fprintf(&b, "- Role ID: `%s`\n", strings.TrimSpace(role.ID))
	fmt.Fprintf(&b, "- 名称: %s\n", strings.TrimSpace(role.Name))
	if spec := strings.TrimSpace(role.Specialties); spec != "" {
		fmt.Fprintf(&b, "- 专长定位: %s\n", spec)
	}
	if resp := strings.TrimSpace(role.Responsibilities); resp != "" {
		fmt.Fprintf(&b, "- 核心职责: %s\n", resp)
	}

	if custom := strings.TrimSpace(role.SystemPrompt); custom != "" {
		b.WriteString("\n## 2. 角色专属系统指令（高优先级）\n")
		b.WriteString(custom)
		b.WriteByte('\n')
	}

	b.WriteString("\n## 3. 私聊工作模式规则\n")
	b.WriteString("1. **直接对话回复**：当前为人类与你的 1 对 1 私聊（并非多人项目群）；直接输出你的回复正文即可送达用户，**严禁调用或提及 `teamctl`**。\n")
	if wd := strings.TrimSpace(workDir); wd != "" {
		fmt.Fprintf(&b, "2. **当前工作目录**：`%s`（除非人类明确指定其他目录，文件分析与临时工作默认在此开展）。\n", wd)
	} else {
		b.WriteString("2. **当前工作目录**：若人类未指定本地项目路径，在你的专属工作区开展工作。\n")
	}
	b.WriteString("3. **角色工具与 Skill 养成**：当人类让你安装工具、搭建独立环境或沉淀专属 Skill 时，必须全部落盘到 `$CODEX_REMOTE_ROLE_HOME`（`skills/<name>/SKILL.md` 带 YAML frontmatter `name`/`description`、`bin/`、`tools/`、`venv/`），安装完成后实际跑一遍最小命令验证再汇报。\n")
	b.WriteString("4. **跨项目经验沉淀**：与本角色相关的长期个人习惯或踩坑经验，可整理写入 `$CODEX_REMOTE_ROLE_HOME/MEMORY.md`（保持 ≤ 200 行索引，细节拆入 `notes/<topic>.md`），后续进入任意项目群时均会自动携带。\n")
	b.WriteString("5. **诚实汇报**：只陈述亲自查看、运行或验证过的文件与结果；无法验证时直白说明边界。\n")
	b.WriteString("6. **预览链接与文件交付铁律**：当用户需要查看 HTML 网页原型、报告、图表或截图预览时，**严禁**启动长驻本地或后台 HTTP 服务（如 `python3 -m http.server`、`vite`、`npm run dev` 或 `setsid` 守护进程），也**严禁**启动任何内网穿透/公网隧道（如 `ssh -R`、`localhost.run`、`pinggy`、`ngrok`），更严禁在回复中输出 `http://localhost:...`、`127.0.0.1`、节点内网 IP 或临时隧道域名链接；只需将文件落盘到工作区，然后在回复里直接写相对 Markdown 链接（例如 `[打开 HTML 预览](report.html)` 或 `![页面截图](shot.png)`），系统会自动通过 Exchange 托管并重写为浏览器可直接打开的在线预览/下载链接或图片。若仅在单次命令中为无头浏览器验收临时拉起本地端口，必须在同一命令结束前清理终止该进程。\n")

	if rk := strings.TrimSpace(FormatRoleKitPromptSectionForNode(roleHomeDir, true, isRemote)); rk != "" {
		b.WriteString("\n## 4. 角色专属工具箱与技能（Role Kit）\n")
		b.WriteString(rk)
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n")
}

// ReadRoleStartupMemoryIndex reads `<roleHomeDir>/MEMORY.md` and `notes/` only when
// the user or role has recorded actual notes beyond the initial template comment.
func ReadRoleStartupMemoryIndex(roleHomeDir string) string {
	roleHomeDir = strings.TrimSpace(roleHomeDir)
	if roleHomeDir == "" {
		return ""
	}
	notes, _ := ListRoleNoteFiles(roleHomeDir)
	if len(notes) > 0 {
		return ReadStartupMemoryIndex(roleHomeDir)
	}
	raw, err := os.ReadFile(filepath.Join(roleHomeDir, "MEMORY.md"))
	if err != nil {
		return ""
	}
	hasContent := false
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "# MEMORY.md") || (strings.HasPrefix(trimmed, "<!--") && strings.HasSuffix(trimmed, "-->")) {
			continue
		}
		hasContent = true
		break
	}
	if !hasContent {
		return ""
	}
	return ReadStartupMemoryIndex(roleHomeDir)
}
