package state

import (
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/pathcanon"
)

func cleanRemoteWorkspacePath(remotePath string) string {
	trimmed := strings.TrimSpace(remotePath)
	if trimmed == "" {
		return ""
	}
	if IsWindowsVolumePath(trimmed) || strings.HasPrefix(trimmed, `\\`) || strings.HasPrefix(trimmed, `\\?\`) || strings.HasPrefix(trimmed, `//?/`) {
		return pathcanon.WorkspaceKeyForGOOS("windows", trimmed)
	}
	if strings.Contains(trimmed, `\`) && !strings.HasPrefix(trimmed, "/") {
		return pathcanon.WorkspaceKeyForGOOS("windows", trimmed)
	}
	cleaned := path.Clean(strings.ReplaceAll(trimmed, `\`, "/"))
	if cleaned == "." {
		return ""
	}
	return cleaned
}

// ParseRemoteWorkspaceKey parses a remote workspace key of the form "node:<nodeID>|<remotePath>".
// It also heals nested or base-dir-joined remote keys like "<base>/node:<nodeID>|<remotePath>".
// Local node keys ("node:local|...") return ok=false so local paths stay unprefixed.
func ParseRemoteWorkspaceKey(value string) (nodeID string, remotePath string, ok bool) {
	trimmed := strings.TrimSpace(value)
	nodePart, pathPart, matched := parsePrefixedRemoteWorkspaceKey(trimmed)
	if !matched {
		nodePart, pathPart, matched = extractEmbeddedRemoteWorkspaceKey(trimmed)
	}
	if !matched {
		return "", "", false
	}
	for range 8 {
		innerNode, innerPath, innerMatched := parsePrefixedRemoteWorkspaceKey(pathPart)
		if !innerMatched {
			innerNode, innerPath, innerMatched = extractEmbeddedRemoteWorkspaceKey(pathPart)
		}
		if !innerMatched {
			break
		}
		nodePart = innerNode
		pathPart = innerPath
	}
	return nodePart, pathPart, true
}

func parsePrefixedRemoteWorkspaceKey(trimmed string) (nodeID string, remotePath string, ok bool) {
	if !strings.HasPrefix(trimmed, "node:") {
		return "", "", false
	}
	rest := strings.TrimPrefix(trimmed, "node:")
	nodePart, pathPart, hasSep := strings.Cut(rest, "|")
	if !hasSep {
		return "", "", false
	}
	nodePart = strings.TrimSpace(nodePart)
	if nodePart == "" || strings.EqualFold(nodePart, "local") || strings.ContainsAny(nodePart, "/\\ \t\r\n") {
		return "", "", false
	}
	return nodePart, strings.TrimSpace(pathPart), true
}

func extractEmbeddedRemoteWorkspaceKey(trimmed string) (nodeID string, remotePath string, ok bool) {
	searchFrom := 0
	for searchFrom < len(trimmed) {
		relIdx := strings.Index(trimmed[searchFrom:], "node:")
		if relIdx < 0 {
			return "", "", false
		}
		idx := searchFrom + relIdx
		searchFrom = idx + len("node:")
		if idx == 0 || (trimmed[idx-1] != '/' && trimmed[idx-1] != '\\') {
			continue
		}
		nodePart, pathPart, matched := parsePrefixedRemoteWorkspaceKey(trimmed[idx:])
		if !matched || !looksLikeAbsoluteRemotePath(pathPart) {
			continue
		}
		return nodePart, pathPart, true
	}
	return "", "", false
}

func looksLikeAbsoluteRemotePath(value string) bool {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return false
	}
	return strings.HasPrefix(trimmed, "/") ||
		strings.HasPrefix(trimmed, "\\") ||
		IsWindowsVolumePath(trimmed)
}

// FormatRemoteWorkspaceKey formats a workspace key targeting a node. For local/empty nodes it
// falls back to standard NormalizeWorkspaceKey normalization.
func FormatRemoteWorkspaceKey(nodeID, remotePath string) string {
	trimmedNode := strings.TrimSpace(nodeID)
	if _, unwrapped, ok := ParseRemoteWorkspaceKey(remotePath); ok {
		remotePath = unwrapped
	}
	if trimmedNode == "" || strings.EqualFold(trimmedNode, "local") || strings.EqualFold(trimmedNode, "node:local") {
		return NormalizeWorkspaceKey(remotePath)
	}
	trimmedNode = strings.TrimPrefix(trimmedNode, "node:")
	if trimmedNode == "" || strings.EqualFold(trimmedNode, "local") {
		return NormalizeWorkspaceKey(remotePath)
	}
	cleaned := cleanRemoteWorkspacePath(remotePath)
	if cleaned == "" {
		return ""
	}
	return "node:" + trimmedNode + "|" + cleaned
}

func NormalizeWorkspaceKey(value string) string {
	if nodeID, remotePath, ok := ParseRemoteWorkspaceKey(value); ok {
		return FormatRemoteWorkspaceKey(nodeID, remotePath)
	}
	return pathcanon.WorkspaceKey(value)
}

func ResolveWorkspaceKey(values ...string) string {
	for _, value := range values {
		if normalized := NormalizeWorkspaceKey(value); normalized != "" {
			return normalized
		}
	}
	return ""
}

func ResolveWorkspaceClaimKey(values ...string) string {
	for _, value := range values {
		raw := strings.TrimSpace(value)
		if ResolveWorkspaceKey(raw) == "" {
			continue
		}
		return ResolveWorkspaceClaimKeyForGOOS(runtime.GOOS, raw)
	}
	return ""
}

func ResolveWorkspaceClaimKeyForGOOS(goos, value string) string {
	raw := strings.TrimSpace(value)
	normalized := ResolveWorkspaceKey(raw)
	if normalized == "" {
		return ""
	}
	if !ShouldResolveWorkspacePathOnHost(goos, raw) {
		return normalized
	}
	if resolved, err := ResolveWorkspaceRootOnHost(raw); err == nil {
		if resolved = ResolveWorkspaceKey(resolved); resolved != "" {
			return resolved
		}
	}
	return normalized
}

func ShouldResolveWorkspacePathOnHost(goos, raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	if _, _, ok := ParseRemoteWorkspaceKey(raw); ok || strings.HasPrefix(raw, "node:") {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(goos)) {
	case "windows":
		if IsWindowsVolumePath(raw) || strings.HasPrefix(raw, `\\`) || strings.HasPrefix(raw, `//`) || strings.HasPrefix(raw, `\`) {
			return true
		}
	default:
		if strings.HasPrefix(raw, "/") {
			return true
		}
	}
	switch raw {
	case ".", "..":
		return true
	}
	return strings.HasPrefix(raw, "./") ||
		strings.HasPrefix(raw, "../") ||
		strings.HasPrefix(raw, `.\\`) ||
		strings.HasPrefix(raw, `..\\`)
}

func IsWindowsVolumePath(value string) bool {
	value = strings.TrimSpace(value)
	if len(value) < 2 || value[1] != ':' {
		return false
	}
	drive := value[0]
	return (drive >= 'a' && drive <= 'z') || (drive >= 'A' && drive <= 'Z')
}

func isWindowsWorkspacePath(value string) bool {
	trimmed := strings.TrimSpace(value)
	return IsWindowsVolumePath(trimmed) || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, `\\`)
}

func canonicalWorkspacePathForCompare(value string, caseInsensitive bool) string {
	cleaned := strings.ReplaceAll(strings.TrimSpace(value), `\`, "/")
	if cleaned == "" {
		return ""
	}
	if len(cleaned) > 1 && !(len(cleaned) == 3 && IsWindowsVolumePath(cleaned) && cleaned[2] == '/') {
		cleaned = strings.TrimRight(cleaned, "/")
		if cleaned == "" {
			cleaned = "/"
		}
	}
	if caseInsensitive {
		cleaned = strings.ToLower(cleaned)
	}
	return cleaned
}

func workspacePathContains(rootPath, candidatePath string) bool {
	caseInsensitive := isWindowsWorkspacePath(rootPath) || isWindowsWorkspacePath(candidatePath)
	root := canonicalWorkspacePathForCompare(rootPath, caseInsensitive)
	cand := canonicalWorkspacePathForCompare(candidatePath, caseInsensitive)
	if root == "" || cand == "" {
		return false
	}
	if cand == root {
		return true
	}
	if root == "/" {
		return strings.HasPrefix(cand, "/")
	}
	if len(root) == 3 && IsWindowsVolumePath(root) && root[2] == '/' {
		return strings.HasPrefix(cand, root)
	}
	return strings.HasPrefix(cand, root+"/")
}

// WorkspaceKeyContains reports whether candidate sits at or beneath root on the same execution node.
// Remote keys ("node:<id>|...") never match local keys or keys from a different remote node.
func WorkspaceKeyContains(root, candidate string) bool {
	normRoot := ResolveWorkspaceClaimKey(root)
	normCand := ResolveWorkspaceClaimKey(candidate)
	if normRoot == "" || normCand == "" {
		return false
	}
	rootNode, rootPath, rootRemote := ParseRemoteWorkspaceKey(normRoot)
	candNode, candPath, candRemote := ParseRemoteWorkspaceKey(normCand)
	if rootRemote != candRemote {
		return false
	}
	if rootRemote {
		if NormalizeBotNodeID(rootNode) != NormalizeBotNodeID(candNode) {
			return false
		}
		return workspacePathContains(rootPath, candPath)
	}
	return workspacePathContains(normRoot, normCand)
}

func ResolveHeadlessResumeWorkspaceKey(workspaceKey, threadCWD string) string {
	workspaceKey = ResolveWorkspaceClaimKey(workspaceKey)
	threadCWD = ResolveWorkspaceClaimKey(threadCWD)
	if workspaceKey == "" {
		return threadCWD
	}
	if threadCWD == "" {
		return workspaceKey
	}
	if wkNode, _, wkRemote := ParseRemoteWorkspaceKey(workspaceKey); wkRemote {
		cwdNode, _, cwdRemote := ParseRemoteWorkspaceKey(threadCWD)
		if !cwdRemote || NormalizeBotNodeID(cwdNode) != NormalizeBotNodeID(wkNode) {
			return workspaceKey
		}
	}
	if WorkspaceKeyContains(workspaceKey, threadCWD) {
		return workspaceKey
	}
	return threadCWD
}

func ResolveWorkspaceRootOnHost(value string) (string, error) {
	if nodeID, remotePath, ok := ParseRemoteWorkspaceKey(value); ok {
		return FormatRemoteWorkspaceKey(nodeID, remotePath), nil
	}
	native := pathcanon.Native(value)
	absolute, err := filepath.Abs(native)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(absolute); err == nil {
		absolute = resolved
	}
	return NormalizeWorkspaceKey(absolute), nil
}

// InstanceNodeID returns the canonical execution node ID for inst, falling back
// from inst.NodeID to parsed remote workspace prefixes, or "node:local".
func InstanceNodeID(inst *InstanceRecord) string {
	if inst == nil {
		return teamLocalNodeID
	}
	if nid := NormalizeBotNodeID(inst.NodeID); nid != "" {
		return nid
	}
	if wkNode, _, ok := ParseRemoteWorkspaceKey(inst.WorkspaceKey); ok {
		return wkNode
	}
	if wrNode, _, ok := ParseRemoteWorkspaceKey(inst.WorkspaceRoot); ok {
		return wrNode
	}
	return teamLocalNodeID
}

// InstanceIsRemote reports whether inst runs on a non-local remote execution node.
func InstanceIsRemote(inst *InstanceRecord) bool {
	nid := InstanceNodeID(inst)
	return nid != "" && nid != teamLocalNodeID
}

func WorkspaceShortName(value string) string {
	key := ResolveWorkspaceKey(value)
	if key == "" {
		return ""
	}
	if _, remotePath, ok := ParseRemoteWorkspaceKey(key); ok {
		key = remotePath
		if key == "" {
			return ""
		}
	}
	short := strings.TrimSpace(path.Base(strings.ReplaceAll(key, `\`, "/")))
	if short == "" || short == "." || short == "/" {
		return key
	}
	return short
}
