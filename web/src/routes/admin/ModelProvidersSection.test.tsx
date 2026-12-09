import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { describe, expect, it, vi } from "vitest";
import type { ModelProviderSummary } from "../../lib/types";
import { makeModelProvider } from "../../test/fixtures";
import { installMockFetch } from "../../test/http";
import { ModelProvidersSection } from "./ModelProvidersSection";

function Harness({
  initialProviders = [],
  onProvidersChanged = vi.fn(),
}: {
  initialProviders?: ModelProviderSummary[];
  onProvidersChanged?: () => void;
}) {
  const [providers, setProviders] = useState(initialProviders);
  return (
    <ModelProvidersSection
      loadError=""
      providers={providers}
      setProviders={setProviders}
      onProvidersChanged={onProvidersChanged}
      onReload={async () => {}}
    />
  );
}

describe("ModelProvidersSection", () => {
  it("exposes strictly the 4 selectable protocols and never allows creating deepseek_official", async () => {
    render(<Harness />);

    const protocolSelect = screen.getByLabelText("协议类型") as HTMLSelectElement;
    const optionValues = Array.from(protocolSelect.options).map((opt) => ({
      value: opt.value,
      disabled: opt.disabled,
    }));

    expect(optionValues).toEqual([
      { value: "openai_responses", disabled: false },
      { value: "openai_chat", disabled: false },
      { value: "anthropic_messages", disabled: false },
      { value: "google_gemini", disabled: false },
    ]);
    expect(
      optionValues.some((opt) => opt.value === "deepseek_official"),
    ).toBe(false);
  });

  it("allows creating google_gemini without baseURL and local endpoint without API Key", async () => {
    const user = userEvent.setup();
    const onProvidersChanged = vi.fn();
    const { calls } = installMockFetch({
      "/api/admin/model-providers": (call) => {
        const body = JSON.parse(String(call.init?.body ?? "{}"));
        return {
          status: 201,
          body: {
            provider: makeModelProvider({
              id: "mp_gemini",
              name: body.name,
              protocol: body.protocol,
              baseURL: body.baseURL || "",
              hasAPIKey: Boolean(body.apiKey),
              extraModels: body.extraModels ?? [],
            }),
          },
        };
      },
      "/api/admin/model-providers/mp_gemini/references": {
        body: { references: [] },
      },
    });

    render(<Harness onProvidersChanged={onProvidersChanged} />);

    await user.type(screen.getByLabelText(/名称/), "Gemini Studio");
    await user.selectOptions(screen.getByLabelText("协议类型"), "google_gemini");
    expect(screen.getByLabelText(/端点地址/)).not.toBeRequired();

    await user.type(
      screen.getByPlaceholderText(/多个模型用逗号分隔/),
      "gemini-2.5-pro, gemini-2.5-flash",
    );
    await user.click(screen.getByRole("button", { name: "保存提供方" }));

    expect(await screen.findByText("模型提供方已创建。")).toBeInTheDocument();
    expect(onProvidersChanged).toHaveBeenCalledTimes(1);

    const createCall = calls.find(
      (call) =>
        call.path === "/api/admin/model-providers" && call.method === "POST",
    );
    expect(JSON.parse(String(createCall?.init?.body ?? "{}"))).toEqual({
      name: "Gemini Studio",
      protocol: "google_gemini",
      baseURL: "",
      extraModels: ["gemini-2.5-pro", "gemini-2.5-flash"],
    });
  });

  it("discovers models, updates provider, surfaces 409 protocol conflict, and deletes with references", async () => {
    const user = userEvent.setup();
    const initial = makeModelProvider({
      id: "mp_shared",
      revision: 2,
      etag: '"model-provider:mp_shared:2"',
      name: "Shared OpenAI",
      protocol: "openai_chat",
      baseURL: "https://api.shared.local/v1",
      hasAPIKey: true,
      extraModels: ["gpt-5"],
      referenceCount: 1,
    });
    const { calls } = installMockFetch({
      "/api/admin/model-providers/mp_shared/references": {
        body: {
          references: [
            { kind: "opencode_profile", name: "Work OC", reason: "provider_in_use" },
          ],
        },
      },
      "/api/admin/model-providers/discover-models": {
        body: {
          models: [{ id: "gpt-5.4" }, { id: "gpt-5.4-mini" }],
        },
      },
      "/api/admin/model-providers/mp_shared": (call) => {
        if (call.method === "DELETE") {
          return { status: 204 };
        }
        const body = JSON.parse(String(call.init?.body ?? "{}"));
        if (body.protocol === "openai_responses") {
          return {
            status: 409,
            body: {
              error: {
                code: "model_provider_protocol_conflict",
                message: "new protocol is incompatible with referencing profiles",
                details: {
                  references: [
                    { kind: "opencode_profile", name: "Work OC", reason: "provider_in_use" },
                  ],
                },
              },
            },
          };
        }
        return {
          status: 200,
          body: {
            provider: makeModelProvider({
              ...initial,
              revision: 3,
              etag: '"model-provider:mp_shared:3"',
              name: body.name,
              protocol: body.protocol ?? initial.protocol,
              baseURL: body.baseURL,
              hasAPIKey: !body.clearAPIKey,
              extraModels: body.extraModels ?? [],
            }),
          },
        };
      },
    });

    render(<Harness initialProviders={[initial]} />);

    expect(await screen.findByText(/OpenCode 配置 · Work OC/)).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "↻ 拉取模型" }));
    expect(await screen.findByText(/已拉取 2 个模型/)).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "+ gpt-5.4" }));
    expect(screen.getByDisplayValue("gpt-5, gpt-5.4")).toBeInTheDocument();

    await user.selectOptions(screen.getByLabelText("协议类型"), "openai_responses");
    await user.click(screen.getByRole("button", { name: "保存修改" }));
    expect(
      await screen.findByText(/新协议与当前已引用该提供方的配置不兼容/),
    ).toBeInTheDocument();

    await user.selectOptions(screen.getByLabelText("协议类型"), "openai_chat");
    await user.click(screen.getByLabelText("清除已保存的 API Key"));
    await user.click(screen.getByRole("button", { name: "保存修改" }));
    expect(await screen.findByText("模型提供方已保存。")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "删除提供方" }));
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText(/OpenCode 配置 · Work OC/)).toBeInTheDocument();
    await user.click(within(dialog).getByRole("button", { name: "确认删除" }));
    expect(await screen.findByText("模型提供方已删除。")).toBeInTheDocument();
    expect(calls.some((call) => call.method === "DELETE")).toBe(true);
  });

  it("displays read-only legacy warning for existing deepseek_official provider and lets user migrate protocol", async () => {
    const user = userEvent.setup();
    const legacy = makeModelProvider({
      id: "mp_ds",
      name: "Legacy DeepSeek",
      protocol: "deepseek_official",
      legacyProtocol: true,
      supportedBackends: ["deepseek"],
      baseURL: "https://api.deepseek.com",
      hasAPIKey: true,
    });
    const { calls } = installMockFetch({
      "/api/admin/model-providers/mp_ds/references": { body: { references: [] } },
      "/api/admin/model-providers/mp_ds": (call) => {
        const body = JSON.parse(String(call.init?.body ?? "{}"));
        return {
          status: 200,
          body: {
            provider: makeModelProvider({
              ...legacy,
              protocol: body.protocol,
              legacyProtocol: false,
            }),
          },
        };
      },
    });

    render(<Harness initialProviders={[legacy]} />);

    expect(
      screen.getByText(/历史兼容协议（DeepSeek Official）/),
    ).toBeInTheDocument();
    const protocolSelect = screen.getByLabelText("协议类型") as HTMLSelectElement;
    const legacyOption = Array.from(protocolSelect.options).find(
      (opt) => opt.value === "deepseek_official",
    );
    expect(legacyOption?.disabled).toBe(true);

    await user.selectOptions(protocolSelect, "openai_chat");
    await user.click(screen.getByRole("button", { name: "保存修改" }));
    expect(await screen.findByText("模型提供方已保存。")).toBeInTheDocument();

    const updateCall = calls.find((call) => call.method === "PUT");
    expect(JSON.parse(String(updateCall?.init?.body ?? "{}")).protocol).toBe(
      "openai_chat",
    );
  });

  it("hydrates latest provider from 412 revision conflict details on save", async () => {
    const user = userEvent.setup();
    const initial = makeModelProvider({
      id: "mp_concurrent",
      name: "Shared One",
      revision: 1,
      etag: '"mp-rev-1"',
      protocol: "openai_chat",
      baseURL: "https://one.example/v1",
    });
    installMockFetch({
      "/api/admin/model-providers/mp_concurrent/references": { body: { references: [] } },
      "/api/admin/model-providers/mp_concurrent": {
        status: 412,
        body: {
          error: {
            code: "model_provider_revision_conflict",
            message: "the model provider changed",
            details: {
              provider: makeModelProvider({
                ...initial,
                revision: 2,
                etag: '"mp-rev-2"',
                name: "Shared Latest Name",
              }),
            },
          },
        },
      },
    });

    render(<Harness initialProviders={[initial]} />);
    await user.click(await screen.findByRole("button", { name: /Shared One/ }));
    await user.click(screen.getByRole("button", { name: "保存修改" }));

    expect(await screen.findByText(/保存没有完成/)).toBeInTheDocument();
    expect(screen.getByLabelText(/名称/)).toHaveValue("Shared Latest Name");
  });

  it("shows 支持跨机下发 badge on API-Key providers and 仅本机可用 on keyless/OAuth providers", async () => {
    const keyed = makeModelProvider({
      id: "mp_keyed",
      name: "Hub Keyed Provider",
      protocol: "openai_responses",
      hasAPIKey: true,
    });
    const keyless = makeModelProvider({
      id: "mp_local",
      name: "Local No-Key Provider",
      protocol: "openai_chat",
      hasAPIKey: false,
    });

    installMockFetch({
      "/api/admin/model-providers/mp_keyed/references": { body: { references: [] } },
      "/api/admin/model-providers/mp_local/references": { body: { references: [] } },
    });

    render(<Harness initialProviders={[keyed, keyless]} />);

    const keyedListBtn = await screen.findByRole("button", { name: /Hub Keyed Provider/ });
    expect(within(keyedListBtn).getByText("支持跨机下发")).toBeInTheDocument();

    const localListBtn = screen.getByRole("button", { name: /Local No-Key Provider/ });
    expect(within(localListBtn).getByText("仅本机可用")).toBeInTheDocument();

    expect(
      screen.getByText(/可用于远端节点「Hub API-Key 跨机下发」模式/),
    ).toBeInTheDocument();
  });
});
