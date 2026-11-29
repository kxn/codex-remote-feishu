import { describe, expect, it } from "vitest";
import {
  buildAdvancedSummary,
  computeModelCardCapabilitySync,
  defaultFallbackModelCards,
  formatTokenCount,
  isGPTPriceGuardModel,
  lookupModelCard,
  normalizeModelSlug,
  parseTokenCountInput,
} from "./modelCards";

describe("modelCards engine", () => {
  it("normalizes reverse proxy group prefixes, routing tags, and date stamps", () => {
    expect(normalizeModelSlug("group/deepseek-v4.1-flash")).toBe("deepseek-v4.1-flash");
    expect(normalizeModelSlug("auto/kimi-k3.1-pro")).toBe("kimi-k3.1-pro");
    expect(
      normalizeModelSlug("openrouter:anthropic/claude-sonnet-4-6[1m]:thinking"),
    ).toBe("claude-sonnet-4-6");
    expect(normalizeModelSlug("vip:gpt-5.4-20260401")).toBe("gpt-5.4");
  });

  it("matches user proxy-prefixed models and frontier cards accurately", () => {
    const deepseek = lookupModelCard(
      defaultFallbackModelCards,
      "group/deepseek-v4.1-flash",
    );
    expect(deepseek.matched).toBe(true);
    expect(deepseek.card?.id).toBe("deepseek-v4.1-flash");
    expect(deepseek.card?.vision).toBe(true);
    expect(deepseek.card?.contextWindow).toBe(1000000);
    expect(deepseek.card?.maxOutputTokens).toBe(384000);

    const luna = lookupModelCard(defaultFallbackModelCards, "gpt-5.6-luna");
    expect(luna.matched).toBe(true);
    expect(luna.card?.supportsPriceGuard272K).toBe(true);

    const glm = lookupModelCard(defaultFallbackModelCards, "group/glm-5.3-flash");
    expect(glm.matched).toBe(true);
    expect(glm.card?.vision).toBe(true);

    const kimi = lookupModelCard(defaultFallbackModelCards, "auto/kimi-k3.1-pro");
    expect(kimi.matched).toBe(true);
    expect(kimi.card?.maxOutputTokens).toBe(1000000);

    const unknown = lookupModelCard(defaultFallbackModelCards, "private/my-custom-v1");
    expect(unknown.matched).toBe(false);
  });

  it("distinguishes GPT price guard eligibility from non-GPT models", () => {
    expect(isGPTPriceGuardModel(defaultFallbackModelCards, "gpt-5.6-luna")).toBe(true);
    expect(isGPTPriceGuardModel(defaultFallbackModelCards, "group/gpt-5.4")).toBe(true);
    expect(isGPTPriceGuardModel(defaultFallbackModelCards, "group/deepseek-v4.1-flash")).toBe(
      false,
    );
    expect(isGPTPriceGuardModel(defaultFallbackModelCards, "auto/kimi-k3.1-pro")).toBe(
      false,
    );
  });

  it("formats and parses token counts cleanly", () => {
    expect(formatTokenCount(1048576)).toBe("1M");
    expect(formatTokenCount(272000)).toBe("272K");
    expect(formatTokenCount(131072)).toBe("128K");
    expect(parseTokenCountInput("128K")).toBe(128000);
    expect(parseTokenCountInput("1.05M")).toBe(1050000);
    expect(parseTokenCountInput("500000")).toBe(500000);
    expect(parseTokenCountInput("-10")).toBeNull();
    expect(parseTokenCountInput("abc")).toBeNull();
  });

  it("builds concise advanced summary line", () => {
    const summary = buildAdvancedSummary({
      backend: "codex",
      primaryModel: "group/deepseek-v4.1-flash",
      modelCards: defaultFallbackModelCards,
      reasoningEffort: "high",
      visionSupported: true,
      contextMode: "codex_default",
      contextWindow: 0,
      maxOutputTokens: 0,
    });
    expect(summary).toContain("推理 high");
    expect(summary).toContain("视觉开启");
    expect(summary).toContain("上下文 1M");
    expect(summary).toContain("输出 384K");
  });

  it("computes capability sync only when switching to a different matched card", () => {
    const synced = computeModelCardCapabilitySync(
      "claude",
      defaultFallbackModelCards,
      "group/deepseek-v4.1-flash",
      "claude-sonnet-4-6",
    );
    expect(synced).toEqual({
      visionSupported: true,
      reasoningEffort: "high",
      contextMode: "extended_1m",
      contextWindow: 1000000,
      maxOutputTokens: 0,
    });

    const claudeSmall = computeModelCardCapabilitySync(
      "claude",
      defaultFallbackModelCards,
      "claude-sonnet-4-6",
      "group/deepseek-v4.1-flash",
    );
    expect(claudeSmall).toEqual({
      visionSupported: true,
      reasoningEffort: "high",
      contextMode: "claude_default",
      contextWindow: 0,
      maxOutputTokens: 0,
    });

    const sameCard = computeModelCardCapabilitySync(
      "claude",
      defaultFallbackModelCards,
      "deepseek-v4.1-flash",
      "group/deepseek-v4.1-flash",
    );
    expect(sameCard).toBeNull();
  });
});
