import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ConsoleRoute } from "./ConsoleRoute";

function jsonResp(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

function sampleSnapshot(projectId = "proj-1", projectName = "会员节上线") {
  return {
    project: {
      id: projectId,
      name: projectName,
      state: "running",
      stateLabel: "运行中",
      objective: "完成主会场布局与首轮回归验收。",
      tasksCount: 1,
      activeMembersCount: 1,
      pendingDecisionsCount: 1,
      updatedAt: "2026-12-12T03:20:00Z",
    },
    members: [
      {
        id: "m-lead",
        name: "陈策",
        role: "总控协调",
        status: "working",
        statusLabel: "工作中",
        lastAction: "协调移动端验收",
        currentTaskId: "t-1",
        currentTaskNumber: 12,
        activeRunId: "run-1",
        runs: [
          {
            id: "run-1",
            title: "#12 协调移动端验收",
            taskId: "t-1",
            taskNumber: 12,
            status: "running",
            statusLabel: "运行中",
            startedAt: "2026-12-12T03:15:00Z",
          },
        ],
      },
    ],
    tasks: [
      {
        id: "t-1",
        taskNumber: 12,
        displayId: "12",
        title: "核对领券弹窗状态",
        summary: "已完成桌面端与竖屏校准。",
        status: "running",
        statusLabel: "进行中",
        priority: "常规",
        ownerId: "m-lead",
        ownerName: "陈策",
        ownerRole: "总控协调",
        updatedAt: "2026-12-12T03:20:00Z",
        artifactIds: ["art-1"],
        decisionIds: ["dec-1"],
        runIds: ["run-1"],
        thread: [
          {
            id: "th-1",
            author: "陈策",
            role: "总控协调",
            isHuman: false,
            ts: "2026-12-12T03:18:00Z",
            text: "已同步给验收角色。",
          },
        ],
      },
    ],
    channelFeed: [
      {
        id: "f-1",
        seq: 1,
        channel: "主群",
        author: "陈策",
        role: "总控协调",
        isHuman: false,
        ts: "2026-12-12T03:19:00Z",
        text: "移动端布局已调通",
        taskRefs: ["12"],
      },
      {
        id: "f-2",
        seq: 2,
        channel: "工作间",
        author: "陈策",
        role: "总控协调",
        isHuman: false,
        ts: "2026-12-12T03:18:00Z",
        text: "核对优惠券批次限领上限",
        taskRefs: ["12"],
      },
    ],
    artifacts: [
      {
        id: "art-1",
        category: "验收报告",
        title: "首轮全流程验收报告",
        author: "陈策",
        updatedAt: "2026-12-12T03:17:00Z",
        taskId: "t-1",
        taskDisplay: "#12",
        excerpt: "正向用例全部通过。",
        hasContent: true,
      },
    ],
    decisions: [
      {
        id: "dec-1",
        title: "确定老客券包档位",
        status: "pending",
        statusLabel: "待确认",
        taskId: "t-1",
        taskDisplay: "#12",
        askedBy: "陈策",
        context: "请在飞书群回复方案编号。",
        options: [
          { key: "选项 1", name: "两档简化" },
          { key: "选项 2", name: "阶梯三档" },
        ],
      },
    ],
    generatedAt: "2026-12-12T03:20:00Z",
  };
}

describe("ConsoleRoute", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    window.history.replaceState({}, "", "/");
    delete document.documentElement.dataset.appRoute;
  });

  it("renders read-only team snapshot, switches channels/views, and inspects run logs & artifacts", async () => {
    window.history.replaceState({}, "", "/console/?project=proj-1");
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url = String(input);
      if (url.includes("/api/console/projects/proj-1/artifacts/art-1")) {
        return jsonResp({ id: "art-1", title: "首轮全流程验收报告", content: "报告正文细节" });
      }
      if (url.includes("/api/console/projects/proj-1/snapshot")) {
        return jsonResp(sampleSnapshot());
      }
      if (url.includes("/api/console/projects")) {
        return jsonResp({ projects: [sampleSnapshot().project] });
      }
      if (url.includes("/api/console/runs/run-1/logs")) {
        return jsonResp({
          runId: "run-1",
          status: "running",
          source: "live",
          steps: [{ id: "s1", ts: "03:15:10", level: "step", msg: "正在执行回归验证" }],
        });
      }
      return jsonResp({ ok: true });
    });

    const { container } = render(<ConsoleRoute />);

    await waitFor(() => {
      expect(screen.getByText("移动端布局已调通")).toBeInTheDocument();
    });

    // Strictly read-only: zero textarea or write/mutation buttons
    expect(container.querySelectorAll("textarea")).toHaveLength(0);
    expect(screen.queryByRole("button", { name: /^(批准|拒绝|暂停|恢复|发送)$/ })).toBeNull();

    const rail = screen.getByLabelText("频道与团队成员");

    // Switch to # 工作间
    fireEvent.click(within(rail).getByRole("button", { name: /工作间/ }));
    expect(screen.getByText("核对优惠券批次限领上限")).toBeInTheDocument();

    // Switch to 任务 and open trace logs
    fireEvent.click(within(rail).getByRole("button", { name: /^任务/ }));
    expect(screen.getByText("核对领券弹窗状态")).toBeInTheDocument();
    fireEvent.click(screen.getByText("核对领券弹窗状态"));
    fireEvent.click(screen.getByRole("button", { name: /执行轨迹/ }));
    await waitFor(() => {
      expect(screen.getByText("正在执行回归验证")).toBeInTheDocument();
    });

    // Switch to 交付产物 and inspect artifact content
    fireEvent.click(within(rail).getByRole("button", { name: /^交付产物/ }));
    fireEvent.click(screen.getByText("首轮全流程验收报告"));
    await waitFor(() => {
      expect(screen.getByText("报告正文细节")).toBeInTheDocument();
    });

    // Switch to 决策记录 and verify Feishu guidance
    fireEvent.click(within(rail).getByRole("button", { name: /^决策记录/ }));
    expect(
      screen.getByText("请在飞书群中回复确认选项（当前控制台为只读展示）。"),
    ).toBeInTheDocument();
  });

  it("shows Slot B error state on initial failure and Slot A banner on 401 expiry", async () => {
    window.history.replaceState({}, "", "/g/demo/console/");
    const fetchMock = vi
      .spyOn(globalThis, "fetch")
      .mockResolvedValueOnce(jsonResp({ error: { message: "暂时不可用" } }, 500))
      .mockResolvedValueOnce(jsonResp({ projects: [sampleSnapshot().project] }))
      .mockResolvedValueOnce(jsonResp(sampleSnapshot()))
      .mockResolvedValueOnce(jsonResp({ error: { code: "external_access_session_expired" } }, 401));

    render(<ConsoleRoute />);

    await waitFor(() => {
      expect(screen.getByText("项目实况加载失败")).toBeInTheDocument();
    });

    fireEvent.click(screen.getByRole("button", { name: "重新加载" }));
    await waitFor(() => {
      expect(screen.getByText("移动端布局已调通")).toBeInTheDocument();
    });

    // Trigger 401 via clicking artifact
    const rail = screen.getByLabelText("频道与团队成员");
    fireEvent.click(within(rail).getByRole("button", { name: /^交付产物/ }));
    fireEvent.click(screen.getByText("首轮全流程验收报告"));
    await waitFor(() => {
      expect(screen.getByRole("alert")).toHaveTextContent("/console");
    });
    expect(fetchMock).toHaveBeenCalled();
  });
});
