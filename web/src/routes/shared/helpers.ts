import { type APIErrorShape, requestJSON, userFacingError } from "../../lib/api";
import type { AutostartDetectResponse } from "../../lib/types";

export function blankToUndefined(value: string): string | undefined {
  const trimmed = value.trim();
  return trimmed ? trimmed : undefined;
}

export function readAPIError(response: { ok: boolean; data: unknown }) {
  if (response.ok) {
    return null;
  }
  const payload = response.data as APIErrorShape;
  return payload.error || null;
}

export async function loadAutostartState(path: string): Promise<{ data: AutostartDetectResponse | null; error: string }> {
  try {
    return {
      data: await requestJSON<AutostartDetectResponse>(path),
      error: "",
    };
  } catch (error) {
    return {
      data: null,
      error: userFacingError(error, "自动运行状态暂时无法读取，请稍后重试。"),
    };
  }
}
