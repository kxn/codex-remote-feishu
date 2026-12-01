import type { ModelCard } from "./types";

export interface ModelLookupResult {
  matched: boolean;
  matchKind?: "exact" | "alias" | "family";
  normalizedSlug: string;
  card?: ModelCard;
}

const TRAILING_TAG_SUFFIXES = [
  ":thinking",
  ":free",
  ":beta",
  ":extended",
  ":online",
  ":latest",
];

const DATE_STAMP_RE = /[-_]\d{8}$/;

export function normalizeModelSlug(raw: string): string {
  let s = raw.trim().toLowerCase();
  if (!s) {
    return "";
  }
  const slashIdx = s.lastIndexOf("/");
  if (slashIdx >= 0) {
    s = s.slice(slashIdx + 1).trim();
  }
  for (;;) {
    let changed = false;
    if (s.endsWith("[1m]")) {
      s = s.slice(0, -4).trim();
      changed = true;
    }
    for (const suffix of TRAILING_TAG_SUFFIXES) {
      if (s.endsWith(suffix)) {
        s = s.slice(0, -suffix.length).trim();
        changed = true;
      }
    }
    if (!changed) {
      break;
    }
  }
  const colonIdx = s.lastIndexOf(":");
  if (colonIdx >= 0) {
    s = s.slice(colonIdx + 1).trim();
  }
  return s.replace(DATE_STAMP_RE, "").trim();
}

export function lookupModelCard(
  cards: ModelCard[],
  rawModel: string,
): ModelLookupResult {
  const norm = normalizeModelSlug(rawModel);
  if (!norm) {
    return { matched: false, normalizedSlug: "" };
  }
  for (const card of cards) {
    if (card.id.trim().toLowerCase() === norm) {
      return {
        matched: true,
        matchKind: "exact",
        normalizedSlug: norm,
        card,
      };
    }
  }
  for (const card of cards) {
    for (const alias of card.aliases ?? []) {
      if (alias.trim().toLowerCase() === norm) {
        return {
          matched: true,
          matchKind: "alias",
          normalizedSlug: norm,
          card,
        };
      }
    }
  }
  let bestLen = -1;
  let bestCard: ModelCard | undefined;
  for (const card of cards) {
    for (const prefix of card.prefixes ?? []) {
      const p = prefix.trim().toLowerCase();
      if (p && norm.startsWith(p) && p.length > bestLen) {
        bestLen = p.length;
        bestCard = card;
      }
    }
  }
  if (bestCard) {
    return {
      matched: true,
      matchKind: "family",
      normalizedSlug: norm,
      card: bestCard,
    };
  }
  return { matched: false, normalizedSlug: norm };
}

export function formatTokenCount(tokens: number | undefined): string {
  if (!tokens || !Number.isFinite(tokens) || tokens <= 0) {
    return "";
  }
  if (tokens === 1048576 || tokens === 1000000) {
    return "1M";
  }
  if (tokens === 524288) {
    return "512K";
  }
  if (tokens >= 1000000) {
    const m = tokens / 1000000;
    return `${Number.isInteger(m) ? m : m.toFixed(1).replace(/\.0$/, "")}M`;
  }
  if (tokens === 262144) {
    return "256K";
  }
  if (tokens === 131072) {
    return "128K";
  }
  if (tokens === 65536) {
    return "64K";
  }
  if (tokens === 32768) {
    return "32K";
  }
  if (tokens === 16384) {
    return "16K";
  }
  if (tokens === 8192) {
    return "8K";
  }
  if (tokens % 1000 === 0 && tokens >= 1000) {
    return `${tokens / 1000}K`;
  }
  if (tokens % 1024 === 0 && tokens >= 102400) {
    return `${tokens / 1024}K`;
  }
  if (tokens >= 1000) {
    const k = tokens / 1000;
    return `${Number.isInteger(k) ? k : Math.round(k)}K`;
  }
  return String(tokens);
}

export interface ModelCapabilitySyncPatch {
  visionSupported: boolean;
  reasoningEffort: string;
  contextMode: string;
  contextWindow: number;
  maxOutputTokens: number;
}

export function computeModelCardCapabilitySync(
  backend: "claude" | "codex" | "opencode" | "deepseek",
  cards: ModelCard[],
  nextModel: string,
  prevModel: string,
): ModelCapabilitySyncPatch | null {
  const next = lookupModelCard(cards, nextModel);
  if (!next.matched || !next.card) {
    return null;
  }
  const prev = lookupModelCard(cards, prevModel);
  if (prev.matched && prev.card?.id === next.card.id) {
    return null;
  }
  const card = next.card;
  const reasoningEffort = card.reasoning
    ? (card.defaultReasoningEffort ?? card.reasoningEfforts?.[0] ?? "")
    : "";
  let contextMode = "default";
  let contextWindow = 0;
  if (backend === "claude") {
    if (card.contextWindow >= 1000000) {
      contextMode = "extended_1m";
      contextWindow = 1000000;
    } else {
      contextMode = "claude_default";
    }
  } else if (backend === "codex") {
    contextMode = "codex_default";
  }
  return {
    visionSupported: card.vision,
    reasoningEffort,
    contextMode,
    contextWindow,
    maxOutputTokens: 0,
  };
}

export function parseTokenCountInput(raw: string): number | null {
  const cleaned = raw.trim().replaceAll(",", "").replaceAll("_", "");
  if (!cleaned) {
    return null;
  }
  const match = /^(\d+(?:\.\d+)?)\s*([kKmM])?$/.exec(cleaned);
  if (!match) {
    return null;
  }
  const num = Number.parseFloat(match[1]);
  if (!Number.isFinite(num) || num <= 0) {
    return null;
  }
  const unit = match[2]?.toLowerCase();
  const multiplier = unit === "m" ? 1000000 : unit === "k" ? 1000 : 1;
  const result = Math.round(num * multiplier);
  if (!Number.isFinite(result) || result <= 0 || result > 20000000) {
    return null;
  }
  return result;
}

export function isGPTPriceGuardModel(
  cards: ModelCard[],
  rawModel: string,
): boolean {
  const lookup = lookupModelCard(cards, rawModel);
  if (lookup.matched && lookup.card) {
    return Boolean(lookup.card.supportsPriceGuard272K);
  }
  const norm = lookup.normalizedSlug;
  return (
    norm.startsWith("gpt-") ||
    norm.startsWith("o3") ||
    norm.startsWith("o4")
  );
}

export function describeReasoningLevelList(levels: string[] | undefined): string {
  if (!levels || levels.length === 0) {
    return "无";
  }
  return levels.join("/");
}

export function formatMatchedCardHint(
  lookup: ModelLookupResult,
): string {
  if (!lookup.matched || !lookup.card) {
    return "";
  }
  const parts = [
    `上下文 ${formatTokenCount(lookup.card.contextWindow)}`,
    `输出 ${formatTokenCount(lookup.card.maxOutputTokens)}`,
    lookup.card.vision ? "支持视觉" : "纯文本",
    lookup.card.reasoning
      ? `推理 ${describeReasoningLevelList(lookup.card.reasoningEfforts)}`
      : "非推理",
  ];
  return parts.join(" · ");
}

export function buildAdvancedSummary(params: {
  backend: "claude" | "codex" | "opencode" | "deepseek";
  primaryModel: string;
  modelCards: ModelCard[];
  reasoningEffort: string;
  visionSupported: boolean;
  contextMode: string;
  contextWindow: number;
  maxOutputTokens: number;
}): string {
  const lookup = lookupModelCard(params.modelCards, params.primaryModel);
  const card = lookup.matched ? lookup.card : undefined;
  const parts: string[] = [];

  if (params.reasoningEffort.trim()) {
    parts.push(`推理 ${params.reasoningEffort.trim()}`);
  } else if (card?.reasoning && card.defaultReasoningEffort) {
    parts.push(`推理 ${card.defaultReasoningEffort}(默认)`);
  }

  parts.push(params.visionSupported ? "视觉开启" : "纯文本");

  if (params.contextMode === "custom" && params.contextWindow > 0) {
    parts.push(`上下文 ${formatTokenCount(params.contextWindow)}`);
  } else if (params.contextMode === "price_guard_272k") {
    parts.push("上下文 272K");
  } else if (params.contextMode === "extended_1m") {
    parts.push("上下文 1M");
  } else if (card?.contextWindow) {
    parts.push(`上下文 ${formatTokenCount(card.contextWindow)}`);
  } else if (params.backend === "claude") {
    parts.push("上下文 默认");
  }

  if (params.maxOutputTokens > 0) {
    parts.push(`输出 ${formatTokenCount(params.maxOutputTokens)}`);
  } else if (card?.maxOutputTokens) {
    parts.push(`输出 ${formatTokenCount(card.maxOutputTokens)}`);
  }

  return parts.join(" · ");
}

// Offline baseline covering all 13 flagship families and key reverse-proxy targets.
// Replaced/extended at runtime by GET /api/admin/modelcards (backed by models.dev + overrides).
export const defaultFallbackModelCards: ModelCard[] = [
  {
    id: "gpt-5.6-luna",
    displayName: "GPT-5.6 Luna",
    family: "OpenAI GPT",
    contextWindow: 1050000,
    maxOutputTokens: 128000,
    vision: true,
    reasoning: true,
    reasoningEfforts: ["low", "medium", "high", "xhigh"],
    defaultReasoningEffort: "high",
    supportsPriceGuard272K: true,
  },
  {
    id: "gpt-5.4",
    displayName: "GPT-5.4",
    family: "OpenAI GPT",
    contextWindow: 1050000,
    maxOutputTokens: 128000,
    vision: true,
    reasoning: true,
    reasoningEfforts: ["low", "medium", "high", "xhigh"],
    defaultReasoningEffort: "high",
    supportsPriceGuard272K: true,
  },
  {
    id: "gpt-5-family",
    displayName: "OpenAI GPT-5 系列（家族回退）",
    family: "OpenAI GPT",
    aliases: ["gpt-5.5"],
    prefixes: ["gpt-5"],
    contextWindow: 1000000,
    maxOutputTokens: 128000,
    vision: true,
    reasoning: true,
    reasoningEfforts: ["low", "medium", "high", "xhigh"],
    defaultReasoningEffort: "high",
    supportsPriceGuard272K: true,
  },
  {
    id: "gpt-4-family",
    displayName: "OpenAI GPT-4 系列（家族回退）",
    family: "OpenAI GPT",
    prefixes: ["gpt-4.1", "gpt-4o", "gpt-4"],
    contextWindow: 128000,
    maxOutputTokens: 16384,
    vision: true,
    reasoning: false,
    supportsPriceGuard272K: true,
  },
  {
    id: "openai-o-family",
    displayName: "OpenAI o3 / o4 系列（家族回退）",
    family: "OpenAI o-series",
    prefixes: ["o3", "o4"],
    contextWindow: 200000,
    maxOutputTokens: 100000,
    vision: true,
    reasoning: true,
    reasoningEfforts: ["low", "medium", "high"],
    defaultReasoningEffort: "high",
    supportsPriceGuard272K: true,
  },
  {
    id: "claude-opus-4-6",
    displayName: "Claude Opus 4.6",
    family: "Anthropic Claude",
    aliases: ["claude-opus-4.6"],
    prefixes: ["claude-opus-4", "claude-4-opus"],
    contextWindow: 200000,
    maxOutputTokens: 128000,
    vision: true,
    reasoning: true,
    reasoningEfforts: ["low", "medium", "high", "max"],
    defaultReasoningEffort: "high",
  },
  {
    id: "claude-sonnet-4-6",
    displayName: "Claude Sonnet 4.6",
    family: "Anthropic Claude",
    aliases: ["claude-sonnet-4.6"],
    prefixes: ["claude-sonnet-4", "claude-4-sonnet", "claude-"],
    contextWindow: 200000,
    maxOutputTokens: 64000,
    vision: true,
    reasoning: true,
    reasoningEfforts: ["low", "medium", "high", "max"],
    defaultReasoningEffort: "high",
  },
  {
    id: "claude-haiku-4-5",
    displayName: "Claude Haiku 4.5",
    family: "Anthropic Claude",
    aliases: ["claude-haiku-4.5"],
    prefixes: ["claude-haiku-4", "claude-3-5-haiku"],
    contextWindow: 200000,
    maxOutputTokens: 64000,
    vision: true,
    reasoning: true,
    reasoningEfforts: ["low", "medium", "high"],
    defaultReasoningEffort: "medium",
  },
  {
    id: "gemini-2.5-pro",
    displayName: "Gemini 2.5 Pro",
    family: "Google Gemini",
    prefixes: ["gemini-3", "gemini-2.5", "gemini-"],
    contextWindow: 1048576,
    maxOutputTokens: 65536,
    vision: true,
    reasoning: true,
    reasoningEfforts: ["low", "medium", "high"],
    defaultReasoningEffort: "high",
  },
  {
    id: "deepseek-v4.1-flash",
    displayName: "DeepSeek V4.1 Flash",
    family: "DeepSeek",
    contextWindow: 1000000,
    maxOutputTokens: 384000,
    vision: true,
    reasoning: true,
    reasoningEfforts: ["low", "medium", "high", "max"],
    defaultReasoningEffort: "high",
  },
  {
    id: "deepseek-v4-flash",
    displayName: "DeepSeek V4 Flash",
    family: "DeepSeek V4",
    aliases: ["deepseek-v4"],
    prefixes: ["deepseek-v4"],
    contextWindow: 1048576,
    maxOutputTokens: 65536,
    vision: false,
    reasoning: true,
    reasoningEfforts: ["low", "high", "max"],
    defaultReasoningEffort: "high",
  },
  {
    id: "deepseek-family",
    displayName: "DeepSeek V3 / R1（家族回退）",
    family: "DeepSeek",
    prefixes: ["deepseek-v3", "deepseek-r1", "deepseek-"],
    contextWindow: 131072,
    maxOutputTokens: 32768,
    vision: false,
    reasoning: true,
    reasoningEfforts: ["low", "high", "max"],
    defaultReasoningEffort: "high",
  },
  {
    id: "mimo-v2.6-pro",
    displayName: "MiMo-V2.6-Pro",
    family: "Xiaomi MiMo",
    contextWindow: 1000000,
    maxOutputTokens: 131072,
    vision: true,
    reasoning: true,
    reasoningEfforts: ["low", "medium", "high"],
    defaultReasoningEffort: "high",
  },
  {
    id: "mimo-v2.5",
    displayName: "Xiaomi MiMo V2",
    family: "Xiaomi MiMo",
    prefixes: ["mimo-v2", "mimo-"],
    contextWindow: 1048576,
    maxOutputTokens: 65536,
    vision: false,
    reasoning: true,
    reasoningEfforts: ["low", "medium", "high"],
    defaultReasoningEffort: "high",
  },
  {
    id: "kimi-k3.1-pro",
    displayName: "Kimi K3.1 Pro",
    family: "Moonshot Kimi",
    contextWindow: 1000000,
    maxOutputTokens: 1000000,
    vision: true,
    reasoning: true,
    reasoningEfforts: ["low", "medium", "high"],
    defaultReasoningEffort: "high",
  },
  {
    id: "kimi-k3-family",
    displayName: "Moonshot Kimi K3 / K2.5（家族回退）",
    family: "Moonshot Kimi",
    prefixes: ["kimi-k3", "kimi-k2.5", "kimi-k2.6", "kimi-k2.7", "kimi-k2.8"],
    contextWindow: 262144,
    maxOutputTokens: 65536,
    vision: true,
    reasoning: true,
    reasoningEfforts: ["low", "medium", "high"],
    defaultReasoningEffort: "high",
  },
  {
    id: "kimi-k2-family",
    displayName: "Moonshot Kimi K2（家族回退）",
    family: "Moonshot Kimi",
    prefixes: ["kimi-k2", "kimi-"],
    contextWindow: 262144,
    maxOutputTokens: 32768,
    vision: false,
    reasoning: true,
    reasoningEfforts: ["low", "medium", "high"],
    defaultReasoningEffort: "medium",
  },
  {
    id: "glm-5.3-flash",
    displayName: "GLM-5.3-Flash",
    family: "Zhipu GLM",
    contextWindow: 1000000,
    maxOutputTokens: 131072,
    vision: true,
    reasoning: true,
    reasoningEfforts: ["low", "medium", "high"],
    defaultReasoningEffort: "high",
  },
  {
    id: "glm-5-family",
    displayName: "Zhipu GLM-5（家族回退）",
    family: "Zhipu GLM",
    prefixes: ["glm-5"],
    contextWindow: 1000000,
    maxOutputTokens: 131072,
    vision: false,
    reasoning: true,
    reasoningEfforts: ["low", "medium", "high"],
    defaultReasoningEffort: "high",
  },
  {
    id: "glm-4v-family",
    displayName: "Zhipu GLM-4 Vision（家族回退）",
    family: "Zhipu GLM",
    prefixes: ["glm-4v", "glm-4.5v", "glm-4.6v", "glm-5v"],
    contextWindow: 131072,
    maxOutputTokens: 16384,
    vision: true,
    reasoning: true,
    reasoningEfforts: ["low", "medium", "high"],
    defaultReasoningEffort: "medium",
  },
  {
    id: "glm-4-family",
    displayName: "Zhipu GLM-4（家族回退）",
    family: "Zhipu GLM",
    prefixes: ["glm-4", "glm-"],
    contextWindow: 200000,
    maxOutputTokens: 65536,
    vision: false,
    reasoning: true,
    reasoningEfforts: ["low", "medium", "high"],
    defaultReasoningEffort: "high",
  },
  {
    id: "minimax-family",
    displayName: "MiniMax M2（家族回退）",
    family: "MiniMax",
    prefixes: ["minimax-m2", "minimax-"],
    contextWindow: 204800,
    maxOutputTokens: 65536,
    vision: false,
    reasoning: true,
    reasoningEfforts: ["low", "medium", "high"],
    defaultReasoningEffort: "high",
  },
  {
    id: "qwen-vl-family",
    displayName: "Qwen VL（家族回退）",
    family: "Alibaba Qwen",
    prefixes: ["qwen3-vl", "qwen2.5-vl"],
    contextWindow: 262144,
    maxOutputTokens: 32768,
    vision: true,
    reasoning: true,
    reasoningEfforts: ["low", "medium", "high"],
    defaultReasoningEffort: "medium",
  },
  {
    id: "qwen-family",
    displayName: "Qwen3 / QwQ（家族回退）",
    family: "Alibaba Qwen",
    prefixes: ["qwen3", "qwq", "qwen"],
    contextWindow: 262144,
    maxOutputTokens: 65536,
    vision: false,
    reasoning: true,
    reasoningEfforts: ["low", "medium", "high"],
    defaultReasoningEffort: "high",
  },
  {
    id: "grok-family",
    displayName: "xAI Grok（家族回退）",
    family: "xAI Grok",
    prefixes: ["grok-4", "grok-3", "grok-"],
    contextWindow: 256000,
    maxOutputTokens: 65536,
    vision: true,
    reasoning: true,
    reasoningEfforts: ["low", "medium", "high"],
    defaultReasoningEffort: "high",
  },
  {
    id: "doubao-seed-family",
    displayName: "ByteDance Doubao / Seed（家族回退）",
    family: "ByteDance Seed",
    prefixes: ["doubao-seed", "seed-code", "doubao-"],
    contextWindow: 256000,
    maxOutputTokens: 32768,
    vision: true,
    reasoning: true,
    reasoningEfforts: ["low", "medium", "high"],
    defaultReasoningEffort: "high",
  },
  {
    id: "mistral-family",
    displayName: "Mistral / Devstral / Codestral（家族回退）",
    family: "Mistral",
    prefixes: ["devstral", "codestral", "mistral-"],
    contextWindow: 256000,
    maxOutputTokens: 32768,
    vision: false,
    reasoning: false,
  },
  {
    id: "llama-4-family",
    displayName: "Meta Llama 4（家族回退）",
    family: "Meta Llama",
    prefixes: ["llama-4"],
    contextWindow: 1048576,
    maxOutputTokens: 32768,
    vision: true,
    reasoning: false,
  },
];
