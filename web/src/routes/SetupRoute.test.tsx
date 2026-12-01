import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
const { navigateToLocalPathMock } = vi.hoisted(() => ({
  navigateToLocalPathMock: vi.fn(),
}));

vi.mock("../lib/navigation", () => ({
  navigateToLocalPath: navigateToLocalPathMock,
}));

import { SetupRoute } from "./SetupRoute";
import {
  makeApp,
  makeBootstrap,
  makeOnboardingStage,
  makeOnboardingWorkflow,
  makeRuntimeRequirementsDetect,
} from "../test/fixtures";
import { installMockFetch } from "../test/http";

describe("SetupRoute", () => {
  afterEach(() => {
    vi.useRealTimers();
    navigateToLocalPathMock.mockReset();
  });

  it("keeps local API requests dot-relative when mounted under a prefixed path", async () => {
    window.history.replaceState({}, "", "/g/demo/setup");

    const { calls } = installMockFetch({
      "/g/demo/api/setup/bootstrap-state": {
        body: makeBootstrap({ admin: { setupURL: "/g/demo/setup" } }),
      },
      "/g/demo/api/setup/onboarding/workflow": {
        body: buildConnectWorkflow([]),
      },
      "/g/demo/api/setup/feishu/onboarding/sessions": {
        status: 201,
        body: {
          session: {
            id: "session-1",
            status: "pending",
            qrCodeDataUrl: "data:image/png;base64,abc",
          },
        },
      },
    });

    render(<SetupRoute />);

    expect(await screen.findByText("Codex Remote")).toBeInTheDocument();
    expect(await screen.findByRole("heading", { name: "连接飞书机器人" })).toBeInTheDocument();
    expect(screen.queryByText("当前还不能完成设置")).not.toBeInTheDocument();
    expect(screen.queryByText("环境正常")).not.toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: "本机集成" })).not.toBeInTheDocument();
    expect(document.title).toBe("Codex Remote Feishu v1.7.0 安装程序");
    await waitFor(() => {
      expect(
        calls.some((call) => call.path === "/g/demo/api/setup/feishu/onboarding/sessions"),
      ).toBe(true);
    });
    expect(calls.length).toBeGreaterThan(0);
    expect(calls.every((call) => call.rawURL.startsWith("./"))).toBe(true);
  });

  it("renders only the active setup stage instead of completed or future stage cards", async () => {
    window.history.replaceState({}, "", "/setup");
    const app = makeApp({
      id: "bot-manual",
      name: "团队机器人",
      appId: "cli_manual",
      verifiedAt: "2026-04-25T08:10:00Z",
    });

    installMockFetch({
      "/api/setup/bootstrap-state": { body: makeBootstrap() },
      "/api/setup/onboarding/workflow": {
        body: buildAutoConfigWorkflow(app, {
          status: "apply_required",
          summary: "存在尚未补齐的飞书配置差异。",
          stageStatus: "pending",
          allowedActions: ["apply", "retry", "defer"],
        }),
      },
    });

    render(<SetupRoute />);

    expect(await screen.findByRole("heading", { name: "配置飞书机器人" })).toBeInTheDocument();
    expect(screen.queryByText("当前还不能完成设置")).not.toBeInTheDocument();
    expect(screen.queryByText("还需要你手动处理")).not.toBeInTheDocument();
    expect(screen.queryByText("环境正常")).not.toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: "准备环境" })).not.toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: "本机集成" })).not.toBeInTheDocument();
    expect(screen.getByText("权限 im:message:send_as_bot")).toBeInTheDocument();
    expect(screen.getByText(/机器人可能无法主动回消息/)).toBeInTheDocument();
    expect(screen.queryByText("这些问题不会阻塞设置，但会影响部分能力。")).not.toBeInTheDocument();
    expect(screen.queryByText("需要在飞书开放平台补齐对应权限后才能继续。")).not.toBeInTheDocument();
  });

  it("shows the existing continue action when auto configuration is complete", async () => {
    window.history.replaceState({}, "", "/setup");
    const user = userEvent.setup();
    const app = makeApp({
      id: "bot-configured",
      name: "团队机器人",
      appId: "cli_configured",
      verifiedAt: "2026-04-25T08:10:00Z",
    });

    installMockFetch({
      "/api/setup/bootstrap-state": { body: makeBootstrap() },
      "/api/setup/onboarding/workflow": {
        body: buildAutoConfigWorkflow(app, {
          status: "clean",
          summary: "飞书应用配置已收敛。",
          stageStatus: "complete",
          allowedActions: ["retry"],
        }),
      },
    });

    render(<SetupRoute />);

    expect(await screen.findByText("飞书应用配置已收敛。")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "继续" }));
    expect(await screen.findByRole("heading", { name: "确认机器人菜单" })).toBeInTheDocument();
  });

  it("copies the raw name for missing scopes, events, and callbacks", async () => {
    window.history.replaceState({}, "", "/setup");
    const user = userEvent.setup();
    const originalClipboard = navigator.clipboard;
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: { writeText },
    });
    const app = makeApp({
      id: "bot-missing-items",
      name: "团队机器人",
      appId: "cli_missing_items",
      consoleLinks: {
        auth: "https://open.feishu.cn/app/cli_missing_items/auth",
        events: "https://open.feishu.cn/app/cli_missing_items/event?tab=event",
        callback: "https://open.feishu.cn/app/cli_missing_items/event?tab=callback",
        bot: "https://open.feishu.cn/app/cli_missing_items/bot",
      },
      verifiedAt: "2026-04-25T08:10:00Z",
    });
    const workflow = buildAutoConfigWorkflow(app, {
      status: "apply_required",
      summary: "存在尚未补齐的飞书配置差异。",
      stageStatus: "pending",
      allowedActions: ["retry"],
    });
    workflow.app!.autoConfig.plan!.blockingRequirements = [
      {
        kind: "scope",
        key: "im:message.group_msg",
        scopeType: "tenant",
        required: true,
        present: false,
      },
      {
        kind: "event",
        key: "im.message.receive_v1",
        required: true,
        present: false,
      },
      {
        kind: "callback",
        key: "card.action.trigger",
        required: true,
        present: false,
      },
    ];

    installMockFetch({
      "/api/setup/bootstrap-state": { body: makeBootstrap() },
      "/api/setup/onboarding/workflow": { body: workflow },
    });

    render(<SetupRoute />);

    expect(await screen.findByRole("button", { name: "复制权限 im:message.group_msg" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "复制事件 im.message.receive_v1" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "复制回调 card.action.trigger" })).toBeInTheDocument();
    const scopeRow = screen.getByText("权限 im:message.group_msg").closest("li");
    const eventRow = screen.getByText("事件 im.message.receive_v1").closest("li");
    const callbackRow = screen.getByText("回调 card.action.trigger").closest("li");
    expect(scopeRow).not.toBeNull();
    expect(eventRow).not.toBeNull();
    expect(callbackRow).not.toBeNull();
    const scopeConsoleLink = within(scopeRow!).getByRole("link", { name: "去后台配置" });
    const eventConsoleLink = within(eventRow!).getByRole("link", { name: "去后台配置" });
    const callbackConsoleLink = within(callbackRow!).getByRole("link", { name: "去后台配置" });
    expect(scopeConsoleLink).toHaveAttribute(
      "href",
      "https://open.feishu.cn/app/cli_missing_items/auth",
    );
    expect(eventConsoleLink).toHaveAttribute(
      "href",
      "https://open.feishu.cn/app/cli_missing_items/event?tab=event",
    );
    expect(callbackConsoleLink).toHaveAttribute(
      "href",
      "https://open.feishu.cn/app/cli_missing_items/event?tab=callback",
    );
    expect(scopeConsoleLink.closest(".requirement-name-row")).toBeNull();
    expect(scopeConsoleLink.closest(".requirement-action")).not.toBeNull();

    await user.click(screen.getByRole("button", { name: "复制权限 im:message.group_msg" }));
    expect(writeText).toHaveBeenCalledWith("im:message.group_msg");
    expect(await screen.findByText("权限 im:message.group_msg 已复制。")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "复制事件 im.message.receive_v1" }));
    await user.click(screen.getByRole("button", { name: "复制回调 card.action.trigger" }));
    expect(writeText).toHaveBeenNthCalledWith(2, "im.message.receive_v1");
    expect(writeText).toHaveBeenNthCalledWith(3, "card.action.trigger");

    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: originalClipboard,
    });
  });

  it("connects manually and shows missing scopes with a copyable import JSON without auto-fill", async () => {
    window.history.replaceState({}, "", "/setup");
    const user = userEvent.setup();

    let workflowState = buildConnectWorkflow([]);
    let appCreated = false;
    const app = makeApp({
      id: "bot-manual",
      name: "团队机器人",
      appId: "cli_manual",
      verifiedAt: "2026-04-25T08:10:00Z",
    });

    installMockFetch({
      "/api/setup/bootstrap-state": { body: makeBootstrap() },
      "/api/setup/onboarding/workflow": () => ({ body: workflowState }),
      "/api/setup/onboarding/workflow?app=bot-manual": () => ({ body: workflowState }),
      "/api/setup/feishu/onboarding/sessions": {
        status: 201,
        body: {
          session: {
            id: "session-1",
            status: "pending",
            qrCodeDataUrl: "data:image/png;base64,abc",
          },
        },
      },
      "/api/setup/feishu/apps": (call) => {
        if (call.method === "POST") {
          appCreated = true;
          return {
            status: 201,
            body: { app },
          };
        }
        return { body: { apps: appCreated ? [app] : [] } };
      },
      "/api/setup/feishu/apps/bot-manual/verify": () => {
        workflowState = buildAutoConfigWorkflow(app, {
          status: "apply_required",
          summary: "存在尚未补齐的飞书配置差异。",
          stageStatus: "pending",
          allowedActions: ["apply", "retry", "defer"],
          missingScopes: [{ scope: "im:message", scopeType: "tenant" }],
        });
        return {
          body: {
            app,
            result: { connected: true, duration: 1_000_000_000 },
          },
        };
      },
    });

    render(<SetupRoute />);

    expect(await screen.findByRole("heading", { name: "连接飞书机器人" })).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "手动输入" }));
    await user.type(screen.getByLabelText("机器人名称（可选）"), "团队机器人");
    await user.type(screen.getByLabelText("App ID"), "cli_manual");
    await user.type(screen.getByLabelText("App Secret"), "secret_manual");
    await user.click(screen.getByRole("button", { name: "验证并继续" }));

    expect(await screen.findByRole("heading", { name: "配置飞书机器人" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "自动补齐" })).not.toBeInTheDocument();
    expect(screen.getByText("权限 im:message")).toBeInTheDocument();
    expect(screen.getByLabelText("全量权限导入 JSON")).toHaveValue(
      JSON.stringify(
        { scopes: { tenant: ["im:message"], user: [] } },
        null,
        2,
      ),
    );
    expect(screen.getByRole("button", { name: "复制全量权限 JSON" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "重新检查" })).toBeInTheDocument();
  });

  it("allows deferring optional auto-config work and continues to menu", async () => {
    window.history.replaceState({}, "", "/setup");
    const user = userEvent.setup();

    const app = makeApp({
      id: "bot-manual",
      name: "团队机器人",
      appId: "cli_manual",
      verifiedAt: "2026-04-25T08:10:00Z",
    });
    let workflowState = buildAutoConfigWorkflow(app, {
      status: "apply_required",
      summary: "存在尚未补齐的飞书配置差异。",
      stageStatus: "pending",
      allowedActions: ["apply", "retry", "defer"],
    });

    const { calls } = installMockFetch({
      "/api/setup/bootstrap-state": { body: makeBootstrap() },
      "/api/setup/onboarding/workflow": { body: workflowState },
      "/api/setup/onboarding/workflow?app=bot-manual": () => ({ body: workflowState }),
      "/api/setup/feishu/apps/bot-manual/onboarding-auto-config/defer": () => {
        workflowState = buildMenuWorkflow(app);
        return { status: 204 };
      },
    });

    render(<SetupRoute />);

    expect(await screen.findByRole("heading", { name: "配置飞书机器人" })).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "先按降级继续" }));

    await waitFor(() => {
      expect(
        calls.some(
          (call) =>
            call.path === "/api/setup/feishu/apps/bot-manual/onboarding-auto-config/defer" &&
            call.method === "POST",
        ),
      ).toBe(true);
    });
    expect(await screen.findByRole("heading", { name: "确认机器人菜单" })).toBeInTheDocument();
  });

  it("shows autostart warning and hides enable action when apply is unavailable", async () => {
    window.history.replaceState({}, "", "/setup");

    installMockFetch({
      "/api/setup/bootstrap-state": { body: makeBootstrap() },
      "/api/setup/onboarding/workflow": {
        body: makeOnboardingWorkflow({
          currentStage: "autostart",
          app: {
            autoConfig: {
              status: "complete",
              summary: "飞书应用配置已收敛。",
              allowedActions: [],
            },
            menu: {
              status: "complete",
              summary: "你已确认机器人菜单配置完成。",
              blocking: false,
              allowedActions: [],
            },
          },
          autostart: {
            allowedActions: [],
            autostart: {
              canApply: false,
              warning: "自动启动状态暂时不可写。",
              lingerHint: "稍后可以在管理页重试。",
            },
          },
        }),
      },
    });

    render(<SetupRoute />);

    expect(await screen.findByRole("heading", { name: "本机集成" })).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "自动运行" })).toBeInTheDocument();
    expect(screen.getByText("自动启动状态暂时不可写。")).toBeInTheDocument();
    expect(screen.getByText("稍后可以在管理页重试。")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "启用自动启动" })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "完成本机集成" })).toBeInTheDocument();
  });

  it("completes machine integration with one button after marking reviewed", async () => {
    window.history.replaceState({}, "", "/setup");
    const user = userEvent.setup();
    const workflowState = makeOnboardingWorkflow({
      currentStage: "autostart",
      autostart: {
        status: "pending",
        summary: "自动启动状态暂不可用。",
        allowedActions: ["apply"],
      },
    });

    const { calls } = installMockFetch({
      "/api/setup/bootstrap-state": { body: makeBootstrap() },
      "/api/setup/onboarding/workflow": () => ({ body: workflowState }),
      "/api/setup/onboarding/machine-integration/complete": {
        status: 204,
        body: {},
      },
    });

    render(<SetupRoute />);

    expect(await screen.findByRole("heading", { name: "本机集成" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "稍后处理自动运行" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "留到 SSH 目标机处理" })).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "完成本机集成" }));

    expect(await screen.findByRole("heading", { name: "欢迎使用" })).toBeInTheDocument();
    expect(
      calls.some((call) => call.path.endsWith("/api/setup/onboarding/machine-integration/complete")),
    ).toBe(true);
  });

  it("offers autostart controls without exposing the retired VS Code integration", async () => {
    window.history.replaceState({}, "", "/setup");
    const user = userEvent.setup();

    const { calls } = installMockFetch({
      "/api/setup/bootstrap-state": { body: makeBootstrap() },
      "/api/setup/onboarding/workflow": {
        body: {
          ...makeOnboardingWorkflow({
            currentStage: "autostart",
            autostart: {
              status: "complete",
              summary: "自动启动已启用。",
              allowedActions: ["disable"],
              autostart: { supported: true, canApply: true, enabled: true },
            },
          }),
          vscode: {
            status: "complete",
            summary: "VS Code 集成已启用。",
            allowedActions: ["disable"],
          },
        },
      },
      "/api/setup/autostart/disable": { status: 200, body: { supported: true, enabled: false } },
    });

    render(<SetupRoute />);

    expect(await screen.findByRole("button", { name: "关闭自动启动" })).toBeInTheDocument();
    expect(screen.queryByText("VS Code 集成已启用。")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "关闭 VS Code 集成" })).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "关闭自动启动" }));
    expect(
      calls.some((call) => call.path.endsWith("/api/setup/autostart/disable")),
    ).toBe(true);
  });

  it("uses objective machine state for enable actions without recording a decision", async () => {
    window.history.replaceState({}, "", "/setup");
    const user = userEvent.setup();

    const { calls } = installMockFetch({
      "/api/setup/bootstrap-state": { body: makeBootstrap() },
      "/api/setup/onboarding/workflow": {
        body: makeOnboardingWorkflow({
          currentStage: "autostart",
          autostart: {
            status: "complete",
            summary: "自动启动未启用。",
            allowedActions: ["apply"],
            autostart: {
              supported: true,
              canApply: true,
              enabled: false,
            },
          },
        }),
      },
      "/api/setup/autostart/apply": {
        status: 200,
        body: { supported: true, enabled: true },
      },
    });

    render(<SetupRoute />);

    expect(await screen.findByRole("button", { name: "启用自动启动" })).toBeInTheDocument();
    expect(screen.getByText("自动启动未启用。")).toBeInTheDocument();
    expect(screen.queryByText(/决策|处理结果/)).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "启用自动启动" }));

    expect(calls.some((call) => call.path.endsWith("/api/setup/autostart/apply"))).toBe(true);
    expect(
      calls.some((call) => call.path.includes("/api/setup/onboarding/machine-decisions/")),
    ).toBe(false);
  });

  it("completes machine integration after marking reviewed", async () => {
    window.history.replaceState({}, "", "/setup");
    const user = userEvent.setup();

    const { calls } = installMockFetch({
      "/api/setup/bootstrap-state": { body: makeBootstrap() },
      "/api/setup/onboarding/workflow": {
        body: makeOnboardingWorkflow({
          currentStage: "autostart",
          autostart: {
            status: "complete",
            summary: "自动启动未启用。",
            allowedActions: ["apply"],
            autostart: { supported: true, enabled: false, canApply: true },
          },
        }),
      },
      "/api/setup/onboarding/machine-integration/complete": {
        status: 204,
        body: {},
      },
    });

    render(<SetupRoute />);

    await user.click(await screen.findByRole("button", { name: "完成本机集成" }));

    expect(await screen.findByRole("heading", { name: "欢迎使用" })).toBeInTheDocument();
    expect(
      calls.some((call) => call.path.endsWith("/api/setup/onboarding/machine-integration/complete")),
    ).toBe(true);
  });

  it("keeps machine integration open when complete call fails", async () => {
    window.history.replaceState({}, "", "/setup");
    const user = userEvent.setup();

    installMockFetch({
      "/api/setup/bootstrap-state": { body: makeBootstrap() },
      "/api/setup/onboarding/workflow": {
        body: makeOnboardingWorkflow({
          currentStage: "autostart",
          autostart: {
            status: "complete",
            summary: "自动启动未启用。",
            allowedActions: ["apply"],
            autostart: { supported: true, enabled: false, canApply: true },
          },
        }),
      },
      "/api/setup/onboarding/machine-integration/complete": {
        status: 500,
        body: {},
      },
    });

    render(<SetupRoute />);

    await user.click(await screen.findByRole("button", { name: "完成本机集成" }));

    expect(await screen.findByRole("heading", { name: "本机集成" })).toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: "欢迎使用" })).not.toBeInTheDocument();
    expect(screen.getByText("当前还不能完成本机集成，请稍后重试。")).toBeInTheDocument();
  });

  it("starts qr onboarding automatically, polls every 5 seconds, and advances to auto-config", async () => {
    window.history.replaceState({}, "", "/setup");
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      let workflowState = buildConnectWorkflow([]);
      const app = makeApp({
        id: "bot-qr",
        name: "扫码机器人",
        appId: "cli_qr",
        verifiedAt: "2026-04-25T08:20:00Z",
      });

      const { calls } = installMockFetch({
        "/api/setup/bootstrap-state": { body: makeBootstrap() },
        "/api/setup/onboarding/workflow": () => ({ body: workflowState }),
        "/api/setup/onboarding/workflow?app=bot-qr": () => ({ body: workflowState }),
        "/api/setup/feishu/onboarding/sessions": {
          status: 201,
          body: {
            session: {
              id: "session-qr",
              status: "pending",
              qrCodeDataUrl: "data:image/png;base64,abc",
            },
          },
        },
        "/api/setup/feishu/onboarding/sessions/session-qr": {
          body: {
            session: {
              id: "session-qr",
              status: "ready",
              qrCodeDataUrl: "data:image/png;base64,abc",
              appId: "cli_qr",
              displayName: "扫码机器人",
            },
          },
        },
        "/api/setup/feishu/onboarding/sessions/session-qr/complete": () => {
          workflowState = buildAutoConfigWorkflow(app, {
            status: "apply_required",
            summary: "存在尚未补齐的飞书配置差异。",
            stageStatus: "pending",
            allowedActions: ["apply", "retry", "defer"],
            missingScopes: [{ scope: "im:message", scopeType: "tenant" }],
          });
          return {
            body: {
              app,
              result: { connected: true, duration: 1_000_000_000 },
              autoConfig: {
                plan: workflowState.app?.autoConfig.plan,
              },
              session: {
                id: "session-qr",
                status: "completed",
                appId: "cli_qr",
                displayName: "扫码机器人",
              },
            },
          };
        },
      });

      render(<SetupRoute />);

      expect(await screen.findByRole("heading", { name: "连接飞书机器人" })).toBeInTheDocument();
      await waitFor(() => {
        expect(
          calls.some((call) => call.path === "/api/setup/feishu/onboarding/sessions"),
        ).toBe(true);
      });
      await vi.advanceTimersByTimeAsync(5_000);

      expect(
        await screen.findByRole("heading", { name: "配置飞书机器人" }),
      ).toBeInTheDocument();
      expect(
        await screen.findByText("存在尚未补齐的飞书配置差异。"),
      ).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "先按降级继续" })).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "复制全量权限 JSON" })).toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "自动补齐" })).not.toBeInTheDocument();
      vi.useRealTimers();
      await userEvent.setup().click(screen.getByRole("button", { name: "重新检查" }));
      expect(
        await screen.findByText("已重新检查，仍有飞书配置差异需要处理。"),
      ).toBeInTheDocument();
      expect(screen.getByText(/^最近检查：/)).toBeInTheDocument();
      expect(
        calls.filter((call) => call.path.startsWith("/api/setup/onboarding/workflow")).length,
      ).toBeGreaterThan(1);
    } finally {
      vi.useRealTimers();
    }
  });

  it("summarizes blocking backend failures with user-facing setup actions", async () => {
    window.history.replaceState({}, "", "/setup");

    installMockFetch({
      "/api/setup/bootstrap-state": { body: makeBootstrap() },
      "/api/setup/onboarding/workflow": {
        body: makeOnboardingWorkflow({
          currentStage: "runtime_requirements",
          runtimeRequirements: makeRuntimeRequirementsDetect({
            ready: false,
            summary: "当前机器还不满足基础运行条件，请先保证 Claude 或 Codex 至少一个可用。",
            checks: [
              {
                id: "headless_launcher",
                title: "服务启动器",
                status: "pass",
                summary: "当前服务已经有可用的 codex-remote 启动器。",
              },
              {
                id: "real_codex_binary",
                title: "Codex 可执行文件",
                status: "fail",
                summary: "当前服务环境下无法解析 Codex 可执行文件。",
              },
              {
                id: "claude_binary",
                title: "Claude 可执行文件",
                status: "fail",
                summary: "当前服务环境下无法解析 Claude 可执行文件。",
              },
            ],
          }),
          app: null,
          stages: [
            makeOnboardingStage({
              id: "runtime_requirements",
              title: "环境检查",
              status: "blocked",
              summary: "当前机器还不满足基础运行条件，请先保证 Claude、Codex、OpenCode 或 Antigravity 至少一个可用。",
              blocking: true,
              allowedActions: ["retry"],
            }),
            makeOnboardingStage({
              id: "connect",
              title: "飞书连接",
              status: "blocked",
              summary: "还没有接入可用的飞书应用。",
              blocking: true,
            }),
          ],
        }),
      },
    });

    render(<SetupRoute />);

    expect(await screen.findByText("当前需要处理")).toBeInTheDocument();
    expect(screen.getByText("对话后端")).toBeInTheDocument();
    expect(screen.getByText("请先保证 Claude、Codex、OpenCode、Antigravity 或 DeepSeek Harness 至少一个可用。")).toBeInTheDocument();
    expect(screen.queryByText("Codex 可执行文件")).not.toBeInTheDocument();
    expect(screen.queryByText("当前服务环境下无法解析 Codex 可执行文件。")).not.toBeInTheDocument();
  });

  it("refreshes workflow with refresh=1 on retry and shows non-blocking stale-path warnings", async () => {
    window.history.replaceState({}, "", "/setup");
    const user = userEvent.setup();

    let retried = false;
    const { calls } = installMockFetch({
      "/api/setup/bootstrap-state": { body: makeBootstrap() },
      "/api/setup/onboarding/workflow": (call) => {
        if (call.path.includes("refresh=1")) {
          retried = true;
        }
        return {
          body: makeOnboardingWorkflow({
            currentStage: "runtime_requirements",
            runtimeRequirements: makeRuntimeRequirementsDetect({
              ready: retried,
              summary: retried
                ? "当前机器已满足基础运行条件，但仍有需要注意的配置风险。"
                : "当前机器还不满足基础运行条件。",
              backends: retried
                ? [
                    {
                      backend: "codex",
                      displayName: "Codex",
                      available: true,
                      mode: "manual_config",
                      staleConfiguredPath: "/old/codex",
                      resolvedPath: "/usr/local/bin/codex",
                      warning: "Configured wrapper.codexRealBinary (/old/codex) does not exist; using /usr/local/bin/codex instead.",
                    },
                  ]
                : [],
              checks: retried
                ? [
                    {
                      id: "codex_stale_path",
                      title: "Codex 手动路径已失效",
                      status: "warn",
                      summary: "Configured wrapper.codexRealBinary (/old/codex) does not exist; using /usr/local/bin/codex instead.",
                    },
                  ]
                : [
                    {
                      id: "real_codex_binary",
                      title: "Codex 可执行文件",
                      status: "fail",
                      summary: "当前服务环境下无法解析 Codex 可执行文件。",
                    },
                  ],
            }),
            app: null,
          }),
        };
      },
    });

    render(<SetupRoute />);

    await user.click(await screen.findByRole("button", { name: "重新检查" }));

    expect(calls.some((c) => c.path === "/api/setup/onboarding/workflow?refresh=1")).toBe(true);
    expect(await screen.findByText("环境正常")).toBeInTheDocument();
    expect(screen.getByText(/存在可恢复的配置提醒/)).toBeInTheDocument();
    expect(screen.getByText(/Configured wrapper\.codexRealBinary/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "继续" })).toBeEnabled();
  });

  it("posts setup complete from the done step", async () => {
    window.history.replaceState({}, "", "/setup");
    const user = userEvent.setup();

    const { calls } = installMockFetch({
      "/api/setup/bootstrap-state": { body: makeBootstrap() },
      "/api/setup/onboarding/workflow": {
        body: makeOnboardingWorkflow({
          currentStage: "done",
          completion: {
            setupRequired: false,
            canComplete: true,
            summary: "当前 setup 已可完成。",
          },
          app: {
            app: { verifiedAt: "2026-04-25T08:10:00Z" },
            autoConfig: {
              ...makeOnboardingStage({
                id: "auto_config",
                title: "飞书自动配置",
                status: "complete",
                summary: "飞书应用配置已收敛。",
              }),
              plan: {
                status: "clean",
                summary: "飞书应用配置已收敛。",
                current: {},
                target: {
                  scopeRequirements: [],
                  events: [],
                  callbacks: [],
                  policy: {
                    eventSubscriptionType: "long_polling",
                    eventRequestUrl: "",
                    callbackType: "long_polling",
                    callbackRequestUrl: "",
                    messageCardCallbackUrl: "",
                    encryptionKeyRequired: false,
                    verificationTokenRequired: false,
                    botEnabled: true,
                    mobileDefaultAbility: "messages",
                    pcDefaultAbility: "messages",
                  },
                },
                diff: {
                  configPatchRequired: false,
                  abilityPatchRequired: false,
                  missingScopes: [],
                  extraScopes: [],
                  missingEvents: [],
                  extraEvents: [],
                  missingCallbacks: [],
                  extraCallbacks: [],
                  callbackTypeMismatch: false,
                  callbackRequestUrlMismatch: false,
                  publishRequired: false,
                },
                publish: {
                  needsPublish: false,
                  awaitingReview: false,
                },
                blockingRequirements: [],
                degradableRequirements: [],
              },
            },
            menu: makeOnboardingStage({
              id: "menu",
              title: "菜单确认",
              status: "complete",
              summary: "你已确认机器人菜单配置完成。",
            }),
          },
          stages: [
            makeOnboardingStage({
              id: "runtime_requirements",
              title: "环境检查",
              status: "complete",
              summary: "当前机器已满足基础运行条件。",
              blocking: false,
            }),
            makeOnboardingStage({
              id: "connect",
              title: "飞书连接",
              status: "complete",
              summary: "当前飞书应用连接验证已通过。",
              blocking: false,
            }),
            makeOnboardingStage({
              id: "auto_config",
              title: "飞书自动配置",
              status: "complete",
              summary: "飞书应用配置已收敛。",
              blocking: false,
            }),
            makeOnboardingStage({
              id: "menu",
              title: "菜单确认",
              status: "complete",
              summary: "你已确认机器人菜单配置完成。",
              blocking: false,
            }),
            makeOnboardingStage({
              id: "autostart",
              title: "自动启动",
              status: "deferred",
              summary: "你选择稍后再处理自动启动。",
              blocking: false,
            }),
            makeOnboardingStage({
              id: "done",
              title: "完成",
              status: "complete",
              summary: "当前 setup 已经可以完成。",
              blocking: false,
            }),
          ],
        }),
      },
      "/api/setup/complete": {
        body: {
          setupRequired: false,
          adminURL: "http://127.0.0.1:9501/admin/",
          message: "ok",
        },
      },
    });

    render(<SetupRoute />);

    expect(await screen.findByRole("heading", { name: "欢迎使用" })).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "进入管理页面" }));

    await waitFor(() => {
      expect(
        calls.some(
          (call) => call.path === "/api/setup/complete" && call.method === "POST",
        ),
      ).toBe(true);
    });
    expect(navigateToLocalPathMock).toHaveBeenCalledWith("./admin/");
  });
});

function buildConnectWorkflow(apps: ReturnType<typeof makeApp>[]) {
  return makeOnboardingWorkflow({
    app: null,
    apps,
    currentStage: "connect",
    completion: {
      setupRequired: true,
      canComplete: false,
      blockingReason: "还没有接入可用的飞书应用。",
    },
    stages: [
      makeOnboardingStage({
        id: "runtime_requirements",
        title: "环境检查",
        status: "complete",
        summary: "当前机器已满足基础运行条件，可以继续后面的可选配置。",
        blocking: false,
        allowedActions: ["retry"],
      }),
      makeOnboardingStage({
        id: "connect",
        title: "飞书连接",
        status: "blocked",
        summary: "还没有接入可用的飞书应用。",
        blocking: true,
        allowedActions: ["start_qr", "submit_manual"],
      }),
    ],
  });
}

function buildAutoConfigWorkflow(
  app: ReturnType<typeof makeApp>,
  options: {
    status: string;
    summary: string;
    stageStatus: string;
    allowedActions: string[];
    missingScopes?: Array<{ scope: string; scopeType?: string }>;
  },
) {
  return makeOnboardingWorkflow({
    currentStage: "auto_config",
    app: {
      app,
      connection: {
        status: "complete",
        summary: "当前飞书应用连接验证已通过。",
        allowedActions: ["verify"],
      },
      autoConfig: {
        status: options.stageStatus,
        summary: options.summary,
        allowedActions: options.allowedActions,
        plan: {
          status: options.status,
          summary: options.summary,
          blockingReason: "",
          blockingRequirements: (options.missingScopes || []).map((item) => ({
            kind: "scope",
            key: item.scope,
            scopeType: item.scopeType || "tenant",
            required: true,
            present: false,
          })),
          degradableRequirements: [
            {
              kind: "scope",
              key: "im:message:send_as_bot",
              feature: "core_message_flow",
              required: false,
              present: false,
              degradeMessage: "机器人可能无法主动回消息。",
            },
          ],
          current: {},
          target: {
            scopeRequirements: [],
            events: [],
            callbacks: [],
            policy: {
              eventSubscriptionType: "long_polling",
              eventRequestUrl: "",
              callbackType: "long_polling",
              callbackRequestUrl: "",
              messageCardCallbackUrl: "",
              encryptionKeyRequired: false,
              verificationTokenRequired: false,
              botEnabled: true,
              mobileDefaultAbility: "messages",
              pcDefaultAbility: "messages",
            },
          },
          diff: {
            configPatchRequired: options.status === "apply_required",
            abilityPatchRequired: false,
            missingScopes: options.missingScopes || [],
            extraScopes: [],
            missingEvents: [],
            extraEvents: [],
            missingCallbacks: [],
            extraCallbacks: [],
            callbackTypeMismatch: false,
            callbackRequestUrlMismatch: false,
            publishRequired: options.status === "publish_required",
          },
          publish: {
            needsPublish: options.status === "publish_required",
            awaitingReview: options.status === "awaiting_review",
          },
        },
      },
      menu: makeOnboardingStage({
        id: "menu",
        title: "菜单确认",
        status: "blocked",
        summary: "请先完成飞书自动配置。",
        blocking: true,
      }),
    },
    completion: {
      setupRequired: true,
      canComplete: false,
      blockingReason: options.summary,
    },
    stages: [
      makeOnboardingStage({
        id: "runtime_requirements",
        title: "环境检查",
        status: "complete",
        summary: "当前机器已满足基础运行条件。",
        blocking: false,
      }),
      makeOnboardingStage({
        id: "connect",
        title: "飞书连接",
        status: "complete",
        summary: "当前飞书应用连接验证已通过。",
        blocking: false,
      }),
      makeOnboardingStage({
        id: "auto_config",
        title: "飞书自动配置",
        status: options.stageStatus,
        summary: options.summary,
        blocking: false,
        allowedActions: options.allowedActions,
      }),
      makeOnboardingStage({
        id: "menu",
        title: "菜单确认",
        status: "blocked",
        summary: "请先完成飞书自动配置。",
        blocking: true,
      }),
      makeOnboardingStage({
        id: "autostart",
        title: "自动启动",
        status: "pending",
        summary: "自动启动未启用。",
        blocking: false,
      }),
    ],
  });
}

function buildMenuWorkflow(app: ReturnType<typeof makeApp>) {
  return makeOnboardingWorkflow({
    currentStage: "menu",
    app: {
      app,
      connection: {
        status: "complete",
        summary: "当前飞书应用连接验证已通过。",
      },
      autoConfig: {
        status: "deferred",
        summary: "你已选择先按降级继续，后续仍可回到这里重新查看审核结果。",
        allowedActions: ["retry"],
        plan: {
          status: "awaiting_review",
          summary: "飞书应用变更已进入审核流程，正在等待审核结果。",
          blockingReason: "",
          blockingRequirements: [],
          degradableRequirements: [
            {
              kind: "scope",
              key: "im:message:send_as_bot",
              feature: "core_message_flow",
              required: false,
              present: false,
              degradeMessage: "机器人可能无法主动回消息。",
            },
          ],
          current: {},
          target: {
            scopeRequirements: [],
            events: [],
            callbacks: [],
            policy: {
              eventSubscriptionType: "long_polling",
              eventRequestUrl: "",
              callbackType: "long_polling",
              callbackRequestUrl: "",
              messageCardCallbackUrl: "",
              encryptionKeyRequired: false,
              verificationTokenRequired: false,
              botEnabled: true,
              mobileDefaultAbility: "messages",
              pcDefaultAbility: "messages",
            },
          },
          diff: {
            configPatchRequired: false,
            abilityPatchRequired: false,
            missingScopes: [],
            extraScopes: [],
            missingEvents: [],
            extraEvents: [],
            missingCallbacks: [],
            extraCallbacks: [],
            callbackTypeMismatch: false,
            callbackRequestUrlMismatch: false,
            publishRequired: false,
          },
          publish: {
            needsPublish: false,
            awaitingReview: true,
          },
        },
      },
      menu: makeOnboardingStage({
        id: "menu",
        title: "菜单确认",
        status: "pending",
        summary: "请在飞书后台确认机器人菜单配置完成，然后回到这里继续。",
        blocking: false,
        allowedActions: ["open_bot", "confirm"],
      }),
    },
    completion: {
      setupRequired: true,
      canComplete: false,
      blockingReason: "还没有确认机器人菜单配置。",
    },
    stages: [
      makeOnboardingStage({
        id: "runtime_requirements",
        title: "环境检查",
        status: "complete",
        summary: "当前机器已满足基础运行条件。",
        blocking: false,
      }),
      makeOnboardingStage({
        id: "connect",
        title: "飞书连接",
        status: "complete",
        summary: "当前飞书应用连接验证已通过。",
        blocking: false,
      }),
      makeOnboardingStage({
        id: "auto_config",
        title: "飞书自动配置",
        status: "deferred",
        summary: "你已选择先按降级继续，后续仍可回到这里重新查看审核结果。",
        blocking: false,
      }),
      makeOnboardingStage({
        id: "menu",
        title: "菜单确认",
        status: "pending",
        summary: "请在飞书后台确认机器人菜单配置完成，然后回到这里继续。",
        blocking: false,
        allowedActions: ["open_bot", "confirm"],
      }),
      makeOnboardingStage({
        id: "autostart",
        title: "自动启动",
        status: "pending",
        summary: "自动启动未启用。",
        blocking: false,
      }),
    ],
  });
}
