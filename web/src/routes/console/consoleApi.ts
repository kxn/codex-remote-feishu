import { requestJSON } from "../../lib/api";
import type {
  ConsoleArtifactContentResponse,
  ConsoleProjectMeta,
  ConsoleProjectSnapshot,
  ConsoleRunLogsResponse,
} from "./consoleTypes";

export async function fetchConsoleProjects(): Promise<ConsoleProjectMeta[]> {
  const res = await requestJSON<{ projects?: ConsoleProjectMeta[] }>(
    "/api/console/projects",
    { method: "GET" },
  );
  return Array.isArray(res.projects) ? res.projects : [];
}

export async function fetchConsoleProjectSnapshot(
  projectId: string,
): Promise<ConsoleProjectSnapshot> {
  return requestJSON<ConsoleProjectSnapshot>(
    `/api/console/projects/${encodeURIComponent(projectId)}/snapshot`,
    { method: "GET" },
  );
}

export async function fetchConsoleArtifactContent(
  projectId: string,
  artifactId: string,
): Promise<ConsoleArtifactContentResponse> {
  return requestJSON<ConsoleArtifactContentResponse>(
    `/api/console/projects/${encodeURIComponent(projectId)}/artifacts/${encodeURIComponent(artifactId)}`,
    { method: "GET" },
  );
}

export async function fetchConsoleRunLogs(
  runId: string,
): Promise<ConsoleRunLogsResponse> {
  return requestJSON<ConsoleRunLogsResponse>(
    `/api/console/runs/${encodeURIComponent(runId)}/logs`,
    { method: "GET" },
  );
}
