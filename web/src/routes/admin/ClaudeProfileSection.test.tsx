import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { describe, expect, it, vi } from "vitest";
import { ClaudeProfileSection } from "./ClaudeProfileSection";
import { makeClaudeProfile, makeModelProvider } from "../../test/fixtures";
import { installMockFetch } from "../../test/http";

describe("ClaudeProfileSection", () => {
  it("keeps editing user-facing and saves only the allowed fields", async () => {
    const user = userEvent.setup();
    const initialProfiles = [
      makeClaudeProfile(),
      makeClaudeProfile({
        id: "devseek",
        name: "DevSeek",
        authMode: "auth_token",
        baseURL: "https://api.example.com/v1",
        hasAuthToken: true,
        model: "mimo-v2.5-pro",
        smallModel: "mimo-v2.5-haiku",
        reasoningEffort: "high",
        builtIn: false,
        persisted: true,
        readOnly: false,
        contextPreference: {
          profileID: "devseek",
          revision: 2,
          etag: '"claude-context-preference:devseek:2"',
          mode: "claude_default",
        },
      }),
    ];
    const { calls } = installMockFetch({
      "/api/admin/claude/profiles/devseek": (call) => {
        const body = JSON.parse(String(call.init?.body ?? "{}"));
        return {
          body: {
            profile: makeClaudeProfile({
              id: "devseek-updated",
              name: body.name,
              authMode: "auth_token",
              baseURL: body.baseURL,
              hasAuthToken: true,
              model: body.model,
              smallModel: body.smallModel,
              reasoningEffort: body.reasoningEffort,
              builtIn: false,
              persisted: true,
              readOnly: false,
              contextPreference: {
                profileID: "devseek-updated",
                revision: 2,
                etag: '"claude-context-preference:devseek-updated:2"',
                mode: "claude_default",
              },
            }),
          },
        };
      },
      "/api/admin/claude/profiles": (call) => {
        const body = JSON.parse(String(call.init?.body ?? "{}"));
        return {
          status: 201,
          body: {
            profile: makeClaudeProfile({
              id: "new-profile",
              name: body.name,
              authMode: "auth_token",
              baseURL: body.baseURL,
              hasAuthToken: Boolean(body.authToken),
              model: body.model,
              smallModel: body.smallModel,
              reasoningEffort: body.reasoningEffort,
              builtIn: false,
              persisted: true,
              readOnly: false,
              contextPreference: {
                profileID: "new-profile",
                revision: 1,
                etag: '"claude-context-preference:new-profile:1"',
                mode: "claude_default",
              },
            }),
          },
        };
      },
      "/api/admin/claude/profiles/devseek-updated/context-preference": (call) => {
        const body = JSON.parse(String(call.init?.body ?? "{}"));
        return {
          body: {
            contextPreference: {
              profileID: "devseek-updated",
              revision: 3,
              etag: '"claude-context-preference:devseek:3"',
              mode: body.mode,
            },
          },
        };
      },
    });

    function Harness() {
      const [profiles, setProfiles] = useState(initialProfiles);
      return (
        <ClaudeProfileSection
          profiles={profiles}
          loadError=""
          modelProviders={[
            makeModelProvider({
              id: "mp_anth",
              name: "Anthropic GW",
              protocol: "anthropic_messages",
            }),
          ]}
          setProfiles={setProfiles}
          onReload={async () => {}}
        />
      );
    }

    render(<Harness />);

    await user.click(await screen.findByRole("button", { name: /DevSeek/ }));

    expect(screen.queryByText("认证方式")).not.toBeInTheDocument();
    expect(screen.queryByText("Token 状态")).not.toBeInTheDocument();
    expect(screen.queryByText("Token 处理方式")).not.toBeInTheDocument();
    expect(screen.queryByText(/不会再次回显/)).not.toBeInTheDocument();

    await user.clear(screen.getByLabelText(/名称/));
    await user.type(screen.getByLabelText(/名称/), "DevSeek 2");
    await user.clear(screen.getByLabelText("端点地址"));
    await user.type(screen.getByLabelText("端点地址"), "https://proxy.second/v1");
    const authTokenInput = screen.getByPlaceholderText("输入认证 Token") as HTMLInputElement;
    await user.type(authTokenInput, "updated-token");
    expect(authTokenInput.value).toBe("updated-token");
    await user.clear(screen.getByLabelText("主模型"));
    await user.type(screen.getByLabelText("主模型"), "claude-sonnet-4-6");
    await user.click(screen.getByRole("button", { name: /高级设置/ }));
    await user.clear(screen.getByLabelText("轻量模型"));
    await user.type(screen.getByLabelText("轻量模型"), "mimo-v2.6-mini");
    await user.selectOptions(screen.getByLabelText("推理强度"), "max");
    await user.selectOptions(screen.getByLabelText("上下文长度"), "extended_1m");
    await user.click(screen.getByRole("button", { name: "保存修改" }));

    expect(await screen.findByText("Claude 配置已保存。")).toBeInTheDocument();
    const updateCall = calls.find(
      (call) => call.method === "PUT" && call.path === "/api/admin/claude/profiles/devseek",
    );
    expect(updateCall).toBeDefined();
    expect(JSON.parse(String(updateCall?.init?.body))).toEqual({
      authMode: "auth_token",
      providerId: "",
      name: "DevSeek 2",
      baseURL: "https://proxy.second/v1",
      authToken: "updated-token",
      model: "claude-sonnet-4-6",
      smallModel: "mimo-v2.6-mini",
      subagentModel: "",
      reasoningEffort: "max",
      visionSupported: true,
      contextWindow: 1000000,
      maxOutputTokens: 0,
    });
    const preferenceCall = calls.find(
      (call) =>
        call.method === "PUT" &&
        call.path === "/api/admin/claude/profiles/devseek-updated/context-preference",
    );
    expect(preferenceCall).toBeDefined();
    expect((preferenceCall?.init?.headers as Record<string, string>)["If-Match"]).toBe(
      '"claude-context-preference:devseek-updated:2"',
    );
    expect(JSON.parse(String(preferenceCall?.init?.body))).toEqual({ mode: "extended_1m" });
    expect(await screen.findByRole("button", { name: /DevSeek 2/ })).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: /新增配置/ }));
    await user.click(screen.getByRole("button", { name: "保存配置" }));
    expect(await screen.findByText("请填写名称。")).toBeInTheDocument();

    await user.type(screen.getByLabelText(/名称/), "新配置");
    await user.selectOptions(screen.getByLabelText("模型提供方"), "mp_anth");
    await user.type(screen.getByLabelText("主模型"), "sonnet-4");
    await user.click(screen.getByRole("button", { name: /高级设置/ }));
    await user.type(screen.getByLabelText("轻量模型"), "haiku-4");
    await user.selectOptions(screen.getByLabelText("推理强度"), "medium");
    await user.click(screen.getByRole("button", { name: "保存配置" }));

    const createCall = calls.find(
      (call) => call.method === "POST" && call.path === "/api/admin/claude/profiles",
    );
    expect(createCall).toBeDefined();
    expect(JSON.parse(String(createCall?.init?.body))).toEqual({
      authMode: "provider",
      providerId: "mp_anth",
      name: "新配置",
      baseURL: "",
      model: "sonnet-4",
      smallModel: "haiku-4",
      subagentModel: "",
      reasoningEffort: "medium",
      visionSupported: false,
      contextWindow: 0,
      maxOutputTokens: 0,
    });
  });

  it("lets the built-in profile save the 1M context preference", async () => {
    const user = userEvent.setup();
    const { calls } = installMockFetch({
      "/api/admin/claude/profiles/default/context-preference": (call) => {
        const body = JSON.parse(String(call.init?.body ?? "{}"));
        return {
          body: {
            contextPreference: {
              profileID: "default",
              revision: 2,
              etag: '"claude-context-preference:default:2"',
              mode: body.mode,
            },
          },
        };
      },
    });

    render(
      <ClaudeProfileSection
        profiles={[
          makeClaudeProfile({
            contextPreference: {
              profileID: "default",
              revision: 1,
              etag: '"claude-context-preference:default:1"',
              mode: "claude_default",
            },
          }),
        ]}
        loadError=""
        setProfiles={() => {}}
        onReload={async () => {}}
      />,
    );

    expect(await screen.findByText("内建默认开启后使用 Sonnet 1M。")).toBeInTheDocument();
    await user.click(screen.getByLabelText("使用 1M 上下文"));
    await user.click(screen.getByRole("button", { name: "保存上下文偏好" }));

    expect(await screen.findByText("上下文偏好已保存。")).toBeInTheDocument();
    const preferenceCall = calls.find(
      (call) =>
        call.method === "PUT" &&
        call.path === "/api/admin/claude/profiles/default/context-preference",
    );
    expect(preferenceCall).toBeDefined();
    expect((preferenceCall?.init?.headers as Record<string, string>)["If-Match"]).toBe(
      '"claude-context-preference:default:1"',
    );
    expect(JSON.parse(String(preferenceCall?.init?.body))).toEqual({ mode: "extended_1m" });
  });

  it("saves and restores subagent model for Claude profiles", async () => {
    const user = userEvent.setup();
    const initialProfiles = [
      makeClaudeProfile(),
      makeClaudeProfile({
        id: "devseek",
        name: "DevSeek",
        authMode: "auth_token",
        baseURL: "https://api.example.com/v1",
        hasAuthToken: true,
        model: "mimo-v2.5-pro",
        smallModel: "mimo-v2.5-haiku",
        subagentModel: "mimo-v2.5-mini",
        reasoningEffort: "high",
        builtIn: false,
        persisted: true,
        readOnly: false,
        contextPreference: {
          profileID: "devseek",
          revision: 2,
          etag: '"claude-context-preference:devseek:2"',
          mode: "claude_default",
        },
      }),
    ];
    const { calls } = installMockFetch({
      "/api/admin/claude/profiles/devseek": (call) => {
        const body = JSON.parse(String(call.init?.body ?? "{}"));
        return {
          body: {
            profile: makeClaudeProfile({
              id: "devseek",
              name: body.name,
              authMode: "auth_token",
              baseURL: body.baseURL,
              hasAuthToken: true,
              model: body.model,
              smallModel: body.smallModel,
              subagentModel: body.subagentModel,
              reasoningEffort: body.reasoningEffort,
              builtIn: false,
              persisted: true,
              readOnly: false,
              contextPreference: {
                profileID: "devseek",
                revision: 3,
                etag: '"claude-context-preference:devseek:3"',
                mode: "claude_default",
              },
            }),
          },
        };
      },
    });

    function Harness() {
      const [profiles, setProfiles] = useState(initialProfiles);
      return (
        <ClaudeProfileSection
          profiles={profiles}
          loadError=""
          setProfiles={setProfiles}
          onReload={async () => {}}
        />
      );
    }

    render(<Harness />);
    await user.click(await screen.findByRole("button", { name: /DevSeek/ }));
    expect(screen.queryByLabelText(/指令/)).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: /高级设置/ }));

    expect(screen.getByLabelText("子代理模型")).toHaveValue("mimo-v2.5-mini");
    await user.clear(screen.getByLabelText("子代理模型"));
    await user.type(screen.getByLabelText("子代理模型"), "mimo-v2.5-mini-2");
    await user.click(screen.getByRole("button", { name: "保存修改" }));

    expect(await screen.findByText("Claude 配置已保存。")).toBeInTheDocument();
    const updateCall = calls.find(
      (call) => call.method === "PUT" && call.path === "/api/admin/claude/profiles/devseek",
    );
    expect(updateCall).toBeDefined();
    expect(JSON.parse(String(updateCall?.init?.body))).toMatchObject({
      subagentModel: "mimo-v2.5-mini-2",
    });
  });

  it("discovers models from endpoint, auto-syncs all capabilities on model switch, and saves custom limits", async () => {
    const user = userEvent.setup();
    const initialProfiles = [
      makeClaudeProfile(),
      makeClaudeProfile({
        id: "devseek",
        name: "DevSeek",
        authMode: "auth_token",
        baseURL: "https://api.example.com/v1",
        hasAuthToken: true,
        model: "claude-haiku-4-5",
        reasoningEffort: "medium",
        visionSupported: true,
        builtIn: false,
        persisted: true,
        readOnly: false,
        contextPreference: {
          profileID: "devseek",
          revision: 2,
          etag: '"claude-context-preference:devseek:2"',
          mode: "claude_default",
        },
      }),
    ];
    const { calls } = installMockFetch({
      "/api/admin/models/discover": {
        body: {
          models: [
            { id: "group/deepseek-v4.1-flash", matched: true },
            { id: "claude-sonnet-4-6", matched: true },
          ],
        },
      },
      "/api/admin/claude/profiles/devseek": (call) => {
        const body = JSON.parse(String(call.init?.body ?? "{}"));
        return {
          body: {
            profile: makeClaudeProfile({
              id: "devseek",
              name: body.name,
              authMode: "auth_token",
              baseURL: body.baseURL,
              hasAuthToken: true,
              model: body.model,
              smallModel: body.smallModel,
              subagentModel: body.subagentModel,
              reasoningEffort: body.reasoningEffort,
              visionSupported: body.visionSupported,
              contextWindow: body.contextWindow,
              maxOutputTokens: body.maxOutputTokens,
              builtIn: false,
              persisted: true,
              readOnly: false,
              contextPreference: {
                profileID: "devseek",
                revision: 2,
                etag: '"claude-context-preference:devseek:2"',
                mode: "claude_default",
              },
            }),
          },
        };
      },
      "/api/admin/claude/profiles/devseek/context-preference": (call) => {
        const body = JSON.parse(String(call.init?.body ?? "{}"));
        return {
          body: {
            contextPreference: {
              profileID: "devseek",
              revision: 3,
              etag: '"claude-context-preference:devseek:3"',
              mode: body.mode,
            },
          },
        };
      },
    });

    function Harness() {
      const [profiles, setProfiles] = useState(initialProfiles);
      return (
        <ClaudeProfileSection
          profiles={profiles}
          loadError=""
          setProfiles={setProfiles}
          onReload={async () => {}}
        />
      );
    }

    render(<Harness />);
    await user.click(await screen.findByRole("button", { name: /DevSeek/ }));
    await user.click(screen.getByRole("button", { name: "↻ 拉取模型" }));
    expect(await screen.findByText("已拉取 2 个模型")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "展开主模型列表" }));
    await user.pointer({
      keys: "[MouseLeft]",
      target: screen.getByRole("button", { name: /group\/deepseek-v4\.1-flash/ }),
    });

    expect(await screen.findByText(/匹配 DeepSeek V4\.1 Flash/)).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: /高级设置/ }));
    expect(screen.getByLabelText("推理强度")).toHaveValue("high");
    expect(screen.getByLabelText("上下文长度")).toHaveValue("extended_1m");
    expect(screen.getByRole("checkbox")).toBeChecked();

    await user.selectOptions(screen.getByLabelText("最大输出长度"), "65536");
    await user.click(screen.getByRole("button", { name: "保存修改" }));

    const updateCall = calls.find(
      (call) => call.method === "PUT" && call.path === "/api/admin/claude/profiles/devseek",
    );
    expect(JSON.parse(String(updateCall?.init?.body))).toMatchObject({
      model: "group/deepseek-v4.1-flash",
      reasoningEffort: "high",
      visionSupported: true,
      contextWindow: 1000000,
      maxOutputTokens: 65536,
    });

    // Verify Claude context options only contain default 200K & 1M and revert to claude_default works cleanly
    const ctxSelect = screen.getByLabelText("上下文长度") as HTMLSelectElement;
    expect(Array.from(ctxSelect.options).map((o) => o.value)).toEqual([
      "claude_default",
      "extended_1m",
    ]);
  });

  it("shows Grant expiry guidance cleanly when endpoint model discovery receives HTTP 410 text/plain", async () => {
    const user = userEvent.setup();
    window.history.replaceState({}, "", "/g/grant-123/admin/");
    const fetchMock = vi.mocked(fetch);
    fetchMock.mockResolvedValueOnce(
      new Response("grant not found", {
        status: 410,
        headers: { "Content-Type": "text/plain; charset=utf-8" },
      }),
    );

    try {
      render(
        <ClaudeProfileSection
          profiles={[
            makeClaudeProfile({
              id: "devseek",
              name: "DevSeek",
              authMode: "auth_token",
              baseURL: "https://api.example.com/v1",
              hasAuthToken: true,
              model: "group/deepseek-v4.1-flash",
              builtIn: false,
              persisted: true,
              readOnly: false,
            }),
          ]}
          loadError=""
          setProfiles={() => {}}
          onReload={async () => {}}
        />,
      );

      await user.click(await screen.findByRole("button", { name: /DevSeek/ }));
      await user.click(screen.getByRole("button", { name: "↻ 拉取模型" }));

      expect(
        await screen.findByText(/临时访问链接（Grant）已过期或失效.*\/admin/),
      ).toBeInTheDocument();
    } finally {
      window.history.replaceState({}, "", "/");
    }
  });

  it("shows friendly message when deleting a Claude profile rejected as in use by team roles", async () => {
    const user = userEvent.setup();
    const initialProfiles = [
      makeClaudeProfile(),
      makeClaudeProfile({
        id: "teamclaude",
        name: "Team Claude",
        authMode: "auth_token",
        baseURL: "https://api.example.com",
        hasAuthToken: true,
        builtIn: false,
        persisted: true,
        readOnly: false,
      }),
    ];
    installMockFetch({
      "/api/admin/claude/profiles/teamclaude/references": {
        body: {
          profileID: "teamclaude",
          references: [{ kind: "team_role", name: "后端", reason: "assigned to AI team role" }],
        },
      },
      "/api/admin/claude/profiles/teamclaude": {
        status: 409,
        body: {
          error: {
            code: "claude_profile_in_use",
            message: "claude profile is still referenced",
            details: {
              profileID: "teamclaude",
              references: [{ kind: "team_role", name: "后端", reason: "assigned to AI team role" }],
            },
          },
        },
      },
    });

    function Harness() {
      const [profiles, setProfiles] = useState(initialProfiles);
      return (
        <ClaudeProfileSection
          profiles={profiles}
          loadError=""
          setProfiles={setProfiles}
          onReload={async () => {}}
        />
      );
    }

    render(<Harness />);
    await user.click(await screen.findByRole("button", { name: /Team Claude/ }));
    await user.click(screen.getByRole("button", { name: "删除配置" }));
    await user.click(screen.getByRole("button", { name: "确认删除" }));

    expect(
      await screen.findByText(
        "删除没有完成：这个配置仍被 AI 团队角色使用，请先切换相关角色的模型配置。",
      ),
    ).toBeInTheDocument();
  });

  it("merges provider extraModels into model selector options", async () => {
    const user = userEvent.setup();
    installMockFetch({});
    render(
      <ClaudeProfileSection
        profiles={[makeClaudeProfile()]}
        loadError=""
        modelProviders={[
          makeModelProvider({
            id: "mp_claude_extra",
            name: "Claude Extra",
            protocol: "anthropic_messages",
            extraModels: ["claude-extra-alpha", "claude-extra-beta"],
          }),
        ]}
        setProfiles={() => {}}
        onReload={async () => {}}
      />,
    );

    await user.click(await screen.findByRole("button", { name: /新增配置/ }));
    await user.selectOptions(screen.getByLabelText("模型提供方"), "mp_claude_extra");
    await user.click(screen.getByRole("button", { name: "展开主模型列表" }));

    expect(await screen.findByText("claude-extra-alpha")).toBeInTheDocument();
    expect(screen.getByText("claude-extra-beta")).toBeInTheDocument();
  });
});
