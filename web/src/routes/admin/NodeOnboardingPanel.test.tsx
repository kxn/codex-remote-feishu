import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import { installMockFetch } from "../../test/http";
import { NodeOnboardingPanel } from "./NodeOnboardingPanel";

describe("NodeOnboardingPanel", () => {
  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("creates onboarding session, renders Linux/Windows/manual commands, and polls until online_ready", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    const onNodeReady = vi.fn();
    let pollStep = 0;

    const { calls } = installMockFetch({
      "/api/admin/nodes/onboarding": () => ({
        status: 201,
        body: {
          session: {
            id: "onb_123",
            targetOS: "linux",
            hintNodeId: "mac-mini",
            displayName: "Mac Mini",
            hubBaseURL: "http://100.64.0.1:9580",
            oneLineCommand:
              'curl -fsSL "http://100.64.0.1:9580/api/node/v1/bootstrap.sh?token=tok_abc" | sh',
            manualPairCommand:
              "codex-remote node pair --hub http://100.64.0.1:9580 --token tok_abc --node-id mac-mini",
            status: "waiting",
            expiresAt: new Date(Date.now() + 15 * 60 * 1000).toISOString(),
          },
        },
      }),
      "/api/admin/nodes/onboarding/onb_123": () => {
        pollStep += 1;
        if (pollStep === 1) {
          return {
            body: {
              session: {
                id: "onb_123",
                targetOS: "linux",
                hubBaseURL: "http://100.64.0.1:9580",
                oneLineCommand:
                  'curl -fsSL "http://100.64.0.1:9580/api/node/v1/bootstrap.sh?token=tok_abc" | sh',
                manualPairCommand:
                  "codex-remote node pair --hub http://100.64.0.1:9580 --token tok_abc --node-id mac-mini",
                status: "paired",
                pairedNodeId: "mac-mini",
                expiresAt: new Date(Date.now() + 14 * 60 * 1000).toISOString(),
              },
            },
          };
        }
        return {
          body: {
            session: {
              id: "onb_123",
              targetOS: "linux",
              hubBaseURL: "http://100.64.0.1:9580",
              oneLineCommand:
                'curl -fsSL "http://100.64.0.1:9580/api/node/v1/bootstrap.sh?token=tok_abc" | sh',
              manualPairCommand:
                "codex-remote node pair --hub http://100.64.0.1:9580 --token tok_abc --node-id mac-mini",
              status: "online_ready",
              pairedNodeId: "mac-mini",
              node: {
                id: "mac-mini",
                displayName: "Mac Mini",
                isLocal: false,
                status: "online",
                online: true,
              },
              expiresAt: new Date(Date.now() + 14 * 60 * 1000).toISOString(),
            },
          },
        };
      },
    });

    render(<NodeOnboardingPanel nodeHubEnabled={true} onNodeReady={onNodeReady} />);

    await user.type(screen.getByLabelText("节点 ID 提示（可选）"), "mac-mini");
    await user.type(screen.getByLabelText("显示名称（可选）"), "Mac Mini");
    await user.click(screen.getByRole("button", { name: "生成一键安装命令" }));

    expect(await screen.findByText("等待运行安装脚本")).toBeInTheDocument();
    expect(
      screen.getByText(/curl -fsSL "http:\/\/100\.64\.0\.1:9580\/api\/node\/v1\/bootstrap\.sh\?token=tok_abc" \| sh/),
    ).toBeInTheDocument();
    expect(
      screen.getByText(/irm "http:\/\/100\.64\.0\.1:9580\/api\/node\/v1\/bootstrap\.ps1\?token=tok_abc" \| iex/),
    ).toBeInTheDocument();
    expect(
      screen.getByText(/codex-remote node pair --hub/),
    ).toBeInTheDocument();
    expect(screen.getByText(/有效期剩余/)).toBeInTheDocument();

    const createCall = calls.find(
      (c) => c.method === "POST" && c.path === "/api/admin/nodes/onboarding",
    );
    expect(JSON.parse(String(createCall?.init?.body))).toEqual({
      hintNodeId: "mac-mini",
      displayName: "Mac Mini",
    });

    await act(async () => {
      await vi.advanceTimersByTimeAsync(2_100);
    });
    expect(
      await screen.findByText("已完成配对，等待节点上线"),
    ).toBeInTheDocument();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(2_100);
    });
    expect(await screen.findByText("已上线就绪")).toBeInTheDocument();
    expect(onNodeReady).toHaveBeenCalledTimes(1);
  });
});
