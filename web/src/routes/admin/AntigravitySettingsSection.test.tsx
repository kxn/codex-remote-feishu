import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import { AntigravitySettingsSection } from "./AntigravitySettingsSection";
import type { AntigravitySettingsResponse } from "../../lib/types";

function makeSettingsResponse(
  overrides: Partial<AntigravitySettingsResponse> = {},
): AntigravitySettingsResponse {
  return {
    settings: {
      promptInjectionMode: "rule_file",
      ...(overrides.settings ?? {}),
    },
    effectivePromptInjectionMode: overrides.effectivePromptInjectionMode ?? "rule_file",
    envOverridePromptInjectionMode: overrides.envOverridePromptInjectionMode,
    resolvedBinary: overrides.resolvedBinary ?? "/usr/local/bin/agy",
    binaryAvailable: overrides.binaryAvailable ?? true,
    binaryError: overrides.binaryError,
  };
}

describe("AntigravitySettingsSection", () => {
  it("renders default rule_file mode, binary status, and saves mode change", async () => {
    const user = userEvent.setup();
    const onSave = vi.fn();

    render(
      <AntigravitySettingsSection
        loadError=""
        loading={false}
        saving={false}
        settings={makeSettingsResponse()}
        onReload={vi.fn()}
        onSave={onSave}
      />,
    );

    expect(screen.getByRole("heading", { name: "Antigravity (agy)" })).toBeInTheDocument();
    expect(screen.getByText("本机 agy 可用")).toBeInTheDocument();

    const select = screen.getByLabelText("角色守则注入方式") as HTMLSelectElement;
    expect(select.value).toBe("rule_file");

    await user.selectOptions(select, "system_prompt_append");
    await user.click(screen.getByRole("button", { name: "保存设置" }));

    expect(onSave).toHaveBeenCalledTimes(1);
    expect(onSave).toHaveBeenCalledWith("system_prompt_append");
  });

  it("renders env override notice and unavailable binary status", () => {
    render(
      <AntigravitySettingsSection
        loadError=""
        loading={false}
        saving={false}
        settings={makeSettingsResponse({
          binaryAvailable: false,
          effectivePromptInjectionMode: "system_prompt_append",
          envOverridePromptInjectionMode: "system_prompt_append",
        })}
        onReload={vi.fn()}
        onSave={vi.fn()}
      />,
    );

    expect(screen.getByText("未检测到 agy 命令")).toBeInTheDocument();
    expect(
      screen.getByText(/当前已由运行环境强制使用「ACP 系统提示词追加」/),
    ).toBeInTheDocument();
  });

  it("renders load error and triggers reload", async () => {
    const user = userEvent.setup();
    const onReload = vi.fn();

    render(
      <AntigravitySettingsSection
        loadError="读取 Antigravity 设置失败"
        loading={false}
        saving={false}
        settings={null}
        onReload={onReload}
        onSave={vi.fn()}
      />,
    );

    expect(screen.getByText("读取 Antigravity 设置失败")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "重新加载" }));
    expect(onReload).toHaveBeenCalledTimes(1);
  });
});
