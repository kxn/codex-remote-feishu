import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import { useState } from "react";
import { DeepSeekProfileSection } from "./DeepSeekProfileSection";
import {
  makeDeepSeekProfile,
  makeDeepSeekSettings,
  makeModelProvider,
} from "../../test/fixtures";
import type {
  DeepSeekProfileSummary,
  DeepSeekSettingsResponse,
  ModelProviderSummary,
} from "../../lib/types";
import { installMockFetch } from "../../test/http";

function Harness({
  initialProfiles = [makeDeepSeekProfile()],
  initialProviders = [
    makeModelProvider({
      id: "mp_ds_chat",
      name: "DeepSeek Chat GW",
      protocol: "openai_chat",
    }),
  ],
  initialSettings = makeDeepSeekSettings(),
  onSaveSettings = vi.fn(),
}: {
  initialProfiles?: DeepSeekProfileSummary[];
  initialProviders?: ModelProviderSummary[];
  initialSettings?: DeepSeekSettingsResponse;
  onSaveSettings?: (patch: { homeDir?: string }) => void;
}) {
  const [profiles, setProfiles] = useState(initialProfiles);
  return (
    <DeepSeekProfileSection
      loadError=""
      modelProviders={initialProviders}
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

  it("creates provider-backed and derived native DeepSeek profiles, and edits/deletes legacy inline profile preserving or clearing apiKey", async () => {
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
              sourceKind: body.sourceKind,
              providerId: body.providerId,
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
      "/api/admin/deepseek/profiles/legacy-inline": (call) => {
        if (call.method === "DELETE") {
          return { status: 204 };
        }
        const body = JSON.parse(String(call.init?.body ?? "{}"));
        return {
          body: {
            profile: {
              id: "legacy-inline",
              name: body.name,
              sourceKind: body.sourceKind,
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
      "/api/admin/deepseek/profiles/legacy-inline/references": {
        body: { profileID: "legacy-inline", references: [] },
      },
    });

    render(
      <Harness
        initialProfiles={[
          makeDeepSeekProfile(),
          makeDeepSeekProfile({
            id: "legacy-inline",
            name: "Legacy Inline",
            providerType: "openai_compatible",
            baseURL: "https://proxy.example/v1",
            hasAPIKey: true,
            model: "deepseek-v4-pro",
            builtIn: false,
            persisted: true,
            readOnly: false,
          }),
        ]}
      />,
    );

    await user.click(screen.getByRole("button", { name: "新增 DeepSeek 配置" }));
    expect(screen.queryByLabelText(/接入方式/)).not.toBeInTheDocument();
    await user.type(screen.getByLabelText(/名称/), "Work DS");
    await user.selectOptions(screen.getByLabelText("模型提供方"), "mp_ds_chat");
    await user.type(screen.getByPlaceholderText(/deepseek-v4-flash/), "deepseek-v4-pro");
    await user.click(screen.getByRole("button", { name: "保存配置" }));

    expect(await screen.findByText("DeepSeek 配置已创建。")).toBeInTheDocument();
    const createCall = calls.find(
      (c) => c.method === "POST" && c.path === "/api/admin/deepseek/profiles",
    );
    expect(JSON.parse(String(createCall?.init?.body))).toMatchObject({
      name: "Work DS",
      sourceKind: "provider",
      providerId: "mp_ds_chat",
      model: "deepseek-v4-pro",
    });

    // Update legacy inline profile without entering API Key -> omits apiKey in PUT payload.
    await user.click(screen.getByRole("button", { name: /Legacy Inline/ }));
    const modelInput = screen.getByPlaceholderText(/deepseek-v4-flash/);
    await user.clear(modelInput);
    await user.type(modelInput, "deepseek-v4-flash");
    await user.click(screen.getByRole("button", { name: "保存修改" }));

    expect(await screen.findByText("DeepSeek 配置已保存。")).toBeInTheDocument();
    const putCalls = calls.filter(
      (c) => c.method === "PUT" && c.path === "/api/admin/deepseek/profiles/legacy-inline",
    );
    expect(putCalls).toHaveLength(1);
    const firstPutBody = JSON.parse(String(putCalls[0]?.init?.body));
    expect(firstPutBody.apiKey).toBeUndefined();
    expect(firstPutBody.clearAPIKey).toBeUndefined();

    // Update with clearAPIKey checked.
    await user.click(screen.getByLabelText("清除已保存的 API Key"));
    await user.click(screen.getByRole("button", { name: "保存修改" }));
    const clearPutCalls = calls.filter(
      (c) => c.method === "PUT" && c.path === "/api/admin/deepseek/profiles/legacy-inline",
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
          c.path === "/api/admin/deepseek/profiles/legacy-inline/references",
      ),
    ).toBe(true);
    expect(
      calls.some(
        (c) =>
          c.method === "DELETE" &&
          c.path === "/api/admin/deepseek/profiles/legacy-inline",
      ),
    ).toBe(true);
  });

  it("offers off/medium/xhigh efforts, keeps deepseek_official non-selectable, omits profileID when clearAPIKey set, and has 重新检查", async () => {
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
          makeDeepSeekProfile({
            id: "legacy-official",
            name: "Legacy Official",
            providerType: "deepseek_official",
            baseURL: "https://api.deepseek.com",
            model: "deepseek-chat",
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
    const inlineTypeSelect = screen.getByLabelText(/接入方式/) as HTMLSelectElement;
    expect(
      Array.from(inlineTypeSelect.options).some(
        (opt) => opt.value === "deepseek_official",
      ),
    ).toBe(false);

    await user.click(screen.getByLabelText("清除已保存的 API Key"));
    await user.click(screen.getByRole("button", { name: "↻ 拉取模型" }));
    const discCall = calls.find((c) => c.path === "/api/admin/models/discover");
    expect(JSON.parse(String(discCall?.init?.body)).profileID).toBeUndefined();

    // Open advanced settings -> openai_compatible has off, medium, xhigh; existing legacy deepseek_official hides medium/xhigh and stays disabled.
    await user.click(screen.getByRole("button", { name: /高级设置/ }));
    const effortSelect = screen.getByLabelText("推理强度");
    expect(within(effortSelect).getByRole("option", { name: /关闭思考/ })).toBeInTheDocument();
    expect(within(effortSelect).getByRole("option", { name: "medium" })).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: /Legacy Official/ }));
    const legacySelect = screen.getByLabelText(/接入方式/) as HTMLSelectElement;
    const legacyOpt = Array.from(legacySelect.options).find(
      (opt) => opt.value === "deepseek_official",
    );
    expect(legacyOpt?.disabled).toBe(true);
    await user.click(screen.getByRole("button", { name: /高级设置/ }));
    const legacyEffortSelect = screen.getByLabelText("推理强度");
    expect(within(legacyEffortSelect).queryByRole("option", { name: "medium" })).toBeNull();
    expect(within(legacyEffortSelect).queryByRole("option", { name: "xhigh" })).toBeNull();
    expect(within(legacyEffortSelect).getByRole("option", { name: /关闭思考/ })).toBeInTheDocument();
  });

  it("parses K/M token limits in DeepSeek advanced fields and maps model_provider_not_found errors", async () => {
    const user = userEvent.setup();
    const { calls } = installMockFetch({
      "/api/admin/deepseek/profiles": (call) => {
        if (call.method === "POST") {
          const body = JSON.parse(String(call.init?.body ?? "{}"));
          if (body.providerId === "mp_missing") {
            return {
              status: 404,
              body: {
                error: {
                  code: "model_provider_not_found",
                  message: "model provider not found",
                },
              },
            };
          }
          return {
            status: 201,
            body: {
              profile: makeDeepSeekProfile({
                id: "ds-200k",
                name: body.name,
                providerId: body.providerId,
                contextWindow: body.contextWindow,
                builtIn: false,
                readOnly: false,
              }),
            },
          };
        }
        return { body: { profiles: [] } };
      },
    });

    const firstRender = render(<Harness />);
    await user.click(screen.getByRole("button", { name: "新增 DeepSeek 配置" }));
    await user.type(screen.getByLabelText(/名称/), "DS 200K");
    await user.selectOptions(screen.getByLabelText("模型提供方"), "mp_ds_chat");
    await user.type(screen.getByPlaceholderText(/deepseek-v4-flash/), "deepseek-chat");
    await user.click(screen.getByRole("button", { name: /高级设置/ }));
    await user.type(screen.getByLabelText("上下文窗口"), "200K");
    await user.click(screen.getByRole("button", { name: "保存配置" }));

    expect(await screen.findByText("DeepSeek 配置已创建。")).toBeInTheDocument();
    const okPost = calls.find(
      (c) => c.method === "POST" && c.path === "/api/admin/deepseek/profiles",
    );
    expect(JSON.parse(String(okPost?.init?.body))).toMatchObject({
      contextWindow: 200000,
    });
    firstRender.unmount();

    // Trigger model_provider_not_found error and verify Chinese message.
    render(
      <Harness
        initialProviders={[
          makeModelProvider({
            id: "mp_missing",
            name: "Gone GW",
            protocol: "openai_chat",
          }),
        ]}
      />,
    );
    await user.click(screen.getByRole("button", { name: "新增 DeepSeek 配置" }));
    await user.type(screen.getByLabelText(/名称/), "DS Missing GW");
    await user.selectOptions(screen.getByLabelText("模型提供方"), "mp_missing");
    await user.type(screen.getByPlaceholderText(/deepseek-v4-flash/), "deepseek-chat");
    await user.click(screen.getByRole("button", { name: "保存配置" }));

    expect(
      await screen.findByText(
        "保存没有完成：所选的模型提供方已不存在，请重新选择提供方或刷新页面。",
      ),
    ).toBeInTheDocument();
  });

  it("merges provider extraModels into model selector options", async () => {
    const user = userEvent.setup();
    installMockFetch({});
    render(
      <Harness
        initialProviders={[
          makeModelProvider({
            id: "mp_ds_extra",
            name: "DeepSeek Extra",
            protocol: "openai_chat",
            extraModels: ["ds-extra-alpha", "ds-extra-beta"],
          }),
        ]}
      />,
    );

    await user.click(await screen.findByRole("button", { name: "新增 DeepSeek 配置" }));
    await user.selectOptions(screen.getByLabelText("模型提供方"), "mp_ds_extra");
    await user.click(screen.getByRole("button", { name: "展开主模型列表" }));

    expect(await screen.findByText("ds-extra-alpha")).toBeInTheDocument();
    expect(screen.getByText("ds-extra-beta")).toBeInTheDocument();
  });
});
