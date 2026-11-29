import { useEffect, useState } from "react";
import {
  buildAdvancedSummary,
  formatTokenCount,
  isGPTPriceGuardModel,
  lookupModelCard,
  parseTokenCountInput,
} from "../../lib/modelCards";
import type { ModelCard } from "../../lib/types";
import { ModelComboInput, type ModelOption } from "./ModelComboInput";

const DEFAULT_REASONING_EFFORTS = ["low", "medium", "high", "xhigh", "max"];
const MAX_OUTPUT_PRESETS = [8192, 16384, 32768, 65536, 131072, 262144];

export interface ProfileAdvancedSectionProps {
  backend: "claude" | "codex" | "opencode";
  disabled?: boolean;
  primaryModel: string;
  modelCards: ModelCard[];
  discoveredOptions: ModelOption[];
  auxFields: {
    smallModel?: string;
    reviewModel?: string;
    subagentModel: string;
  };
  onAuxChange: (patch: {
    smallModel?: string;
    reviewModel?: string;
    subagentModel?: string;
  }) => void;
  reasoningEffort: string;
  onReasoningChange: (value: string) => void;
  visionSupported: boolean;
  onVisionChange: (value: boolean) => void;
  contextMode: string;
  contextWindow: number;
  onContextChange: (next: { contextMode: string; contextWindow: number }) => void;
  maxOutputTokens: number;
  onMaxOutputChange: (value: number) => void;
  contextFooterNote?: string;
}

export function ProfileAdvancedSection({
  backend,
  disabled,
  primaryModel,
  modelCards,
  discoveredOptions,
  auxFields,
  onAuxChange,
  reasoningEffort,
  onReasoningChange,
  visionSupported,
  onVisionChange,
  contextMode,
  contextWindow,
  onContextChange,
  maxOutputTokens,
  onMaxOutputChange,
  contextFooterNote,
}: ProfileAdvancedSectionProps) {
  const [open, setOpen] = useState(false);
  const [customCtxText, setCustomCtxText] = useState(() =>
    contextWindow > 0 ? String(contextWindow) : "",
  );
  const [customOutSelected, setCustomOutSelected] = useState(
    () => maxOutputTokens > 0 && !MAX_OUTPUT_PRESETS.includes(maxOutputTokens),
  );
  const [customOutText, setCustomOutText] = useState(() =>
    maxOutputTokens > 0 ? String(maxOutputTokens) : "",
  );

  useEffect(() => {
    if (contextMode === "custom" && contextWindow > 0) {
      setCustomCtxText(String(contextWindow));
    } else if (contextMode !== "custom") {
      setCustomCtxText("");
    }
  }, [contextMode, contextWindow]);

  useEffect(() => {
    if (maxOutputTokens > 0 && !MAX_OUTPUT_PRESETS.includes(maxOutputTokens)) {
      setCustomOutSelected(true);
      setCustomOutText(String(maxOutputTokens));
    } else if (maxOutputTokens === 0) {
      setCustomOutSelected(false);
      setCustomOutText("");
    } else {
      setCustomOutSelected(false);
    }
  }, [maxOutputTokens]);

  const lookup = lookupModelCard(modelCards, primaryModel);
  const card = lookup.matched ? lookup.card : undefined;
  const allowGPT272K =
    backend === "codex" &&
    (isGPTPriceGuardModel(modelCards, primaryModel) ||
      contextMode === "price_guard_272k");

  const allowedReasoningOptions = (() => {
    const base = card
      ? card.reasoning
        ? card.reasoningEfforts ?? []
        : []
      : DEFAULT_REASONING_EFFORTS;
    const list = [...base];
    const current = reasoningEffort.trim();
    if (current && !list.includes(current)) {
      list.push(current);
    }
    return list;
  })();

  const outputSelectValue = customOutSelected
    ? "custom"
    : MAX_OUTPUT_PRESETS.includes(maxOutputTokens)
      ? String(maxOutputTokens)
      : "0";

  const summary = buildAdvancedSummary({
    backend,
    primaryModel,
    modelCards,
    reasoningEffort,
    visionSupported,
    contextMode,
    contextWindow,
    maxOutputTokens,
  });

  return (
    <div className="advanced-disclosure">
      <button
        aria-expanded={open}
        className="advanced-disclosure-toggle"
        disabled={disabled}
        type="button"
        onClick={() => setOpen((prev) => !prev)}
      >
        <span className="advanced-disclosure-title">
          {open ? "▾ 高级设置" : "▸ 高级设置"}
        </span>
        <span className="advanced-disclosure-summary">{summary}</span>
      </button>

      {open ? (
        <div className="advanced-disclosure-body">
          <div className="form-grid">
            {backend === "codex" ? (
              <ModelComboInput
                disabled={disabled}
                label="审阅模型"
                modelCards={modelCards}
                options={discoveredOptions}
                placeholder="可选，默认跟随主模型"
                value={auxFields.reviewModel ?? ""}
                onChange={(reviewModel) => onAuxChange({ reviewModel })}
              />
            ) : (
              <ModelComboInput
                disabled={disabled}
                label="轻量模型"
                modelCards={modelCards}
                options={discoveredOptions}
                placeholder="可选，默认跟随主模型"
                value={auxFields.smallModel ?? ""}
                onChange={(smallModel) => onAuxChange({ smallModel })}
              />
            )}
            <ModelComboInput
              disabled={disabled}
              label="子代理模型"
              modelCards={modelCards}
              options={discoveredOptions}
              placeholder="可选，默认跟随主模型"
              value={auxFields.subagentModel}
              onChange={(subagentModel) => onAuxChange({ subagentModel })}
            />
          </div>

          <div className="form-grid">
            <label className="field">
              <span>推理强度</span>
              <select
                disabled={disabled}
                value={reasoningEffort}
                onChange={(event) => onReasoningChange(event.target.value)}
              >
                <option value="">
                  {card && !card.reasoning
                    ? "关闭（当前模型非推理模型）"
                    : card?.defaultReasoningEffort
                      ? `跟随默认（${card.defaultReasoningEffort}）`
                      : "跟随默认 / 不指定"}
                </option>
                {allowedReasoningOptions.map((level) => (
                  <option key={level} value={level}>
                    {level}
                  </option>
                ))}
              </select>
            </label>

            <label className="field">
              <span>视觉能力</span>
              <span className="checkbox-line checkbox-line-card">
                <input
                  checked={visionSupported}
                  disabled={disabled}
                  type="checkbox"
                  onChange={(event) => onVisionChange(event.target.checked)}
                />
                <span>支持图像输入</span>
              </span>
            </label>
          </div>

          <div className="form-grid">
            <div className="field">
              <label className="field-label" htmlFor={`ctx-select-${backend}`}>
                上下文长度
              </label>
              <div className="token-limit-row">
                <select
                  disabled={disabled}
                  id={`ctx-select-${backend}`}
                  value={contextMode}
                  onChange={(event) => {
                    const nextMode = event.target.value;
                    if (nextMode === "custom") {
                      const seed =
                        contextWindow > 0
                          ? contextWindow
                          : card?.contextWindow || 200000;
                      setCustomCtxText(String(seed));
                      onContextChange({
                        contextMode: "custom",
                        contextWindow: seed,
                      });
                    } else if (backend === "claude" && nextMode === "extended_1m") {
                      onContextChange({
                        contextMode: "extended_1m",
                        contextWindow: 1000000,
                      });
                    } else {
                      onContextChange({ contextMode: nextMode, contextWindow: 0 });
                    }
                  }}
                >
                  {backend === "codex" ? (
                    <>
                      <option value="codex_default">
                        {card?.contextWindow
                          ? `用满模型上限（${formatTokenCount(card.contextWindow)}）`
                          : "用满模型上限（跟随 Codex）"}
                      </option>
                      {allowGPT272K ? (
                        <option value="price_guard_272k">
                          272K 费用优先（GPT）
                        </option>
                      ) : null}
                      {contextMode === "extended_1m" ? (
                        <option value="extended_1m">1M（历史配置）</option>
                      ) : null}
                      <option value="custom">自定义手填</option>
                    </>
                  ) : backend === "claude" ? (
                    <>
                      <option value="default">默认 200K</option>
                      <option value="extended_1m">1M 扩展上下文</option>
                      <option value="custom">自定义手填</option>
                    </>
                  ) : (
                    <>
                      <option value="default">
                        {card?.contextWindow
                          ? `用满模型上限（${formatTokenCount(card.contextWindow)}）`
                          : "用满模型上限（跟随模型卡）"}
                      </option>
                      <option value="custom">自定义手填</option>
                    </>
                  )}
                </select>
                {contextMode === "custom" ? (
                  <input
                    aria-label="自定义上下文长度"
                    disabled={disabled}
                    placeholder="例如 500K 或 1048576"
                    type="text"
                    value={customCtxText}
                    onChange={(event) => {
                      const raw = event.target.value;
                      setCustomCtxText(raw);
                      const parsed = parseTokenCountInput(raw);
                      if (parsed !== null) {
                        onContextChange({
                          contextMode: "custom",
                          contextWindow: parsed,
                        });
                      }
                    }}
                  />
                ) : null}
              </div>
              {contextFooterNote ? (
                <span className="field-hint">{contextFooterNote}</span>
              ) : null}
            </div>

            <div className="field">
              <label className="field-label" htmlFor={`out-select-${backend}`}>
                最大输出长度
              </label>
              <div className="token-limit-row">
                <select
                  disabled={disabled}
                  id={`out-select-${backend}`}
                  value={outputSelectValue}
                  onChange={(event) => {
                    const nextVal = event.target.value;
                    if (nextVal === "custom") {
                      const seed =
                        maxOutputTokens > 0
                          ? maxOutputTokens
                          : card?.maxOutputTokens || 32768;
                      setCustomOutSelected(true);
                      setCustomOutText(String(seed));
                      onMaxOutputChange(seed);
                    } else {
                      setCustomOutSelected(false);
                      onMaxOutputChange(Number.parseInt(nextVal, 10) || 0);
                    }
                  }}
                >
                  <option value="0">
                    {card?.maxOutputTokens
                      ? `跟随模型卡（${formatTokenCount(card.maxOutputTokens)}）`
                      : "跟随后端默认"}
                  </option>
                  {MAX_OUTPUT_PRESETS.map((preset) => (
                    <option key={preset} value={String(preset)}>
                      {formatTokenCount(preset)}（{preset}）
                    </option>
                  ))}
                  <option value="custom">自定义手填</option>
                </select>
                {customOutSelected ? (
                  <input
                    aria-label="自定义最大输出长度"
                    disabled={disabled}
                    placeholder="例如 64K 或 65536"
                    type="text"
                    value={customOutText}
                    onChange={(event) => {
                      const raw = event.target.value;
                      setCustomOutText(raw);
                      const parsed = parseTokenCountInput(raw);
                      if (parsed !== null) {
                        onMaxOutputChange(parsed);
                      }
                    }}
                  />
                ) : null}
              </div>
            </div>
          </div>
        </div>
      ) : null}
    </div>
  );
}
