import { type ReactNode, useEffect, useMemo, useState } from "react";
import {
  APIRequestError,
  type APIErrorShape,
  type AuthExpiredEvent,
  formatError,
  getSingleChatDefaults,
  isAuthExpiredError,
  requestJSON,
  requestJSONAllowHTTPError,
  sendJSON,
  subscribeAuthExpired,
  userFacingError,
} from "../lib/api";
import type {
  AdminNodesListResponse,
  AntigravityProfilesResponse,
  AntigravityProfileSummary,
  AntigravityPromptInjectionMode,
  AntigravitySettingsResponse,
  AutostartDetectResponse,
  BootstrapState,
  ClaudeProfilesResponse,
  ClaudeProfileSummary,
  CodexProfilesResponse,
  CodexProfileSummary,
  DeepSeekProfilesResponse,
  DeepSeekProfileSummary,
  DeepSeekSettingsResponse,
  ExchangeGCResponse,
  ExchangeStatsResponse,
  FeishuAppAutoConfigPlan,
  FeishuAppAutoConfigPlanResponse,
  FeishuAppAutoConfigPlanView,
  FeishuBotFacts,
  FeishuAppResponse,
  FeishuAppSummary,
  FeishuAppsResponse,
  ImageStagingCleanupResponse,
  ImageStagingStatusResponse,
  LogsStorageCleanupResponse,
  LogsStorageStatusResponse,
  ModelCard,
  ModelCardsRefreshResponse,
  ModelCardsResponse,
  ModelProviderSummary,
  ModelProvidersResponse,
  OpenCodeProfilesResponse,
  OpenCodeProfileSummary,
  PreviewDriveCleanupResponse,
  PreviewDriveStatusResponse,
  SingleChatDefaultsSettings,
  TeamNodeSummary,
  VisionAssistResponse,
  WebPreviewCacheCleanupResponse,
  WebPreviewCacheStatusResponse,
} from "../lib/types";
import { defaultFallbackModelCards } from "../lib/modelCards";
import {
  blankToUndefined,
  loadAutostartState,
  readAPIError,
} from "./shared/helpers";
import {
  resolveRuntimeApplyFailureTarget,
  saveAndVerifyFeishuApp,
  useQRCodeOnboardingFlow,
} from "./shared/feishuFlow";
import {
  autoConfigClipboardFailureMessage,
  buildFullScopesImportJSON,
  describeAutoConfigRefreshFeedback,
  describeAutoConfigSummary,
  describeEventCheckHint,
  hasMissingSelfManageScope,
  type AutoConfigRequirementRow,
  autoConfigNoticeTone,
  noticeFromAutoConfigView,
} from "./shared/feishuAutoConfig";
import { AutoConfigRequirementList } from "./shared/AutoConfigRequirementList";
import { runAdminStorageCleanup } from "./shared/adminStorage";
import { AntigravityProfileSection } from "./admin/AntigravityProfileSection";
import { AntigravitySettingsSection } from "./admin/AntigravitySettingsSection";
import { BotSingleChatSettingsCard } from "./admin/BotSingleChatSettingsCard";
import { ClaudeProfileSection } from "./admin/ClaudeProfileSection";
import { CodexProfileSection } from "./admin/CodexProfileSection";
import { DeepSeekProfileSection } from "./admin/DeepSeekProfileSection";
import { ModelProvidersSection } from "./admin/ModelProvidersSection";
import { nodeDisplayTitle } from "./admin/NodeExecutionShared";
import { NodesSection } from "./admin/NodesSection";
import { OpenCodeProfileSection } from "./admin/OpenCodeProfileSection";
import {
  filterCompatibleModelProviders,
  modelProviderProtocolLabel,
} from "./admin/ProfileEditorShared";
import { RuntimeBackendsSection } from "./admin/RuntimeBackendsSection";
import { SingleChatDefaultsSection } from "./admin/SingleChatDefaultsSection";
import { TeamSection } from "./admin/TeamSection";
import { useSessionKeepalive } from "../lib/keepalive";
import { AuthExpiredBanner, BrandLockup, Toast } from "../components/ui";

type NoticeTone = "good" | "warn" | "danger";

type DetailNotice = {
  tone: NoticeTone;
  message: string;
};

type AutoConfigState =
  | { status: "idle" }
  | { status: "ready"; data: FeishuAppAutoConfigPlanResponse; resultStatus?: string }
  | { status: "error"; message: string };

type NewRobotForm = {
  name: string;
  appId: string;
  appSecret: string;
};

type AdminAreaID = "overview" | "bots" | "team" | "nodes" | "backends" | "system";
type BackendTabID =
  | "providers"
  | "claude"
  | "codex"
  | "opencode"
  | "antigravity"
  | "deepseek"
  | "vision";
type OverviewTodoItem = {
  id: string;
  text: string;
  tone: "warn" | "danger" | "idle";
  area: AdminAreaID;
  robotID?: string;
};

const newRobotID = "new";

const adminAreas: Array<{ id: AdminAreaID; name: string }> = [
  { id: "overview", name: "总览" },
  { id: "bots", name: "机器人" },
  { id: "team", name: "AI 团队" },
  { id: "nodes", name: "执行节点" },
  { id: "backends", name: "对话后端" },
  { id: "system", name: "系统" },
];

export function AdminRoute() {
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState("");
  const [activeArea, setActiveArea] = useState<AdminAreaID>("overview");
  const [backendTab, setBackendTab] = useState<BackendTabID>("claude");
  const [bootstrap, setBootstrap] = useState<BootstrapState | null>(null);
  const [apps, setApps] = useState<FeishuAppSummary[]>([]);
  const [selectedRobotID, setSelectedRobotID] = useState(newRobotID);
  const [autoConfigPlans, setAutoConfigPlans] = useState<Record<string, AutoConfigState>>(
    {},
  );
  const [autoConfigCheckedAt, setAutoConfigCheckedAt] = useState<Record<string, string>>(
    {},
  );
  const [detailNotice, setDetailNotice] = useState<DetailNotice | null>(null);
  const [autoConfigCopyNotice, setAutoConfigCopyNotice] = useState<DetailNotice | null>(null);
  const [modelProviders, setModelProviders] = useState<ModelProviderSummary[]>([]);
  const [modelProvidersError, setModelProvidersError] = useState("");
  const [antigravityProfiles, setAntigravityProfiles] = useState<
    AntigravityProfileSummary[]
  >([]);
  const [antigravityProfilesError, setAntigravityProfilesError] = useState("");
  const [codexProfiles, setCodexProfiles] = useState<CodexProfileSummary[]>([]);
  const [codexProfilesError, setCodexProfilesError] = useState("");
  const [claudeProfiles, setClaudeProfiles] = useState<ClaudeProfileSummary[]>([]);
  const [claudeProfilesError, setClaudeProfilesError] = useState("");
  const [openCodeProfiles, setOpenCodeProfiles] = useState<OpenCodeProfileSummary[]>([]);
  const [openCodeProfilesError, setOpenCodeProfilesError] = useState("");
  const [deepSeekProfiles, setDeepSeekProfiles] = useState<DeepSeekProfileSummary[]>([]);
  const [deepSeekProfilesError, setDeepSeekProfilesError] = useState("");
  const [deepSeekSettings, setDeepSeekSettings] =
    useState<DeepSeekSettingsResponse | null>(null);
  const [deepSeekSettingsLoading, setDeepSeekSettingsLoading] = useState(false);
  const [deepSeekSettingsError, setDeepSeekSettingsError] = useState("");
  const [deepSeekSettingsSaving, setDeepSeekSettingsSaving] = useState(false);
  const [modelCards, setModelCards] = useState<ModelCard[]>(defaultFallbackModelCards);
  const [modelCardsRefreshing, setModelCardsRefreshing] = useState(false);
  const [modelCardsNotice, setModelCardsNotice] = useState<DetailNotice | null>(null);
  const [authExpired, setAuthExpired] = useState<AuthExpiredEvent | null>(null);
  const [antigravitySettings, setAntigravitySettings] =
    useState<AntigravitySettingsResponse | null>(null);
  const [antigravitySettingsLoading, setAntigravitySettingsLoading] = useState(false);
  const [antigravitySettingsError, setAntigravitySettingsError] = useState("");
  const [antigravitySettingsSaving, setAntigravitySettingsSaving] = useState(false);
  const [visionAssist, setVisionAssist] = useState<VisionAssistResponse | null>(null);
  const [visionAssistError, setVisionAssistError] = useState("");
  const [visionAssistSaveError, setVisionAssistSaveError] = useState("");
  const [visionAssistSaving, setVisionAssistSaving] = useState(false);
  const [newRobotForm, setNewRobotForm] = useState<NewRobotForm>({
    name: "",
    appId: "",
    appSecret: "",
  });
  const [autostart, setAutostart] = useState<AutostartDetectResponse | null>(
    null,
  );
  const [autostartError, setAutostartError] = useState("");
  const [imageStaging, setImageStaging] =
    useState<ImageStagingStatusResponse | null>(null);
  const [imageStagingError, setImageStagingError] = useState("");
  const [logsStorage, setLogsStorage] = useState<LogsStorageStatusResponse | null>(
    null,
  );
  const [logsStorageError, setLogsStorageError] = useState("");
  const [previewMap, setPreviewMap] = useState<
    Record<string, PreviewDriveStatusResponse>
  >({});
  const [previewError, setPreviewError] = useState("");
  const [nodes, setNodes] = useState<TeamNodeSummary[]>([]);
  const [exchangeStats, setExchangeStats] = useState<ExchangeStatsResponse | null>(null);
  const [exchangeError, setExchangeError] = useState("");
  const [webPreviewCache, setWebPreviewCache] =
    useState<WebPreviewCacheStatusResponse | null>(null);
  const [webPreviewCacheNotice, setWebPreviewCacheNotice] = useState<{
    tone: "good" | "warn";
    message: string;
  } | null>(null);
  const [singleChatDefaults, setSingleChatDefaults] =
    useState<SingleChatDefaultsSettings | null>(null);
  const [actionBusy, setActionBusy] = useState("");
  const [deleteTargetID, setDeleteTargetID] = useState<string | null>(null);

  const selectedApp = useMemo(
    () => apps.find((app) => app.id === selectedRobotID) ?? null,
    [apps, selectedRobotID],
  );
  const selectedAutoConfig: AutoConfigState = selectedApp
    ? autoConfigPlans[selectedApp.id] || { status: "idle" }
    : { status: "idle" };
  const versionTitle = buildAdminPageTitle(bootstrap);
  const previewSummary = useMemo(() => {
    return Object.values(previewMap).reduce(
      (accumulator, item) => {
        accumulator.fileCount += item.summary.fileCount;
        accumulator.bytes += item.summary.estimatedBytes;
        return accumulator;
      },
      { fileCount: 0, bytes: 0 },
    );
  }, [previewMap]);
  const {
    connectMode,
    connectError,
    onboardingSession,
    changeConnectMode,
    clearConnectError,
    completeQRCodeSession,
    resetConnectFlow,
  } = useQRCodeOnboardingFlow({
    enabled: selectedRobotID === newRobotID,
    actionBusy,
    setActionBusy,
    sessionsPath: "/api/admin/feishu/onboarding/sessions",
    onCompleteSuccess: async (appID, _session, response) => {
      await loadAdminPage({ preferredRobotID: appID });
      syncAutoConfigView(response.app, response.autoConfig);
      setSelectedRobotID(appID);
      setActiveArea("bots");
      setDetailNotice(noticeFromAutoConfigView(response.autoConfig) || {
        tone: "good",
        message: "已完成连接验证。",
      });
    },
    resetSessionOnSuccess: true,
  });

  useSessionKeepalive({
    endpoint: "/api/admin/keepalive",
    enabled: !authExpired,
  });

  useEffect(() => {
    document.title = versionTitle;
  }, [versionTitle]);

  useEffect(() => {
    const unsubscribe = subscribeAuthExpired(setAuthExpired);
    void loadAdminPage().catch((error) => {
      setLoadError(
        userFacingError(error, "当前页面暂时无法读取状态，请刷新后重试。"),
      );
      setLoading(false);
    });
    void loadModelCardsSilently();
    return unsubscribe;
  }, []);

  useEffect(() => {
    setAutoConfigPlans((current) => {
      const next: Record<string, AutoConfigState> = {};
      for (const app of apps) {
        next[app.id] = current[app.id] || { status: "idle" };
      }
      return next;
    });
    setAutoConfigCheckedAt((current) => {
      const next: Record<string, string> = {};
      for (const app of apps) {
        if (current[app.id]) {
          next[app.id] = current[app.id];
        }
      }
      return next;
    });
  }, [apps]);

  useEffect(() => {
    if (selectedRobotID === newRobotID) {
      return;
    }
    resetConnectFlow();
  }, [selectedRobotID]);

  async function loadAdminPage(options?: { preferredRobotID?: string }) {
    setLoading(true);
    setLoadError("");

    const [
      bootstrapState,
      appList,
      modelProvidersResult,
      antigravityProfilesResult,
      codexProfilesResult,
      claudeProfilesResult,
      openCodeProfilesResult,
      deepSeekProfilesResult,
      autostartState,
      imageResult,
      logsResult,
      nodesResult,
      exchangeResult,
      webPreviewCacheResult,
      singleChatDefaultsResult,
    ] = await Promise.all([
      requestJSON<BootstrapState>("/api/admin/bootstrap-state"),
      requestJSON<FeishuAppsResponse>("/api/admin/feishu/apps"),
      safeRequest<ModelProvidersResponse>("/api/admin/model-providers"),
      safeRequest<AntigravityProfilesResponse>("/api/admin/antigravity/profiles"),
      safeRequest<CodexProfilesResponse>("/api/admin/codex/profiles"),
      safeRequest<ClaudeProfilesResponse>("/api/admin/claude/profiles"),
      safeRequest<OpenCodeProfilesResponse>("/api/admin/opencode/profiles"),
      safeRequest<DeepSeekProfilesResponse>("/api/admin/deepseek/profiles"),
      loadAutostartState("/api/admin/autostart/detect"),
      safeRequest<ImageStagingStatusResponse>("/api/admin/storage/image-staging"),
      safeRequest<LogsStorageStatusResponse>("/api/admin/storage/logs"),
      safeRequest<AdminNodesListResponse>("/api/admin/nodes"),
      safeRequest<ExchangeStatsResponse>("/api/admin/exchange/stats"),
      safeRequest<WebPreviewCacheStatusResponse>("/api/admin/storage/web-preview"),
      getSingleChatDefaults().catch(() => null),
    ]);

    const previewResults = await Promise.allSettled(
      appList.apps.map(async (app) => {
        const data = await requestJSON<PreviewDriveStatusResponse>(
          `/api/admin/storage/preview-drive/${encodeURIComponent(app.id)}`,
        );
        return [app.id, data] as const;
      }),
    );

    const previews: Record<string, PreviewDriveStatusResponse> = {};
    let previewFailed = false;
    previewResults.forEach((result) => {
      if (result.status === "fulfilled") {
        previews[result.value[0]] = result.value[1];
        return;
      }
      previewFailed = true;
    });

    const nextSelectedRobotID =
      appList.apps.find((app) => app.id === options?.preferredRobotID)?.id ||
      appList.apps.find((app) => app.id === selectedRobotID)?.id ||
      appList.apps[0]?.id ||
      newRobotID;

    setBootstrap(bootstrapState);
    setApps(appList.apps);
    setSelectedRobotID(nextSelectedRobotID);
    setModelProviders(modelProvidersResult.data?.providers || []);
    setModelProvidersError(modelProvidersResult.error);
    setAntigravityProfiles(antigravityProfilesResult.data?.profiles || []);
    setAntigravityProfilesError(antigravityProfilesResult.error);
    setCodexProfiles(codexProfilesResult.data?.profiles || []);
    setCodexProfilesError(codexProfilesResult.error);
    setClaudeProfiles(claudeProfilesResult.data?.profiles || []);
    setClaudeProfilesError(claudeProfilesResult.error);
    setOpenCodeProfiles(openCodeProfilesResult.data?.profiles || []);
    setOpenCodeProfilesError(openCodeProfilesResult.error);
    setDeepSeekProfiles(deepSeekProfilesResult.data?.profiles || []);
    setDeepSeekProfilesError(deepSeekProfilesResult.error);
    setAutostart(autostartState.data);
    setAutostartError(autostartState.error);
    setImageStaging(imageResult.data);
    setImageStagingError(imageResult.error);
    setLogsStorage(logsResult.data);
    setLogsStorageError(logsResult.error);
    setPreviewMap(previews);
    setPreviewError(previewFailed ? "部分机器人预览文件状态暂时无法读取，请稍后重试。" : "");
    setNodes(nodesResult.data?.nodes || []);
    setExchangeStats(exchangeResult.data);
    setExchangeError("");
    setWebPreviewCache(webPreviewCacheResult.data);
    setWebPreviewCacheNotice(null);
    if (singleChatDefaultsResult) {
      setSingleChatDefaults(singleChatDefaultsResult);
    }
    setLoading(false);
  }

  async function refreshAppsList() {
    const result = await safeRequest<FeishuAppsResponse>("/api/admin/feishu/apps");
    if (result.data) {
      setApps(result.data.apps);
    }
  }

  async function refreshNodesState() {
    const [nodesResult, appsResult] = await Promise.all([
      safeRequest<AdminNodesListResponse>("/api/admin/nodes"),
      safeRequest<FeishuAppsResponse>("/api/admin/feishu/apps"),
    ]);
    if (nodesResult.data) {
      setNodes(nodesResult.data.nodes || []);
    }
    if (appsResult.data) {
      setApps(appsResult.data.apps);
    }
  }

  async function createRobot() {
    if (!newRobotForm.appId.trim() || !newRobotForm.appSecret.trim()) {
      setDetailNotice({
        tone: "danger",
        message: "请填写完整的 App ID 和 App Secret。",
      });
      return;
    }

    setActionBusy("create-robot");
    try {
      let savedApp: FeishuAppSummary | null = null;
      const result = await saveAndVerifyFeishuApp({
        save: async () => {
          const saved = await sendJSON<FeishuAppResponse>("/api/admin/feishu/apps", "POST", {
            name: blankToUndefined(newRobotForm.name),
            appId: blankToUndefined(newRobotForm.appId),
            appSecret: blankToUndefined(newRobotForm.appSecret),
            enabled: true,
          });
          savedApp = saved.app;
          return { appID: saved.app.id, autoConfig: saved.autoConfig };
        },
        verifyPath: (appID) =>
          `/api/admin/feishu/apps/${encodeURIComponent(appID)}/verify`,
        reload: (appID) => loadAdminPage({ preferredRobotID: appID }),
      });
      setSelectedRobotID(result.appID);
      setActiveArea("bots");
      if (!result.verified) {
        setDetailNotice({
          tone: "danger",
          message: "连接验证没有通过，请检查 App ID 和 App Secret 后重试。",
        });
        return;
      }
      if (result.autoConfig && savedApp) {
        syncAutoConfigView(savedApp, result.autoConfig);
      }
      setDetailNotice(noticeFromAutoConfigView(result.autoConfig) || {
        tone: "good",
        message: "已完成连接验证。",
      });
      setNewRobotForm({ name: "", appId: "", appSecret: "" });
    } catch (error: unknown) {
      if (await maybeRecoverRuntimeApplyFailure(error)) {
        return;
      }
      setDetailNotice({ tone: "danger", message: userFacingError(error, "当前还不能保存这个机器人，请稍后重试。") });
    } finally {
      setActionBusy("");
    }
  }

  async function maybeRecoverRuntimeApplyFailure(error: unknown): Promise<boolean> {
    const appID = resolveRuntimeApplyFailureTarget(error);
    if (!appID) {
      return false;
    }
    await loadAdminPage({
      preferredRobotID: appID,
    });
    setSelectedRobotID(appID);
    setDetailNotice({
      tone: "warn",
      message:
        "配置已经保存，但当前运行中的机器人还没有同步完成。请稍后刷新状态后再继续。",
    });
    return true;
  }

  function syncAppSummary(app: FeishuAppSummary) {
    setApps((current) => current.map((item) => (item.id === app.id ? app : item)));
  }

  function syncAutoConfigPlan(
    app: FeishuAppSummary,
    plan: FeishuAppAutoConfigPlanResponse["plan"],
    resultStatus?: string,
  ) {
    syncAppSummary(app);
    setAutoConfigPlans((current) => ({
      ...current,
      [app.id]: {
        status: "ready",
        resultStatus,
        data: {
          app,
          plan,
        },
      },
    }));
  }

  function syncAutoConfigView(
    app: FeishuAppSummary,
    view?: FeishuAppAutoConfigPlanView,
  ) {
    if (!view) {
      return;
    }
    syncAppSummary(app);
    if (view.plan) {
      syncAutoConfigPlan(app, view.plan, view.plan.status);
      return;
    }
    if (view.error) {
      syncAutoConfigError(app.id, "已保存机器人，但暂时无法确认飞书配置结果。");
    }
  }

  function syncAutoConfigError(appID: string, message: string) {
    setAutoConfigPlans((current) => ({
      ...current,
      [appID]: { status: "error", message },
    }));
  }

  async function loadRobotConfigurationPlan(appID: string) {
    const response = await requestJSONAllowHTTPError<
      FeishuAppAutoConfigPlanResponse | APIErrorShape
    >(`/api/admin/feishu/apps/${encodeURIComponent(appID)}/auto-config/plan`);
    if (!response.ok) {
      syncAutoConfigError(appID, "暂时无法确认飞书自动配置状态。");
      setAutoConfigCheckedAt((current) => ({
        ...current,
        [appID]: new Date().toISOString(),
      }));
      return;
    }
    const payload = response.data as FeishuAppAutoConfigPlanResponse;
    syncAutoConfigPlan(payload.app, payload.plan);
    setAutoConfigCheckedAt((current) => ({
      ...current,
      [appID]: new Date().toISOString(),
    }));
    return payload;
  }

  async function recheckRobotConfigurationPlan() {
    if (!selectedApp?.id) {
      return;
    }
    const appID = selectedApp.id;
    setAutoConfigCopyNotice(null);
    setActionBusy("permission-auto-config-check");
    try {
      const payload = await loadRobotConfigurationPlan(appID);
      if (!payload) {
        setDetailNotice({
          tone: "warn",
          message: "重新检查没有完成，暂时无法确认飞书自动配置状态。",
        });
        return;
      }
      setDetailNotice({
        tone: autoConfigNoticeTone(payload.plan.status),
        message: describeAutoConfigRefreshFeedback(payload.plan.status),
      });
    } catch (error) {
      const msg = userFacingError(error, "重新检查没有完成，暂时无法确认飞书自动配置状态。");
      syncAutoConfigError(appID, isAuthExpiredError(error) ? msg : "暂时无法确认飞书自动配置状态。");
      setDetailNotice({
        tone: isAuthExpiredError(error) ? "danger" : "warn",
        message: msg,
      });
    } finally {
      setActionBusy("");
    }
  }

  async function syncRobotFacts() {
    if (!selectedApp?.id || selectedApp.id === newRobotID) {
      return;
    }
    const appID = selectedApp.id;
    setActionBusy("facts-refresh");
    setDetailNotice(null);
    try {
      const facts = await requestJSON<FeishuBotFacts>(
        `/api/admin/feishu/apps/${encodeURIComponent(appID)}/facts/refresh`,
        { method: "POST" },
      );
      const updatedName = facts.appName?.trim() || selectedApp.name || "";
      syncAppSummary({
        ...selectedApp,
        name: updatedName,
      });
      setDetailNotice({
        tone: "good",
        message: updatedName
          ? `已从飞书同步机器人名称：${updatedName}`
          : "已从飞书同步机器人信息。",
      });
    } catch (error) {
      setDetailNotice({
        tone: "danger",
        message: userFacingError(error, "从飞书同步失败，当前仍显示本地信息。"),
      });
    } finally {
      setActionBusy("");
    }
  }

  async function deleteRobot() {
    if (!deleteTargetID) {
      return;
    }
    setActionBusy("delete-robot");
    try {
      const response = await requestJSONAllowHTTPError<unknown>(
        `/api/admin/feishu/apps/${encodeURIComponent(deleteTargetID)}`,
        { method: "DELETE" },
      );
      if (!response.ok) {
        throw new APIRequestError(
          response.status,
          "delete failed",
          readAPIError(response)?.code,
          readAPIError(response)?.details,
        );
      }
      await loadAdminPage();
      setDetailNotice({ tone: "good", message: "机器人已删除。" });
      setDeleteTargetID(null);
    } catch (error: unknown) {
      if (await maybeRecoverRuntimeApplyFailure(error)) {
        setDeleteTargetID(null);
        return;
      }
      setDetailNotice({ tone: "danger", message: userFacingError(error, "当前还不能删除这个机器人，请稍后重试。") });
    } finally {
      setActionBusy("");
      setDeleteTargetID(null);
    }
  }

  async function enableAutostart() {
    setActionBusy("autostart");
    try {
      const response = await sendJSON<AutostartDetectResponse>(
        "/api/admin/autostart/apply",
        "POST",
      );
      setAutostart(response);
      setAutostartError("");
    } catch (error) {
      setAutostartError(userFacingError(error, "自动运行设置暂时没有更新成功。"));
    } finally {
      setActionBusy("");
    }
  }

  async function disableAutostart() {
    setActionBusy("autostart");
    try {
      const response = await sendJSON<AutostartDetectResponse>(
        "/api/admin/autostart/disable",
        "POST",
      );
      setAutostart(response);
      setAutostartError("");
    } catch (error) {
      setAutostartError(userFacingError(error, "自动运行设置暂时没有更新成功。"));
    } finally {
      setActionBusy("");
    }
  }

  async function cleanupImageStaging() {
    await runAdminStorageCleanup({
      busyKey: "cleanup-image",
      setActionBusy,
      request: () =>
        sendJSON<ImageStagingCleanupResponse>(
          "/api/admin/storage/image-staging/cleanup",
          "POST",
        ),
      onSuccess: (response) => {
        setImageStaging((current) =>
          current
            ? {
                ...current,
                fileCount: response.remainingFileCount,
                totalBytes: response.remainingBytes,
              }
            : current,
        );
        setImageStagingError("");
      },
      onError: (error) => {
        setImageStagingError(userFacingError(error, "图片暂存清理没有完成，请稍后重试。"));
      },
    });
  }

  async function cleanupLogsStorage() {
    await runAdminStorageCleanup({
      busyKey: "cleanup-logs",
      setActionBusy,
      request: () =>
        sendJSON<LogsStorageCleanupResponse>(
          "/api/admin/storage/logs/cleanup",
          "POST",
          { olderThanHours: 24 },
        ),
      onSuccess: (response) => {
        setLogsStorage((current) =>
          current
            ? {
                ...current,
                fileCount: response.remainingFileCount,
                totalBytes: response.remainingBytes,
              }
            : current,
        );
        setLogsStorageError("");
      },
      onError: (error) => {
        setLogsStorageError(userFacingError(error, "日志清理没有完成，请稍后重试。"));
      },
    });
  }

  async function cleanupPreviewDrive() {
    if (apps.length === 0) {
      return;
    }
    await runAdminStorageCleanup({
      busyKey: "cleanup-preview",
      setActionBusy,
      request: () =>
        Promise.allSettled(
          apps.map((app) =>
            sendJSON<PreviewDriveCleanupResponse>(
              `/api/admin/storage/preview-drive/${encodeURIComponent(app.id)}/cleanup`,
              "POST",
            ),
          ),
        ),
      onSuccess: (results) => {
        const nextMap: Record<string, PreviewDriveStatusResponse> = { ...previewMap };
        let failedReason: unknown = null;
        let failed = false;
        results.forEach((result) => {
          if (result.status !== "fulfilled") {
            failed = true;
            if (!failedReason) {
              failedReason = result.reason;
            }
            return;
          }
          nextMap[result.value.gatewayId] = {
            gatewayId: result.value.gatewayId,
            name: result.value.name,
            summary: result.value.result.summary,
          };
        });
        setPreviewMap(nextMap);
        setPreviewError(
          failed
            ? userFacingError(failedReason, "部分预览文件暂时没有清理成功。")
            : "",
        );
      },
      onError: (error) => {
        setPreviewError(userFacingError(error, "预览文件清理没有完成，请稍后重试。"));
      },
    });
  }

  async function cleanupWebPreviewCache() {
    await runAdminStorageCleanup({
      busyKey: "cleanup-web-preview",
      setActionBusy,
      request: async () => {
        const res = await sendJSON<WebPreviewCacheCleanupResponse>(
          "/api/admin/storage/web-preview/cleanup",
          "POST",
          { all: true },
        );
        const latest = await safeRequest<WebPreviewCacheStatusResponse>(
          "/api/admin/storage/web-preview",
        );
        return { res, latest: latest.data };
      },
      onSuccess: ({ res, latest }) => {
        if (latest) {
          setWebPreviewCache(latest);
        } else {
          setWebPreviewCache((current) => ({
            local: res.local,
            nodes: res.nodes,
            totalFiles: res.remainingFiles,
            totalBytes: res.remainingBytes,
            onlineNodeCount: res.onlineNodeCount,
            offlineNodeCount: res.offlineNodeCount ?? current?.offlineNodeCount ?? 0,
          }));
        }
        const skipped = res.skippedOfflineNodes?.filter(Boolean) || [];
        const failedNodes = (res.nodes || [])
          .filter((item) => item.online && item.status === "error")
          .map((item) => item.displayName || item.nodeId);
        const notes: string[] = [];
        if (skipped.length > 0) {
          notes.push(`已跳过离线节点：${skipped.join("、")}`);
        }
        if (failedNodes.length > 0) {
          notes.push(`以下节点清理未成功：${failedNodes.join("、")}`);
        }
        setWebPreviewCacheNotice({
          tone: skipped.length > 0 || failedNodes.length > 0 ? "warn" : "good",
          message:
            `已清理 ${res.deletedFiles} 个网页预览缓存文件（释放 ${formatBytes(res.deletedBytes)}）。` +
            (notes.length > 0 ? ` ${notes.join("；")}。` : ""),
        });
      },
      onError: (error) => {
        setWebPreviewCacheNotice({
          tone: "warn",
          message: userFacingError(error, "网页预览缓存清理没有完成，请稍后重试。"),
        });
      },
    });
  }

  async function cleanupExchangeStorage() {
    await runAdminStorageCleanup({
      busyKey: "cleanup-exchange",
      setActionBusy,
      request: async () => {
        const gcResult = await sendJSON<ExchangeGCResponse>(
          "/api/admin/exchange/gc",
          "POST",
          {},
        );
        const latestStats = await safeRequest<ExchangeStatsResponse>(
          "/api/admin/exchange/stats",
        );
        return { gcResult, latestStats: latestStats.data };
      },
      onSuccess: ({ gcResult, latestStats }) => {
        if (latestStats) {
          setExchangeStats(latestStats);
        }
        setExchangeError("");
        setDetailNotice({
          tone: "good",
          message: `已清理 ${gcResult.deletedObjects} 个过期交换文件（释放 ${formatBytes(gcResult.freedBytes)}）。`,
        });
      },
      onError: (error) => {
        setExchangeError(
          userFacingError(error, "跨机文件交换区清理没有完成，请稍后重试。"),
        );
      },
    });
  }

  async function copyMissingScopesImportJSON(
    plan: FeishuAppAutoConfigPlan | undefined | null,
  ) {
    const content = buildFullScopesImportJSON(plan);
    if (!content || !navigator.clipboard?.writeText) {
      setAutoConfigCopyNotice({
        tone: "warn",
        message: autoConfigClipboardFailureMessage,
      });
      return;
    }
    try {
      await navigator.clipboard.writeText(content);
      setAutoConfigCopyNotice({ tone: "good", message: "全量权限 JSON 已复制。" });
    } catch {
      setAutoConfigCopyNotice({
        tone: "warn",
        message: autoConfigClipboardFailureMessage,
      });
    }
  }

  async function copyAutoConfigRequirement(row: AutoConfigRequirementRow) {
    if (!navigator.clipboard?.writeText) {
      setAutoConfigCopyNotice({
        tone: "warn",
        message: autoConfigClipboardFailureMessage,
      });
      return;
    }
    try {
      await navigator.clipboard.writeText(row.copyValue);
      setAutoConfigCopyNotice({ tone: "good", message: `${row.label} 已复制。` });
    } catch {
      setAutoConfigCopyNotice({
        tone: "warn",
        message: autoConfigClipboardFailureMessage,
      });
    }
  }

  function renderRobotDetail() {
    if (!selectedApp) {
      return (
        <section className="card">
          <div className="step-stage-head">
            <h3>添加机器人</h3>
            <p>扫码或手动输入接入飞书应用</p>
          </div>
          <div className="choice-toggle">
            <button
              className={connectMode === "qr" ? "primary-button" : "ghost-button"}
              type="button"
              onClick={() => changeConnectMode("qr")}
            >
              扫码创建
            </button>
            <button
              className={
                connectMode === "manual" ? "primary-button" : "ghost-button"
              }
              type="button"
              onClick={() => changeConnectMode("manual")}
            >
              手动输入
            </button>
          </div>
          {connectMode === "qr" ? (
            <div className="scan-preview">
              <div>
                <div className="scan-frame">
                  {onboardingSession?.qrCodeDataUrl ? (
                    <img alt="飞书扫码创建二维码" src={onboardingSession.qrCodeDataUrl} />
                  ) : (
                    <span>二维码准备中</span>
                  )}
                </div>
                <p className="qr-hint">用飞书扫一扫，创建并接入机器人</p>
              </div>
              <div className="detail-stack">
                {onboardingSession?.status === "pending" ? (
                  <div className="notice-banner warn">正在等待扫码结果...</div>
                ) : null}
                {onboardingSession?.status === "ready" && !connectError ? (
                  <div className="notice-banner good">
                    扫码成功，连接验证已通过，正在加入机器人列表...
                  </div>
                ) : null}
                {onboardingSession?.status === "failed" ||
                onboardingSession?.status === "expired" ||
                connectError ? (
                  <div className="notice-banner danger">
                    {connectError || "当前扫码没有继续成功，请重新开始。"}
                  </div>
                ) : null}
                <div className="button-row">
                  {(connectError ||
                    onboardingSession?.status === "failed" ||
                    onboardingSession?.status === "expired") && (
                    <button
                      className="primary-button"
                      type="button"
                      disabled={actionBusy === "qr-start"}
                      onClick={() => resetConnectFlow()}
                    >
                      重新扫码
                    </button>
                  )}
                  {onboardingSession?.status === "ready" && connectError ? (
                    <button
                      className="primary-button"
                      type="button"
                      disabled={actionBusy === "qr-complete"}
                      onClick={() => {
                        if (onboardingSession?.id) {
                          clearConnectError();
                          void completeQRCodeSession(onboardingSession.id);
                        }
                      }}
                    >
                      重新验证
                    </button>
                  ) : null}
                  <button
                    className="ghost-button"
                    type="button"
                    onClick={() => changeConnectMode("manual")}
                  >
                    改用手动输入
                  </button>
                </div>
              </div>
            </div>
          ) : (
            <div className="detail-stack stack-top">
              <div className="form-grid">
                <label className="field">
                  <span>
                    App ID <em className="field-required">*</em>
                  </span>
                  <input
                    aria-label="App ID"
                    placeholder="请输入 App ID"
                    value={newRobotForm.appId}
                    onChange={(event) =>
                      setNewRobotForm((current) => ({
                        ...current,
                        appId: event.target.value,
                      }))
                    }
                  />
                </label>
                <label className="field">
                  <span>
                    App Secret <em className="field-required">*</em>
                  </span>
                  <input
                    aria-label="App Secret"
                    placeholder="请输入 App Secret"
                    value={newRobotForm.appSecret}
                    onChange={(event) =>
                      setNewRobotForm((current) => ({
                        ...current,
                        appSecret: event.target.value,
                      }))
                    }
                  />
                </label>
                <label className="field form-grid-span-2">
                  <span>机器人名称（可选）</span>
                  <input
                    aria-label="机器人名称（可选）"
                    placeholder="例如：运营机器人"
                    value={newRobotForm.name}
                    onChange={(event) =>
                      setNewRobotForm((current) => ({
                        ...current,
                        name: event.target.value,
                      }))
                    }
                  />
                </label>
              </div>
              <div className="button-row">
                <button
                  className="primary-button"
                  type="button"
                  disabled={actionBusy === "create-robot"}
                  onClick={() => void createRobot()}
                >
                  连接并验证
                </button>
              </div>
            </div>
          )}
        </section>
      );
    }

    return (
      <>
        <section className="card">
          <div className="card-head">
            <div>
              <h3>{selectedApp.name || "未命名机器人"}</h3>
            </div>
            <div className="inline-status-row">
              <button
                className="secondary-button"
                type="button"
                disabled={Boolean(actionBusy)}
                onClick={() => void syncRobotFacts()}
              >
                {actionBusy === "facts-refresh" ? "同步中..." : "从飞书同步"}
              </button>
              <span className={`badge ${connectionTone(selectedApp)}`}>
                {describeConnectionState(selectedApp)}
              </span>
            </div>
          </div>
          <dl className="definition-list">
            <div>
              <dt>连接</dt>
              <dd>{describeConnectionState(selectedApp)}</dd>
            </div>
            <div>
              <dt>启用状态</dt>
              <dd className="inline-status-row">
                <span className={`dot ${selectedApp.enabled ? "good" : "idle"}`} />
                {selectedApp.enabled ? "已启用" : "未启用"}
              </dd>
            </div>
            <div>
              <dt>最近验证</dt>
              <dd>{selectedApp.verifiedAt ? formatTimestamp(selectedApp.verifiedAt) : "暂未验证"}</dd>
            </div>
            <div>
              <dt>使用模式</dt>
              <dd className="inline-status-row">
                {selectedApp.teamRole ? (
                  <>
                    <span className="robot-tag team">
                      AI 团队 · {selectedApp.teamRole.roleName || selectedApp.teamRole.roleId}
                    </span>
                    <span className={`robot-tag ${selectedApp.teamRole.directChatEnabled ? "good" : "warn"}`}>
                      {selectedApp.teamRole.directChatEnabled ? "角色模式已开启" : "角色模式已关闭"}
                    </span>
                    {selectedApp.teamRole.nodeId ||
                    selectedApp.teamRole.nodeDisplayName ||
                    selectedApp.teamRole.nodeOnline !== undefined ? (
                      <>
                        <span className="robot-tag">
                          节点：
                          {selectedApp.teamRole.nodeDisplayName?.trim() ||
                            selectedApp.teamRole.nodeId ||
                            "本机节点"}
                        </span>
                        <span
                          className={`badge ${selectedApp.teamRole.nodeOnline === false ? "warn" : "good"}`}
                        >
                          {selectedApp.teamRole.nodeOnline === false ? "节点离线" : "节点在线"}
                        </span>
                      </>
                    ) : null}
                    <button
                      className="ghost-button"
                      type="button"
                      onClick={() => setActiveArea("team")}
                    >
                      前往 AI 团队
                    </button>
                  </>
                ) : (
                  <span className="robot-tag">通用单聊</span>
                )}
              </dd>
            </div>
          </dl>
          {selectedApp.runtimeApply?.pending ? (
            <div className="notice-banner warn">
              当前机器人还在同步设置，请稍后刷新状态后再继续操作。
            </div>
          ) : null}
        </section>
        {!selectedApp.teamRole ? (
          <BotSingleChatSettingsCard
            antigravityProfiles={antigravityProfiles}
            app={selectedApp}
            claudeProfiles={claudeProfiles}
            codexProfiles={codexProfiles}
            deepSeekProfiles={deepSeekProfiles}
            globalDefaults={singleChatDefaults}
            modelCards={modelCards}
            modelProviders={modelProviders}
            nodes={nodes}
            openCodeProfiles={openCodeProfiles}
            onConfigSaved={(appId, savedCfg) =>
              setApps((current) =>
                current.map((item) =>
                  item.id === appId ? { ...item, singleChatConfig: savedCfg } : item,
                ),
              )
            }
            onNavigateToGlobalDefaults={() => setActiveArea("system")}
          />
        ) : null}
        {renderPermissionCheckCard()}
        <section className="card">
          <h3>连接信息</h3>
          <dl className="definition-list">
            <div>
              <dt>App ID</dt>
              <dd className="mono">{selectedApp.appId || "未填写"}</dd>
            </div>
            <div>
              <dt>飞书后台</dt>
              <dd>
                {selectedApp.consoleLinks?.auth ? (
                  <a
                    className="inline-link"
                    href={selectedApp.consoleLinks.auth}
                    rel="noreferrer"
                    target="_blank"
                  >
                    应用权限页面
                  </a>
                ) : null}
                {selectedApp.consoleLinks?.auth && selectedApp.consoleLinks?.bot ? " · " : null}
                {selectedApp.consoleLinks?.bot ? (
                  <a
                    className="inline-link"
                    href={selectedApp.consoleLinks.bot}
                    rel="noreferrer"
                    target="_blank"
                  >
                    机器人后台
                  </a>
                ) : null}
                {!selectedApp.consoleLinks?.auth && !selectedApp.consoleLinks?.bot
                  ? "暂不可用"
                  : null}
              </dd>
            </div>
          </dl>
        </section>
        <section className="card">
          <h3>危险区</h3>
          {selectedApp.readOnly ? (
            <div className="notice-banner warn">当前机器人由运行环境提供，不能在这里删除。</div>
          ) : (
            <p className="card-sub">删除后将移除这个机器人，此操作不可恢复。</p>
          )}
          <div className="button-row">
            <button
              className="danger-button"
              type="button"
              disabled={Boolean(selectedApp.readOnly)}
              onClick={() => setDeleteTargetID(selectedApp.id)}
            >
              删除机器人
            </button>
          </div>
        </section>
      </>
    );
  }

  function renderPermissionCheckCard() {
    if (!selectedApp) {
      return null;
    }
    const disabled = Boolean(actionBusy);
    const autoConfigPlan =
      selectedAutoConfig.status === "ready" ? selectedAutoConfig.data.plan : null;
    const missingScopes = autoConfigPlan?.diff?.missingScopes || [];
    const eventCheckHint = describeEventCheckHint(autoConfigPlan);
    const missingSelfManage = hasMissingSelfManageScope(autoConfigPlan);
    const checkedAt = autoConfigCheckedAt[selectedApp.id] || "";
    return (
      <section className="card">
        <div className="card-head">
          <div>
            <h3>权限检查</h3>
          </div>
          <button
            className="secondary-button"
            type="button"
            disabled={disabled}
            onClick={() => void recheckRobotConfigurationPlan()}
          >
            {actionBusy === "permission-auto-config-check" ? "检查中..." : "重新检查配置"}
          </button>
        </div>
        {selectedAutoConfig.status === "idle" ? (
          <div className="empty-state">需要确认权限时，可以在这里检查当前配置差异。</div>
        ) : null}
        {selectedAutoConfig.status === "error" ? (
          <div className="detail-stack">
            <div className="notice-banner warn">{selectedAutoConfig.message}</div>
            <div className="button-row">
              <button
                className="secondary-button"
                type="button"
                disabled={disabled}
                onClick={() => void recheckRobotConfigurationPlan()}
              >
                重新检查
              </button>
            </div>
          </div>
        ) : null}
        {selectedAutoConfig.status === "ready" && autoConfigPlan ? (
          <div className="detail-stack">
            <div className={`notice-banner ${autoConfigNoticeTone(autoConfigPlan.status)}`}>
              {autoConfigPlan.summary?.trim() || describeAutoConfigSummary(autoConfigPlan.status)}
            </div>
            {eventCheckHint ? (
              <div className="notice-banner warn">
                {eventCheckHint}
                {!missingSelfManage && selectedApp.consoleLinks?.version ? (
                  <>
                    {" "}
                    <a
                      className="inline-link"
                      href={selectedApp.consoleLinks.version}
                      rel="noreferrer"
                      target="_blank"
                    >
                      去版本管理发布
                    </a>
                  </>
                ) : null}
              </div>
            ) : null}
            {autoConfigCopyNotice ? (
              <Toast tone={autoConfigCopyNotice.tone} message={autoConfigCopyNotice.message} />
            ) : null}
            <AutoConfigRequirementList
              title="必须补齐"
              requirements={autoConfigPlan.blockingRequirements || []}
              tone="danger"
              consoleLinks={selectedApp.consoleLinks}
              onCopy={(row) => void copyAutoConfigRequirement(row)}
            />
            <AutoConfigRequirementList
              title="可稍后处理"
              requirements={autoConfigPlan.degradableRequirements || []}
              tone="warn"
              consoleLinks={selectedApp.consoleLinks}
              onCopy={(row) => void copyAutoConfigRequirement(row)}
            />
            {missingScopes.length > 0 ? (
              <>
                <textarea
                  className="permission-json"
                  readOnly
                  value={buildFullScopesImportJSON(autoConfigPlan)}
                  aria-label="全量权限导入 JSON"
                />
                <p className="support-copy">
                  直接复制全量权限 JSON 到飞书后台「批量导入/导出权限」一次性导入（已开通的权限飞书会自动跳过）并发布版本，再回到这里点「重新检查配置」即可拉出缺失事件。
                </p>
                <div className="button-row">
                  <button
                    className="secondary-button"
                    type="button"
                    disabled={disabled}
                    onClick={() => void copyMissingScopesImportJSON(autoConfigPlan)}
                  >
                    复制全量权限 JSON
                  </button>
                  {selectedApp.consoleLinks?.auth ? (
                    <a
                      className="ghost-button"
                      href={selectedApp.consoleLinks.auth}
                      rel="noreferrer"
                      target="_blank"
                    >
                      去权限管理导入
                    </a>
                  ) : null}
                  {selectedApp.consoleLinks?.version ? (
                    <a
                      className="ghost-button"
                      href={selectedApp.consoleLinks.version}
                      rel="noreferrer"
                      target="_blank"
                    >
                      去版本管理发布
                    </a>
                  ) : null}
                </div>
              </>
            ) : (autoConfigPlan.diff?.missingEvents?.length ||
                autoConfigPlan.diff?.missingCallbacks?.length ||
                autoConfigPlan.publish?.needsPublish) &&
              selectedApp.consoleLinks?.version ? (
              <div className="button-row">
                <a
                  className="ghost-button"
                  href={selectedApp.consoleLinks.version}
                  rel="noreferrer"
                  target="_blank"
                >
                  去版本管理发布
                </a>
              </div>
            ) : null}
            {checkedAt ? (
              <p className="support-copy">最近检查：{formatTimestamp(checkedAt)}</p>
            ) : null}
          </div>
        ) : null}
      </section>
    );
  }

  function changeArea(area: AdminAreaID) {
    setActiveArea(area);
  }

  function renderAdminChrome(content: ReactNode, options?: { showToast?: boolean }) {
    return (
      <div className="admin-page">
        <aside className="sidebar">
          <BrandLockup subtitle="管理" />
          <nav className="side-nav" aria-label="管理导航">
            {adminAreas.map((area) => (
              <button
                key={area.id}
                className={activeArea === area.id ? "on" : ""}
                type="button"
                onClick={() => changeArea(area.id)}
              >
                {area.name}
              </button>
            ))}
          </nav>
        </aside>
        <header className="mobile-brand">
          <BrandLockup subtitle="管理" compact />
        </header>
        <main className="content">
          <AuthExpiredBanner event={authExpired} />
          {options?.showToast !== false && detailNotice ? (
            <Toast tone={detailNotice.tone} message={detailNotice.message} />
          ) : null}
          {content}
        </main>
        <nav className="bottom-tabs" aria-label="管理导航">
          {adminAreas.map((area) => (
            <button
              key={area.id}
              className={activeArea === area.id ? "on" : ""}
              type="button"
              onClick={() => changeArea(area.id)}
            >
              {area.name}
            </button>
          ))}
        </nav>
      </div>
    );
  }

  function renderCurrentArea() {
    switch (activeArea) {
      case "bots":
        return renderBotsArea();
      case "team":
        return (
          <TeamSection
            antigravityProfiles={antigravityProfiles}
            apps={apps}
            claudeProfiles={claudeProfiles}
            codexProfiles={codexProfiles}
            deepSeekProfiles={deepSeekProfiles}
            modelCards={modelCards}
            modelProviders={modelProviders}
            openCodeProfiles={openCodeProfiles}
            onRolesChanged={refreshAppsList}
          />
        );
      case "nodes":
        return <NodesSection onNodesChanged={refreshNodesState} />;
      case "backends":
        return renderBackendsArea();
      case "system":
        return renderSystemArea();
      default:
        return renderOverviewArea();
    }
  }

  function renderOverviewArea() {
    const connectedCount = apps.filter((app) => describeConnectionState(app) === "连接正常").length;
    const onlineNodeCount = nodes.filter((node) => node.online).length;
    const hasIncompatibleNode = nodes.some((node) => node.compatibility === "incompatible");
    const hasWarnNode = nodes.some(
      (node) =>
        node.compatibility === "update_recommended" || (!node.isLocal && !node.online),
    );
    const totalBytes =
      previewSummary.bytes +
      (imageStaging?.totalBytes || 0) +
      (logsStorage?.totalBytes || 0);
    const totalFiles =
      previewSummary.fileCount +
      (imageStaging?.fileCount || 0) +
      (logsStorage?.fileCount || 0);
    const todoItems = buildOverviewTodoItems();

    return (
      <>
        <h1 className="area-title">{versionTitle}</h1>
        <div className="stat-row">
          <article className="stat-card">
            <p>机器人</p>
            <strong>{apps.length}</strong>
            <span>
              <span className={`dot ${apps.length === 0 ? "idle" : connectedCount === apps.length ? "good" : "warn"}`} />
              {connectedCount} 个连接正常
            </span>
          </article>
          <article className="stat-card">
            <p>执行节点</p>
            <strong>{nodes.length}</strong>
            <span>
              <span
                className={`dot ${
                  nodes.length === 0
                    ? "idle"
                    : hasIncompatibleNode
                      ? "danger"
                      : hasWarnNode
                        ? "warn"
                        : "good"
                }`}
              />
              {nodes.length === 0
                ? "仅本机默认"
                : hasIncompatibleNode
                  ? `${onlineNodeCount} 个在线 · 存在不兼容节点`
                  : `${onlineNodeCount} 个在线`}
            </span>
          </article>
          <article className="stat-card">
            <p>存储占用</p>
            <strong>约 {formatBytes(totalBytes)}</strong>
            <span>{totalFiles} 个文件</span>
          </article>
          <article className="stat-card">
            <p>系统集成</p>
            <div className="status-stack">
              <span className="status-line">
                <span className={`dot ${autostart?.enabled ? "good" : "idle"}`} />
                自动运行{autostart?.enabled ? "已启用" : "未启用"}
              </span>
            </div>
          </article>
        </div>
        <section className="card">
          <h3>需要处理</h3>
          {todoItems.length === 0 ? (
            <div className="empty-state">一切正常，当前没有需要处理的事项。</div>
          ) : (
            <div className="req-group">
              {todoItems.map((item) => (
                <div className="req-item" key={item.id}>
                  <span className={`dot ${item.tone}`} />
                  <div className="label">{item.text}</div>
                  <button
                    className="ghost-button"
                    type="button"
                    onClick={() => {
                      if (item.robotID) {
                        setSelectedRobotID(item.robotID);
                      }
                      setActiveArea(item.area);
                    }}
                  >
                    前往处理
                  </button>
                </div>
              ))}
            </div>
          )}
        </section>
      </>
    );
  }

  function buildOverviewTodoItems(): OverviewTodoItem[] {
    const items: OverviewTodoItem[] = [];
    for (const node of nodes) {
      const nodeLabel = nodeDisplayTitle(node);
      if (node.compatibility === "incompatible") {
        items.push({
          id: `node-incompat:${node.id}`,
          text: `节点「${nodeLabel}」版本不兼容，请执行 OTA 升级`,
          tone: "danger",
          area: "nodes",
        });
      } else if (node.compatibility === "update_recommended") {
        items.push({
          id: `node-update:${node.id}`,
          text: `节点「${nodeLabel}」建议升级版本`,
          tone: "warn",
          area: "nodes",
        });
      }
      if (!node.isLocal && !node.online) {
        items.push({
          id: `node-offline:${node.id}`,
          text: `远端节点「${nodeLabel}」当前离线`,
          tone: "warn",
          area: "nodes",
        });
      }
    }
    for (const app of apps) {
      if (app.runtimeApply?.pending) {
        items.push({
          id: `${app.id}:runtime`,
          text: `「${app.name || "未命名机器人"}」正在同步运行设置`,
          tone: "warn",
          area: "bots",
          robotID: app.id,
        });
      }
    }
    if (!autostartError && autostart?.supported && !autostart.enabled) {
      items.push({
        id: "autostart",
        text: "自动运行未启用",
        tone: "idle",
        area: "system",
      });
    }
    const storageFileCount =
      previewSummary.fileCount +
      (imageStaging?.fileCount || 0) +
      (logsStorage?.fileCount || 0);
    if (storageFileCount > 0) {
      items.push({
        id: "storage",
        text: `存储可清理（${storageFileCount} 个文件）`,
        tone: "idle",
        area: "system",
      });
    }
    return items;
  }

  function renderBotsArea() {
    return (
      <>
        <h1 className="area-title">机器人</h1>
        <div className="split">
          <div className="list-pane">
            {apps.map((app) => (
              <button
                key={app.id}
                className={`list-row${selectedRobotID === app.id ? " on" : ""}`}
                type="button"
                onClick={() => {
                  setDetailNotice(null);
                  setAutoConfigCopyNotice(null);
                  setSelectedRobotID(app.id);
                }}
              >
                <span className={`dot ${connectionTone(app)}`} />
                <span className="row-main">
                  <span className="row-title">{app.name || "未命名机器人"}</span>
                  <span className="row-sub">{app.appId || "未填写 App ID"}</span>
                  <span className="row-tags">
                    {app.teamRole ? (
                      <>
                        <span className="robot-tag team">
                          AI 团队 · {app.teamRole.roleName || app.teamRole.roleId}
                        </span>
                        <span className={`robot-tag ${app.teamRole.directChatEnabled ? "good" : "warn"}`}>
                          {app.teamRole.directChatEnabled ? "角色模式" : "角色模式已关"}
                        </span>
                        {app.teamRole.nodeId ||
                        app.teamRole.nodeDisplayName ||
                        app.teamRole.nodeOnline !== undefined ? (
                          <span
                            className={`badge ${app.teamRole.nodeOnline === false ? "warn" : "good"}`}
                          >
                            {app.teamRole.nodeDisplayName?.trim() ||
                              app.teamRole.nodeId ||
                              "本机节点"}
                            {app.teamRole.nodeOnline === false ? " · 离线" : " · 在线"}
                          </span>
                        ) : null}
                      </>
                    ) : (
                      <>
                        <span className="robot-tag">通用单聊</span>
                        {app.singleChatConfig?.nodeId &&
                        app.singleChatConfig.nodeId !== "node:local" ? (
                          <span className="robot-tag">
                            {nodeDisplayTitle(
                              nodes.find((n) => n.id === app.singleChatConfig?.nodeId),
                              app.singleChatConfig.nodeId,
                            )}
                          </span>
                        ) : null}
                      </>
                    )}
                  </span>
                </span>
              </button>
            ))}
            <button
              className={`list-row${selectedRobotID === newRobotID ? " on" : ""}`}
              type="button"
              onClick={() => {
                setDetailNotice(null);
                setAutoConfigCopyNotice(null);
                setSelectedRobotID(newRobotID);
              }}
            >
              <span className="row-main">
                <span className="row-title inline-link">添加机器人</span>
              </span>
            </button>
          </div>
          <div className="detail-pane">{renderRobotDetail()}</div>
        </div>
      </>
    );
  }

  function renderBackendsArea() {
    return (
      <>
        <div className="backend-header-row">
          <h1 className="area-title">对话后端</h1>
          <button
            className="secondary-button"
            disabled={modelCardsRefreshing}
            type="button"
            onClick={() => void refreshModelCards()}
          >
            {modelCardsRefreshing ? "刷新模型卡..." : "刷新模型卡"}
          </button>
        </div>
        {modelCardsNotice ? (
          <div className={`notice-banner ${modelCardsNotice.tone}`} role="status">
            {modelCardsNotice.message}
          </div>
        ) : null}
        <div className="tab-bar">
          <button
            className={backendTab === "providers" ? "on" : ""}
            type="button"
            onClick={() => {
              setBackendTab("providers");
              void refreshProviderDependentState();
            }}
          >
            模型提供方
          </button>
          <button
            className={backendTab === "claude" ? "on" : ""}
            type="button"
            onClick={() => setBackendTab("claude")}
          >
            Claude
          </button>
          <button
            className={backendTab === "codex" ? "on" : ""}
            type="button"
            onClick={() => setBackendTab("codex")}
          >
            Codex
          </button>
          <button
            className={backendTab === "opencode" ? "on" : ""}
            type="button"
            onClick={() => setBackendTab("opencode")}
          >
            OpenCode
          </button>
          <button
            className={backendTab === "antigravity" ? "on" : ""}
            type="button"
            onClick={() => {
              setBackendTab("antigravity");
              if (!antigravitySettings && !antigravitySettingsLoading) {
                void loadAntigravitySettings();
              }
            }}
          >
            Antigravity
          </button>
          <button
            className={backendTab === "deepseek" ? "on" : ""}
            type="button"
            onClick={() => {
              setBackendTab("deepseek");
              if (!deepSeekSettings && !deepSeekSettingsLoading) {
                void loadDeepSeekSettings();
              }
            }}
          >
            DeepSeek
          </button>
          <button
            className={backendTab === "vision" ? "on" : ""}
            type="button"
            onClick={() => {
              setBackendTab("vision");
              if (!visionAssist) {
                void loadVisionAssist();
              }
            }}
          >
            辅助模型
          </button>
        </div>
        {backendTab === "providers" ? (
          <ModelProvidersSection
            loadError={modelProvidersError}
            providers={modelProviders}
            setProviders={setModelProviders}
            onProvidersChanged={async () => {
              await refreshProviderDependentState();
            }}
            onReload={async () => {
              await loadAdminPage({ preferredRobotID: selectedRobotID });
            }}
          />
        ) : backendTab === "claude" ? (
          <ClaudeProfileSection
            loadError={claudeProfilesError}
            modelCards={modelCards}
            modelProviders={modelProviders}
            profiles={claudeProfiles}
            setProfiles={setClaudeProfiles}
            onNavigateToProviders={() => setBackendTab("providers")}
            onReload={async () => {
              await loadAdminPage({ preferredRobotID: selectedRobotID });
            }}
          />
        ) : backendTab === "codex" ? (
          <CodexProfileSection
            loadError={codexProfilesError}
            modelCards={modelCards}
            modelProviders={modelProviders}
            profiles={codexProfiles}
            setProfiles={setCodexProfiles}
            onNavigateToProviders={() => setBackendTab("providers")}
            onReload={async () => {
              await loadAdminPage({ preferredRobotID: selectedRobotID });
            }}
          />
        ) : backendTab === "opencode" ? (
          <OpenCodeProfileSection
            loadError={openCodeProfilesError}
            modelCards={modelCards}
            modelProviders={modelProviders}
            profiles={openCodeProfiles}
            setProfiles={setOpenCodeProfiles}
            onNavigateToProviders={() => setBackendTab("providers")}
            onReload={async () => {
              await loadAdminPage({ preferredRobotID: selectedRobotID });
            }}
          />
        ) : backendTab === "antigravity" ? (
          <>
            <AntigravityProfileSection
              loadError={antigravityProfilesError}
              profiles={antigravityProfiles}
              setProfiles={setAntigravityProfiles}
              onReload={async () => {
                await loadAdminPage({ preferredRobotID: selectedRobotID });
              }}
            />
            <AntigravitySettingsSection
              loadError={antigravitySettingsError}
              loading={antigravitySettingsLoading}
              saving={antigravitySettingsSaving}
              settings={antigravitySettings}
              onReload={() => void loadAntigravitySettings()}
              onSave={(mode) => void saveAntigravitySettings(mode)}
            />
          </>
        ) : backendTab === "deepseek" ? (
          <DeepSeekProfileSection
            loadError={deepSeekProfilesError}
            modelCards={modelCards}
            modelProviders={modelProviders}
            profiles={deepSeekProfiles}
            setProfiles={setDeepSeekProfiles}
            settings={deepSeekSettings}
            settingsError={deepSeekSettingsError}
            settingsLoading={deepSeekSettingsLoading}
            settingsSaving={deepSeekSettingsSaving}
            onNavigateToProviders={() => setBackendTab("providers")}
            onReload={async () => {
              await loadAdminPage({ preferredRobotID: selectedRobotID });
              await loadDeepSeekSettings();
            }}
            onReloadSettings={() => void loadDeepSeekSettings()}
            onSaveSettings={(patch) => void saveDeepSeekSettings(patch)}
          />
        ) : (
          renderVisionAssistArea()
        )}
      </>
    );
  }

  async function loadModelCardsSilently() {
    try {
      const data = await requestJSON<ModelCardsResponse>("/api/admin/modelcards", {
        method: "GET",
      });
      if (Array.isArray(data?.cards) && data.cards.length > 0) {
        setModelCards(data.cards);
      }
    } catch {
      // Keep defaultFallbackModelCards when offline or in isolated UI test mocks.
    }
  }

  async function refreshModelCards() {
    setModelCardsRefreshing(true);
    setModelCardsNotice(null);
    try {
      const data = await sendJSON<ModelCardsRefreshResponse>(
        "/api/admin/modelcards/refresh",
        "POST",
        {},
      );
      if (Array.isArray(data.cards) && data.cards.length > 0) {
        setModelCards(data.cards);
      }
      setModelCardsNotice({
        tone: "good",
        message: data.updated
          ? `模型卡已更新（共 ${data.count} 条）。`
          : `已是最新模型卡（共 ${data.count} 条）。`,
      });
    } catch (error) {
      setModelCardsNotice({
        tone: "warn",
        message: formatError(error),
      });
    } finally {
      setModelCardsRefreshing(false);
    }
  }

  async function loadAntigravitySettings() {
    setAntigravitySettingsLoading(true);
    try {
      const data = await requestJSON<AntigravitySettingsResponse>(
        "/api/admin/antigravity/settings",
        { method: "GET" },
      );
      setAntigravitySettings(data);
      setAntigravitySettingsError("");
    } catch (error) {
      setAntigravitySettingsError(formatError(error));
    } finally {
      setAntigravitySettingsLoading(false);
    }
  }

  async function saveAntigravitySettings(mode: AntigravityPromptInjectionMode) {
    setAntigravitySettingsSaving(true);
    try {
      const saved = await sendJSON<AntigravitySettingsResponse>(
        "/api/admin/antigravity/settings",
        "PUT",
        { promptInjectionMode: mode },
      );
      setAntigravitySettings(saved);
      setAntigravitySettingsError("");
      setDetailNotice({ tone: "good", message: "Antigravity 设置已保存。" });
    } catch (error) {
      setAntigravitySettingsError(formatError(error));
    } finally {
      setAntigravitySettingsSaving(false);
    }
  }

  async function loadDeepSeekSettings() {
    setDeepSeekSettingsLoading(true);
    try {
      const data = await requestJSON<DeepSeekSettingsResponse>(
        "/api/admin/deepseek/settings",
        { method: "GET" },
      );
      setDeepSeekSettings(data);
      setDeepSeekSettingsError("");
    } catch (error) {
      setDeepSeekSettingsError(formatError(error));
    } finally {
      setDeepSeekSettingsLoading(false);
    }
  }

  async function saveDeepSeekSettings(patch: { homeDir?: string }) {
    setDeepSeekSettingsSaving(true);
    try {
      const saved = await sendJSON<DeepSeekSettingsResponse>(
        "/api/admin/deepseek/settings",
        "PUT",
        patch,
      );
      setDeepSeekSettings(saved);
      setDeepSeekSettingsError("");
      setDetailNotice({ tone: "good", message: "DeepSeek Harness 设置已保存。" });
    } catch (error) {
      setDeepSeekSettingsError(formatError(error));
    } finally {
      setDeepSeekSettingsSaving(false);
    }
  }

  async function loadVisionAssist() {
    try {
      const data = await requestJSON<VisionAssistResponse>("/api/admin/vision-assist", {
        method: "GET",
      });
      setVisionAssist(data);
      setVisionAssistError("");
      setVisionAssistSaveError("");
    } catch (error) {
      setVisionAssistError(formatError(error));
    }
  }

  async function refreshProviderDependentState() {
    const [
      modelProvidersResult,
      codexProfilesResult,
      claudeProfilesResult,
      openCodeProfilesResult,
      deepSeekProfilesResult,
    ] = await Promise.all([
      safeRequest<ModelProvidersResponse>("/api/admin/model-providers"),
      safeRequest<CodexProfilesResponse>("/api/admin/codex/profiles"),
      safeRequest<ClaudeProfilesResponse>("/api/admin/claude/profiles"),
      safeRequest<OpenCodeProfilesResponse>("/api/admin/opencode/profiles"),
      safeRequest<DeepSeekProfilesResponse>("/api/admin/deepseek/profiles"),
    ]);
    if (modelProvidersResult.data?.providers) {
      setModelProviders(modelProvidersResult.data.providers);
      setModelProvidersError(modelProvidersResult.error);
    }
    if (codexProfilesResult.data?.profiles) {
      setCodexProfiles(codexProfilesResult.data.profiles);
      setCodexProfilesError(codexProfilesResult.error);
    }
    if (claudeProfilesResult.data?.profiles) {
      setClaudeProfiles(claudeProfilesResult.data.profiles);
      setClaudeProfilesError(claudeProfilesResult.error);
    }
    if (openCodeProfilesResult.data?.profiles) {
      setOpenCodeProfiles(openCodeProfilesResult.data.profiles);
      setOpenCodeProfilesError(openCodeProfilesResult.error);
    }
    if (deepSeekProfilesResult.data?.profiles) {
      setDeepSeekProfiles(deepSeekProfilesResult.data.profiles);
      setDeepSeekProfilesError(deepSeekProfilesResult.error);
    }
    if (visionAssist) {
      await loadVisionAssist();
    }
  }

  async function saveVisionAssist() {
    if (!visionAssist) {
      return;
    }
    setVisionAssistSaving(true);
    setVisionAssistSaveError("");
    const settings = visionAssist.settings;
    const payload = settings.providerId?.trim()
      ? {
          providerId: settings.providerId.trim(),
          model: settings.model?.trim() ?? "",
        }
      : settings;
    try {
      const saved = await sendJSON<VisionAssistResponse>(
        "/api/admin/vision-assist",
        "PUT",
        payload,
      );
      setVisionAssist(saved);
      setVisionAssistError("");
      setVisionAssistSaveError("");
      setDetailNotice({ tone: "good", message: "辅助模型配置已保存。" });
    } catch (error) {
      setVisionAssistSaveError(formatError(error));
    } finally {
      setVisionAssistSaving(false);
    }
  }

  function updateVisionSetting(key: keyof VisionAssistResponse["settings"], value: string) {
    setVisionAssistSaveError("");
    setVisionAssist((current) =>
      current
        ? { ...current, settings: { ...current.settings, [key]: value } }
        : current,
    );
  }

  function renderVisionAssistArea() {
    if (visionAssistError) {
      return (
        <section className="card">
          <h3>辅助模型</h3>
          <div className="notice-banner warn">{visionAssistError}</div>
          <div className="button-row">
            <button className="primary-button" type="button" onClick={() => void loadVisionAssist()}>
              重新加载
            </button>
          </div>
        </section>
      );
    }
    if (!visionAssist) {
      return (
        <section className="card">
          <h3>辅助模型</h3>
          <div className="button-row">
            <button className="primary-button" type="button" onClick={() => void loadVisionAssist()}>
              加载配置
            </button>
          </div>
        </section>
      );
    }
    const settings = visionAssist.settings;
    const compatibleProviders = filterCompatibleModelProviders(
      modelProviders,
      "vision",
    );
    const hasLegacyInline =
      !settings.providerId?.trim() &&
      Boolean(settings.baseURL?.trim() || visionAssist.hasAPIKey);
    const selectedProviderID = settings.providerId?.trim() || "";
    const matchedProvider =
      modelProviders.find((item) => item.id === selectedProviderID) ?? null;
    const isMissingProvider =
      visionAssist.statusCode === "provider_not_found" ||
      visionAssist.statusCode === "model_provider_missing" ||
      Boolean(selectedProviderID && !matchedProvider);
    const isIncompatibleProvider =
      visionAssist.statusCode === "provider_protocol_incompatible" ||
      visionAssist.statusCode === "model_provider_protocol_incompatible";

    return (
      <section className="card">
        <h3>图片辅助模型</h3>
        {isMissingProvider ? (
          <div className="notice-banner warn stack-top">
            原绑定的模型提供方已不存在，请重新选择提供方或切换到内联配置。
          </div>
        ) : isIncompatibleProvider ? (
          <div className="notice-banner warn stack-top">
            当前绑定的模型提供方协议不受图片辅助支持，请更换提供方。
          </div>
        ) : null}
        <div className="form-grid stack-top">
          <label className="field form-grid-span-2">
            <span>模型提供方</span>
            <div className="inline-status-row">
              <select
                aria-label="模型提供方"
                value={selectedProviderID}
                onChange={(event) => {
                  const nextProviderID = event.target.value;
                  setVisionAssistSaveError("");
                  setVisionAssist((current) => {
                    if (!current) {
                      return current;
                    }
                    const switchingToInline =
                      Boolean(current.settings.providerId?.trim()) &&
                      nextProviderID === "";
                    return {
                      ...current,
                      settings: {
                        ...current.settings,
                        providerId: nextProviderID,
                        ...(switchingToInline
                          ? { protocol: "openai_chat", baseURL: "", apiKey: "" }
                          : {}),
                      },
                    };
                  });
                }}
              >
                <option value="">
                  {hasLegacyInline
                    ? "不使用提供方（沿用旧版自定义连接）"
                    : "请选择或留空使用自定义连接"}
                </option>
                {selectedProviderID &&
                !compatibleProviders.some((item) => item.id === selectedProviderID) ? (
                  <option value={selectedProviderID} disabled>
                    {matchedProvider
                      ? `不兼容的提供方 (${matchedProvider.name})`
                      : `已删除的提供方 (${selectedProviderID})`}
                  </option>
                ) : null}
                {compatibleProviders.map((provider) => (
                  <option key={provider.id} value={provider.id}>
                    {provider.name}（{modelProviderProtocolLabel(provider.protocol)}）
                  </option>
                ))}
              </select>
              <button
                className="ghost-button"
                type="button"
                onClick={() => setBackendTab("providers")}
              >
                去管理模型提供方
              </button>
            </div>
            {matchedProvider ? (
              <small className="field-hint">
                已绑定：{[
                  modelProviderProtocolLabel(matchedProvider.protocol),
                  matchedProvider.baseURL?.trim() || "默认官方端点",
                  matchedProvider.hasAPIKey ? "已配置 API Key" : "无 API Key",
                ].join(" · ")}
              </small>
            ) : null}
          </label>

          {!selectedProviderID ? (
            <>
              <label className="field">
                <span>协议</span>
                <select
                  aria-label="协议"
                  value={settings.protocol ?? "openai_chat"}
                  onChange={(event) => updateVisionSetting("protocol", event.target.value)}
                >
                  <option value="openai_chat">OpenAI Chat</option>
                  <option value="openai_responses">OpenAI Responses</option>
                  <option value="anthropic">Anthropic Messages</option>
                  <option value="gemini">Gemini</option>
                </select>
              </label>
              <label className="field">
                <span>Base URL</span>
                <input
                  aria-label="Base URL"
                  placeholder="https://api.example.com/v1"
                  value={settings.baseURL ?? ""}
                  onChange={(event) => updateVisionSetting("baseURL", event.target.value)}
                />
              </label>
              <label className="field">
                <span>API Key</span>
                <input
                  aria-label="API Key"
                  type="password"
                  placeholder={
                    (visionAssist.hasInlineAPIKey ?? (!selectedProviderID && visionAssist.hasAPIKey))
                      ? "已配置，留空保持不变"
                      : "输入 API Key"
                  }
                  value={settings.apiKey ?? ""}
                  onChange={(event) => updateVisionSetting("apiKey", event.target.value)}
                />
              </label>
            </>
          ) : null}

          <label className="field">
            <span>模型名</span>
            <input
              aria-label="模型名"
              placeholder="gpt-5.6-vision"
              value={settings.model ?? ""}
              onChange={(event) => updateVisionSetting("model", event.target.value)}
            />
          </label>
        </div>
        {visionAssistSaveError ? (
          <div className="notice-banner warn stack-top">{visionAssistSaveError}</div>
        ) : null}
        <div className="button-row">
          <button
            className="primary-button"
            type="button"
            disabled={visionAssistSaving}
            onClick={() => void saveVisionAssist()}
          >
            {visionAssistSaving ? "保存中…" : "保存"}
          </button>
        </div>
      </section>
    );
  }

  function renderSystemArea() {
    return (
      <>
        <h1 className="area-title">系统</h1>
        <RuntimeBackendsSection
          onBackendUpdated={(backend) => {
            if (backend === "deepseek" || backend === "all") {
              setDeepSeekSettings(null);
              if (deepSeekSettings || backendTab === "deepseek") {
                void loadDeepSeekSettings();
              }
            }
          }}
        />
        <SingleChatDefaultsSection
          initialDefaults={singleChatDefaults}
          onUpdated={setSingleChatDefaults}
        />
        <section className="card">
          <h3>自动运行</h3>
          <div className="status-line">
            <span className={`dot ${autostart?.enabled ? "good" : "idle"}`} />
            <span>{describeAutostart(autostart, autostartError)}</span>
          </div>
          {autostartError ? (
            <div className="notice-banner warn">{autostartError}</div>
          ) : null}
          {!autostartError && autostart?.supported && !autostart.enabled ? (
            <div className="button-row">
              <button
                className="primary-button"
                type="button"
                disabled={actionBusy === "autostart" || !autostart.canApply}
                onClick={() => void enableAutostart()}
              >
                启用自动运行
              </button>
            </div>
          ) : null}
          {!autostartError && autostart?.supported && autostart.enabled ? (
            <div className="button-row">
              <button
                className="secondary-button"
                type="button"
                disabled={actionBusy === "autostart"}
                onClick={() => void disableAutostart()}
              >
                关闭自动运行
              </button>
            </div>
          ) : null}
        </section>
        <section className="card">
          <h3>网络模式</h3>
          <div className="status-line">
            <span className={`dot ${bootstrap?.externalAccess?.networkMode ? "good" : "idle"}`} />
            <span>{describeNetworkMode(bootstrap)}</span>
          </div>
        </section>
        <section className="card">
          <h3>存储维护</h3>
          {previewError ? <div className="notice-banner warn">{previewError}</div> : null}
          {imageStagingError ? (
            <div className="notice-banner warn">{imageStagingError}</div>
          ) : null}
          {logsStorageError ? (
            <div className="notice-banner warn">{logsStorageError}</div>
          ) : null}
          {exchangeError ? (
            <div className="notice-banner warn">{exchangeError}</div>
          ) : null}
          {webPreviewCacheNotice ? (
            <div className={`notice-banner ${webPreviewCacheNotice.tone}`} role="status">
              {webPreviewCacheNotice.message}
            </div>
          ) : null}
          <div className="req-group">
            <StorageCleanupRow
              title="预览文件"
              summary={formatFileSummary(previewSummary.fileCount, previewSummary.bytes)}
              buttonLabel="清理旧预览"
              disabled={actionBusy === "cleanup-preview" || apps.length === 0}
              onClick={() => void cleanupPreviewDrive()}
            />
            <StorageCleanupRow
              title="网页预览缓存"
              summary={formatWebPreviewCacheSummary(webPreviewCache)}
              buttonLabel="一键清理缓存"
              disabled={actionBusy === "cleanup-web-preview" || !webPreviewCache}
              onClick={() => void cleanupWebPreviewCache()}
            />
            <StorageCleanupRow
              title="图片暂存"
              summary={formatFileSummary(imageStaging?.fileCount || 0, imageStaging?.totalBytes || 0)}
              buttonLabel="清理旧图片"
              disabled={actionBusy === "cleanup-image"}
              onClick={() => void cleanupImageStaging()}
            />
            <StorageCleanupRow
              title="日志文件"
              summary={formatFileSummary(logsStorage?.fileCount || 0, logsStorage?.totalBytes || 0)}
              buttonLabel="清理一天前日志"
              disabled={actionBusy === "cleanup-logs"}
              onClick={() => void cleanupLogsStorage()}
            />
            <StorageCleanupRow
              title="跨机文件交换区"
              summary={
                exchangeStats
                  ? `已用 ${formatBytes(exchangeStats.used_bytes)} / ${formatBytes(exchangeStats.quota_bytes)}（共 ${exchangeStats.object_count} 个文件${
                      exchangeStats.warning
                        ? ` · 容量已达 ${exchangeStats.percent_used.toFixed(0)}%`
                        : ""
                    }）`
                  : "暂未启用或无数据"
              }
              buttonLabel="清理过期对象"
              disabled={actionBusy === "cleanup-exchange" || !exchangeStats}
              onClick={() => void cleanupExchangeStorage()}
            />
          </div>
        </section>
        <section className="card">
          <h3>会话信息</h3>
          <dl className="definition-list">
            <div>
              <dt>访问方式</dt>
              <dd>{describeAdminSession(bootstrap)}</dd>
            </div>
          </dl>
        </section>
      </>
    );
  }

  if (loading) {
    return renderAdminChrome(
      <section className="card">
        <div className="empty-state">
          <div className="loading-dot" />
          <span>正在读取最新状态</span>
        </div>
      </section>,
      { showToast: false },
    );
  }

  if (loadError) {
    return renderAdminChrome(
      <section className="card">
        <div className="empty-state error">
          <strong>当前页面暂时无法打开</strong>
          <p>{loadError}</p>
          <div className="button-row">
            <button
              className="secondary-button"
              type="button"
              onClick={() => void loadAdminPage()}
            >
              重新加载
            </button>
          </div>
        </div>
      </section>,
      { showToast: false },
    );
  }

  return renderAdminChrome(
    <>
      {renderCurrentArea()}
      {deleteTargetID ? (
        <div className="modal-backdrop" role="presentation">
          <div
            className="modal-card"
            role="dialog"
            aria-modal="true"
            aria-labelledby="delete-robot-title"
          >
            <h3 id="delete-robot-title">确认删除机器人</h3>
            <p className="modal-copy">
              删除后将移除“
              {apps.find((app) => app.id === deleteTargetID)?.name || "当前机器人"}
              ”，此操作不可恢复。
            </p>
            <div className="modal-actions">
              <button
                className="secondary-button"
                type="button"
                onClick={() => setDeleteTargetID(null)}
              >
                取消
              </button>
              <button
                className="danger-button"
                type="button"
                disabled={actionBusy === "delete-robot"}
                onClick={() => void deleteRobot()}
              >
                确认删除
              </button>
            </div>
          </div>
        </div>
      ) : null}
    </>,
  );
}

async function safeRequest<T>(path: string) {
  try {
    return {
      data: await requestJSON<T>(path),
      error: "",
    };
  } catch (error) {
    return {
      data: null,
      error: userFacingError(error, "暂时没有读取成功，请稍后重试。"),
    };
  }
}

function buildAdminPageTitle(bootstrap: BootstrapState | null): string {
  const name = bootstrap?.product.name?.trim() || "Codex Remote Feishu";
  const version = bootstrap?.product.version?.trim();
  return version ? `${name} ${version} 管理` : `${name} 管理`;
}

function describeConnectionState(app: FeishuAppSummary): string {
  switch (app.status?.state) {
    case "connected":
      return "连接正常";
    case "disabled":
      return "已停用";
    case "error":
      return "需要处理";
    default:
      return "待确认";
  }
}

function connectionTone(app: FeishuAppSummary): "good" | "warn" | "danger" | "idle" {
  switch (app.status?.state) {
    case "connected":
      return "good";
    case "error":
      return "danger";
    case "disabled":
      return "idle";
    default:
      return "warn";
  }
}

function describeAdminSession(bootstrap: BootstrapState | null): string {
  const session = bootstrap?.session;
  if (!session) {
    return "暂不可用";
  }
  if (session.trustedLoopback) {
    return "本机直连";
  }
  if (!session.authenticated) {
    return "未认证";
  }
  if (session.expiresAt) {
    return `已认证会话，到期时间 ${formatTimestamp(session.expiresAt)}`;
  }
  return "已认证会话";
}

function describeNetworkMode(bootstrap: BootstrapState | null): string {
  const mode = bootstrap?.externalAccess?.networkMode?.trim() || "wan";
  if (mode === "local") {
    return "本机直连。";
  }
  if (mode.startsWith("lan:")) {
    return `LAN 直连：${mode.slice(4)}`;
  }
  return "WAN 外链。";
}

function describeAutostart(
  autostart: AutostartDetectResponse | null,
  error: string,
): string {
  if (error) {
    return "暂时没有读取成功。";
  }
  if (!autostart) {
    return "暂时没有读取成功。";
  }
  if (!autostart.supported) {
    return "当前系统不支持。";
  }
  return autostart.enabled ? "当前已启用。" : "当前未启用。";
}

function StorageCleanupRow(props: {
  title: string;
  summary: string;
  buttonLabel: string;
  disabled: boolean;
  onClick: () => void;
}) {
  return (
    <div className="req-item">
      <div>
        <div className="label">{props.title}</div>
        <div className="detail">{props.summary}</div>
      </div>
      <button
        className="secondary-button storage-row-action"
        type="button"
        disabled={props.disabled}
        onClick={props.onClick}
      >
        {props.buttonLabel}
      </button>
    </div>
  );
}

function formatBytes(value: number): string {
  if (value <= 0) {
    return "0 B";
  }
  const units = ["B", "KB", "MB", "GB", "TB"];
  let current = value;
  let index = 0;
  while (current >= 1024 && index < units.length - 1) {
    current /= 1024;
    index += 1;
  }
  return `${current >= 100 || index === 0 ? current.toFixed(0) : current.toFixed(1)} ${units[index]}`;
}

function formatFileSummary(fileCount: number, bytes: number): string {
  return `${fileCount} 个文件，约 ${formatBytes(bytes)}`;
}

function formatWebPreviewCacheSummary(
  cache: WebPreviewCacheStatusResponse | null,
): string {
  if (!cache) {
    return "暂未启用或无数据";
  }
  const base = formatFileSummary(cache.totalFiles, cache.totalBytes);
  const parts: string[] = [`本机 ${cache.local?.fileCount || 0} 个`];
  if (cache.onlineNodeCount > 0) {
    parts.push(`在线远端 ${cache.onlineNodeCount} 台`);
  }
  if (cache.offlineNodeCount > 0) {
    parts.push(`${cache.offlineNodeCount} 台离线`);
  }
  return `${base}（${parts.join(" · ")}）`;
}

function formatTimestamp(value: string): string {
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) {
    return "暂不可用";
  }
  return new Intl.DateTimeFormat("zh-CN", {
    dateStyle: "medium",
    timeStyle: "short",
  }).format(date);
}
