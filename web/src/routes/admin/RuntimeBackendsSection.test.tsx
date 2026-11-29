import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import { installMockFetch } from "../../test/http";
import { RuntimeBackendsSection } from "./RuntimeBackendsSection";

describe("RuntimeBackendsSection", () => {
  it("renders all four backends, supports refresh=1 and resetting manual path to follow shell", async () => {
    window.history.replaceState({}, "", "/admin");
    const user = userEvent.setup();

    let refreshed = false;
    const { calls } = installMockFetch({
      "/api/admin/runtime-requirements/detect": () => ({
        body: {
          ready: true,
          summary: "就绪",
          backends: [
            {
              backend: "codex",
              displayName: "Codex",
              available: true,
              mode: "manual_config",
              configuredPath: "/opt/custom/codex",
              resolvedPath: "/opt/custom/codex",
              version: "0.170.0",
            },
            {
              backend: "claude",
              displayName: "Claude Code",
              available: true,
              mode: "follow_shell",
              resolvedPath: "/tmp/nvm/bin/claude",
              version: refreshed ? "2.2.0" : "2.1.0",
            },
            {
              backend: "opencode",
              displayName: "OpenCode",
              available: false,
              mode: "follow_shell",
              error: "not found",
            },
            {
              backend: "antigravity",
              displayName: "Antigravity (agy)",
              available: true,
              mode: "follow_shell",
              resolvedPath: "/tmp/bin/agy",
              version: "1.0.0",
            },
          ],
          checks: [],
        },
      }),
      "/api/admin/runtime-requirements/detect?refresh=1": () => {
        refreshed = true;
        return {
          body: {
            ready: true,
            summary: "已刷新",
            backends: [
              {
                backend: "codex",
                displayName: "Codex",
                available: true,
                mode: "manual_config",
                configuredPath: "/opt/custom/codex",
                resolvedPath: "/opt/custom/codex",
                version: "0.170.0",
              },
              {
                backend: "claude",
                displayName: "Claude Code",
                available: true,
                mode: "follow_shell",
                resolvedPath: "/tmp/nvm/bin/claude",
                version: "2.2.0",
              },
              {
                backend: "opencode",
                displayName: "OpenCode",
                available: false,
                mode: "follow_shell",
              },
              {
                backend: "antigravity",
                displayName: "Antigravity (agy)",
                available: true,
                mode: "follow_shell",
                resolvedPath: "/tmp/bin/agy",
                version: "1.0.0",
              },
            ],
            checks: [],
          },
        };
      },
      "/api/admin/runtime-requirements/backends/codex": (call) => {
        const body = JSON.parse(String(call.init?.body ?? "{}"));
        expect(body.binaryPath).toBe("");
        return {
          body: {
            ready: true,
            summary: "已恢复跟随 Shell",
            backends: [
              {
                backend: "codex",
                displayName: "Codex",
                available: true,
                mode: "follow_shell",
                configuredPath: "codex",
                resolvedPath: "/tmp/nvm/bin/codex",
                version: "0.175.0",
              },
            ],
            checks: [],
          },
        };
      },
    });

    render(<RuntimeBackendsSection />);

    expect(await screen.findByText("Codex")).toBeInTheDocument();
    expect(screen.getByText("Claude Code")).toBeInTheDocument();
    expect(screen.getByText("OpenCode")).toBeInTheDocument();
    expect(screen.getByText("Antigravity (agy)")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "刷新环境" }));
    expect(await screen.findByText(/2\.2\.0/)).toBeInTheDocument();
    expect(calls.some((c) => c.path.endsWith("/api/admin/runtime-requirements/detect?refresh=1"))).toBe(true);

    // Reset manual_config path back to follow_shell ("")
    await user.click(screen.getByRole("button", { name: "恢复跟随 Shell" }));
    expect(await screen.findByText("已恢复跟随当前 Shell 环境。")).toBeInTheDocument();
    expect(screen.getByText("/tmp/nvm/bin/codex")).toBeInTheDocument();
  });

  it("blocks upgrade when Option B busy reasons exist", async () => {
    window.history.replaceState({}, "", "/admin");
    const user = userEvent.setup();

    installMockFetch({
      "/api/admin/runtime-requirements/detect": {
        body: {
          ready: true,
          summary: "就绪",
          backends: [
            {
              backend: "claude",
              displayName: "Claude Code",
              available: true,
              mode: "follow_shell",
              resolvedPath: "/tmp/bin/claude",
              version: "2.1.0",
            },
          ],
          checks: [],
        },
      },
      "/api/admin/backends/claude/upgrade/preflight": {
        body: {
          backend: "claude",
          displayName: "Claude",
          currentVersion: "2.1.0",
          commandSummary: "claude update",
          upgradeable: true,
          hasUpdate: true,
          canUpgrade: false,
          blockedReasons: ["会话 inst-1 正在执行对话任务", "AI Team 角色 coder 正在运行中"],
          managedIdleCount: 1,
          teamIdleCount: 0,
        },
      },
    });

    render(<RuntimeBackendsSection />);
    await user.click(await screen.findByRole("button", { name: "检查更新 / 升级" }));

    expect(await screen.findByText("存在正在运行的会话，暂不可升级：")).toBeInTheDocument();
    expect(screen.getByText("会话 inst-1 正在执行对话任务")).toBeInTheDocument();
    expect(screen.getByText("AI Team 角色 coder 正在运行中")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "开始升级" })).toBeDisabled();
  });

  it("keeps external process checkbox unchecked by default, confirms killExternal, and polls until completion", async () => {
    window.history.replaceState({}, "", "/admin");
    const user = userEvent.setup();

    let statusPollCount = 0;
    const { calls } = installMockFetch({
      "/api/admin/runtime-requirements/detect": {
        body: {
          ready: true,
          summary: "就绪",
          backends: [
            {
              backend: "claude",
              displayName: "Claude Code",
              available: true,
              mode: "follow_shell",
              resolvedPath: "/tmp/bin/claude",
              version: "2.1.0",
            },
          ],
          checks: [],
        },
      },
      "/api/admin/runtime-requirements/detect?refresh=1": {
        body: {
          ready: true,
          summary: "就绪",
          backends: [
            {
              backend: "claude",
              displayName: "Claude Code",
              available: true,
              mode: "follow_shell",
              resolvedPath: "/tmp/bin/claude",
              version: "2.2.0",
            },
          ],
          checks: [],
        },
      },
      "/api/admin/backends/claude/upgrade/preflight": {
        body: {
          backend: "claude",
          displayName: "Claude",
          currentVersion: "2.1.0",
          commandSummary: "claude update",
          upgradeable: true,
          hasUpdate: true,
          canUpgrade: true,
          managedIdleCount: 1,
          teamIdleCount: 2,
          externalProcesses: [
            {
              pid: 8821,
              startTime: "2026-11-29T10:00:00Z",
              cmdLine: "claude --chat",
              cwd: "/tmp/proj",
            },
          ],
        },
      },
      "/api/admin/backends/claude/upgrade/start": (call) => {
        const body = JSON.parse(String(call.init?.body ?? "{}"));
        expect(body.killExternal).toBe(true);
        expect(body.externalTargets).toEqual([{ pid: 8821, startTime: "2026-11-29T10:00:00Z" }]);
        return {
          status: 202,
          body: {
            ok: true,
            transaction: {
              id: "claude-upgrade-1",
              backend: "claude",
              stage: "upgrading",
              message: "正在执行 Claude 升级...",
              stoppedManagedCount: 1,
              stoppedTeamCount: 2,
              killedExternalCount: 1,
              startedAt: "2026-11-29T10:05:00Z",
            },
          },
        };
      },
      "/api/admin/backends/upgrade/status": () => {
        statusPollCount += 1;
        if (statusPollCount === 1) {
          return { body: { active: null, last: null } };
        }
        return {
          body: {
            active: null,
            last: {
              id: "claude-upgrade-1",
              backend: "claude",
              stage: "succeeded",
              beforeVersion: "2.1.0",
              afterVersion: "2.2.0",
              stoppedManagedCount: 1,
              stoppedTeamCount: 2,
              killedExternalCount: 1,
              outputTail: "updated claude cleanly",
              startedAt: "2026-11-29T10:05:00Z",
              finishedAt: "2026-11-29T10:05:05Z",
            },
          },
        };
      },
    });

    render(<RuntimeBackendsSection />);
    await user.click(await screen.findByRole("button", { name: "检查更新 / 升级" }));

    const checkbox = await screen.findByRole("checkbox", {
      name: /同时结束以上外部进程/,
    });
    expect(checkbox).not.toBeChecked();

    await user.click(checkbox);
    expect(checkbox).toBeChecked();

    await user.click(screen.getByRole("button", { name: "开始升级" }));

    await waitFor(
      () => {
        expect(screen.getByText(/升级完成/)).toBeInTheDocument();
      },
      { timeout: 4000 },
    );
    expect(screen.getByText(/2\.1\.0 → 2\.2\.0/)).toBeInTheDocument();
    expect(calls.some((c) => c.path.endsWith("/api/admin/runtime-requirements/detect?refresh=1"))).toBe(true);
  });

  it("renders stale configured path warning with one-click reset, envKey badge, and no-op upgrade clarity", async () => {
    window.history.replaceState({}, "", "/admin");
    const user = userEvent.setup();

    const { calls } = installMockFetch({
      "/api/admin/runtime-requirements/detect": () => ({
        body: {
          ready: true,
          summary: "就绪",
          backends: [
            {
              backend: "codex",
              displayName: "Codex",
              available: true,
              mode: "manual_config",
              configuredPath: "/old/nvm/bin/codex",
              staleConfiguredPath: "/old/nvm/bin/codex",
              resolvedPath: "/opt/homebrew/bin/codex",
              warning: "Configured wrapper.codexRealBinary (/old/nvm/bin/codex) does not exist; using /opt/homebrew/bin/codex (user_shell_path) instead.",
              version: "0.175.0",
            },
            {
              backend: "claude",
              displayName: "Claude Code",
              available: true,
              mode: "env_override",
              envKey: "CLAUDE_BIN",
              resolvedPath: "/custom/claude",
              version: "2.1.0",
            },
          ],
          checks: [],
        },
      }),
      "/api/admin/backends/upgrade/status": () => ({
        body: {
          active: null,
          last: {
            id: "codex-upgrade-noop",
            backend: "codex",
            stage: "succeeded",
            beforeVersion: "0.175.0",
            afterVersion: "0.175.0",
            changed: false,
            stoppedManagedCount: 0,
            stoppedTeamCount: 0,
            killedExternalCount: 0,
            startedAt: "2026-11-29T10:10:00Z",
            finishedAt: "2026-11-29T10:10:02Z",
          },
        },
      }),
      "/api/admin/runtime-requirements/backends/codex": (call) => {
        const body = JSON.parse(String(call.init?.body ?? "{}"));
        expect(body.binaryPath).toBe("");
        return {
          body: {
            ready: true,
            summary: "就绪",
            backends: [
              {
                backend: "codex",
                displayName: "Codex",
                available: true,
                mode: "follow_shell",
                configuredPath: "codex",
                resolvedPath: "/opt/homebrew/bin/codex",
                version: "0.175.0",
              },
            ],
            checks: [],
          },
        };
      },
    });

    render(<RuntimeBackendsSection />);

    expect(await screen.findByText(/Configured wrapper\.codexRealBinary/)).toBeInTheDocument();
    expect(screen.getByText(/环境变量覆盖 \(CLAUDE_BIN\)/)).toBeInTheDocument();
    expect(screen.getByText(/当前已是最新版本 0\.175\.0（未发生版本变更）/)).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "清除失效路径并恢复跟随 Shell" }));
    expect(await screen.findByText("已恢复跟随当前 Shell 环境。")).toBeInTheDocument();
    expect(calls.some((c) => c.path === "/api/admin/runtime-requirements/backends/codex" && c.method === "PUT")).toBe(true);
  });
});
