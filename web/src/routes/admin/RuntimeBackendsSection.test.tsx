import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import { installMockFetch } from "../../test/http";
import { RuntimeBackendsSection } from "./RuntimeBackendsSection";

describe("RuntimeBackendsSection", () => {
  it("renders backends, supports refresh=1 and resetting manual path to follow shell", async () => {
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

    expect(await screen.findByText("运行环境与 CLI 版本")).toBeInTheDocument();
    expect(screen.getByText("Codex")).toBeInTheDocument();
    expect(screen.getByText("Claude Code")).toBeInTheDocument();
    expect(screen.getByText("OpenCode")).toBeInTheDocument();
    expect(screen.getByText("Antigravity (agy)")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "刷新检测" }));
    expect(await screen.findByText(/2\.2\.0/)).toBeInTheDocument();
    expect(calls.some((c) => c.path.endsWith("/api/admin/runtime-requirements/detect?refresh=1"))).toBe(true);

    // Reset manual_config path back to follow_shell ("")
    await user.click(screen.getByRole("button", { name: "恢复跟随 Shell" }));
    expect(await screen.findByText("已恢复跟随当前 Shell 环境。")).toBeInTheDocument();
    expect(screen.getByText("/tmp/nvm/bin/codex")).toBeInTheDocument();
  });

  it("renders managed_daemon source, stale instance counts, updateHint, and reloads idle instances", async () => {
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
              mode: "follow_shell",
              source: "managed_daemon",
              resolvedPath: "/tmp/.codex/packages/app-server-daemon/current/codex",
              version: "0.177.3",
              runningManagedCount: 3,
              staleIdleCount: 2,
              staleBusyCount: 1,
              updateHint: "使用官方客户端自动更新、Homebrew 或 npm i -g @openai/codex 升级后，系统会自动识别新版本并轮换空闲实例。",
            },
          ],
          checks: [],
        },
      }),
      "/api/admin/runtime-requirements/reload": () => ({
        body: {
          reload: {
            reloadedManagedCount: 1,
            reloadedTeamCount: 1,
            deferredBusyCount: 1,
          },
          detect: {
            ready: true,
            summary: "就绪",
            backends: [
              {
                backend: "codex",
                displayName: "Codex",
                available: true,
                mode: "follow_shell",
                source: "managed_daemon",
                resolvedPath: "/tmp/.codex/packages/app-server-daemon/current/codex",
                version: "0.177.3",
                runningManagedCount: 1,
                staleIdleCount: 0,
                staleBusyCount: 1,
                updateHint: "使用官方客户端自动更新、Homebrew 或 npm i -g @openai/codex 升级后，系统会自动识别新版本并轮换空闲实例。",
              },
            ],
            checks: [],
          },
        },
      }),
    });

    render(<RuntimeBackendsSection />);

    expect(await screen.findByText("Codex 自动更新托管包")).toBeInTheDocument();
    expect(screen.getByText("待轮换空闲实例 2")).toBeInTheDocument();
    expect(screen.getByText("繁忙暂缓实例 1")).toBeInTheDocument();
    expect(screen.getByText(/系统会自动识别新版本并轮换空闲实例/)).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "重载空闲实例" }));

    expect(await screen.findByText("已重载 2 个空闲实例，另有 1 个繁忙实例待空闲后切换。")).toBeInTheDocument();
    expect(screen.queryByText("待轮换空闲实例 2")).not.toBeInTheDocument();
    expect(screen.getByText("繁忙暂缓实例 1")).toBeInTheDocument();
    expect(calls.some((c) => c.path === "/api/admin/runtime-requirements/reload" && c.method === "POST")).toBe(true);
  });

  it("renders stale configured path warning with one-click reset and envKey badge", async () => {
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

    await user.click(screen.getByRole("button", { name: "清除失效路径并恢复跟随 Shell" }));
    expect(await screen.findByText("已恢复跟随当前 Shell 环境。")).toBeInTheDocument();
    expect(calls.some((c) => c.path === "/api/admin/runtime-requirements/backends/codex" && c.method === "PUT")).toBe(true);
  });

  it("renders codex-live shared daemon status without binary path editor", async () => {
    installMockFetch({
      "/api/admin/runtime-requirements/detect": () => ({
        body: {
          ready: true,
          summary: "就绪",
          backends: [
            {
              backend: "codex",
              displayName: "Codex",
              available: true,
              mode: "follow_shell",
              resolvedPath: "/usr/local/bin/codex",
              version: "0.177.3",
            },
            {
              backend: "codex-live",
              displayName: "Codex Live",
              available: true,
              mode: "shared_daemon",
              source: "codex_daemon",
              resolvedPath: "/tmp/codex-live.sock",
              version: "0.177.3",
            },
          ],
          checks: [],
        },
      }),
    });

    render(<RuntimeBackendsSection />);

    expect(await screen.findByText("Codex Live")).toBeInTheDocument();
    expect(screen.getByText("共享 Daemon")).toBeInTheDocument();
    expect(screen.getByText("本地 Codex Daemon")).toBeInTheDocument();
    expect(screen.getByText(/Socket 路径：/)).toBeInTheDocument();
    // Only the single binary-backed `codex` row should render a path edit button.
    expect(screen.getAllByRole("button", { name: "自定义路径" })).toHaveLength(1);
  });
});
