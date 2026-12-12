import { currentRouteIsConsole, isExternalGrantMount, relativeLocalPath } from "./paths";
import type {
  FeishuAppSingleChatConfigResponse,
  FeishuAppSingleChatConfigWriteRequest,
  NodeHubConfigResponse,
  NodeHubConfigWriteRequest,
  NodeOnboardingCreateRequest,
  NodeOnboardingSession,
  NodeOnboardingSessionResponse,
  NodeProbeResponse,
  NodeSelfUpgradeResponse,
  SingleChatDefaultsResponse,
  SingleChatDefaultsSettings,
  TeamNodeSummary,
} from "./types";

export interface APIErrorShape {
  error?: {
    code?: string;
    message?: string;
    details?: unknown;
  };
}

export interface JSONResult<T> {
  ok: boolean;
  status: number;
  data: T;
}

export interface JSONRequestOptions {
  timeoutMs?: number;
}

export interface AuthExpiredEvent {
  status: number;
  code: string;
  message: string;
  isExternalGrant: boolean;
}

const AUTH_EXPIRED_CODES = new Set([
  "admin_auth_required",
  "setup_auth_required",
  "external_access_grant_expired",
  "external_access_session_expired",
  "access_grant_expired",
]);

const authExpiredListeners = new Set<(event: AuthExpiredEvent | null) => void>();

export function subscribeAuthExpired(
  listener: (event: AuthExpiredEvent | null) => void,
): () => void {
  authExpiredListeners.add(listener);
  return () => {
    authExpiredListeners.delete(listener);
  };
}

function notifyAuthExpired(event: AuthExpiredEvent | null) {
  for (const listener of [...authExpiredListeners]) {
    listener(event);
  }
}

export function isAuthExpiredCode(code: string | undefined): boolean {
  const normalized = code?.trim().toLowerCase() ?? "";
  return normalized !== "" && AUTH_EXPIRED_CODES.has(normalized);
}

export function isAuthExpiredError(error: unknown): boolean {
  if (!(error instanceof APIRequestError)) {
    return false;
  }
  if (isAuthExpiredCode(error.code)) {
    return true;
  }
  return error.status === 401 || error.status === 410;
}

export function buildAuthExpiredMessage(
  isExternal: boolean = isExternalGrantMount(),
): string {
  if (currentRouteIsConsole()) {
    if (isExternal) {
      return "访问凭证已到期，请回到飞书项目群发送 /console 获取新的只读访问链接。";
    }
    return "当前控制台会话已失效，请刷新页面或重新打开控制台。";
  }
  if (isExternal) {
    return "当前临时访问链接（Grant）已过期或失效，请在飞书重新发送 /admin 获取新的访问链接。";
  }
  return "当前管理会话已失效，请刷新页面或重新打开管理页面。";
}

function maybeNotifyAuthExpired(status: number, code?: string) {
  if (status === 401 || status === 410 || isAuthExpiredCode(code)) {
    const isExternal = isExternalGrantMount();
    const resolvedCode =
      code?.trim() ||
      (status === 401
        ? "external_access_session_expired"
        : "external_access_grant_expired");
    notifyAuthExpired({
      status,
      code: resolvedCode,
      message: buildAuthExpiredMessage(isExternal),
      isExternalGrant: isExternal,
    });
  }
}

export class APIRequestError extends Error {
  readonly status: number;
  readonly code?: string;
  readonly details?: unknown;

  constructor(status: number, message: string, code?: string, details?: unknown) {
    super(message);
    this.name = "APIRequestError";
    this.status = status;
    this.code = code;
    this.details = details;
  }
}

export async function requestJSON<T>(
  path: string,
  init?: RequestInit,
  options?: JSONRequestOptions,
): Promise<T> {
  const result = await requestJSONAllowHTTPError<T | APIErrorShape>(
    path,
    init,
    options,
  );
  if (!result.ok) {
    const payload = result.data as APIErrorShape;
    const apiError = payload.error;
    const message =
      isAuthExpiredError(
        new APIRequestError(result.status, "", apiError?.code?.trim()),
      )
        ? buildAuthExpiredMessage()
        : apiError?.message?.trim() || `request failed with status ${result.status}`;
    throw new APIRequestError(
      result.status,
      message,
      apiError?.code?.trim(),
      apiError?.details,
    );
  }
  return result.data as T;
}

export async function requestJSONAllowHTTPError<T>(
  path: string,
  init?: RequestInit,
  options?: JSONRequestOptions,
): Promise<JSONResult<T>> {
  const timeout = createTimeoutSignal(options?.timeoutMs, init?.signal);
  try {
    const response = await fetch(resolveRequestPath(path), {
      credentials: "same-origin",
      ...init,
      signal: timeout.signal,
      headers: {
        Accept: "application/json",
        ...(init?.headers ?? {}),
      },
    });

    const text = await response.text();
    const contentType = response.headers.get("content-type") ?? "";
    const isJSON = contentType.includes("application/json");

    if (!isJSON) {
      if (
        response.status === 401 ||
        response.status === 410 ||
        response.status === 530
      ) {
        const isExternal = isExternalGrantMount();
        const code =
          response.status === 401
            ? "external_access_session_expired"
            : "external_access_grant_expired";
        const message = buildAuthExpiredMessage(isExternal);
        notifyAuthExpired({
          status: response.status,
          code,
          message,
          isExternalGrant: isExternal,
        });
        throw new APIRequestError(
          response.status,
          message,
          code,
          text.trim() || undefined,
        );
      }
      const snippet = text.trim().slice(0, 160);
      throw new APIRequestError(
        response.status,
        snippet
          ? `HTTP ${response.status}: ${snippet}`
          : `unexpected response content-type: ${contentType || "unknown"}`,
      );
    }

    const parsed = JSON.parse(text) as T;
    if (response.ok) {
      notifyAuthExpired(null);
    } else {
      const apiErr = (parsed as APIErrorShape)?.error;
      maybeNotifyAuthExpired(response.status, apiErr?.code);
    }
    return {
      ok: response.ok,
      status: response.status,
      data: parsed,
    };
  } catch (error: unknown) {
    if (timeout.timedOut && isAbortError(error)) {
      throw new APIRequestError(
        408,
        "request timed out",
        "request_timeout",
        options?.timeoutMs,
      );
    }
    throw error;
  } finally {
    timeout.cleanup();
  }
}

export async function requestVoid(path: string, init?: RequestInit): Promise<void> {
  const response = await fetch(resolveRequestPath(path), {
    credentials: "same-origin",
    ...init,
    headers: {
      Accept: "application/json",
      ...(init?.headers ?? {}),
    },
  });
  if (response.ok) {
    notifyAuthExpired(null);
    return;
  }

  const text = await response.text();
  const contentType = response.headers.get("content-type") ?? "";
  if (contentType.includes("application/json") && text) {
    try {
      const payload = JSON.parse(text) as APIErrorShape;
      const apiError = payload.error;
      maybeNotifyAuthExpired(response.status, apiError?.code);
      throw new APIRequestError(
        response.status,
        apiError?.message?.trim() || response.statusText,
        apiError?.code?.trim(),
        apiError?.details,
      );
    } catch (err) {
      if (err instanceof APIRequestError) {
        throw err;
      }
    }
  }
  if (
    response.status === 401 ||
    response.status === 410 ||
    response.status === 530
  ) {
    const isExternal = isExternalGrantMount();
    const code =
      response.status === 401
        ? "external_access_session_expired"
        : "external_access_grant_expired";
    const message = buildAuthExpiredMessage(isExternal);
    notifyAuthExpired({
      status: response.status,
      code,
      message,
      isExternalGrant: isExternal,
    });
    throw new APIRequestError(
      response.status,
      message,
      code,
      text.trim() || undefined,
    );
  }
  throw new APIRequestError(response.status, text.trim() || response.statusText);
}

export async function sendJSON<TResponse>(
  path: string,
  method: string,
  body?: unknown,
  options?: JSONRequestOptions,
): Promise<TResponse> {
  return sendJSONWithHeaders(path, method, body, {}, options);
}

export async function sendJSONWithHeaders<TResponse>(
  path: string,
  method: string,
  body: unknown,
  extraHeaders: Record<string, string>,
  options?: JSONRequestOptions,
): Promise<TResponse> {
  const headers: Record<string, string> = {};
  const init: RequestInit = { method, headers };
  if (body !== undefined) {
    headers["Content-Type"] = "application/json";
    init.body = JSON.stringify(body);
  }
  Object.assign(headers, extraHeaders);
  return requestJSON<TResponse>(path, init, options);
}

export function formatError(error: unknown): string {
  if (error instanceof APIRequestError) {
    if (isAuthExpiredError(error)) {
      return buildAuthExpiredMessage();
    }
    const detail = formatErrorDetails(error.details);
    const base = error.code ? `${error.code}: ${error.message}` : error.message;
    if (detail && detail !== error.message) {
      return `${base} (${detail})`;
    }
    return base;
  }
  if (error instanceof TypeError) {
    return isExternalGrantMount()
      ? "无法连接到服务（临时访问链接可能已断开或服务正在重启），请在飞书重新发送 /admin 获取新的访问链接。"
      : "无法连接到本地服务，请确认服务正常运行后重试。";
  }
  if (error instanceof Error) {
    return error.message;
  }
  return String(error);
}

export function userFacingError(error: unknown, fallback: string): string {
  if (isAuthExpiredError(error) || error instanceof TypeError) {
    return formatError(error);
  }
  return fallback;
}

function resolveRequestPath(path: string): string {
  return relativeLocalPath(path);
}

function createTimeoutSignal(timeoutMs?: number, upstream?: AbortSignal | null) {
  if (!timeoutMs || timeoutMs <= 0) {
    return {
      signal: upstream,
      timedOut: false,
      cleanup: () => {},
    };
  }

  const controller = new AbortController();
  let timedOut = false;
  const timeoutID = setTimeout(() => {
    timedOut = true;
    controller.abort();
  }, timeoutMs);

  const abortFromUpstream = () => controller.abort();
  if (upstream) {
    if (upstream.aborted) {
      controller.abort();
    } else {
      upstream.addEventListener("abort", abortFromUpstream, { once: true });
    }
  }

  return {
    signal: controller.signal,
    get timedOut() {
      return timedOut;
    },
    cleanup: () => {
      clearTimeout(timeoutID);
      upstream?.removeEventListener("abort", abortFromUpstream);
    },
  };
}

function isAbortError(error: unknown): boolean {
  return (
    typeof error === "object" &&
    error !== null &&
    "name" in error &&
    (error as { name?: string }).name === "AbortError"
  );
}

function formatErrorDetails(details: unknown): string {
  if (details === undefined || details === null) {
    return "";
  }
  if (typeof details === "string") {
    return details.trim();
  }
  try {
    return JSON.stringify(details);
  } catch {
    return String(details);
  }
}

export async function getNodeHubConfig(): Promise<NodeHubConfigResponse> {
  return requestJSON<NodeHubConfigResponse>("/api/admin/node-hub");
}

export async function updateNodeHubConfig(
  req: NodeHubConfigWriteRequest,
): Promise<NodeHubConfigResponse> {
  return sendJSON<NodeHubConfigResponse>("/api/admin/node-hub", "PUT", req);
}

export async function probeNode(nodeId: string): Promise<NodeProbeResponse> {
  const res = await sendJSON<NodeProbeResponse | TeamNodeSummary>(
    `/api/admin/nodes/${encodeURIComponent(nodeId)}/probe`,
    "POST",
    {},
  );
  if (res && typeof res === "object" && "node" in res) {
    return res as NodeProbeResponse;
  }
  if (res && typeof res === "object" && "id" in res) {
    return { ok: true, node: res as TeamNodeSummary };
  }
  return res as NodeProbeResponse;
}

export async function createNodeOnboarding(
  req: NodeOnboardingCreateRequest,
): Promise<NodeOnboardingSessionResponse> {
  const res = await sendJSON<NodeOnboardingSessionResponse | NodeOnboardingSession>(
    "/api/admin/nodes/onboarding",
    "POST",
    req,
  );
  if (res && typeof res === "object" && "session" in res && res.session) {
    return res as NodeOnboardingSessionResponse;
  }
  return { session: res as NodeOnboardingSession };
}

export async function getNodeOnboarding(
  sessionId: string,
): Promise<NodeOnboardingSessionResponse> {
  const res = await requestJSON<NodeOnboardingSessionResponse | NodeOnboardingSession>(
    `/api/admin/nodes/onboarding/${encodeURIComponent(sessionId)}`,
  );
  if (res && typeof res === "object" && "session" in res && res.session) {
    return res as NodeOnboardingSessionResponse;
  }
  return { session: res as NodeOnboardingSession };
}

export async function selfUpgradeNode(
  nodeId: string,
  force?: boolean,
): Promise<NodeSelfUpgradeResponse> {
  return sendJSON<NodeSelfUpgradeResponse>(
    `/api/admin/nodes/${encodeURIComponent(nodeId)}/self-upgrade`,
    "POST",
    { force: Boolean(force) },
  );
}

export async function getSingleChatDefaults(): Promise<SingleChatDefaultsSettings> {
  const res = await requestJSON<SingleChatDefaultsResponse | SingleChatDefaultsSettings>(
    "/api/admin/single-chat-defaults",
  );
  if (res && typeof res === "object" && "settings" in res && res.settings) {
    return res.settings;
  }
  return res as SingleChatDefaultsSettings;
}

export async function updateSingleChatDefaults(
  req: SingleChatDefaultsSettings,
): Promise<SingleChatDefaultsSettings> {
  const res = await sendJSON<SingleChatDefaultsResponse | SingleChatDefaultsSettings>(
    "/api/admin/single-chat-defaults",
    "PUT",
    req,
  );
  if (res && typeof res === "object" && "settings" in res && res.settings) {
    return res.settings;
  }
  return res as SingleChatDefaultsSettings;
}

export async function getFeishuAppSingleChatConfig(
  appId: string,
): Promise<FeishuAppSingleChatConfigResponse> {
  const res = await requestJSON<
    FeishuAppSingleChatConfigResponse | FeishuAppSingleChatConfigResponse["config"]
  >(`/api/admin/feishu/apps/${encodeURIComponent(appId)}/single-chat-config`);
  if (res && typeof res === "object" && "config" in res && res.config) {
    return res as FeishuAppSingleChatConfigResponse;
  }
  return { config: res as FeishuAppSingleChatConfigResponse["config"] };
}

export async function updateFeishuAppSingleChatConfig(
  appId: string,
  req: FeishuAppSingleChatConfigWriteRequest,
): Promise<FeishuAppSingleChatConfigResponse> {
  const res = await sendJSON<
    FeishuAppSingleChatConfigResponse | FeishuAppSingleChatConfigResponse["config"]
  >(`/api/admin/feishu/apps/${encodeURIComponent(appId)}/single-chat-config`, "PUT", req);
  if (res && typeof res === "object" && "config" in res && res.config) {
    return res as FeishuAppSingleChatConfigResponse;
  }
  return { config: res as FeishuAppSingleChatConfigResponse["config"] };
}
