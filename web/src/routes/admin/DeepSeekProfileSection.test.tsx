import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import { useState } from "react";
import { DeepSeekProfileSection } from "./DeepSeekProfileSection";
import {
  makeDeepSeekProfile,
  makeDeepSeekSettings,
} from "../../test/fixtures";
import type {
  DeepSeekProfileSummary,
  DeepSeekSettingsResponse,
} from "../../lib/types";
import { installMockFetch } from "../../test/http";

function Harness({
  initialProfiles = [makeDeepSeekProfile()],
  initialSettings = makeDeepSeekSettings(),
  onSaveSettings = vi.fn(),
}: {
  initialProfiles?: DeepSeekProfileSummary[];
  initialSettings?: DeepSeekSettingsResponse;
  onSaveSettings?: (patch: { homeDir?: string }) => void;
}) {
  const [profiles, setProfiles] = useState(initialProfiles);
  return (
    <DeepSeekProfileSection
      loadError=""
      profiles={profiles}
      setProfiles={setProfiles}
      settings={initialSettings}
      settingsError=""
      settingsLoading={false}
      settingsSaving={false}
      onReload={async () => {}}
      onReloadSettings={() => {}}
      onSaveSettings={onSaveSettings}
    />
  );
}

describe("DeepSeekProfileSection", () => {
  it("renders built-in default card, Node < 24.9.0 warning, and saves homeDir setting", async () => {
    const user = userEvent.setup();
    const onSaveSettings = vi.fn();
    render(
      <Harness
        initialSettings={makeDeepSeekSettings({
          nodeVersion: "22.14.0",
          nodeSupported: false,
          minimumNodeVersion: "24.9.0",
          nativeConfigured: false,
        })}
        onSaveSettings={onSaveSettings}
      />,
    );

    expect(
      screen.getByText(/DeepSeek Harness 需要 Node\.js >= 24\.9\.0/),
    ).toBeInTheDocument();
    expect(
      screen.getByText(/尚未检测到本机凭据或配置/),
    ).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: /高级环境设置/ }));
    const homeInput = screen.getByLabelText("配置目录（DSH_HOME，留空使用默认）");
    await user.type(homeInput, "/data/dsh-custom");
    await user.click(screen.getByRole("button", { name: "保存目录" }));

    expect(onSaveSettings).toHaveBeenCalledWith({ homeDir: "/data/dsh-custom" });
  });

  it("creates, updates preserving/clearing apiKey, and deletes a custom DeepSeek profile", async () => {
    const user = userEvent.setup();
    const { calls } = installMockFetch({
      "/api/admin/deepseek/profiles": (call) => {
        const body = JSON.parse(String(call.init?.body ?? "{}"));
        return {
          status: 201,
          body: {
            profile: {
              id: "work-ds",
              name: body.name,
              providerType: body.providerType,
              baseURL: body.baseURL,
              hasAPIKey: Boolean(body.apiKey),
              model: body.model,
              available: true,
              builtIn: false,
              persisted: true,
              readOnly: false,
            },
          },
        };
      },
      "/api/admin/deepseek/profiles/work-ds": (call) => {
        if (call.method === "DELETE") {
          return { status: 204 };
        }
        const body = JSON.parse(String(call.init?.body ?? "{}"));
        return {
          body: {
            profile: {
              id: "work-ds",
              name: body.name,
              providerType: body.providerType,
              baseURL: body.baseURL,
              hasAPIKey: !body.clearAPIKey,
              model: body.model,
              available: true,
              builtIn: false,
              persisted: true,
              readOnly: false,
            },
          },
        };
      },
      "/api/admin/deepseek/profiles/work-ds/references": {
        body: { profileID: "work-ds", references: [] },
      },
    });

    render(<Harness />);

    await user.click(screen.getByRole("button", { name: "新增 DeepSeek 配置" }));
    await user.type(screen.getByLabelText(/名称/), "Work DS");
    await user.selectOptions(screen.getByLabelText(/接入方式/), "openai_compatible");
    await user.type(screen.getByLabelText(/端点地址/), "https://proxy.example/v1");
    await user.type(screen.getByLabelText("API Key"), "sk-secret");
    await user.type(screen.getByPlaceholderText(/deepseek-v4-flash/), "deepseek-v4-pro");
    await user.click(screen.getByRole("button", { name: "保存配置" }));

    expect(await screen.findByText("DeepSeek 配置已创建。")).toBeInTheDocument();
    const createCall = calls.find(
      (c) => c.method === "POST" && c.path === "/api/admin/deepseek/profiles",
    );
    expect(JSON.parse(String(createCall?.init?.body))).toMatchObject({
      name: "Work DS",
      providerType: "openai_compatible",
      baseURL: "https://proxy.example/v1",
      apiKey: "sk-secret",
      model: "deepseek-v4-pro",
    });

    // Update without entering API Key -> omits apiKey in PUT payload.
    const modelInput = screen.getByPlaceholderText(/deepseek-v4-flash/);
    await user.clear(modelInput);
    await user.type(modelInput, "deepseek-v4-flash");
    await user.click(screen.getByRole("button", { name: "保存修改" }));

    expect(await screen.findByText("DeepSeek 配置已保存。")).toBeInTheDocument();
    const putCalls = calls.filter(
      (c) => c.method === "PUT" && c.path === "/api/admin/deepseek/profiles/work-ds",
    );
    expect(putCalls).toHaveLength(1);
    const firstPutBody = JSON.parse(String(putCalls[0]?.init?.body));
    expect(firstPutBody.apiKey).toBeUndefined();
    expect(firstPutBody.clearAPIKey).toBeUndefined();

    // Update with clearAPIKey checked.
    await user.click(screen.getByLabelText("清除已保存的 API Key"));
    await user.click(screen.getByRole("button", { name: "保存修改" }));
    const clearPutCalls = calls.filter(
      (c) => c.method === "PUT" && c.path === "/api/admin/deepseek/profiles/work-ds",
    );
    expect(JSON.parse(String(clearPutCalls[1]?.init?.body))).toMatchObject({
      clearAPIKey: true,
    });

    // Delete flow fetches references and calls DELETE.
    await user.click(screen.getByRole("button", { name: "删除配置" }));
    const dialog = await screen.findByRole("dialog");
    await user.click(within(dialog).getByRole("button", { name: "确认删除" }));

    expect(await screen.findByText("DeepSeek 配置已删除。")).toBeInTheDocument();
    expect(
      calls.some(
        (c) =>
          c.method === "GET" &&
          c.path === "/api/admin/deepseek/profiles/work-ds/references",
      ),
    ).toBe(true);
    expect(
      calls.some(
        (c) =>
          c.method === "DELETE" &&
          c.path === "/api/admin/deepseek/profiles/work-ds",
      ),
    ).toBe(true);
  });

  it("offers off effort, hides medium/xhigh on official, omits profileID when clearAPIKey set, and has 重新检查", async () => {
    const user = userEvent.setup();
    const onReloadSettings = vi.fn();
    const { calls } = installMockFetch({
      "/api/admin/models/discover": { body: { models: [{ id: "m-new" }] } },
    });
    render(
      <DeepSeekProfileSection
        loadError=""
        profiles={[
          makeDeepSeekProfile(),
          makeDeepSeekProfile({
            id: "compat-1",
            name: "Compat 1",
            providerType: "openai_compatible",
            baseURL: "https://gw.example/v1",
            model: "m1",
            hasAPIKey: true,
            builtIn: false,
            readOnly: false,
          }),
        ]}
        setProfiles={() => {}}
        settings={makeDeepSeekSettings()}
        settingsError=""
        settingsLoading={false}
        settingsSaving={false}
        onReload={async () => {}}
        onReloadSettings={onReloadSettings}
        onSaveSettings={() => {}}
      />,
    );

    await user.click(screen.getByRole("button", { name: "重新检查" }));
    expect(onReloadSettings).toHaveBeenCalledTimes(1);

    // Clear API key then click discover -> profileID must be omitted.
    await user.click(screen.getByRole("button", { name: /Compat 1/ }));
    await user.click(screen.getByLabelText("清除已保存的 API Key"));
    await user.click(screen.getByRole("button", { name: "↻ 拉取模型" }));
    const discCall = calls.find((c) => c.path === "/api/admin/models/discover");
    expect(JSON.parse(String(discCall?.init?.body)).profileID).toBeUndefined();

    // Open advanced settings -> openai_compatible has off, medium, xhigh; deepseek_official hides medium/xhigh.
    await user.click(screen.getByRole("button", { name: /高级设置/ }));
    const effortSelect = screen.getByLabelText("推理强度");
    expect(within(effortSelect).getByRole("option", { name: /关闭思考/ })).toBeInTheDocument();
    expect(within(effortSelect).getByRole("option", { name: "medium" })).toBeInTheDocument();

    await user.selectOptions(screen.getByLabelText(/接入方式/), "deepseek_official");
    expect(within(effortSelect).queryByRole("option", { name: "medium" })).toBeNull();
    expect(within(effortSelect).queryByRole("option", { name: "xhigh" })).toBeNull();
    expect(within(effortSelect).getByRole("option", { name: /关闭思考/ })).toBeInTheDocument();
  });
});
