import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import { installMockFetch } from "../../test/http";
import { NodesSection } from "./NodesSection";

describe("NodesSection", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it("loads node hub config & nodes, saves hub settings with TLS, probes, and deletes remote nodes", async () => {
    const user = userEvent.setup();
    const onNodesChanged = vi.fn(async () => {});
    let deleted = false;
    let probed = false;

    const { calls } = installMockFetch({
      "/api/admin/node-hub": (call) => {
        if (call.method === "PUT") {
          const body = JSON.parse(String(call.init?.body ?? "{}"));
          return {
            body: {
              settings: {
                enabled: body.enabled,
                bindHost: body.bindHost,
                port: body.port,
                listenAddr: body.listenAddr,
                publicBaseURL: body.publicBaseURL,
                allowedCIDRs: body.allowedCIDRs ?? [],
                tls: body.tls,
              },
              listenAddr: body.listenAddr,
              baseURL: body.publicBaseURL,
            },
          };
        }
        return {
          body: {
            settings: {
              enabled: true,
              bindHost: "127.0.0.1",
              port: 9580,
              allowedCIDRs: ["127.0.0.0/8"],
              tls: { enabled: false, certFile: "", keyFile: "" },
            },
            listenAddr: "127.0.0.1:9580",
            baseURL: "http://127.0.0.1:9580",
          },
        };
      },
      "/api/admin/nodes": () => ({
        body: {
          nodeHubEnabled: true,
          hubVersion: "v1.8.0",
          listenAddr: "127.0.0.1:9580",
          baseURL: "http://127.0.0.1:9580",
          nodes: [
            {
              id: "node:local",
              displayName: "本机中心节点",
              isLocal: true,
              os: "linux",
              arch: "amd64",
              hostname: "hub-host",
              agentVersion: "v1.8.0",
              compatibility: "compatible",
              defaultWorkspaceRoot: "/var/workspaces",
              backends: ["codex", "claude"],
              backendsDetail: [
                { backend: "codex", installed: true, version: "0.175.0" },
                { backend: "claude", installed: true, version: "2.1.0" },
                { backend: "opencode", installed: false },
              ],
              localProfilesDetail: {
                codex: [{ id: "native", name: "本机默认", available: true }],
              },
              usage: {
                singleChatBots: [{ id: "bot-1", name: "主机器人", pinned: false }],
                teamRoles: [{ id: "role-lead", name: "TechLead" }],
              },
              status: "online",
              online: true,
            },
            ...(deleted
              ? []
              : [
                  {
                    id: "win-dev-01",
                    displayName: "Windows 构建机",
                    isLocal: false,
                    os: "windows",
                    arch: "amd64",
                    hostname: "WIN-DEV",
                    agentVersion: probed ? "v1.8.0" : "v1.6.0",
                    compatibility: probed ? "compatible" : "incompatible",
                    compatibilityReason: probed
                      ? ""
                      : "协议版本过低，请升级至 v1.8.0",
                    defaultWorkspaceRoot: "D:\\workspaces",
                    backends: ["codex"],
                    backendsDetail: [
                      { backend: "codex", installed: true, version: "0.175.0" },
                    ],
                    localProfilesDetail: {
                      codex: [{ id: "win-fast", name: "win-fast", available: true }],
                    },
                    usage: {
                      singleChatBots: [
                        { id: "bot-win", name: "Windows 助手", pinned: true },
                      ],
                    },
                    status: "online",
                    online: true,
                  },
                ]),
          ],
        },
      }),
      "/api/admin/nodes/win-dev-01/probe": () => {
        probed = true;
        return {
          body: {
            ok: true,
            node: {
              id: "win-dev-01",
              displayName: "Windows 构建机",
              isLocal: false,
              os: "windows",
              arch: "amd64",
              hostname: "WIN-DEV",
              agentVersion: "v1.8.0",
              compatibility: "compatible",
              backends: ["codex"],
              status: "online",
              online: true,
            },
          },
        };
      },
      "/api/admin/nodes/win-dev-01": (call) => {
        if (call.method === "DELETE") {
          deleted = true;
          return { body: { ok: true } };
        }
        return { status: 404, body: {} };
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
    });

    render(<NodesSection onNodesChanged={onNodesChanged} />);

    expect(await screen.findByText("Windows 构建机")).toBeInTheDocument();
    expect(screen.getByText("版本兼容")).toBeInTheDocument();
    expect(screen.getByText("不兼容（需升级）")).toBeInTheDocument();
    expect(screen.getByText(/维护门禁：节点版本不兼容/)).toBeInTheDocument();
    expect(screen.getByText(/win-fast/)).toBeInTheDocument();
    expect(screen.getByText(/D:\\workspaces/)).toBeInTheDocument();
    expect(screen.getByText(/单聊：Windows 助手（已锁定）/)).toBeInTheDocument();
    expect(screen.getByText(/团队：TechLead/)).toBeInTheDocument();

    // Save Node Hub settings with TLS validation & valid payload
    const listenInput = screen.getByLabelText("监听地址");
    await user.clear(listenInput);
    await user.type(listenInput, "0.0.0.0:9588");
    const publicURLInput = screen.getByLabelText("对外访问地址");
    await user.clear(publicURLInput);
    await user.type(publicURLInput, "https://hub.example.com:9588");

    await user.click(screen.getByLabelText("启用 TLS 加密通信"));
    await user.click(screen.getByRole("button", { name: "保存服务设置" }));
    expect(
      await screen.findByText(/启用 TLS 时请填写证书路径/),
    ).toBeInTheDocument();

    await user.type(screen.getByLabelText("TLS 证书路径"), "/etc/certs/hub.crt");
    await user.type(screen.getByLabelText("TLS 私钥路径"), "/etc/certs/hub.key");
    await user.click(screen.getByRole("button", { name: "保存服务设置" }));

    expect(await screen.findByText("多机节点服务设置已保存。")).toBeInTheDocument();
    const putHub = calls.find(
      (c) => c.method === "PUT" && c.path === "/api/admin/node-hub",
    );
    expect(JSON.parse(String(putHub?.init?.body))).toMatchObject({
      enabled: true,
      bindHost: "0.0.0.0",
      port: 9588,
      listenAddr: "0.0.0.0:9588",
      publicBaseURL: "https://hub.example.com:9588",
      tls: {
        enabled: true,
        certFile: "/etc/certs/hub.crt",
        keyFile: "/etc/certs/hub.key",
      },
    });

    // Probe remote node
    const winCard = screen.getByRole("article", { name: "节点 Windows 构建机" });
    await user.click(within(winCard).getByRole("button", { name: "重新探测" }));
    expect(
      await screen.findByText("已完成节点「Windows 构建机」的能力探测。"),
    ).toBeInTheDocument();

    // Diagnostics doctor inside disclosure
    await user.click(within(winCard).getByText("诊断与技术详情"));
    await user.click(within(winCard).getByRole("button", { name: "自检" }));
    expect(await within(winCard).findByText(/git version 2\.45\.0/)).toBeInTheDocument();

    // Delete remote node
    await user.click(within(winCard).getByRole("button", { name: "删除" }));
    expect(await screen.findByText("已移除节点 win-dev-01。")).toBeInTheDocument();
    expect(screen.queryByText("Windows 构建机")).not.toBeInTheDocument();
    expect(onNodesChanged).toHaveBeenCalled();
  });

  it("handles OTA self-upgrade 409 busy warning and allows force=true confirmation", async () => {
    const user = userEvent.setup();
    const { calls } = installMockFetch({
      "/api/admin/node-hub": {
        body: {
          settings: {
            enabled: true,
            bindHost: "0.0.0.0",
            port: 9580,
            allowedCIDRs: [],
          },
        },
      },
      "/api/admin/nodes": {
        body: {
          nodeHubEnabled: true,
          hubVersion: "v1.8.0",
          nodes: [
            {
              id: "mac-01",
              displayName: "Mac Studio",
              isLocal: false,
              os: "darwin",
              arch: "arm64",
              agentVersion: "v1.7.5",
              compatibility: "update_recommended",
              compatibilityReason: "建议升级至 v1.8.0",
              usage: { activeRuns: 1, activeSessions: 2 },
              status: "online",
              online: true,
            },
          ],
        },
      },
      "/api/admin/nodes/mac-01/self-upgrade": (call) => {
        const body = JSON.parse(String(call.init?.body ?? "{}"));
        if (!body.force) {
          return {
            status: 409,
            body: {
              error: {
                code: "node_busy",
                message: "节点正在执行任务，无法安全重启",
                details: { activeRuns: 1, activeSessions: 2 },
              },
            },
          };
        }
        return {
          body: {
            accepted: true,
            targetVersion: "v1.8.0",
            message: "已强制下发 OTA 升级至 v1.8.0",
          },
        };
      },
    });

    render(<NodesSection />);

    const macCard = await screen.findByRole("article", { name: "节点 Mac Studio" });
    expect(within(macCard).getByText("建议升级")).toBeInTheDocument();

    await user.click(within(macCard).getByRole("button", { name: "OTA 升级" }));
    await user.click(within(macCard).getByRole("button", { name: "开始 OTA 升级" }));

    expect(
      await within(macCard).findByText("节点忙碌，需要确认是否强制升级"),
    ).toBeInTheDocument();
    expect(
      within(macCard).getByText(/活动团队任务 1 个 · 活动单聊会话 2 个/),
    ).toBeInTheDocument();

    await user.click(
      within(macCard).getByRole("button", { name: /强制升级/ }),
    );
    expect(
      await within(macCard).findByText("已强制下发 OTA 升级至 v1.8.0"),
    ).toBeInTheDocument();

    const upgradeCalls = calls.filter(
      (c) => c.method === "POST" && c.path === "/api/admin/nodes/mac-01/self-upgrade",
    );
    expect(upgradeCalls).toHaveLength(2);
    expect(JSON.parse(String(upgradeCalls[0]?.init?.body))).toEqual({ force: false });
    expect(JSON.parse(String(upgradeCalls[1]?.init?.body))).toEqual({ force: true });
  });

  it("shows copyable one-line manual upgrade command when legacy v1 node returns requiresManual", async () => {
    const user = userEvent.setup();
    installMockFetch({
      "/api/admin/node-hub": {
        body: {
          settings: {
            enabled: true,
            bindHost: "0.0.0.0",
            port: 9580,
            allowedCIDRs: [],
          },
        },
      },
      "/api/admin/nodes": {
        body: {
          nodeHubEnabled: true,
          hubVersion: "v1.8.0",
          nodes: [
            {
              id: "linux-v1",
              displayName: "Legacy Linux",
              isLocal: false,
              os: "linux",
              arch: "amd64",
              agentVersion: "dev",
              protocolVersion: 1,
              compatibility: "incompatible",
              compatibilityReason: "node protocol v1 is below minimum v2",
              status: "online",
              online: true,
            },
          ],
        },
      },
      "/api/admin/nodes/linux-v1/self-upgrade": () => ({
        body: {
          accepted: false,
          requiresManual: true,
          targetVersion: "v1.8.0",
          manualCommand: 'curl -fsSL "http://10.10.10.9:9580/api/node/v1/bootstrap.sh?token=tok1" | sh',
          manualCommandOS: "linux",
          message: "该节点当前运行旧版协议，请先执行一次手动升级命令。",
        },
      }),
    });

    render(<NodesSection />);

    const card = await screen.findByRole("article", { name: "节点 Legacy Linux" });
    await user.click(within(card).getByRole("button", { name: "OTA 升级" }));
    await user.click(within(card).getByRole("button", { name: "开始 OTA 升级" }));

    expect(
      await within(card).findByText(/curl -fsSL "http:\/\/10\.10\.10\.9:9580\/api\/node\/v1\/bootstrap\.sh\?token=tok1" \| sh/),
    ).toBeInTheDocument();
    expect(
      within(card).getByRole("button", { name: "复制升级命令" }),
    ).toBeInTheDocument();
  });
});
