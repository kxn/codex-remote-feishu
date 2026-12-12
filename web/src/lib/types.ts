export interface GatewayStatus {
  gatewayId: string;
  name?: string;
  state: string;
  disabled: boolean;
  lastError?: string;
  lastConnectedAt?: string;
  lastVerifiedAt?: string;
}

export interface BootstrapState {
  phase: string;
  setupRequired: boolean;
  sshSession: boolean;
  product: {
    name: string;
    version?: string;
  };
  session: {
    authenticated: boolean;
    trustedLoopback: boolean;
    scope?: string;
    expiresAt?: string;
  };
  config: {
    path: string;
    version: number;
  };
  relay: {
    listenHost: string;
    listenPort: string;
    serverURL: string;
  };
  admin: {
    listenHost: string;
    listenPort: string;
    url: string;
    setupURL?: string;
    setupTokenRequired: boolean;
    setupTokenExpiresAt?: string;
  };
  externalAccess: {
    networkMode: string;
  };
  feishu: {
    appCount: number;
    enabledAppCount: number;
    configuredAppCount: number;
    runtimeConfiguredApps: number;
  };
  gateways?: GatewayStatus[];
}

export interface RuntimeStatus {
  instances: Array<Record<string, unknown>>;
  surfaces: Array<Record<string, unknown>>;
  gateways?: GatewayStatus[];
  pendingRemoteTurns: Array<Record<string, unknown>>;
  activeRemoteTurns: Array<Record<string, unknown>>;
}

export interface FeishuTeamRoleBinding {
  roleId: string;
  roleName: string;
  isLeader?: boolean;
  directChatEnabled: boolean;
  nodeId?: string;
  nodeDisplayName?: string;
  nodeOnline?: boolean;
}

export interface FeishuAppSingleChatConfig {
  gatewayId?: string;
  nodeId: string;
  nodeLockMode: "flexible" | "pinned" | string;
  backend: "codex" | "claude" | "opencode" | "antigravity" | "deepseek" | string;
  codexProfileId?: string;
  claudeProfileId?: string;
  openCodeProfileId?: string;
  antigravityProfileId?: string;
  deepSeekProfileId?: string;
  remoteModelSource?: "node_local" | "hub_dispatch" | string;
  remoteLocalProfileName?: string;
  remoteHubProviderId?: string;
  remoteHubModel?: string;
  desiredAccessMode?: string;
  desiredReasoningEffort?: string;
  effectiveAccessMode?: string;
  effectivePlanMode?: boolean;
  accessMappingNote?: string;
  effectiveReasoningEffort?: string;
  reasoningMappingNote?: string;
}

export interface FeishuAppSingleChatConfigResponse {
  config: FeishuAppSingleChatConfig;
  notes?: string[];
}

export interface SingleChatDefaultsSettings {
  defaultAccessMode?: string;
  defaultReasoningEffort?: string;
}

export interface FeishuAppSummary {
  id: string;
  name?: string;
  appId?: string;
  consoleLinks?: {
    auth?: string;
    events?: string;
    callback?: string;
    bot?: string;
    version?: string;
  };
  hasSecret: boolean;
  enabled: boolean;
  verifiedAt?: string;
  persisted: boolean;
  runtimeOnly?: boolean;
  runtimeOverride?: boolean;
  readOnly?: boolean;
  readOnlyReason?: string;
  status?: GatewayStatus;
  runtimeApply?: FeishuRuntimeApplyState;
  teamRole?: FeishuTeamRoleBinding;
  singleChatConfig?: FeishuAppSingleChatConfig;
}

export interface FeishuBotFacts {
  gatewayID: string;
  appID: string;
  appName?: string;
  botOpenID?: string;
  scopes?: Array<{
    scopeName: string;
    scopeType?: string;
    grantStatus: number;
  }>;
  fetchedAt?: string;
  lastError?: string;
  lastErrorAt?: string;
}

export interface FeishuRuntimeApplyState {
  pending: boolean;
  action?: string;
  error?: string;
  updatedAt?: string;
  retryAvailable?: boolean;
}

export type SelectableModelProviderProtocol =
  | "openai_responses"
  | "openai_chat"
  | "anthropic_messages"
  | "google_gemini";

export type ModelProviderProtocol =
  | SelectableModelProviderProtocol
  | "deepseek_official";

export interface ModelProviderSummary {
  id: string;
  revision: number;
  etag?: string;
  name: string;
  protocol: ModelProviderProtocol | string;
  legacyProtocol?: boolean;
  supportedBackends: string[];
  baseURL?: string;
  hasAPIKey: boolean;
  extraModels?: string[];
  referenceCount: number;
}

export interface ModelProvidersResponse {
  providers: ModelProviderSummary[];
}

export interface ModelProviderResponse {
  provider: ModelProviderSummary;
}

export interface ModelProviderWriteRequest {
  name?: string;
  protocol?: string;
  baseURL?: string;
  apiKey?: string;
  clearAPIKey?: boolean;
  extraModels?: string[];
}

export interface ModelProviderDiscoverRequest {
  providerId?: string;
  protocol?: string;
  baseURL?: string;
  apiKey?: string;
  token?: string;
}

export interface ClaudeProfileSummary {
  id: string;
  name?: string;
  authMode?: string;
  providerId?: string;
  providerName?: string;
  providerProtocol?: string;
  baseURL?: string;
  hasAuthToken: boolean;
  model?: string;
  smallModel?: string;
  subagentModel?: string;
  reasoningEffort?: string;
  visionSupported?: boolean;
  contextWindow?: number;
  maxOutputTokens?: number;
  builtIn?: boolean;
  available?: boolean;
  statusCode?: string;
  persisted: boolean;
  readOnly?: boolean;
  contextPreference?: ProfileContextPreference;
}

export interface ClaudeProfilesResponse {
  profiles: ClaudeProfileSummary[];
}

export interface ClaudeProfileResponse {
  profile: ClaudeProfileSummary;
}

export interface ClaudeProfileWriteRequest {
  name?: string;
  authMode?: string;
  providerId?: string;
  baseURL?: string;
  authToken?: string;
  model?: string;
  smallModel?: string;
  subagentModel?: string;
  reasoningEffort?: string;
  visionSupported?: boolean;
  contextWindow?: number;
  maxOutputTokens?: number;
}

export interface ProfileContextPreference {
  profileID: string;
  revision: number;
  etag: string;
  mode: string;
}

export interface CodexProfileSummary {
  id: string;
  revision?: number;
  etag?: string;
  kind: "native" | "oauth" | "api" | string;
  builtIn?: boolean;
  providerId?: string;
  providerName?: string;
  providerProtocol?: string;
  name?: string;
  baseURL?: string;
  model?: string;
  reviewModel?: string;
  subagentModel?: string;
  reasoningEffort?: string;
  visionSupported?: boolean;
  contextWindow?: number;
  maxOutputTokens?: number;
  statusCode?: string;
  available: boolean;
  hasAPIKey?: boolean;
  editable: boolean;
  deletable: boolean;
  contextEditable: boolean;
  contextPreference: ProfileContextPreference;
  requestedContextWindow?: number;
  effectiveContextWindow?: number;
  contextStatus?: string;
}

export interface CodexProfilesResponse {
  profiles: CodexProfileSummary[];
}

export interface CodexProfileResponse {
  profile: CodexProfileSummary;
}

export interface CodexContextPreferenceResponse {
  contextPreference: ProfileContextPreference;
}

export interface CodexProfileReference {
  kind: string;
  name?: string;
  reason?: string;
}

export interface CodexProfileReferencesResponse {
  profileID: string;
  references: CodexProfileReference[];
}

export interface CodexProfileWriteRequest {
  kind?: "native" | "oauth" | "api" | string;
  providerId?: string;
  name?: string;
  baseURL?: string;
  apiKey?: string;
  model?: string;
  reviewModel?: string;
  subagentModel?: string;
  reasoningEffort?: string;
  visionSupported?: boolean;
  contextWindow?: number;
  maxOutputTokens?: number;
}

export interface OpenCodeProfileSummary {
  id: string;
  revision?: number;
  etag?: string;
  name?: string;
  sourceKind?: string;
  providerId?: string;
  providerName?: string;
  providerProtocol?: string;
  providerType?: string;
  baseURL?: string;
  hasAPIKey: boolean;
  model?: string;
  smallModel?: string;
  reviewModel?: string;
  subagentModel?: string;
  reasoningEffort?: string;
  visionSupported?: boolean;
  contextWindow?: number;
  maxOutputTokens?: number;
  projectConfigMode?: string;
  dataIsolationMode?: string;
  permissionMode?: string;
  available: boolean;
  statusCode?: string;
  builtIn?: boolean;
  persisted: boolean;
  readOnly?: boolean;
}

export interface OpenCodeProfilesResponse {
  profiles: OpenCodeProfileSummary[];
}

export interface OpenCodeProfileResponse {
  profile: OpenCodeProfileSummary;
}

export interface OpenCodeProfileReference {
  kind: string;
  name?: string;
  reason?: string;
}

export interface OpenCodeProfileReferencesResponse {
  profileID: string;
  references: OpenCodeProfileReference[];
}

export interface OpenCodeProfileWriteRequest {
  name?: string;
  sourceKind?: string;
  providerId?: string;
  providerType?: string;
  baseURL?: string;
  apiKey?: string;
  model?: string;
  smallModel?: string;
  reviewModel?: string;
  subagentModel?: string;
  reasoningEffort?: string;
  visionSupported?: boolean;
  contextWindow?: number;
  maxOutputTokens?: number;
}

export interface FeishuAppMutation {
  kind?: string;
  message?: string;
  reconnectRequested?: boolean;
  requiresNewChat?: boolean;
}

export interface FeishuAppsResponse {
  apps: FeishuAppSummary[];
}

export interface FeishuAppResponse {
  app: FeishuAppSummary;
  mutation?: FeishuAppMutation;
  autoConfig?: FeishuAppAutoConfigPlanView;
}

export interface FeishuRuntimeApplyFailureDetails {
  gatewayId?: string;
  app?: FeishuAppSummary;
}

export interface VerifyResult {
  connected: boolean;
  errorCode?: string;
  errorMessage?: string;
  duration: number;
}

export interface FeishuAppVerifyResponse {
  app: FeishuAppSummary;
  result: VerifyResult;
}

export interface FeishuAppAutoConfigScopeRef {
  scope: string;
  scopeType?: string;
}

export interface FeishuAppAutoConfigRequirementStatus {
  kind: string;
  key: string;
  scopeType?: string;
  feature?: string;
  purpose?: string;
  required: boolean;
  degradeMessage?: string;
  present: boolean;
}

export interface FeishuAppAutoConfigObservedState {
  configuredScopes?: FeishuAppAutoConfigScopeRef[];
  configuredEvents?: string[];
  configuredCallbacks?: string[];
  eventsVerifiable?: boolean;
  callbacksVerifiable?: boolean;
  callbackType?: string;
  callbackRequestUrl?: string;
  onlineVersionId?: string;
  onlineVersion?: string;
  onlineVersionStatus?: string;
  unauditVersionId?: string;
  unauditVersion?: string;
  unauditVersionStatus?: string;
  activeVersionId?: string;
  activeVersion?: string;
  activeVersionStatus?: string;
  activeVersionEvents?: string[];
  botEnabled?: boolean;
  messageCardCallbackUrl?: string;
  mobileDefaultAbility?: string;
  pcDefaultAbility?: string;
  encryptionKeyConfigured?: boolean;
  verificationTokenConfigured?: boolean;
}

export interface FeishuAppAutoConfigTargetScopeRequirement {
  scope: string;
  scopeType?: string;
  feature?: string;
  required: boolean;
  degradeMessage?: string;
}

export interface FeishuAppAutoConfigTargetEventRequirement {
  event: string;
  purpose?: string;
  feature?: string;
  required: boolean;
  degradeMessage?: string;
}

export interface FeishuAppAutoConfigTargetCallbackRequirement {
  callback: string;
  purpose?: string;
  feature?: string;
  required: boolean;
  degradeMessage?: string;
}

export interface FeishuAppAutoConfigTargetState {
  scopeRequirements?: FeishuAppAutoConfigTargetScopeRequirement[];
  events?: FeishuAppAutoConfigTargetEventRequirement[];
  callbacks?: FeishuAppAutoConfigTargetCallbackRequirement[];
  policy?: Record<string, unknown>;
}

export interface FeishuAppAutoConfigDiff {
  configPatchRequired: boolean;
  abilityPatchRequired: boolean;
  missingScopes?: FeishuAppAutoConfigScopeRef[];
  extraScopes?: FeishuAppAutoConfigScopeRef[];
  missingEvents?: string[];
  extraEvents?: string[];
  missingCallbacks?: string[];
  extraCallbacks?: string[];
  callbackTypeMismatch?: boolean;
  callbackRequestUrlMismatch?: boolean;
  publishRequired: boolean;
}

export interface FeishuAppAutoConfigPublishState {
  onlineVersionId?: string;
  onlineVersion?: string;
  onlineVersionStatus?: string;
  unauditVersionId?: string;
  unauditVersion?: string;
  unauditVersionStatus?: string;
  activeVersionId?: string;
  activeVersion?: string;
  activeVersionStatus?: string;
  needsPublish: boolean;
  awaitingReview: boolean;
}

export interface FeishuAppAutoConfigPlan {
  status: string;
  summary?: string;
  blockingReason?: string;
  blockingRequirements?: FeishuAppAutoConfigRequirementStatus[];
  degradableRequirements?: FeishuAppAutoConfigRequirementStatus[];
  current: FeishuAppAutoConfigObservedState;
  target: FeishuAppAutoConfigTargetState;
  diff: FeishuAppAutoConfigDiff;
  publish: FeishuAppAutoConfigPublishState;
}

export interface FeishuAppAutoConfigPlanResponse {
  app: FeishuAppSummary;
  plan: FeishuAppAutoConfigPlan;
}

export interface FeishuAppAutoConfigPlanView {
  plan?: FeishuAppAutoConfigPlan;
  error?: string;
}

export interface FeishuOnboardingSession {
  id: string;
  status: string;
  verificationUrl?: string;
  qrCodeDataUrl?: string;
  expiresAt?: string;
  pollIntervalSeconds?: number;
  appId?: string;
  displayName?: string;
  errorCode?: string;
  errorMessage?: string;
}

export interface FeishuOnboardingSessionResponse {
  session: FeishuOnboardingSession;
}

export interface FeishuOnboardingGuide {
  autoConfiguredSummary?: string;
  remainingManualActions?: string[];
  recommendedNextStep?: string;
}

export interface FeishuOnboardingCompleteResponse {
  app: FeishuAppSummary;
  mutation?: FeishuAppMutation;
  result: VerifyResult;
  session: FeishuOnboardingSession;
  guide?: FeishuOnboardingGuide;
  autoConfig?: FeishuAppAutoConfigPlanView;
}

export interface FeishuManifestResponse {
  manifest: {
    events: Array<{
      event: string;
      purpose?: string;
    }>;
    callbacks: Array<{
      callback: string;
      purpose?: string;
    }>;
  };
}

export interface AutostartDetectResponse {
  platform: string;
  supported: boolean;
  manager?: string;
  currentManager?: string;
  status: string;
  configured: boolean;
  enabled: boolean;
  installStatePath?: string;
  serviceUnitPath?: string;
  canApply: boolean;
  warning?: string;
  lingerHint?: string;
}

export interface RuntimeRequirementCheck {
  id: string;
  title: string;
  status: string;
  summary: string;
  detail?: string;
}

export interface AntigravityModelOption {
  id: string;
  name: string;
  description?: string;
  efforts?: string[];
}

export interface AntigravityModelsResponse {
  available: boolean;
  binaryPath?: string;
  defaultModel?: string;
  models: AntigravityModelOption[];
  error?: string;
}

export interface RuntimeRequirementsDetectResponse {
  ready: boolean;
  summary: string;
  currentBinary?: string;
  codexRealBinary?: string;
  codexRealBinarySource?: string;
  resolvedCodexRealBinary?: string;
  openCodeBinary?: string;
  resolvedOpenCodeBinary?: string;
  antigravityBinary?: string;
  resolvedAntigravityBinary?: string;
  deepSeekBinary?: string;
  resolvedDeepSeekBinary?: string;
  deepSeekNodeVersion?: string;
  deepSeekNodeSupported?: boolean;
  lookupMode?: string;
  backends?: BackendRuntimeInfo[];
  checks: RuntimeRequirementCheck[];
  notes?: string[];
}

export interface OnboardingWorkflowDecision {
  value?: string;
  decidedAt?: string;
}

export interface OnboardingWorkflowStage {
  id: string;
  title: string;
  status: string;
  summary: string;
  blocking?: boolean;
  optional?: boolean;
  allowedActions?: string[];
}

export interface OnboardingWorkflowMachineStep extends OnboardingWorkflowStage {
  decision?: OnboardingWorkflowDecision;
  autostart?: AutostartDetectResponse;
  error?: string;
}

export interface OnboardingWorkflowAutoConfig extends OnboardingWorkflowStage {
  decision?: OnboardingWorkflowDecision;
  resultStatus?: string;
  plan?: FeishuAppAutoConfigPlan;
  longConnection?: {
    onlineInstanceCount: number;
    checkedAt: string;
  };
  error?: string;
}

export interface OnboardingWorkflowApp {
  app: FeishuAppSummary;
  connection: OnboardingWorkflowStage;
  autoConfig: OnboardingWorkflowAutoConfig;
  menu: OnboardingWorkflowStage;
}

export interface OnboardingWorkflowGuide {
  autoConfiguredSummary?: string;
  remainingManualActions?: string[];
  recommendedNextStep?: string;
}

export interface OnboardingWorkflowCompletion {
  setupRequired: boolean;
  canComplete: boolean;
  summary: string;
  blockingReason?: string;
}

export interface OnboardingWorkflowResponse {
  apps: FeishuAppSummary[];
  selectedAppId?: string;
  currentStage: string;
  machineState: string;
  completion: OnboardingWorkflowCompletion;
  runtimeRequirements: RuntimeRequirementsDetectResponse;
  app?: OnboardingWorkflowApp;
  autostart: OnboardingWorkflowMachineStep;
  guide?: OnboardingWorkflowGuide;
  stages: OnboardingWorkflowStage[];
}

export interface SetupCompleteResponse {
  setupRequired: boolean;
  adminURL: string;
  message: string;
}

export interface ImageStagingStatusResponse {
  rootDir: string;
  fileCount: number;
  totalBytes: number;
  activeFileCount: number;
  activeBytes: number;
}

export interface ImageStagingCleanupResponse {
  rootDir: string;
  olderThanHours: number;
  deletedFiles: number;
  deletedBytes: number;
  skippedActiveCount: number;
  remainingFileCount: number;
  remainingBytes: number;
}

export interface PreviewDriveSummary {
  statePath?: string;
  status?: string;
  statusMessage?: string;
  rootToken?: string;
  rootURL?: string;
  fileCount: number;
  scopeCount: number;
  estimatedBytes: number;
  unknownSizeFileCount: number;
  oldestLastUsedAt?: string;
  newestLastUsedAt?: string;
}

export interface PreviewDriveStatusResponse {
  gatewayId: string;
  name?: string;
  summary: PreviewDriveSummary;
}

export interface PreviewDriveCleanupResponse {
  gatewayId: string;
  name?: string;
  olderThanHours: number;
  result: {
    deletedFileCount: number;
    deletedEstimatedBytes: number;
    skippedUnknownLastUsedCount: number;
    summary: PreviewDriveSummary;
  };
}

export interface LogsStorageStatusResponse {
  rootDir: string;
  fileCount: number;
  totalBytes: number;
  latestFileAt?: string;
}

export interface LogsStorageCleanupResponse {
  rootDir: string;
  olderThanHours: number;
  deletedFiles: number;
  deletedBytes: number;
  remainingFileCount: number;
  remainingBytes: number;
}

export interface VisionAssistSettings {
  providerId?: string;
  protocol?: string;
  baseURL?: string;
  apiKey?: string;
  model?: string;
}

export interface ProfileReference {
  kind: string;
  name?: string;
  reason?: string;
}

export interface ProfileReferencesResponse {
  profileID?: string;
  references: ProfileReference[];
}

export interface VisionAssistResponse {
  configured: boolean;
  hasAPIKey: boolean;
  hasInlineAPIKey?: boolean;
  providerName?: string;
  providerProtocol?: string;
  statusCode?: string;
  settings: VisionAssistSettings;
}

export interface AntigravityProfileSummary {
  id: string;
  name?: string;
  model?: string;
  reasoningEffort?: string;
  instruction?: string;
  builtIn?: boolean;
  available: boolean;
  statusCode?: string;
  editable: boolean;
  deletable: boolean;
}

export interface AntigravityProfilesResponse {
  profiles: AntigravityProfileSummary[];
}

export interface AntigravityProfileResponse {
  profile: AntigravityProfileSummary;
}

export interface AntigravityProfileWriteRequest {
  name?: string;
  model?: string;
  reasoningEffort?: string;
  instruction?: string;
}

export type AntigravityPromptInjectionMode = "rule_file" | "system_prompt_append";

export interface AntigravitySettings {
  binaryPath?: string;
  stateDbPath?: string;
  promptInjectionMode?: AntigravityPromptInjectionMode;
}

export interface AntigravitySettingsResponse {
  settings: AntigravitySettings;
  effectivePromptInjectionMode: AntigravityPromptInjectionMode;
  envOverridePromptInjectionMode?: AntigravityPromptInjectionMode;
  resolvedBinary?: string;
  binaryAvailable: boolean;
  binaryError?: string;
}

export interface DeepSeekSettings {
  binaryPath?: string;
  homeDir?: string;
}

export interface DeepSeekSettingsResponse {
  settings: DeepSeekSettings;
  resolvedHomeDir?: string;
  resolvedBinary?: string;
  binaryAvailable: boolean;
  binaryError?: string;
  nodeVersion?: string;
  nodeSupported: boolean;
  minimumNodeVersion: string;
  nativeConfigured: boolean;
}

export interface DeepSeekProfileSummary {
  id: string;
  name?: string;
  sourceKind?: string;
  providerId?: string;
  providerName?: string;
  providerProtocol?: string;
  providerType?: string;
  baseURL?: string;
  hasAPIKey: boolean;
  model?: string;
  extraModels?: string[];
  thinkingFormat?: string;
  instruction?: string;
  reasoningEffort?: string;
  visionSupported?: boolean;
  contextWindow?: number;
  maxOutputTokens?: number;
  available: boolean;
  statusCode?: string;
  builtIn?: boolean;
  persisted: boolean;
  readOnly?: boolean;
}

export interface DeepSeekProfilesResponse {
  profiles: DeepSeekProfileSummary[];
}

export interface DeepSeekProfileResponse {
  profile: DeepSeekProfileSummary;
}

export interface DeepSeekProfileReference {
  kind: string;
  name?: string;
  reason?: string;
}

export interface DeepSeekProfileReferencesResponse {
  profileID: string;
  references: DeepSeekProfileReference[];
}

export interface DeepSeekProfileWriteRequest {
  name?: string;
  sourceKind?: string;
  providerId?: string;
  providerType?: string;
  baseURL?: string;
  apiKey?: string;
  clearAPIKey?: boolean;
  model?: string;
  extraModels?: string[];
  thinkingFormat?: string;
  instruction?: string;
  reasoningEffort?: string;
  visionSupported?: boolean;
  contextWindow?: number;
  maxOutputTokens?: number;
}

export interface TeamArchetypePreset {
  id: string;
  name: string;
  label: string;
  summary: string;
  defaultName: string;
  defaultLeader: boolean;
  reviewerIsolation: boolean;
  responsibilities: string;
}

export type NodeCompatibilityStatus =
  | "compatible"
  | "update_recommended"
  | "incompatible"
  | string;

export interface NodeBackendCapability {
  backend: "codex" | "claude" | "opencode" | "antigravity" | "deepseek" | string;
  installed: boolean;
  version?: string;
  reason?: string;
  binaryPath?: string;
}

export interface NodeLocalProfileSummary {
  id: string;
  name: string;
  model?: string;
  available: boolean;
  reason?: string;
}

export interface NodeUsageSummary {
  singleChatBots?: Array<{ id: string; name?: string; pinned?: boolean }>;
  teamRoles?: Array<{ id: string; name: string }>;
  activeRuns?: number;
  activeSessions?: number;
}

export interface TeamNodeSummary {
  id: string;
  displayName?: string;
  isLocal: boolean;
  os?: string;
  arch?: string;
  hostname?: string;
  agentVersion?: string;
  bootId?: string;
  buildFingerprint?: string;
  protocolVersion?: number;
  defaultWorkspaceRoot?: string;
  installMode?: string;
  executablePath?: string;
  compatibility?: NodeCompatibilityStatus;
  compatibilityReason?: string;
  backends?: string[];
  localProfiles?: Record<string, string[]>;
  backendsDetail?: NodeBackendCapability[];
  localProfilesDetail?: Record<string, NodeLocalProfileSummary[]>;
  usage?: NodeUsageSummary;
  status: "online" | "offline" | "disabled" | string;
  online: boolean;
  lastHeartbeatAt?: string;
  updatedAt?: string;
}

export interface TeamRoleSummary {
  id: string;
  name: string;
  archetype?: string;
  isLeader: boolean;
  reviewerIsolation?: boolean;
  planBeforeEdit?: boolean;
  specialties?: string;
  maxConcurrency?: number;
  responsibilities: string;
  systemPrompt?: string;
  directChatEnabled?: boolean;
  backend: "codex" | "claude" | "opencode" | "antigravity" | "deepseek" | string;
  modelProfile: string;
  nodeId?: string;
  modelSource?: string;
  localProfileName?: string;
  hubProviderId?: string;
  bindingGeneration?: number;
  gatewayId: string;
  botAppId?: string;
  botOpenId?: string;
  createdAt?: string;
  updatedAt?: string;
}

export interface TeamProjectSummary {
  id: string;
  name: string;
  chatId: string;
  leaderRoleId: string;
  workspaceRoot: string;
  primaryWorkspaceNodeId?: string;
  gitRelayBareDir?: string;
  seedObjectId?: string;
  status: "active" | "paused" | "archived" | string;
  activeRuns: number;
  openTasks: number;
  pendingDecisions: number;
  membersCount: number;
  updatedAt?: string;
}

export interface AdminNodesListResponse {
  nodeHubEnabled: boolean;
  hubVersion?: string;
  hubBuildFingerprint?: string;
  hubProtocolVersion?: number;
  listenAddr?: string;
  baseURL?: string;
  nodes: TeamNodeSummary[];
}

export interface NodeHubTLSSettings {
  enabled: boolean;
  certFile?: string;
  keyFile?: string;
}

export interface NodeHubConfigSettings {
  enabled: boolean;
  bindHost: string;
  port: number;
  allowedCIDRs: string[];
  listenAddr?: string;
  publicBaseURL?: string;
  tls?: NodeHubTLSSettings;
}

export interface NodeHubConfigResponse {
  settings: NodeHubConfigSettings;
  listenAddr?: string;
  baseURL?: string;
  publicBaseURL?: string;
}

export interface NodeHubConfigWriteRequest {
  enabled: boolean;
  bindHost?: string;
  port?: number;
  listenAddr?: string;
  publicBaseURL?: string;
  allowedCIDRs?: string[];
  tls?: NodeHubTLSSettings;
}

export interface NodeProbeResponse {
  ok?: boolean;
  node?: TeamNodeSummary;
}

export interface NodeOnboardingSession {
  id: string;
  targetOS: "windows" | "darwin" | "linux" | string;
  hintNodeId?: string;
  displayName?: string;
  hubBaseURL: string;
  oneLineCommand: string;
  manualPairCommand: string;
  linuxCommand?: string;
  windowsCommand?: string;
  status: "waiting" | "paired" | "online_ready" | "expired" | string;
  pairedNodeId?: string;
  node?: TeamNodeSummary | null;
  expiresAt: string;
}

export interface NodeOnboardingCreateRequest {
  targetOS?: "windows" | "darwin" | "linux" | string;
  hintNodeId?: string;
  displayName?: string;
  ttlMinutes?: number;
}

export interface NodeOnboardingSessionResponse {
  session: NodeOnboardingSession;
}

export interface NodeSelfUpgradeResponse {
  accepted: boolean;
  requiresManual?: boolean;
  targetVersion?: string;
  message?: string;
  manualCommand?: string;
  manualCommandOS?: string;
  hubBaseURL?: string;
}

export interface SingleChatDefaultsResponse {
  settings: SingleChatDefaultsSettings;
}

export type FeishuAppSingleChatConfigWriteRequest = Omit<
  FeishuAppSingleChatConfig,
  | "gatewayId"
  | "effectiveAccessMode"
  | "effectivePlanMode"
  | "accessMappingNote"
  | "effectiveReasoningEffort"
  | "reasoningMappingNote"
>;

export interface NodePairingTokenResponse {
  token: string;
  expiresAt: string;
  hubBaseURL: string;
  command: string;
}

export interface NodeDoctorReport {
  node_id: string;
  os: string;
  arch: string;
  hostname: string;
  agent_version?: string;
  git_version?: string;
  git_exec_path?: string;
  state_dir?: string;
  state_writable: boolean;
  backends?: string[];
  local_profiles?: Record<string, string[]>;
  warnings?: string[];
  checked_at?: string;
}

export interface ExchangeStatsResponse {
  driver: string;
  used_bytes: number;
  physical_bytes: number;
  object_count: number;
  quota_bytes: number;
  warn_percent: number;
  warning: boolean;
  percent_used: number;
}

export interface ExchangeGCResponse {
  deletedObjects: number;
  freedBytes: number;
  removedBlobs: number;
}

export interface WebPreviewCacheLocalSummary {
  rootDir: string;
  fileCount: number;
  recordCount: number;
  totalBytes: number;
  maxBytes: number;
  ttlHours: number;
}

export interface WebPreviewCacheNodeEntry {
  nodeId: string;
  displayName?: string;
  online: boolean;
  status: string;
  rootDir?: string;
  fileCount: number;
  totalBytes: number;
  maxBytes?: number;
  ttlHours?: number;
  deletedFiles?: number;
  deletedBytes?: number;
  error?: string;
}

export interface WebPreviewCacheStatusResponse {
  local: WebPreviewCacheLocalSummary;
  nodes: WebPreviewCacheNodeEntry[];
  totalFiles: number;
  totalBytes: number;
  onlineNodeCount: number;
  offlineNodeCount: number;
}

export interface WebPreviewCacheCleanupResponse {
  local: WebPreviewCacheLocalSummary;
  nodes: WebPreviewCacheNodeEntry[];
  deletedFiles: number;
  deletedBytes: number;
  remainingFiles: number;
  remainingBytes: number;
  onlineNodeCount: number;
  offlineNodeCount: number;
  skippedOfflineNodes?: string[];
}

export interface TeamOverviewResponse {
  roles: TeamRoleSummary[];
  projects: TeamProjectSummary[];
  archetypes?: TeamArchetypePreset[];
  nodes?: TeamNodeSummary[];
}

export interface TeamRoleResponse {
  role: TeamRoleSummary;
}

export interface TeamRoleSkillSummary {
  name: string;
  dirName: string;
  description?: string;
  path: string;
  updatedAt?: string;
}

export interface TeamRoleToolSummary {
  name: string;
  path: string;
  executable: boolean;
  isSymlink?: boolean;
  sizeBytes: number;
  updatedAt?: string;
}

export interface TeamRoleKitSnapshot {
  roleId: string;
  roleHomeDir: string;
  skillsDir: string;
  binDir: string;
  toolsDir: string;
  skills: TeamRoleSkillSummary[];
  tools: TeamRoleToolSummary[];
}

export interface TeamRoleKitResponse {
  kit: TeamRoleKitSnapshot;
}

export interface TeamProjectResponse {
  project: TeamProjectSummary;
}

export interface ModelCard {
  id: string;
  displayName: string;
  family: string;
  aliases?: string[];
  prefixes?: string[];
  contextWindow: number;
  maxOutputTokens: number;
  vision: boolean;
  reasoning: boolean;
  reasoningEfforts?: string[];
  defaultReasoningEffort?: string;
  supportsPriceGuard272K?: boolean;
}

export interface ModelCardsResponse {
  schemaVersion: number;
  updatedAt?: string;
  source?: string;
  count: number;
  cards: ModelCard[];
}

export interface ModelCardsRefreshResponse extends ModelCardsResponse {
  updated: boolean;
}

export interface ModelDiscoverRequest {
  backend: "claude" | "codex" | "opencode" | "deepseek";
  providerId?: string;
  providerType?: string;
  baseURL?: string;
  token?: string;
  profileID?: string;
}

export interface DiscoveredModel {
  id: string;
  ownedBy?: string;
  matched: boolean;
  matchKind?: string;
  card?: ModelCard;
}

export interface ModelDiscoverResponse {
  models: DiscoveredModel[];
  endpoint?: string;
}

export interface BackendRuntimeInfo {
  backend: "codex" | "claude" | "opencode" | "antigravity" | "deepseek" | string;
  displayName: string;
  available: boolean;
  mode: "follow_shell" | "manual_config" | "env_override" | string;
  configuredPath?: string;
  staleConfiguredPath?: string;
  envKey?: string;
  resolvedPath?: string;
  realPath?: string;
  source?: string;
  version?: string;
  warning?: string;
  error?: string;
  runningManagedCount?: number;
  staleIdleCount?: number;
  staleBusyCount?: number;
  updateHint?: string;
}

export interface BackendReloadStats {
  reloadedManagedCount: number;
  reloadedTeamCount: number;
  deferredBusyCount: number;
}

export interface RuntimeRequirementsReloadResponse {
  reload: BackendReloadStats;
  detect: RuntimeRequirementsDetectResponse;
}
