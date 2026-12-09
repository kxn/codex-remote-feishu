import { afterEach, describe, expect, it, vi } from "vitest";
import {
  createNodeOnboarding,
  formatError,
  getFeishuAppSingleChatConfig,
  getNodeHubConfig,
  getNodeOnboarding,
  getSingleChatDefaults,
  isAuthExpiredError,
  probeNode,
  requestJSON,
  selfUpgradeNode,
  subscribeAuthExpired,
  updateFeishuAppSingleChatConfig,
  updateNodeHubConfig,
  updateSingleChatDefaults,
  type AuthExpiredEvent,
} from "./api";

describe("api helpers", () => {
  afterEach(() => {
    vi.useRealTimers();
    window.history.replaceState({}, "", "/");
  });

  it("normalizes root-based local requests to dot-relative fetch paths", async () => {
    const fetchMock = vi.mocked(fetch);
    fetchMock.mockResolvedValue(
      new Response(JSON.stringify({ ok: true }), {
        status: 200,
        headers: {
          "Content-Type": "application/json",
        },
      }),
    );

    await requestJSON<{ ok: boolean }>("/api/admin/bootstrap-state");

    expect(fetchMock).toHaveBeenCalledWith(
      "./api/admin/bootstrap-state",
      expect.objectContaining({
        credentials: "same-origin",
      }),
    );
  });

  it("times out requests when timeoutMs is provided", async () => {
    vi.useFakeTimers();
    const fetchMock = vi.mocked(fetch);
    fetchMock.mockImplementation((_input, init) => {
      return new Promise<Response>((_resolve, reject) => {
        const signal = init?.signal as AbortSignal | undefined;
        signal?.addEventListener(
          "abort",
          () => reject(new DOMException("The operation was aborted.", "AbortError")),
          { once: true },
        );
      });
    });

    const request = expect(
      requestJSON<{ ok: boolean }>(
        "/api/admin/bootstrap-state",
        undefined,
        { timeoutMs: 1_000 },
      ),
    ).rejects.toMatchObject({
      code: "request_timeout",
      status: 408,
    });

    await vi.advanceTimersByTimeAsync(1_000);
    await request;
  });

  it("detects 410 text/plain grant expiry on external mount and ignores 502 discover errors", async () => {
    window.history.replaceState({}, "", "/g/grant-123/admin/");
    const events: Array<AuthExpiredEvent | null> = [];
    const unsubscribe = subscribeAuthExpired((event) => events.push(event));

    try {
      const fetchMock = vi.mocked(fetch);
      fetchMock.mockResolvedValueOnce(
        new Response("grant not found", {
          status: 410,
          headers: { "Content-Type": "text/plain; charset=utf-8" },
        }),
      );

      let caught: unknown = null;
      try {
        await requestJSON("/api/admin/models/discover", { method: "POST" });
      } catch (err) {
        caught = err;
      }
      expect(isAuthExpiredError(caught)).toBe(true);
      expect(formatError(caught)).toContain("/admin");
      expect(events).toHaveLength(1);
      expect(events[0]).toMatchObject({
        status: 410,
        isExternalGrant: true,
      });

      // Upstream 502 JSON error (e.g. model discovery upstream auth failure) must not trigger global Grant expired.
      fetchMock.mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            error: { code: "discover_auth_failed", message: "上游 Token 无效" },
          }),
          { status: 502, headers: { "Content-Type": "application/json" } },
        ),
      );
      let discoverErr: unknown = null;
      try {
        await requestJSON("/api/admin/models/discover", { method: "POST" });
      } catch (err) {
        discoverErr = err;
      }
      expect(isAuthExpiredError(discoverErr)).toBe(false);
      expect(events).toHaveLength(1);
    } finally {
      unsubscribe();
    }
  });

  it("calls Step 6 node hub, onboarding, upgrade, single-chat defaults, and bot config endpoints with dot-relative paths", async () => {
    const fetchMock = vi.mocked(fetch);
    const jsonResp = (data: unknown) =>
      new Response(JSON.stringify(data), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      });

    fetchMock
      .mockResolvedValueOnce(
        jsonResp({
          settings: { enabled: true, bindHost: "0.0.0.0", port: 9580, allowedCIDRs: [] },
        }),
      )
      .mockResolvedValueOnce(
        jsonResp({
          settings: { enabled: true, bindHost: "0.0.0.0", port: 9581, allowedCIDRs: [] },
        }),
      )
      .mockResolvedValueOnce(jsonResp({ node: { id: "win-1", isLocal: false, status: "online", online: true } }))
      .mockResolvedValueOnce(
        jsonResp({
          session: { id: "onb_1", targetOS: "linux", hubBaseURL: "http://hub:9580", oneLineCommand: "curl ...", manualPairCommand: "pair ...", status: "waiting", expiresAt: "2026-12-10T00:00:00Z" },
        }),
      )
      .mockResolvedValueOnce(
        jsonResp({
          session: { id: "onb_1", targetOS: "linux", hubBaseURL: "http://hub:9580", oneLineCommand: "curl ...", manualPairCommand: "pair ...", status: "online_ready", expiresAt: "2026-12-10T00:00:00Z" },
        }),
      )
      .mockResolvedValueOnce(jsonResp({ accepted: true, targetVersion: "v1.8.0" }))
      .mockResolvedValueOnce(jsonResp({ defaultAccessMode: "confirm", defaultReasoningEffort: "medium" }))
      .mockResolvedValueOnce(jsonResp({ settings: { defaultAccessMode: "auto", defaultReasoningEffort: "high" } }))
      .mockResolvedValueOnce(jsonResp({ config: { nodeId: "node:local", nodeLockMode: "flexible", backend: "codex" } }))
      .mockResolvedValueOnce(jsonResp({ config: { nodeId: "win-1", nodeLockMode: "pinned", backend: "claude" } }));

    await getNodeHubConfig();
    await updateNodeHubConfig({ enabled: true, bindHost: "0.0.0.0", port: 9581 });
    const probed = await probeNode("win-1");
    expect(probed.node?.id).toBe("win-1");

    const created = await createNodeOnboarding({ hintNodeId: "win-1" });
    expect(created.session.id).toBe("onb_1");

    const polled = await getNodeOnboarding("onb_1");
    expect(polled.session.status).toBe("online_ready");

    const upgrade = await selfUpgradeNode("win-1", true);
    expect(upgrade.accepted).toBe(true);

    const defaults = await getSingleChatDefaults();
    expect(defaults.defaultAccessMode).toBe("confirm");

    const updatedDefaults = await updateSingleChatDefaults({
      defaultAccessMode: "auto",
      defaultReasoningEffort: "high",
    });
    expect(updatedDefaults.defaultAccessMode).toBe("auto");

    const botCfg = await getFeishuAppSingleChatConfig("bot-1");
    expect(botCfg.config.backend).toBe("codex");

    const updatedBotCfg = await updateFeishuAppSingleChatConfig("bot-1", {
      nodeId: "win-1",
      nodeLockMode: "pinned",
      backend: "claude",
    });
    expect(updatedBotCfg.config.nodeLockMode).toBe("pinned");

    const calledURLs = fetchMock.mock.calls.map(([url]) => String(url));
    expect(calledURLs).toEqual([
      "./api/admin/node-hub",
      "./api/admin/node-hub",
      "./api/admin/nodes/win-1/probe",
      "./api/admin/nodes/onboarding",
      "./api/admin/nodes/onboarding/onb_1",
      "./api/admin/nodes/win-1/self-upgrade",
      "./api/admin/single-chat-defaults",
      "./api/admin/single-chat-defaults",
      "./api/admin/feishu/apps/bot-1/single-chat-config",
      "./api/admin/feishu/apps/bot-1/single-chat-config",
    ]);
  });
});
