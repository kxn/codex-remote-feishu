import type {
  AntigravityProfileSummary,
  ClaudeProfileSummary,
  CodexProfileSummary,
  DeepSeekProfileSummary,
  ModelProviderSummary,
  NodeLocalProfileSummary,
  OpenCodeProfileSummary,
  TeamNodeSummary,
} from "../../lib/types";
import { modelProviderSupportsBackend } from "./ProfileEditorShared";

export const LOCAL_NODE_ID = "node:local";

export const EXECUTION_BACKENDS = [
  { value: "codex", label: "Codex" },
  { value: "claude", label: "Claude Code" },
  { value: "opencode", label: "OpenCode" },
  { value: "antigravity", label: "Antigravity (agy)" },
  { value: "deepseek", label: "DeepSeek Harness" },
] as const;

export const SINGLE_CHAT_EXECUTION_BACKENDS = [
  { value: "codex", label: "Codex" },
  { value: "codex-live", label: "Codex Live" },
  { value: "claude", label: "Claude Code" },
  { value: "opencode", label: "OpenCode" },
  { value: "antigravity", label: "Antigravity (agy)" },
  { value: "deepseek", label: "DeepSeek Harness" },
] as const;

export const SINGLE_CHAT_ACCESS_MODES = [
  { value: "confirm", label: "确认执行 (confirm)" },
  { value: "accept_edits", label: "自动接受编辑 (accept_edits)" },
  { value: "auto", label: "自动决策 (auto)" },
  { value: "full_access", label: "完全放行 (full_access)" },
  { value: "plan", label: "仅规划模式 (plan)" },
] as const;

export const SINGLE_CHAT_REASONING_EFFORTS = [
  { value: "off", label: "关闭 (off)" },
  { value: "minimal", label: "极简 (minimal)" },
  { value: "low", label: "低 (low)" },
  { value: "medium", label: "中 (medium)" },
  { value: "high", label: "高 (high)" },
  { value: "xhigh", label: "超高 (xhigh)" },
  { value: "max", label: "极限 (max)" },
] as const;

export type LocalBackendProfilesBundle = {
  codexProfiles: CodexProfileSummary[];
  claudeProfiles: ClaudeProfileSummary[];
  openCodeProfiles: OpenCodeProfileSummary[];
  deepSeekProfiles: DeepSeekProfileSummary[];
  antigravityProfiles: AntigravityProfileSummary[];
};

export type ResolvedBackendCapability = {
  known: boolean;
  installed: boolean;
  version?: string;
  reason?: string;
  binaryPath?: string;
};

export function backendDisplayLabel(backend: string): string {
  switch (backend) {
    case "codex-live":
      return "Codex Live";
    case "claude":
      return "Claude Code";
    case "opencode":
      return "OpenCode";
    case "antigravity":
      return "Antigravity (agy)";
    case "deepseek":
      return "DeepSeek Harness";
    default:
      return "Codex";
  }
}

export function nodeDisplayTitle(
  node?: TeamNodeSummary | null,
  fallbackNodeId?: string,
): string {
  if (node) {
    return node.displayName?.trim() || node.id;
  }
  const trimmed = fallbackNodeId?.trim() || "";
  if (!trimmed || trimmed === LOCAL_NODE_ID) {
    return "本机节点 (Hub)";
  }
  return trimmed;
}

export function fallbackLocalNode(): TeamNodeSummary {
  return {
    id: LOCAL_NODE_ID,
    displayName: "本机节点 (Hub)",
    isLocal: true,
    status: "online",
    online: true,
  };
}

export function withFallbackLocalNode(nodes: TeamNodeSummary[]): TeamNodeSummary[] {
  return nodes.length > 0 ? nodes : [fallbackLocalNode()];
}

export function compatibilityBadgeInfo(
  compatibility?: string,
): { label: string; tone: "good" | "warn" | "danger" } | null {
  switch (compatibility?.trim()) {
    case "compatible":
      return { label: "版本兼容", tone: "good" };
    case "update_recommended":
      return { label: "建议升级", tone: "warn" };
    case "incompatible":
      return { label: "不兼容（需升级）", tone: "danger" };
    default:
      return null;
  }
}

export function getNodeBackendCapability(
  node: TeamNodeSummary | null | undefined,
  backend: string,
): ResolvedBackendCapability {
  if (!node) {
    return { known: false, installed: true };
  }
  const hasDetail = Array.isArray(node.backendsDetail) && node.backendsDetail.length > 0;
  const hasArray = Array.isArray(node.backends);
  if (!hasDetail && !hasArray) {
    return { known: false, installed: true };
  }

  if (hasDetail) {
    const found = node.backendsDetail!.find((item) => item.backend === backend);
    if (found) {
      return {
        known: true,
        installed: Boolean(found.installed),
        version: found.version,
        reason: found.reason,
        binaryPath: found.binaryPath,
      };
    }
  }
  if (hasArray) {
    return {
      known: true,
      installed: node.backends!.includes(backend),
    };
  }
  return { known: true, installed: false };
}

export function firstInstalledBackendForNode(
  node: TeamNodeSummary | null | undefined,
): string | null {
  for (const item of EXECUTION_BACKENDS) {
    if (getNodeBackendCapability(node, item.value).installed) {
      return item.value;
    }
  }
  return null;
}

export function getRemoteNodeLocalProfiles(
  node: TeamNodeSummary | null | undefined,
  backend: string,
): NodeLocalProfileSummary[] {
  if (!node) {
    return [];
  }
  const detail = node.localProfilesDetail?.[backend];
  if (Array.isArray(detail)) {
    return detail;
  }
  const names = node.localProfiles?.[backend];
  if (Array.isArray(names)) {
    return names.map((name) => ({
      id: name,
      name,
      available: true,
    }));
  }
  return [];
}

export function isProviderBackendCompatible(
  provider: ModelProviderSummary,
  backend: string,
): boolean {
  if (modelProviderSupportsBackend(provider.protocol, backend)) {
    return true;
  }
  if (
    Array.isArray(provider.supportedBackends) &&
    provider.supportedBackends.some(
      (item) => item.toLowerCase() === backend.toLowerCase(),
    )
  ) {
    return true;
  }
  return false;
}

export function isProviderHubDispatchEligible(
  provider: ModelProviderSummary,
  backend: string,
): boolean {
  if (!provider.hasAPIKey) {
    return false;
  }
  if (backend.trim().toLowerCase() === "antigravity") {
    return false;
  }
  return isProviderBackendCompatible(provider, backend);
}

export function localProfilesForBackend(
  backend: string,
  bundle: LocalBackendProfilesBundle,
  currentModelProfile: string,
): Array<{ id: string; name: string }> {
  const {
    codexProfiles,
    claudeProfiles,
    openCodeProfiles,
    deepSeekProfiles,
    antigravityProfiles,
  } = bundle;

  const withMissingFallback = (
    items: Array<{ id: string; name: string }>,
    builtInIDs: string[],
  ) => {
    const trimmed = currentModelProfile.trim();
    if (
      trimmed &&
      !builtInIDs.includes(trimmed) &&
      !items.some((item) => item.id === trimmed)
    ) {
      return [{ id: trimmed, name: `已删除的配置（${trimmed}）` }, ...items];
    }
    return items;
  };

  switch (backend) {
    case "claude":
      return withMissingFallback(
        claudeProfiles.map((item) => ({ id: item.id, name: item.name || item.id })),
        ["default"],
      );
    case "opencode":
      return withMissingFallback(
        openCodeProfiles.map((item) => ({ id: item.id, name: item.name || item.id })),
        ["default", "op_default"],
      );
    case "deepseek":
      return withMissingFallback(
        deepSeekProfiles.map((item) => ({ id: item.id, name: item.name || item.id })),
        ["default"],
      );
    case "antigravity": {
      const items = antigravityProfiles
        .filter((item) => !item.builtIn && item.id !== "default")
        .map((item) => ({
          id: item.id,
          name: item.model?.trim()
            ? `${item.name || item.id}（${item.model.trim()}）`
            : item.name || item.id,
        }));
      const trimmed = currentModelProfile.trim();
      if (trimmed && !items.some((item) => item.id === trimmed)) {
        if (trimmed === "default") {
          items.unshift({
            id: trimmed,
            name: "本机默认",
          });
        } else if (trimmed.startsWith("agp_")) {
          items.unshift({
            id: trimmed,
            name: `已删除的 Antigravity 配置（${trimmed}）`,
          });
        } else {
          items.unshift({
            id: trimmed,
            name: `历史模型 ID：${trimmed}（兼容保留）`,
          });
        }
      }
      return items;
    }
    default:
      return withMissingFallback(
        codexProfiles.map((item) => ({ id: item.id, name: item.name || item.id })),
        ["default", "native", "cp_native", "cp_oauth", "oauth"],
      );
  }
}

export function formatSingleChatAccessModeLabel(value?: string): string {
  const normalized = value?.trim().toLowerCase() || "";
  if (!normalized) {
    return "跟随后端默认";
  }
  const found = SINGLE_CHAT_ACCESS_MODES.find((item) => item.value === normalized);
  return found ? found.label : normalized;
}

export function formatSingleChatReasoningLabel(value?: string): string {
  const normalized = value?.trim().toLowerCase() || "";
  if (!normalized) {
    return "跟随模型默认";
  }
  const found = SINGLE_CHAT_REASONING_EFFORTS.find((item) => item.value === normalized);
  return found ? found.label : normalized;
}

export function parseNodeWorkspaceSpec(raw: string): { nodeId: string; path: string } {
  const trimmed = raw.trim();
  if (!trimmed) {
    return { nodeId: LOCAL_NODE_ID, path: "" };
  }
  if (trimmed.startsWith(`${LOCAL_NODE_ID}:`)) {
    return {
      nodeId: LOCAL_NODE_ID,
      path: trimmed.slice(`${LOCAL_NODE_ID}:`.length).trim(),
    };
  }
  // Preserve Windows drive letters such as C:\work or D:/repos/app.
  if (/^[A-Za-z]:/.test(trimmed)) {
    return { nodeId: LOCAL_NODE_ID, path: trimmed };
  }
  const colon = trimmed.indexOf(":");
  if (colon > 1) {
    const prefix = trimmed.slice(0, colon).trim();
    const rest = trimmed.slice(colon + 1).trim();
    const lower = prefix.toLowerCase();
    if (
      rest &&
      !rest.startsWith("//") &&
      lower !== "http" &&
      lower !== "https" &&
      lower !== "file" &&
      lower !== "ftp" &&
      /^[A-Za-z0-9][A-Za-z0-9._-]*$/.test(prefix)
    ) {
      return { nodeId: prefix, path: rest };
    }
  }
  return { nodeId: LOCAL_NODE_ID, path: trimmed };
}

export function formatNodeWorkspaceSpec(nodeId: string, path: string): string {
  const trimmedPath = path.trim();
  if (!trimmedPath) {
    return "";
  }
  const norm = nodeId.trim() || LOCAL_NODE_ID;
  if (norm === LOCAL_NODE_ID) {
    return trimmedPath;
  }
  return `${norm}:${trimmedPath}`;
}
