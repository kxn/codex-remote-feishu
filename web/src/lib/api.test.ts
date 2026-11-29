import { afterEach, describe, expect, it, vi } from "vitest";
import {
  formatError,
  isAuthExpiredError,
  requestJSON,
  subscribeAuthExpired,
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
});
