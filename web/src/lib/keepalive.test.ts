import { renderHook } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { useSessionKeepalive } from "./keepalive";

describe("useSessionKeepalive", () => {
  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("pings periodically and immediately when tab becomes visible", async () => {
    vi.useFakeTimers();
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockResolvedValue(
      new Response(JSON.stringify({ ok: true }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      }),
    );

    const onTick = vi.fn();
    renderHook(() =>
      useSessionKeepalive({
        endpoint: "/api/admin/keepalive",
        enabled: true,
        intervalMs: 60_000,
        debounceMs: 5_000,
        onTick,
      }),
    );

    await vi.advanceTimersByTimeAsync(60_100);
    expect(fetchSpy).toHaveBeenCalledTimes(1);
    expect(onTick).toHaveBeenCalledTimes(1);

    await vi.advanceTimersByTimeAsync(6_000);
    Object.defineProperty(document, "visibilityState", {
      configurable: true,
      value: "visible",
    });
    document.dispatchEvent(new Event("visibilitychange"));
    await Promise.resolve();
    await Promise.resolve();
    expect(fetchSpy).toHaveBeenCalledTimes(2);
  });

  it("invokes onAuthExpired on 401", async () => {
    vi.useFakeTimers();
    vi.spyOn(globalThis, "fetch").mockResolvedValue(
      new Response(JSON.stringify({ error: { code: "external_access_session_expired" } }), {
        status: 401,
        headers: { "Content-Type": "application/json" },
      }),
    );

    const onAuthExpired = vi.fn();
    renderHook(() =>
      useSessionKeepalive({
        endpoint: "/api/console/keepalive",
        enabled: true,
        intervalMs: 10_000,
        onAuthExpired,
      }),
    );

    await vi.advanceTimersByTimeAsync(10_100);
    expect(onAuthExpired).toHaveBeenCalledTimes(1);
  });
});
