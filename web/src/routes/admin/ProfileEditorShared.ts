import { APIRequestError } from "../../lib/api";
import type {
  ModelProviderSummary,
  SelectableModelProviderProtocol,
} from "../../lib/types";

export const SELECTABLE_MODEL_PROVIDER_PROTOCOLS: ReadonlyArray<{
  value: SelectableModelProviderProtocol;
  label: string;
  description: string;
}> = [
  {
    value: "openai_responses",
    label: "OpenAI Responses",
    description: "适用于 Codex 与图片辅助模型",
  },
  {
    value: "openai_chat",
    label: "OpenAI Chat (兼容对话)",
    description: "适用于 OpenCode、DeepSeek 与图片辅助模型（含本地 Ollama / vLLM）",
  },
  {
    value: "anthropic_messages",
    label: "Anthropic Messages",
    description: "适用于 Claude Code、DeepSeek 与图片辅助模型",
  },
  {
    value: "google_gemini",
    label: "Google Gemini",
    description: "适用于 OpenCode 与图片辅助模型",
  },
];

export function modelProviderProtocolLabel(protocol?: string): string {
  switch (protocol?.trim()) {
    case "openai_responses":
      return "OpenAI Responses";
    case "openai_chat":
      return "OpenAI Chat";
    case "anthropic_messages":
      return "Anthropic Messages";
    case "google_gemini":
      return "Google Gemini";
    case "deepseek_official":
      return "DeepSeek 官方（历史兼容，只读）";
    default:
      return protocol?.trim() || "未知协议";
  }
}

export function modelProviderSupportsBackend(protocol?: string, backend?: string): boolean {
  const p = protocol?.trim().toLowerCase() || "";
  const b = backend?.trim().toLowerCase() || "";
  switch (b) {
    case "codex":
      return p === "openai_responses";
    case "claude":
      return p === "anthropic_messages";
    case "opencode":
      return p === "openai_chat" || p === "google_gemini";
    case "deepseek":
      return p === "openai_chat" || p === "anthropic_messages" || p === "deepseek_official";
    case "vision":
    case "vision_assist":
      return (
        p === "openai_responses" ||
        p === "openai_chat" ||
        p === "anthropic_messages" ||
        p === "google_gemini"
      );
    default:
      return false;
  }
}

export function filterCompatibleModelProviders(
  providers: ModelProviderSummary[],
  backend: "codex" | "claude" | "opencode" | "deepseek" | "vision",
): ModelProviderSummary[] {
  return providers.filter((item) => modelProviderSupportsBackend(item.protocol, backend));
}

export type ProfileListItem = {
  id: string;
};

export function appendOrReplaceProfileItem<T extends ProfileListItem>(
  items: T[],
  item: T,
  previousID = item.id,
): T[] {
  const nextItems = items
    .filter((current) => current.id !== previousID || current.id === item.id)
    .map((current) => (current.id === item.id ? item : current));
  if (nextItems.some((current) => current.id === item.id)) {
    return nextItems;
  }
  return [...nextItems, item];
}

export function removeProfileItem<T extends ProfileListItem>(items: T[], targetID: string): T[] {
  return items.filter((item) => item.id !== targetID);
}

export function requiredProfileFieldMessage(value: string, label: string): string {
  const normalizedLabel = label.trim();
  const separator = /^[A-Za-z0-9]/.test(normalizedLabel) ? " " : "";
  return value.trim() ? "" : `请填写${separator}${normalizedLabel}。`;
}

export function maxProfileTextLengthMessage(value: string, maxChars: number, label: string): string {
  return value.length > maxChars ? `${label}最多 ${maxChars} 字符。` : "";
}

export type ProfileReferenceLike = {
  kind?: string;
  name?: string;
  reason?: string;
};

export function referenceKindLabel(value?: string): string {
  switch (value?.trim()) {
    case "active_instance":
    case "surface_desired":
    case "surface_actual":
    case "session":
    case "thread":
      return "会话";
    case "pending_headless":
      return "待启动";
    case "queue_item":
    case "active_queue_item":
    case "queued_request":
    case "queue":
      return "队列";
    case "bot_default":
      return "机器人";
    case "team_role":
      return "AI 团队角色";
    case "workspace":
      return "工作区";
    case "codex_profile":
      return "Codex 配置";
    case "claude_profile":
      return "Claude 配置";
    case "opencode_profile":
      return "OpenCode 配置";
    case "deepseek_profile":
      return "DeepSeek 配置";
    case "antigravity_profile":
      return "Antigravity 配置";
    case "model_provider":
      return "模型提供方";
    case "vision_assist":
      return "辅助模型";
    default:
      return "使用中";
  }
}

export function sanitizeReferenceName(value?: string): string {
  const text = value?.trim() || "";
  if (!text || text.includes("/") || text.includes("\\") || text.includes(":")) {
    return "";
  }
  return text;
}

export function referenceReasonLabel(value?: string): string {
  switch (value?.trim()) {
    case "profile_in_use":
    case "active_session":
      return "正在使用";
    case "pending_request":
      return "等待处理";
    default:
      return "";
  }
}

export function formatProfileReferenceLabel(reference: ProfileReferenceLike, includeReason = false): string {
  const parts = [referenceKindLabel(reference.kind), sanitizeReferenceName(reference.name)];
  if (includeReason) {
    parts.push(referenceReasonLabel(reference.reason));
  }
  return parts.filter(Boolean).join(" · ");
}

export function describeCommonProfileError(error: unknown): string | null {
  if (!(error instanceof APIRequestError)) {
    return null;
  }
  switch (error.code) {
    case "model_provider_not_found":
      return "所选的模型提供方已不存在，请重新选择提供方或刷新页面。";
    case "model_provider_protocol_incompatible":
      return "所选的模型提供方协议与当前对话后端不兼容，请更换提供方。";
    case "profile_catalog_degraded":
      return "配置目录状态异常，请先检查或刷新页面。";
    default:
      return null;
  }
}
