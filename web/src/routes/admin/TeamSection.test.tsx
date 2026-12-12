import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import { TeamSection } from "./TeamSection";
import {
  makeAntigravityProfile,
  makeApp,
  makeClaudeProfile,
  makeCodexProfile,
  makeDeepSeekProfile,
  makeOpenCodeProfile,
} from "../../test/fixtures";
import { installMockFetch } from "../../test/http";
import type { TeamProjectSummary, TeamRoleSummary } from "../../lib/types";

function makeTeamTestProps() {
  return {
    apps: [
      makeApp({ id: "bot-1", name: "负责人机器人", appId: "cli_lead" }),
      makeApp({ id: "bot-2", name: "测试机器人", appId: "cli_qa" }),
    ],
    codexProfiles: [
      makeCodexProfile(),
      makeCodexProfile({ id: "codex-fast", name: "Codex Fast", kind: "custom", editable: true, deletable: true }),
    ],
    claudeProfiles: [
      makeClaudeProfile(),
      makeClaudeProfile({ id: "claude-dev", name: "Claude Pro", builtIn: false, persisted: true, readOnly: false }),
    ],
    openCodeProfiles: [
      makeOpenCodeProfile(),
      makeOpenCodeProfile({ id: "oc-kimi", name: "Kimi K2", builtIn: false, persisted: true, readOnly: false }),
    ],
    deepSeekProfiles: [
      makeDeepSeekProfile(),
      makeDeepSeekProfile({ id: "ds-work", name: "DeepSeek Work", builtIn: false, persisted: true, readOnly: false }),
    ],
    antigravityProfiles: [
      makeAntigravityProfile(),
      makeAntigravityProfile({ id: "agp_deep", name: "Gemini Pro High", model: "gemini-2.5-pro", builtIn: false, editable: true, deletable: true }),
    ],
  };
}

describe("TeamSection", () => {
  it("loads team overview, renders role list, and updates an existing role", async () => {
    const user = userEvent.setup();
    const initialRoles: TeamRoleSummary[] = [
      {
        id: "role-lead",
        name: "TechLead",
        isLeader: true,
        responsibilities: "需求拆解与分工",
        backend: "codex",
        modelProfile: "",
        gatewayId: "bot-1",
      },
      {
        id: "role-dev",
        name: "后端开发",
        isLeader: false,
        responsibilities: "API 开发",
        backend: "claude",
        modelProfile: "",
        gatewayId: "bot-2",
      },
    ];

    const { calls } = installMockFetch({
      "/api/admin/team/overview": {
        body: { roles: initialRoles, projects: [] },
      },
      "/api/admin/team/roles/role-dev": (call) => {
        const body = JSON.parse(String(call.init?.body ?? "{}"));
        return {
          body: {
            role: {
              id: "role-dev",
              name: body.name,
              isLeader: body.isLeader,
              responsibilities: body.responsibilities,
              backend: body.backend,
              modelProfile: body.modelProfile,
              gatewayId: body.gatewayId,
            },
          },
        };
      },
    });

    render(<TeamSection {...makeTeamTestProps()} />);

    expect(await screen.findByRole("heading", { name: "AI 团队" })).toBeInTheDocument();
    expect(await screen.findByRole("button", { name: /TechLead/ })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /后端开发/ })).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: /后端开发/ }));
    const responsibilitiesInput = screen.getByLabelText("职责说明");
    await user.clear(responsibilitiesInput);
    await user.type(responsibilitiesInput, "负责后端 API 与数据库迁移");
    await user.selectOptions(screen.getByLabelText("模型配置"), "claude-dev");
    await user.click(screen.getByRole("button", { name: "保存修改" }));

    expect(await screen.findByText("AI 同事角色已保存。")).toBeInTheDocument();
    const updateCall = calls.find(
      (call) => call.method === "PUT" && call.path === "/api/admin/team/roles/role-dev",
    );
    expect(updateCall).toBeDefined();
    expect(JSON.parse(String(updateCall?.init?.body))).toEqual({
      name: "后端开发",
      archetype: "",
      isLeader: false,
      reviewerIsolation: false,
      planBeforeEdit: false,
      specialties: "",
      maxConcurrency: 1,
      responsibilities: "负责后端 API 与数据库迁移",
      systemPrompt: "",
      directChatEnabled: false,
      backend: "claude",
      modelProfile: "claude-dev",
      nodeId: "node:local",
      gatewayId: "bot-2",
    });
  });

  it("validates empty name, creates a new AI role bound to a Feishu bot, and deletes a role", async () => {
    const user = userEvent.setup();
    const { calls } = installMockFetch({
      "/api/admin/team/overview": {
        body: {
          roles: [],
          projects: [],
          archetypes: [
            {
              id: "verify-gate",
              name: "独立验收 / 审核门禁",
              label: "测试 / 独立盲审",
              summary: "独立对照需求与原始产物验收，不轻信实现者自述",
              defaultName: "测试验收",
              defaultLeader: false,
              reviewerIsolation: true,
              responsibilities:
                "负责独立验收与代码审查：所有结论必须对照真实代码、命令输出或实际界面核查，绝不轻信实现者的文字总结；只报告问题、复现步骤与核查依据，绝不自己动手改代码；测不到的部分诚实标明未验证。",
            },
          ],
        },
      },
      "/api/admin/team/roles": (call) => {
        const body = JSON.parse(String(call.init?.body ?? "{}"));
        return {
          body: {
            role: {
              id: "role-qa",
              name: body.name,
              isLeader: body.isLeader,
              responsibilities: body.responsibilities,
              backend: body.backend,
              modelProfile: body.modelProfile,
              gatewayId: body.gatewayId,
            },
          },
        };
      },
      "/api/admin/team/roles/role-qa": {
        body: { ok: true },
      },
    });

    render(<TeamSection {...makeTeamTestProps()} />);

    expect(await screen.findByRole("button", { name: /新增 AI 同事/ })).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: /新增 AI 同事/ }));
    await user.click(screen.getByRole("button", { name: "创建角色" }));
    expect(await screen.findByText("请填写同事角色名称。")).toBeInTheDocument();

    await user.type(screen.getByLabelText(/角色名称/), "QA 测试");
    await user.selectOptions(screen.getByLabelText("绑定飞书机器人"), "bot-2");
    await user.selectOptions(screen.getByLabelText("对话后端"), "opencode");
    await user.selectOptions(screen.getByLabelText("模型配置"), "oc-kimi");
    await user.type(screen.getByLabelText("职责说明"), "负责端到端回归测试");
    await user.click(screen.getByLabelText(/设为团队负责人/));
    await user.click(screen.getByRole("button", { name: "创建角色" }));

    expect(await screen.findByText("AI 同事角色已创建。")).toBeInTheDocument();
    const createCall = calls.find(
      (call) => call.method === "POST" && call.path === "/api/admin/team/roles",
    );
    expect(createCall).toBeDefined();
    expect(JSON.parse(String(createCall?.init?.body))).toEqual({
      name: "QA 测试",
      archetype: "",
      isLeader: true,
      reviewerIsolation: false,
      planBeforeEdit: false,
      specialties: "",
      maxConcurrency: 1,
      responsibilities: "负责端到端回归测试",
      systemPrompt: "",
      directChatEnabled: true,
      backend: "opencode",
      modelProfile: "oc-kimi",
      nodeId: "node:local",
      gatewayId: "bot-2",
    });

    await user.click(screen.getByRole("button", { name: "删除角色" }));
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByRole("heading", { name: "删除团队角色" })).toBeInTheDocument();
    await user.click(within(dialog).getByRole("button", { name: "确认删除" }));

    expect(await screen.findByText("团队角色已删除。")).toBeInTheDocument();
    expect(
      calls.some((call) => call.method === "DELETE" && call.path === "/api/admin/team/roles/role-qa"),
    ).toBe(true);
  });

  it("manages group projects and surfaces delete conflict errors", async () => {
    const user = userEvent.setup();
    const roleLead: TeamRoleSummary = {
      id: "role-lead",
      name: "TechLead",
      isLeader: true,
      responsibilities: "统筹",
      backend: "codex",
      modelProfile: "",
      gatewayId: "bot-1",
    };
    const projectItem: TeamProjectSummary = {
      id: "proj-1",
      name: "架构重构群",
      chatId: "oc_team_1",
      leaderRoleId: "role-lead",
      workspaceRoot: "/tmp/repo-a",
      status: "active",
      activeRuns: 1,
      openTasks: 2,
      pendingDecisions: 1,
      membersCount: 3,
    };

    const { calls } = installMockFetch({
      "/api/admin/team/overview": {
        body: { roles: [roleLead], projects: [projectItem] },
      },
      "/api/admin/team/roles/role-lead": {
        status: 409,
        body: {
          error: {
            code: "role_has_active_runs",
            message: "该角色当前有任务正在执行，请先暂停或停止后再删除。",
          },
        },
      },
      "/api/admin/team/projects/proj-1/pause": {
        body: { project: { ...projectItem, status: "paused" } },
      },
      "/api/admin/team/projects/proj-1/resume": {
        body: { project: { ...projectItem, status: "active" } },
      },
      "/api/admin/team/projects/proj-1/workspace": (call) => {
        const body = JSON.parse(String(call.init?.body ?? "{}"));
        return {
          body: { project: { ...projectItem, workspaceRoot: body.workspaceRoot } },
        };
      },
    });

    render(<TeamSection {...makeTeamTestProps()} />);

    expect(await screen.findByRole("button", { name: /TechLead/ })).toBeInTheDocument();
    await user.click(await screen.findByRole("button", { name: "删除角色" }));
    const dialog = await screen.findByRole("dialog");
    await user.click(within(dialog).getByRole("button", { name: "确认删除" }));
    expect(
      await screen.findByText(/该角色当前有任务正在执行，请先暂停或停止后再删除/),
    ).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "群协作项目 (1)" }));
    expect(await screen.findByRole("heading", { name: "架构重构群" })).toBeInTheDocument();
    expect(screen.getByText("进行中")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "暂停协作" }));
    expect(await screen.findByText("项目已暂停。")).toBeInTheDocument();
    expect(screen.getByText("已暂停")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "恢复协作" }));
    expect(await screen.findByText("项目已恢复运行。")).toBeInTheDocument();
    expect(screen.getByText("进行中")).toBeInTheDocument();

    const workspaceInput = screen.getByLabelText("工作目录");
    await user.clear(workspaceInput);
    await user.type(workspaceInput, "/tmp/repo-b");
    await user.click(screen.getByRole("button", { name: "保存目录" }));

    expect(await screen.findByText("项目工作目录已更新。")).toBeInTheDocument();
    const workspaceCall = calls.find(
      (call) => call.method === "PUT" && call.path === "/api/admin/team/projects/proj-1/workspace",
    );
    expect(workspaceCall).toBeDefined();
    expect(JSON.parse(String(workspaceCall?.init?.body))).toEqual({
      workspaceRoot: "/tmp/repo-b",
    });
  });

  it("fills role fields automatically from a built-in archetype preset", async () => {
    const user = userEvent.setup();
    const { calls } = installMockFetch({
      "/api/admin/team/overview": {
        body: {
          roles: [],
          projects: [],
          archetypes: [
            {
              id: "verify-gate",
              name: "独立验收 / 审核门禁",
              label: "测试 / 独立盲审",
              summary: "独立对照需求与原始产物验收，不轻信实现者自述",
              defaultName: "测试验收",
              defaultLeader: false,
              reviewerIsolation: true,
              responsibilities:
                "负责独立验收与代码审查：所有结论必须对照真实代码、命令输出或实际界面核查，绝不轻信实现者的文字总结；只报告问题、复现步骤与核查依据，绝不自己动手改代码；测不到的部分诚实标明未验证。",
            },
          ],
        },
      },
      "/api/admin/team/roles": (call) => {
        const body = JSON.parse(String(call.init?.body ?? "{}"));
        return {
          body: {
            role: {
              id: "role-qa-preset",
              ...body,
            },
          },
        };
      },
    });

    render(<TeamSection {...makeTeamTestProps()} />);

    await user.click(await screen.findByRole("button", { name: /新增 AI 同事/ }));
    await user.selectOptions(screen.getByLabelText("快捷角色模板"), "verify-gate");

    expect(screen.getByLabelText(/角色名称/)).toHaveValue("测试验收");
    expect(screen.getByLabelText(/独立验收视角/)).toBeChecked();
    expect(screen.getByLabelText("职责说明")).toHaveValue(
      "负责独立验收与代码审查：所有结论必须对照真实代码、命令输出或实际界面核查，绝不轻信实现者的文字总结；只报告问题、复现步骤与核查依据，绝不自己动手改代码；测不到的部分诚实标明未验证。",
    );

    await user.click(screen.getByRole("button", { name: "创建角色" }));
    expect(await screen.findByText("AI 同事角色已创建。")).toBeInTheDocument();

    const createCall = calls.find(
      (call) => call.method === "POST" && call.path === "/api/admin/team/roles",
    );
    expect(JSON.parse(String(createCall?.init?.body))).toMatchObject({
      name: "测试验收",
      archetype: "verify-gate",
      isLeader: false,
      reviewerIsolation: true,
    });
  });

  it("selects named Antigravity profiles and preserves legacy raw model IDs", async () => {
    const user = userEvent.setup();
    const { calls } = installMockFetch({
      "/api/admin/team/overview": {
        body: {
          roles: [
            {
              id: "role-legacy-agy",
              name: "旧版研究员",
              isLeader: false,
              responsibilities: "调研",
              backend: "antigravity",
              modelProfile: "gemini-4-neon",
              gatewayId: "bot-1",
            },
          ],
          projects: [],
          archetypes: [
            {
              id: "verify-gate",
              name: "独立验收 / 审核门禁",
              label: "测试 / 独立盲审",
              summary: "独立对照需求与原始产物验收，不轻信实现者自述",
              defaultName: "测试验收",
              defaultLeader: false,
              reviewerIsolation: true,
              responsibilities:
                "负责独立验收与代码审查：所有结论必须对照真实代码、命令输出或实际界面核查，绝不轻信实现者的文字总结；只报告问题、复现步骤与核查依据，绝不自己动手改代码；测不到的部分诚实标明未验证。",
            },
          ],
        },
      },
      "/api/admin/team/roles": (call) => {
        const body = JSON.parse(String(call.init?.body ?? "{}"));
        return {
          status: 201,
          body: {
            role: {
              id: "role-agy",
              ...body,
            },
          },
        };
      },
    });

    render(<TeamSection {...makeTeamTestProps()} />);

    await user.click(await screen.findByRole("button", { name: /旧版研究员/ }));
    expect(
      screen.getByRole("option", { name: "历史模型 ID：gemini-4-neon（兼容保留）" }),
    ).toBeInTheDocument();

    await user.click(await screen.findByRole("button", { name: /新增 AI 同事/ }));
    await user.type(screen.getByLabelText(/角色名称/), "架构师");
    await user.selectOptions(screen.getByLabelText("对话后端"), "antigravity");

    expect(
      await screen.findByRole("option", { name: "Gemini Pro High（gemini-2.5-pro）" }),
    ).toBeInTheDocument();
    await user.selectOptions(screen.getByLabelText("模型配置"), "agp_deep");
    await user.type(screen.getByLabelText("职责说明"), "负责架构设计");
    await user.click(screen.getByRole("button", { name: "创建角色" }));

    expect(await screen.findByText("AI 同事角色已创建。")).toBeInTheDocument();
    const createCall = calls.find(
      (call) => call.method === "POST" && call.path === "/api/admin/team/roles",
    );
    expect(JSON.parse(String(createCall?.init?.body))).toMatchObject({
      name: "架构师",
      backend: "antigravity",
      modelProfile: "agp_deep",
      responsibilities: "负责架构设计",
    });
  });

  it("warns when a leader uses a non-coordinator archetype preset", async () => {
    const user = userEvent.setup();
    installMockFetch({
      "/api/admin/team/overview": {
        body: {
          roles: [],
          projects: [],
          archetypes: [
            {
              id: "pa-coordinator",
              name: "统筹协调官（PA）",
              label: "主协调 / 默认负责人",
              summary: "统筹需求拆解、跨角色讨论组织与对人清晰汇报",
              defaultName: "统筹协调官",
              defaultLeader: true,
              reviewerIsolation: false,
              responsibilities: "负责项目统筹与研发闭环协调",
            },
            {
              id: "operator",
              name: "端到端执行工程师",
              label: "开发 / 一线执行",
              summary: "负责功能实现",
              defaultName: "开发工程师",
              defaultLeader: false,
              reviewerIsolation: false,
              responsibilities: "负责功能实现",
            },
          ],
        },
      },
    });

    render(<TeamSection {...makeTeamTestProps()} />);

    await user.click(await screen.findByRole("button", { name: /新增 AI 同事/ }));
    await user.selectOptions(screen.getByLabelText("快捷角色模板"), "operator");
    await user.click(screen.getByLabelText(/设为团队负责人/));

    expect(
      screen.getByText(/建议将团队负责人的快捷角色模板切换为「统筹协调官（PA）\(pa-coordinator\)」/),
    ).toBeInTheDocument();

    await user.selectOptions(screen.getByLabelText("快捷角色模板"), "pa-coordinator");
    expect(
      screen.queryByText(/建议将团队负责人的快捷角色模板切换为「统筹协调官（PA）\(pa-coordinator\)」/),
    ).not.toBeInTheDocument();
  });

  it("supports Role DM toggle defaults, saves systemPrompt, and lazily inspects & deletes role kit", async () => {
    const user = userEvent.setup();
    let currentKit = {
      roleId: "role-re",
      roleHomeDir: "/tmp/team-homes/role-re",
      skillsDir: "/tmp/team-homes/role-re/skills",
      binDir: "/tmp/team-homes/role-re/bin",
      toolsDir: "/tmp/team-homes/role-re/tools",
      skills: [
        {
          name: "apk-unpack",
          dirName: "apk-unpack",
          description: "反编译与脱壳分析",
          path: "/tmp/team-homes/role-re/skills/apk-unpack/SKILL.md",
        },
      ],
      tools: [
        {
          name: "jadx-cli",
          path: "/tmp/team-homes/role-re/bin/jadx-cli",
          executable: true,
          sizeBytes: 1024,
        },
      ],
    };

    const existingSpecialist: TeamRoleSummary = {
      id: "role-re",
      name: "逆向专家",
      isLeader: false,
      responsibilities: "APK 与 ELF 逆向",
      systemPrompt: "优先检查 JNI 导出符号。",
      directChatEnabled: true,
      backend: "claude",
      modelProfile: "claude-dev",
      gatewayId: "bot-2",
    };

    const { calls } = installMockFetch({
      "/api/admin/team/overview": {
        body: {
          roles: [existingSpecialist],
          projects: [],
          archetypes: [
            {
              id: "pa-coordinator",
              name: "统筹协调官（PA）",
              label: "主协调 / 默认负责人",
              summary: "统筹拆单",
              defaultName: "统筹协调官",
              defaultLeader: true,
              reviewerIsolation: false,
              responsibilities: "项目协调",
            },
          ],
        },
      },
      "/api/admin/team/roles": (call) => {
        const body = JSON.parse(String(call.init?.body ?? "{}"));
        return {
          body: {
            role: {
              id: "role-new-dm",
              ...body,
            },
          },
        };
      },
      "/api/admin/team/roles/role-re/kit": () => ({
        body: { kit: currentKit },
      }),
      "/api/admin/team/roles/role-re/kit/skills/apk-unpack": () => {
        currentKit = { ...currentKit, skills: [] };
        return { body: { kit: currentKit } };
      },
      "/api/admin/team/roles/role-re/kit/tools/jadx-cli": () => {
        currentKit = { ...currentKit, tools: [] };
        return { body: { kit: currentKit } };
      },
    });

    render(<TeamSection {...makeTeamTestProps()} />);

    // 1. Existing role displays 角色模式 badge and keeps kit collapsed without firing /kit request.
    expect(await screen.findByText(/· 角色模式/)).toBeInTheDocument();
    expect(calls.some((c) => c.path.includes("/kit"))).toBe(false);

    // 2. Expanding advanced section lazily loads skills & tools and allows deleting them.
    await user.click(screen.getByRole("button", { name: /高级：系统提示词与专属技能\/工具/ }));
    expect(await screen.findByText("apk-unpack")).toBeInTheDocument();
    expect(screen.getByText("反编译与脱壳分析")).toBeInTheDocument();
    expect(screen.getByText("jadx-cli")).toBeInTheDocument();
    expect(screen.getByLabelText("角色系统提示词（可选）")).toHaveValue("优先检查 JNI 导出符号。");

    await user.click(screen.getByRole("button", { name: "删除技能 apk-unpack" }));
    expect(screen.queryByText("apk-unpack")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "删除工具 jadx-cli" }));
    expect(screen.queryByText("jadx-cli")).not.toBeInTheDocument();
    expect(await screen.findByText(/尚未安装专属技能或工具/)).toBeInTheDocument();

    // 3. New role defaults directChatEnabled=true across presets; explicit uncheck/re-check toggles it.
    await user.click(screen.getByRole("button", { name: /新增 AI 同事/ }));
    expect(screen.getByLabelText("私聊固定为角色模式")).toBeChecked();

    await user.selectOptions(screen.getByLabelText("快捷角色模板"), "pa-coordinator");
    expect(screen.getByLabelText("私聊固定为角色模式")).toBeChecked();

    await user.click(screen.getByLabelText("私聊固定为角色模式"));
    expect(screen.getByLabelText("私聊固定为角色模式")).not.toBeChecked();
    await user.click(screen.getByLabelText("私聊固定为角色模式"));
    expect(screen.getByLabelText("私聊固定为角色模式")).toBeChecked();
    const planBeforeEditCheckbox = screen.getByLabelText("改代码前先报方案（供负责人核对）");
    expect(planBeforeEditCheckbox).not.toBeChecked();
    await user.click(planBeforeEditCheckbox);
    expect(planBeforeEditCheckbox).toBeChecked();
    await user.click(screen.getByRole("button", { name: /高级：系统提示词与专属技能\/工具/ }));
    await user.type(screen.getByLabelText("角色系统提示词（可选）"), "只读验证优先。");
    await user.click(screen.getByRole("button", { name: "创建角色" }));

    expect(await screen.findByText("AI 同事角色已创建。")).toBeInTheDocument();
    const createCall = calls.find(
      (call) => call.method === "POST" && call.path === "/api/admin/team/roles",
    );
    expect(JSON.parse(String(createCall?.init?.body))).toMatchObject({
      directChatEnabled: true,
      planBeforeEdit: true,
      systemPrompt: "只读验证优先。",
    });
  });

  it("supports selecting deepseek backend and deepseek profile for a team role", async () => {
    const user = userEvent.setup();
    const { calls } = installMockFetch({
      "/api/admin/team/overview": {
        body: { roles: [], projects: [] },
      },
      "/api/admin/team/roles": (call) => {
        const body = JSON.parse(String(call.init?.body ?? "{}"));
        return {
          status: 201,
          body: {
            role: {
              id: "role-ds",
              ...body,
            },
          },
        };
      },
    });

    render(<TeamSection {...makeTeamTestProps()} />);
    await user.click(await screen.findByRole("button", { name: /新增 AI 同事/ }));
    await user.type(screen.getByLabelText(/角色名称/), "DeepSeek 工程师");
    await user.selectOptions(screen.getByLabelText("对话后端"), "deepseek");
    await user.selectOptions(screen.getByLabelText("模型配置"), "ds-work");
    await user.click(screen.getByRole("button", { name: "创建角色" }));

    expect(await screen.findByText("AI 同事角色已创建。")).toBeInTheDocument();
    const createCall = calls.find(
      (call) => call.method === "POST" && call.path === "/api/admin/team/roles",
    );
    expect(JSON.parse(String(createCall?.init?.body))).toMatchObject({
      backend: "deepseek",
      modelProfile: "ds-work",
    });
  });

  it("renders Antigravity default option and deleted agp_ profile fallback label properly", async () => {
    const user = userEvent.setup();
    installMockFetch({
      "/api/admin/team/overview": {
        body: {
          roles: [
            {
              id: "role-default-agy",
              name: "默认反重力",
              backend: "antigravity",
              modelProfile: "default",
              responsibilities: "执行",
              gatewayId: "bot-1",
            },
            {
              id: "role-deleted-agp",
              name: "失效配置反重力",
              backend: "antigravity",
              modelProfile: "agp_deleted",
              responsibilities: "执行",
              gatewayId: "bot-1",
            },
          ],
          projects: [],
        },
      },
    });

    const props = makeTeamTestProps();
    render(<TeamSection {...props} />);

    await user.click(await screen.findByRole("button", { name: /默认反重力/ }));
    expect(screen.getByRole("option", { name: "本机默认" })).toBeInTheDocument();
    expect((screen.getByLabelText("模型配置") as HTMLSelectElement).value).toBe("default");
    // Checkbox label uses .checkbox-line styling
    expect(screen.getByText(/设为团队负责人/).closest("label")).toHaveClass("checkbox-line");

    await user.click(await screen.findByRole("button", { name: /失效配置反重力/ }));
    expect(
      screen.getByRole("option", { name: "已删除的 Antigravity 配置（agp_deleted）" }),
    ).toBeInTheDocument();
  });

  it("shows fallback option label when a non-Antigravity team role references a deleted profile", async () => {
    const user = userEvent.setup();
    installMockFetch({
      "/api/admin/team/overview": {
        body: {
          roles: [
            {
              id: "role-deleted-codex",
              name: "失效配置 Codex",
              backend: "codex",
              modelProfile: "cp_gone",
              responsibilities: "执行",
              gatewayId: "bot-1",
            },
          ],
          projects: [],
        },
      },
    });

    render(<TeamSection {...makeTeamTestProps()} />);
    await user.click(await screen.findByRole("button", { name: /失效配置 Codex/ }));
    expect(
      screen.getByRole("option", { name: "已删除的配置（cp_gone）" }),
    ).toBeInTheDocument();
  });

  it("selects execution node and prompts cutover confirmation modal on 409", async () => {
    const user = userEvent.setup();
    let attempt = 0;
    const { calls } = installMockFetch({
      "/api/admin/team/overview": {
        body: {
          roles: [],
          projects: [],
          nodes: [
            { id: "node:local", displayName: "本机节点 (Hub)", isLocal: true, status: "online", online: true },
            { id: "win-dev-01", displayName: "Windows-VS2022", isLocal: false, status: "online", online: true },
          ],
        },
      },
      "/api/admin/team/roles": (call) => {
        attempt++;
        const body = JSON.parse(String(call.init?.body ?? "{}"));
        if (attempt === 1 && !body.confirmResetSingleChat) {
          return {
            status: 409,
            body: {
              error: {
                code: "confirm_reset_single_chat_required",
                message: "该机器人曾运行过传统自由单聊模式，确认切换到团队角色？",
              },
            },
          };
        }
        return {
          body: {
            role: {
              id: "role-win",
              name: body.name,
              isLeader: false,
              responsibilities: body.responsibilities,
              backend: body.backend,
              modelProfile: body.modelProfile,
              nodeId: body.nodeId,
              bindingGeneration: 1,
              gatewayId: body.gatewayId,
            },
          },
        };
      },
    });

    render(<TeamSection {...makeTeamTestProps()} />);
    await user.click(await screen.findByRole("button", { name: /新增 AI 同事/ }));
    await user.type(screen.getByLabelText(/角色名称/), "Windows 构建员");
    await user.selectOptions(screen.getByLabelText("运行节点"), "win-dev-01");
    await user.click(screen.getByRole("button", { name: "创建角色" }));

    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByRole("heading", { name: "确认切换机器人至团队角色" })).toBeInTheDocument();
    await user.click(within(dialog).getByRole("button", { name: "确认并切换" }));

    expect(await screen.findByText("AI 同事角色已创建。")).toBeInTheDocument();
    const postCalls = calls.filter((call) => call.method === "POST" && call.path === "/api/admin/team/roles");
    expect(postCalls).toHaveLength(2);
    expect(JSON.parse(String(postCalls[1]?.init?.body))).toMatchObject({
      nodeId: "win-dev-01",
      confirmResetSingleChat: true,
    });
  });

  it("enforces API-key-only hub_dispatch providers and locks antigravity to node_local on remote nodes", async () => {
    const user = userEvent.setup();
    installMockFetch({
      "/api/admin/team/overview": {
        body: {
          roles: [],
          projects: [],
          nodes: [
            {
              id: "node:local",
              displayName: "本机节点 (Hub)",
              isLocal: true,
              status: "online",
              online: true,
            },
            {
              id: "mac-studio",
              displayName: "Mac Studio",
              isLocal: false,
              status: "online",
              online: true,
              backends: ["codex", "antigravity"],
              localProfiles: {
                codex: ["mac-fast"],
              },
            },
          ],
        },
      },
    });

    render(
      <TeamSection
        {...makeTeamTestProps()}
        modelProviders={[
          {
            id: "prov-keyed",
            revision: 1,
            name: "Hub OpenAI Keyed",
            protocol: "openai",
            supportedBackends: ["codex"],
            hasAPIKey: true,
            referenceCount: 0,
          },
          {
            id: "prov-oauth",
            revision: 1,
            name: "Hidden OAuth Provider",
            protocol: "openai",
            supportedBackends: ["codex"],
            hasAPIKey: false,
            referenceCount: 0,
          },
        ]}
      />,
    );

    await user.click(await screen.findByRole("button", { name: /新增 AI 同事/ }));
    await user.selectOptions(screen.getByLabelText("运行节点"), "mac-studio");

    // Default node_local lists remote zero-secret profile names.
    expect(screen.getByRole("option", { name: "mac-fast" })).toBeInTheDocument();

    // Switching to hub_dispatch lists ONLY hasAPIKey=true providers (never OAuth/keyless).
    await user.selectOptions(screen.getByLabelText("模型来源"), "hub_dispatch");
    expect(screen.getByRole("option", { name: /Hub OpenAI Keyed/ })).toBeInTheDocument();
    expect(screen.queryByRole("option", { name: /Hidden OAuth Provider/ })).not.toBeInTheDocument();

    // Switching backend to antigravity locks modelSource to node_local.
    await user.selectOptions(screen.getByLabelText("对话后端"), "antigravity");
    expect(screen.getByLabelText(/^模型来源/)).toBeDisabled();
    expect(screen.getByLabelText(/^模型来源/)).toHaveValue("node_local");
  });

  it("removes nodes sub-tab, enforces strict 3-level cascading with uninstalled backend warning & ModelComboInput, and supports node+path workspace editor", async () => {
    const user = userEvent.setup();
    const { calls } = installMockFetch({
      "/api/admin/team/overview": {
        body: {
          roles: [
            {
              id: "role-legacy-uninstalled",
              name: "老角色",
              isLeader: false,
              responsibilities: "测试",
              backend: "claude",
              modelProfile: "",
              nodeId: "win-dev-01",
              gatewayId: "bot-1",
            },
          ],
          projects: [
            {
              id: "proj-win",
              name: "跨机项目",
              chatId: "oc_win_1",
              leaderRoleId: "role-legacy-uninstalled",
              workspaceRoot: "D:\\repos\\legacy-app",
              primaryWorkspaceNodeId: "win-dev-01",
              status: "active",
              activeRuns: 0,
              openTasks: 0,
              pendingDecisions: 0,
              membersCount: 1,
            },
          ],
          nodes: [
            {
              id: "node:local",
              displayName: "本机节点 (Hub)",
              isLocal: true,
              status: "online",
              online: true,
              backendsDetail: [
                { backend: "codex", installed: true },
                { backend: "claude", installed: true },
              ],
            },
            {
              id: "win-dev-01",
              displayName: "Windows 构建机",
              isLocal: false,
              status: "online",
              online: true,
              backendsDetail: [
                { backend: "codex", installed: true, version: "0.175.0" },
                { backend: "claude", installed: false, reason: "missing claude binary" },
                { backend: "opencode", installed: false },
                { backend: "antigravity", installed: false },
                { backend: "deepseek", installed: false },
              ],
            },
          ],
        },
      },
      "/api/admin/team/roles": (call) => {
        const body = JSON.parse(String(call.init?.body ?? "{}"));
        return {
          status: 201,
          body: {
            role: {
              id: "role-remote-dispatch",
              ...body,
            },
          },
        };
      },
      "/api/admin/team/projects/proj-win/workspace": (call) => {
        const body = JSON.parse(String(call.init?.body ?? "{}"));
        return {
          body: {
            project: {
              id: "proj-win",
              name: "跨机项目",
              chatId: "oc_win_1",
              leaderRoleId: "role-legacy-uninstalled",
              workspaceRoot: "C:\\work\\new-app",
              primaryWorkspaceNodeId: body.primaryWorkspaceNodeId || "win-dev-01",
              status: "active",
              activeRuns: 0,
              openTasks: 0,
              pendingDecisions: 0,
              membersCount: 1,
            },
          },
        };
      },
    });

    render(
      <TeamSection
        {...makeTeamTestProps()}
        modelProviders={[
          {
            id: "mp_codex",
            revision: 1,
            name: "Hub Codex API",
            protocol: "openai_responses",
            supportedBackends: ["codex"],
            hasAPIKey: true,
            extraModels: ["gpt-5.4"],
            referenceCount: 0,
          },
          {
            id: "mp_oauth_only",
            revision: 1,
            name: "OAuth Only",
            protocol: "openai_responses",
            supportedBackends: ["codex"],
            hasAPIKey: false,
            referenceCount: 0,
          },
        ]}
      />,
    );

    // 1. No nodes sub-tab inside AI Team
    const roleBtn = await screen.findByRole("button", { name: /老角色/ });
    expect(screen.queryByRole("button", { name: /执行节点与交换区/ })).not.toBeInTheDocument();

    // 2. Role list card displays Node name + online badge
    expect(within(roleBtn).getByText("Windows 构建机")).toBeInTheDocument();
    expect(within(roleBtn).getByText("在线")).toBeInTheDocument();

    // 3. Legacy saved role with uninstalled backend displays warning banner & disabled option
    expect(
      await screen.findByText(/当前角色配置的对话后端「Claude Code」在节点「Windows 构建机」上未安装/),
    ).toBeInTheDocument();
    const disabledClaudeOpt = screen.getByRole("option", {
      name: "Claude Code（该节点未安装）",
    }) as HTMLOptionElement;
    expect(disabledClaudeOpt.disabled).toBe(true);

    // 4. Creating a new remote role with hub_dispatch + ModelComboInput
    await user.click(screen.getByRole("button", { name: /新增 AI 同事/ }));
    await user.type(screen.getByLabelText(/角色名称/), "远端构建师");
    await user.selectOptions(screen.getByLabelText("运行节点"), "win-dev-01");
    await user.selectOptions(screen.getByLabelText("模型来源"), "hub_dispatch");
    expect(screen.getByRole("option", { name: /Hub Codex API/ })).toBeInTheDocument();
    expect(screen.queryByRole("option", { name: /OAuth Only/ })).not.toBeInTheDocument();

    await user.selectOptions(screen.getByLabelText("中心 API 模型源"), "mp_codex");
    const modelInput = screen.getByLabelText("下发模型");
    await user.type(modelInput, "gpt-5.4");
    await user.click(screen.getByRole("button", { name: "创建角色" }));

    expect(await screen.findByText("AI 同事角色已创建。")).toBeInTheDocument();
    const createCall = calls.find(
      (c) => c.method === "POST" && c.path === "/api/admin/team/roles",
    );
    expect(JSON.parse(String(createCall?.init?.body))).toMatchObject({
      nodeId: "win-dev-01",
      backend: "codex",
      modelSource: "hub_dispatch",
      hubProviderId: "mp_codex",
      modelProfile: "gpt-5.4",
    });

    // 5. Project workspace editor uses Node dropdown + Path input without mangling Windows drive letters
    await user.click(screen.getByRole("button", { name: "群协作项目 (1)" }));
    const wsNodeSelect = (await screen.findByLabelText(
      "工作目录所在节点",
    )) as HTMLSelectElement;
    const wsPathInput = screen.getByLabelText("工作目录") as HTMLInputElement;
    expect(wsNodeSelect.value).toBe("win-dev-01");
    expect(wsPathInput.value).toBe("D:\\repos\\legacy-app");

    await user.clear(wsPathInput);
    await user.type(wsPathInput, "C:\\work\\new-app");
    await user.click(screen.getByRole("button", { name: "保存目录" }));

    expect(await screen.findByText("项目工作目录已更新。")).toBeInTheDocument();
    const wsCall = calls.find(
      (c) => c.method === "PUT" && c.path === "/api/admin/team/projects/proj-win/workspace",
    );
    expect(JSON.parse(String(wsCall?.init?.body))).toEqual({
      workspaceRoot: "win-dev-01:C:\\work\\new-app",
      primaryWorkspaceNodeId: "win-dev-01",
    });
  });
});
