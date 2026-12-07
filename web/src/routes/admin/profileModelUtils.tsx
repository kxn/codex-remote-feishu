import { useEffect, useState } from "react";
import { formatError, sendJSON } from "../../lib/api";
import { formatMatchedCardHint, lookupModelCard } from "../../lib/modelCards";
import type {
  ModelCard,
  ModelDiscoverRequest,
  ModelDiscoverResponse,
} from "../../lib/types";
import type { ModelOption } from "./ModelComboInput";

export function useModelDiscovery(resetKey: string) {
  const [discovering, setDiscovering] = useState(false);
  const [discoverError, setDiscoverError] = useState("");
  const [discoveredOptions, setDiscoveredOptions] = useState<ModelOption[]>([]);
  const [discoverNotice, setDiscoverNotice] = useState("");

  useEffect(() => {
    setDiscovering(false);
    setDiscoverError("");
    setDiscoverNotice("");
    setDiscoveredOptions([]);
  }, [resetKey]);

  async function discover(payload: ModelDiscoverRequest) {
    setDiscovering(true);
    setDiscoverError("");
    setDiscoverNotice("");
    try {
      const response = await sendJSON<ModelDiscoverResponse>(
        "/api/admin/models/discover",
        "POST",
        payload,
      );
      const list = (response.models ?? []).map((item) => ({
        id: item.id,
        card: item.card,
      }));
      setDiscoveredOptions(list);
      setDiscoverNotice(
        list.length > 0
          ? `已拉取 ${list.length} 个模型`
          : "端点连接成功，但返回了空模型列表，请手动输入模型名",
      );
      return list;
    } catch (error) {
      setDiscoverError(formatError(error));
      return null;
    } finally {
      setDiscovering(false);
    }
  }

  function fail(message: string) {
    setDiscoverError(message);
    setDiscoverNotice("");
  }

  return {
    discovering,
    discoverError,
    discoverNotice,
    discoveredOptions,
    discover,
    fail,
  };
}

export function DiscoverModelsButton({
  loading,
  disabled,
  onClick,
}: {
  loading: boolean;
  disabled?: boolean;
  onClick: () => void;
}) {
  return (
    <button
      className="secondary-button"
      disabled={disabled || loading}
      type="button"
      onClick={onClick}
    >
      {loading ? "拉取中..." : "↻ 拉取模型"}
    </button>
  );
}

export function mergeModelOptions(
  discovered: ModelOption[],
  extraModels?: string[],
): ModelOption[] {
  const seen = new Set<string>();
  const out: ModelOption[] = [];
  for (const item of discovered) {
    const id = item.id.trim();
    if (!id) {
      continue;
    }
    const key = id.toLowerCase();
    if (seen.has(key)) {
      continue;
    }
    seen.add(key);
    out.push({ ...item, id });
  }
  for (const raw of extraModels ?? []) {
    const id = raw.trim();
    if (!id) {
      continue;
    }
    const key = id.toLowerCase();
    if (seen.has(key)) {
      continue;
    }
    seen.add(key);
    out.push({ id });
  }
  return out;
}

export function ModelCardMatchHint({
  model,
  modelCards,
  discoverError,
  discoverNotice,
}: {
  model: string;
  modelCards: ModelCard[];
  discoverError?: string;
  discoverNotice?: string;
}) {
  const trimmed = model.trim();
  const lookup = lookupModelCard(modelCards, trimmed);
  const hint = formatMatchedCardHint(lookup);

  return (
    <>
      {trimmed ? (
        lookup.matched && lookup.card ? (
          <div>
            ✓ 匹配 {lookup.card.displayName} · {hint}
          </div>
        ) : (
          <div>未匹配模型卡 · 可在下方高级设置中手动配置能力项</div>
        )
      ) : null}
      {discoverNotice ? <div>{discoverNotice}</div> : null}
      {discoverError ? (
        <div className="notice-banner danger compact" role="alert">
          {discoverError}
        </div>
      ) : null}
    </>
  );
}
