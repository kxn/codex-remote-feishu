export type ConsoleProjectState = "running" | "paused" | "idle";
export type ConsoleMemberStatus = "working" | "compacting" | "attention" | "silent" | "idle";
export type ConsoleTaskStatus = "running" | "attention" | "blocked" | "done" | "idle";

export interface ConsoleProjectMeta {
  id: string;
  name: string;
  state: ConsoleProjectState;
  stateLabel: string;
  objective: string;
  tasksCount: number;
  activeMembersCount: number;
  pendingDecisionsCount: number;
  updatedAt: string;
}

export interface ConsoleRunSummary {
  id: string;
  title: string;
  taskId?: string;
  taskNumber?: number;
  status: string;
  statusLabel: string;
  startedAt: string;
  endedAt?: string;
  nodeId?: string;
}

export interface ConsoleMemberView {
  id: string;
  name: string;
  role: string;
  status: ConsoleMemberStatus;
  statusLabel: string;
  silentLabel?: string;
  phase?: string;
  lastAction: string;
  currentTaskId?: string;
  currentTaskNumber?: number;
  activeRunId?: string;
  runs: ConsoleRunSummary[];
}

export interface ConsoleMessageView {
  id: string;
  seq?: number;
  channel?: string;
  author: string;
  role: string;
  isHuman: boolean;
  ts: string;
  text: string;
  taskRefs?: string[];
}

export interface ConsoleTaskView {
  id: string;
  taskNumber: number;
  displayId: string;
  title: string;
  summary: string;
  status: ConsoleTaskStatus;
  statusLabel: string;
  priority: string;
  ownerId: string;
  ownerName: string;
  ownerRole: string;
  updatedAt: string;
  artifactIds: string[];
  decisionIds: string[];
  runIds: string[];
  thread: ConsoleMessageView[];
}

export interface ConsoleArtifactView {
  id: string;
  category: string;
  title: string;
  author: string;
  updatedAt: string;
  taskId?: string;
  taskDisplay?: string;
  excerpt: string;
  externalUrl?: string;
  hasContent: boolean;
}

export interface ConsoleDecisionOptionView {
  key: string;
  name: string;
  desc?: string;
}

export interface ConsoleDecisionView {
  id: string;
  title: string;
  status: "pending" | "resolved";
  statusLabel: string;
  taskId?: string;
  taskDisplay?: string;
  askedBy: string;
  askedAt?: string;
  chosenOption?: string;
  resolvedAt?: string;
  context?: string;
  options: ConsoleDecisionOptionView[];
}

export interface ConsoleProjectSnapshot {
  project: ConsoleProjectMeta;
  members: ConsoleMemberView[];
  tasks: ConsoleTaskView[];
  channelFeed: ConsoleMessageView[];
  artifacts: ConsoleArtifactView[];
  decisions: ConsoleDecisionView[];
  generatedAt: string;
}

export interface ConsoleArtifactContentResponse {
  id: string;
  title: string;
  content: string;
  truncated?: boolean;
  externalUrl?: string;
}

export interface ConsoleRunStepView {
  id: string;
  ts: string;
  level: string;
  msg: string;
  detail?: string;
}

export interface ConsoleRunLogsResponse {
  runId: string;
  status: string;
  source: string;
  steps: ConsoleRunStepView[];
}
