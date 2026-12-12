import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import {
  makeAntigravityProfile,
  makeApp,
  makeClaudeProfile,
  makeCodexProfile,
  makeDeepSeekProfile,
  makeModelProvider,
  makeOpenCodeProfile,
} from "../../test/fixtures";
import { installMockFetch } from "../../test/http";
import { BotSingleChatSettingsCard } from "./BotSingleChatSettingsCard";

function makeProps() {
  return {
    app: makeApp({
      id: "bot-free",
      name: "单聊助手",
      appId: "cli_free",
    }),
    nodes: [
      {
        id: "node:local",
        displayName: "本机节点 (Hub)",
        isLocal: true,
        status: "online",
        online: true,
        backendsDetail: [
          { backend: "codex", installed: true, version: "0.175.0" },
          { backend: "claude", installed: true },
        ],
      },
      {
        id: "mac-studio",
        displayName: "Mac Studio",
        isLocal: false,
        status: "online",
        online: true,
        backends: ["codex", "antigravity"],
        backendsDetail: [
          { backend: "codex", installed: true, version: "0.176.0" },
          { backend: "claude", installed: false, reason: "claude not found" },
          { backend: "opencode", installed: false },
          { backend: "antigravity", installed: true },
          { backend: "deepseek", installed: false },
        ],
        localProfilesDetail: {
          codex: [{ id: "mac-fast", name: "mac-fast", model: "gpt-5.4", available: true }],
          antigravity: [{ id: "default", name: "本机默认", available: true }],
        },
      },
    ],
    codexProfiles: [makeCodexProfile()],
    claudeProfiles: [makeClaudeProfile()],
    openCodeProfiles: [makeOpenCodeProfile()],
    deepSeekProfiles: [makeDeepSeekProfile()],
    antigravityProfiles: [makeAntigravityProfile()],
    modelProviders: [
      makeModelProvider({
        id: "mp_keyed",
        name: "Keyed OpenAI",
        protocol: "openai_responses",
        hasAPIKey: true,
        extraModels: ["gpt-5.4", "gpt-5.4-mini"],
      }),
      makeModelProvider({
        id: "mp_oauth",
        name: "OAuth Keyless Provider",
        protocol: "openai_responses",
        hasAPIKey: false,
      }),
      makeModelProvider({
        id: "mp_anth",
        name: "Keyed Anthropic",
        protocol: "anthropic_messages",
        hasAPIKey: true,
      }),
    ],
    globalDefaults: {
      defaultAccessMode: "confirm",
      defaultReasoningEffort: "medium",
    },
  };
}

describe("BotSingleChatSettingsCard", () => {
  it("enforces 3-level cascading, hides OAuth in hub_dispatch, supports ModelComboInput, and saves config", async () => {
    const user = userEvent.setup();
    const onConfigSaved = vi.fn();
    const { calls } = installMockFetch({
      "/api/admin/feishu/apps/bot-free/single-chat-config": (call) => {
        if (call.method === "PUT") {
          const body = JSON.parse(String(call.init?.body ?? "{}"));
          return {
            body: {
              config: body,
            },
          };
        }
        return {
          body: {
            config: {
              nodeId: "node:local",
              nodeLockMode: "flexible",
              backend: "codex",
              codexProfileId: "codex-native",
              desiredAccessMode: "",
              desiredReasoningEffort: "",
            },
          },
        };
      },
    });

    render(<BotSingleChatSettingsCard {...makeProps()} onConfigSaved={onConfigSaved} />);

    // Select remote node Mac Studio
    const nodeSelect = await screen.findByLabelText("执行节点");
    await user.selectOptions(nodeSelect, "mac-studio");

    // Lock node mode
    await user.selectOptions(screen.getByLabelText("节点锁定模式"), "pinned");

    // Backend select disables uninstalled backends with clear label
    const claudeOpt = screen.getByRole("option", {
      name: "Claude Code（该节点未安装）",
    }) as HTMLOptionElement;
    expect(claudeOpt.disabled).toBe(true);
    const codexOpt = screen.getByRole("option", { name: "Codex" }) as HTMLOptionElement;
    expect(codexOpt.disabled).toBe(false);

    // Remote local profile visible under node_local
    expect(
      screen.getByRole("option", { name: "mac-fast（gpt-5.4）" }),
    ).toBeInTheDocument();

    // Switch to hub_dispatch -> only API-key & backend-compatible providers visible
    await user.selectOptions(screen.getByLabelText("单聊模型来源"), "hub_dispatch");
    expect(
      screen.getByRole("option", { name: /Keyed OpenAI/ }),
    ).toBeInTheDocument();
    expect(
      screen.queryByRole("option", { name: /OAuth Keyless Provider/ }),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole("option", { name: /Keyed Anthropic/ }),
    ).not.toBeInTheDocument();

    await user.selectOptions(screen.getByLabelText("Hub API-Key 模型提供方"), "mp_keyed");
    const modelCombo = screen.getByLabelText("下发模型");
    await user.clear(modelCombo);
    await user.type(modelCombo, "gpt-5.4");

    // Per-bot preferences include global default option
    expect(
      screen.getByRole("option", { name: /跟随全局默认（确认执行 \(confirm\)）/ }),
    ).toBeInTheDocument();
    await user.selectOptions(screen.getByLabelText("单聊权限与审批模式"), "accept_edits");
    await user.selectOptions(screen.getByLabelText("单聊推理强度"), "high");

    await user.click(screen.getByRole("button", { name: "保存单聊配置" }));
    expect(await screen.findByText("单聊执行配置已保存。")).toBeInTheDocument();

    const putCall = calls.find(
      (c) =>
        c.method === "PUT" &&
        c.path === "/api/admin/feishu/apps/bot-free/single-chat-config",
    );
    expect(JSON.parse(String(putCall?.init?.body))).toMatchObject({
      nodeId: "mac-studio",
      nodeLockMode: "pinned",
      backend: "codex",
      remoteModelSource: "hub_dispatch",
      remoteHubProviderId: "mp_keyed",
      remoteHubModel: "gpt-5.4",
      desiredAccessMode: "accept_edits",
      desiredReasoningEffort: "high",
    });
    expect(onConfigSaved).toHaveBeenCalledTimes(1);
  });

  it("shows legacy uninstalled backend warning and surfaces 409 bot_busy error on save", async () => {
    const user = userEvent.setup();
    installMockFetch({
      "/api/admin/feishu/apps/bot-free/single-chat-config": (call) => {
        if (call.method === "PUT") {
          return {
            status: 409,
            body: {
              error: {
                code: "bot_busy",
                message: "该机器人当前有正在运行的单聊回合，请稍后再试。",
              },
            },
          };
        }
        return {
          body: {
            config: {
              nodeId: "mac-studio",
              nodeLockMode: "flexible",
              backend: "claude",
            },
          },
        };
      },
    });

    render(<BotSingleChatSettingsCard {...makeProps()} />);

    expect(
      await screen.findByText(/当前保存的对话后端「Claude Code」在节点「Mac Studio」上未安装/),
    ).toBeInTheDocument();

    await user.selectOptions(screen.getByLabelText("单聊对话后端"), "codex");
    await user.click(screen.getByRole("button", { name: "保存单聊配置" }));

    expect(
      await screen.findByText("该机器人当前有正在运行的单聊回合，请稍后再试。"),
    ).toBeInTheDocument();
  });

  it("supports Codex Live in single-chat selector, hides profile picker, and locks remote source to node_local", async () => {
    const user = userEvent.setup();
    const { calls } = installMockFetch({
      "/api/admin/feishu/apps/bot-free/single-chat-config": (call) => {
        if (call.method === "PUT") {
          return {
            body: {
              config: JSON.parse(String(call.init?.body ?? "{}")),
            },
          };
        }
        return {
          body: {
            config: {
              nodeId: "node:local",
              nodeLockMode: "flexible",
              backend: "codex",
            },
          },
        };
      },
    });

    const props = makeProps();
    props.nodes[0].backendsDetail!.push({
      backend: "codex-live",
      installed: true,
      version: "0.177.3",
    });
    props.nodes[1].backends!.push("codex-live");
    props.nodes[1].backendsDetail!.push({
      backend: "codex-live",
      installed: true,
      version: "0.177.3",
    });

    render(<BotSingleChatSettingsCard {...props} />);

    const backendSelect = await screen.findByLabelText("单聊对话后端");
    await user.selectOptions(backendSelect, "codex-live");

    expect(screen.queryByLabelText("本地模型配置")).not.toBeInTheDocument();
    expect(screen.getByText(/Codex Live 直接接入本机共享 Codex Daemon/)).toBeInTheDocument();

    await user.selectOptions(screen.getByLabelText("执行节点"), "mac-studio");
    const sourceSelect = screen.getByLabelText("单聊模型来源") as HTMLSelectElement;
    expect(sourceSelect).toBeDisabled();
    expect(sourceSelect.value).toBe("node_local");
    expect(screen.queryByLabelText("节点本地配置")).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "保存单聊配置" }));
    const putCall = calls.find((c) => c.method === "PUT");
    expect(putCall).toBeTruthy();
    const body = JSON.parse(String(putCall!.init?.body ?? "{}"));
    expect(body.backend).toBe("codex-live");
    expect(body.remoteModelSource).toBe("node_local");
  });
});
