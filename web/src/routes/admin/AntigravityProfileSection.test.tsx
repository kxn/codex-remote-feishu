import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { describe, expect, it } from "vitest";
import type { AntigravityProfileSummary } from "../../lib/types";
import { makeAntigravityProfile } from "../../test/fixtures";
import { installMockFetch } from "../../test/http";
import { AntigravityProfileSection } from "./AntigravityProfileSection";

function Harness({
  initialProfiles = [makeAntigravityProfile()],
}: {
  initialProfiles?: AntigravityProfileSummary[];
}) {
  const [profiles, setProfiles] = useState(initialProfiles);
  return (
    <AntigravityProfileSection
      loadError=""
      profiles={profiles}
      setProfiles={setProfiles}
      onReload={async () => {}}
    />
  );
}

describe("AntigravityProfileSection", () => {
  it("renders built-in default card and loads available agy models without exposing model provider selectors", async () => {
    installMockFetch({
      "/api/admin/antigravity/models": {
        body: {
          available: true,
          defaultModel: "gemini-2.5-pro",
          models: [
            { id: "gemini-2.5-pro", name: "Gemini 2.5 Pro", efforts: ["low", "high"] },
            { id: "claude-sonnet-4", name: "Claude Sonnet 4" },
          ],
        },
      },
    });

    render(<Harness />);

    expect(await screen.findByText("宿主机 agy 默认配置")).toBeInTheDocument();
    expect(await screen.findByText(/gemini-2\.5-pro/)).toBeInTheDocument();
    expect(screen.queryByLabelText("模型提供方")).not.toBeInTheDocument();
  });

  it("creates, updates, and deletes a custom Antigravity profile with reference warning", async () => {
    const user = userEvent.setup();
    const { calls } = installMockFetch({
      "/api/admin/antigravity/models": {
        body: {
          available: true,
          defaultModel: "gemini-2.5-pro",
          models: [
            { id: "gemini-2.5-pro", name: "Gemini 2.5 Pro", efforts: ["low", "high"] },
          ],
        },
      },
      "/api/admin/antigravity/profiles": (call) => {
        const body = JSON.parse(String(call.init?.body ?? "{}"));
        return {
          status: 201,
          body: {
            profile: makeAntigravityProfile({
              id: "agp_deep",
              builtIn: false,
              editable: true,
              deletable: true,
              name: body.name,
              model: body.model,
              reasoningEffort: body.reasoningEffort,
              instruction: body.instruction,
            }),
          },
        };
      },
      "/api/admin/antigravity/profiles/agp_deep": (call) => {
        if (call.method === "DELETE") {
          return { status: 204 };
        }
        const body = JSON.parse(String(call.init?.body ?? "{}"));
        return {
          status: 200,
          body: {
            profile: makeAntigravityProfile({
              id: "agp_deep",
              builtIn: false,
              editable: true,
              deletable: true,
              name: body.name,
              model: body.model,
              reasoningEffort: body.reasoningEffort,
              instruction: body.instruction,
            }),
          },
        };
      },
      "/api/admin/antigravity/profiles/agp_deep/references": {
        body: {
          profileID: "agp_deep",
          references: [{ kind: "team_role", name: "架构师", reason: "profile_in_use" }],
        },
      },
    });

    render(<Harness />);

    await user.click(screen.getByRole("button", { name: /新增配置/ }));
    await user.type(screen.getByLabelText(/名称/), "Gemini Pro High");
    await user.type(screen.getByLabelText("主模型"), "gemini-2.5-pro");
    await user.selectOptions(screen.getByLabelText("思考强度"), "high");
    await user.type(screen.getByLabelText("附加系统提示词"), "Prefer concise diff");
    await user.click(screen.getByRole("button", { name: "保存配置" }));

    expect(await screen.findByText("Antigravity 配置已创建。")).toBeInTheDocument();

    const nameInput = screen.getByLabelText(/名称/);
    await user.clear(nameInput);
    await user.type(nameInput, "Gemini Renamed");
    await user.click(screen.getByRole("button", { name: "保存修改" }));
    expect(await screen.findByText("Antigravity 配置已保存。")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "删除配置" }));
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText(/AI 团队角色 · 架构师/)).toBeInTheDocument();
    await user.click(within(dialog).getByRole("button", { name: "确认删除" }));
    expect(await screen.findByText("Antigravity 配置已删除。")).toBeInTheDocument();
    expect(calls.some((call) => call.method === "DELETE")).toBe(true);
  });

  it("bypasses backend model cache when clicking refresh button", async () => {
    const user = userEvent.setup();
    const { calls } = installMockFetch({
      "/api/admin/antigravity/models": {
        body: {
          available: true,
          models: [{ id: "gemini-2.5-flash", name: "Gemini 2.5 Flash", efforts: ["low"] }],
        },
      },
      "/api/admin/antigravity/models?refresh=1": {
        body: {
          available: true,
          models: [
            { id: "gemini-2.5-flash", name: "Gemini 2.5 Flash", efforts: ["low"] },
            { id: "gemini-3-pro", name: "Gemini 3 Pro", efforts: ["high"] },
          ],
        },
      },
    });

    render(<Harness />);
    await user.click(await screen.findByRole("button", { name: /新增配置/ }));
    expect(calls.filter((c) => c.path === "/api/admin/antigravity/models")).toHaveLength(1);

    await user.click(screen.getByRole("button", { name: "↻ 刷新可用模型" }));
    expect(
      calls.filter((c) => c.path === "/api/admin/antigravity/models?refresh=1"),
    ).toHaveLength(1);
    await user.click(screen.getByRole("button", { name: "展开主模型列表" }));
    expect(await screen.findByText(/gemini-3-pro/i)).toBeInTheDocument();
  });
});
