import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import { installMockFetch } from "../../test/http";
import { TeamNodesPanel } from "./TeamNodesPanel";

describe("TeamNodesPanel", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it("renders nodes, issues pairing command, runs doctor & logs, and triggers exchange GC", async () => {
    const user = userEvent.setup();
    const { calls } = installMockFetch({
      "/api/admin/nodes": {
        body: {
          nodeHubEnabled: true,
          baseURL: "http://100.64.0.1:9580",
          nodes: [
            {
              id: "node:local",
              displayName: "本机中心节点",
              isLocal: true,
              os: "linux",
              arch: "amd64",
              backends: ["codex", "claude"],
              status: "online",
              online: true,
            },
            {
              id: "win-dev-01",
              displayName: "Windows 构建机",
              isLocal: false,
              os: "windows",
              arch: "amd64",
              backends: ["codex"],
              status: "online",
              online: true,
            },
          ],
        },
      },
      "/api/admin/exchange/stats": {
        body: {
          driver: "local",
          used_bytes: 8500000,
          physical_bytes: 8500000,
          object_count: 12,
          quota_bytes: 10000000,
          warn_percent: 80,
          warning: true,
          percent_used: 85,
        },
      },
      "/api/admin/nodes/pairing-token": {
        body: {
          token: "ptok_test_123",
          expiresAt: "2026-12-03T12:00:00Z",
          hubBaseURL: "http://100.64.0.1:9580",
          command: "codex-remote node pair --hub http://100.64.0.1:9580 --token ptok_test_123 --node-id mac-02",
        },
      },
      "/api/admin/nodes/win-dev-01/doctor": {
        body: {
          report: {
            node_id: "win-dev-01",
            os: "windows",
            arch: "amd64",
            hostname: "WIN-DEV",
            git_version: "git version 2.45.0",
            state_writable: true,
          },
        },
      },
      "/api/admin/nodes/win-dev-01/logs?lines=80": {
        body: {
          nodeId: "win-dev-01",
          lines: ["2026-12-03T10:00:00Z [run-1] started cleanly"],
        },
      },
      "/api/admin/exchange/gc": {
        body: {
          deletedObjects: 3,
          freedBytes: 2048,
          removedBlobs: 2,
        },
      },
    });

    render(<TeamNodesPanel />);

    expect(await screen.findByText("Windows 构建机")).toBeInTheDocument();
    expect(screen.getByText("容量已达 85%")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "添加远端节点" }));
    await user.type(screen.getByLabelText(/节点名称标识/), "mac-02");
    await user.click(screen.getByRole("button", { name: "生成一次性配对命令" }));
    expect(await screen.findByText(/codex-remote node pair --hub/)).toBeInTheDocument();

    const doctorButtons = screen.getAllByRole("button", { name: "自检" });
    await user.click(doctorButtons[1]!);
    expect(await screen.findByText(/git version 2\.45\.0/)).toBeInTheDocument();

    const logButtons = screen.getAllByRole("button", { name: "日志" });
    await user.click(logButtons[1]!);
    expect(await screen.findByText(/started cleanly/)).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "清理过期对象" }));
    expect(await screen.findByText(/已清理 3 个过期文件/)).toBeInTheDocument();
    expect(calls.some((c) => c.method === "POST" && c.path === "/api/admin/exchange/gc")).toBe(true);
  });

  it("notifies parent via onNodesChanged when clicking 刷新 button", async () => {
    const user = userEvent.setup();
    const onNodesChanged = vi.fn(async () => {});
    const { calls } = installMockFetch({
      "/api/admin/nodes": {
        body: {
          nodeHubEnabled: true,
          baseURL: "https://hub.example.com",
          nodes: [],
        },
      },
      "/api/admin/exchange/stats": {
        body: {
          blobCount: 0,
          totalBytes: 0,
          gcExpiredThresholdSeconds: 86400,
        },
      },
    });

    render(<TeamNodesPanel onNodesChanged={onNodesChanged} />);
    await screen.findByRole("button", { name: "刷新" });
    expect(onNodesChanged).not.toHaveBeenCalled();

    await user.click(screen.getByRole("button", { name: "刷新" }));
    expect(onNodesChanged).toHaveBeenCalledTimes(1);
    expect(calls.filter((c) => c.method === "GET" && c.path === "/api/admin/nodes")).toHaveLength(2);
  });
});
