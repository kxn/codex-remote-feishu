import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import { installMockFetch } from "../../test/http";
import { SingleChatDefaultsSection } from "./SingleChatDefaultsSection";

describe("SingleChatDefaultsSection", () => {
  it("loads and updates global single-chat defaults without blocking warnings", async () => {
    const user = userEvent.setup();
    const onUpdated = vi.fn();
    const { calls } = installMockFetch({
      "/api/admin/single-chat-defaults": (call) => {
        if (call.method === "PUT") {
          const body = JSON.parse(String(call.init?.body ?? "{}"));
          return {
            body: {
              settings: body,
            },
          };
        }
        return {
          body: {
            defaultAccessMode: "confirm",
            defaultReasoningEffort: "medium",
          },
        };
      },
    });

    render(<SingleChatDefaultsSection onUpdated={onUpdated} />);

    const accessSelect = (await screen.findByLabelText(
      "全局默认权限与审批模式",
    )) as HTMLSelectElement;
    const reasoningSelect = screen.getByLabelText(
      "全局默认推理强度",
    ) as HTMLSelectElement;
    expect(accessSelect.value).toBe("confirm");
    expect(reasoningSelect.value).toBe("medium");
    expect(
      screen.getByText(/系统会自动匹配最接近的支持档位，不弹阻塞提示/),
    ).toBeInTheDocument();

    await user.selectOptions(accessSelect, "plan");
    await user.selectOptions(reasoningSelect, "xhigh");
    await user.click(screen.getByRole("button", { name: "保存默认偏好" }));

    expect(
      await screen.findByText("全局单聊默认设置已保存。"),
    ).toBeInTheDocument();
    const putCall = calls.find(
      (c) => c.method === "PUT" && c.path === "/api/admin/single-chat-defaults",
    );
    expect(JSON.parse(String(putCall?.init?.body))).toEqual({
      defaultAccessMode: "plan",
      defaultReasoningEffort: "xhigh",
    });
    expect(onUpdated).toHaveBeenCalledWith({
      defaultAccessMode: "plan",
      defaultReasoningEffort: "xhigh",
    });
  });
});
