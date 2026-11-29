import { describe, expect, it } from "vitest";
import {
  buildFullScopesImportJSON,
  buildMissingScopesImportJSON,
  describeAutoConfigBlockingReason,
  describeAutoConfigRequirementDisplay,
  describeEventCheckHint,
  groupAutoConfigRequirements,
  hasMissingSelfManageScope,
  noticeFromAutoConfigView,
  onboardingAutoConfigNoticeTone,
  selfManageScopeKey,
} from "./feishuAutoConfig";
import { makeAutoConfigPlan } from "../../test/fixtures";

describe("feishu auto-config shared helpers", () => {
  it("builds a missing-only scopes import JSON grouped by token type", () => {
    const plan = makeAutoConfigPlan({
      diff: {
        configPatchRequired: true,
        abilityPatchRequired: false,
        missingScopes: [
          { scope: "im:message", scopeType: "tenant" },
          { scope: "calendar:calendar:read", scopeType: "user" },
          { scope: "drive:drive", scopeType: "tenant" },
        ],
        extraScopes: [],
        missingEvents: [],
        extraEvents: [],
        missingCallbacks: [],
        extraCallbacks: [],
        callbackTypeMismatch: false,
        callbackRequestUrlMismatch: false,
        publishRequired: true,
      },
    });
    expect(buildMissingScopesImportJSON(plan)).toBe(
      JSON.stringify(
        {
          scopes: {
            tenant: ["im:message", "drive:drive"],
            user: ["calendar:calendar:read"],
          },
        },
        null,
        2,
      ),
    );
  });

  it("returns empty tenant/user groups when no scopes are missing", () => {
    expect(buildMissingScopesImportJSON(makeAutoConfigPlan())).toBe(
      JSON.stringify({ scopes: { tenant: [], user: [] } }, null, 2),
    );
  });

  it("builds requirement display rows from the shared label/detail rules", () => {
    expect(
      describeAutoConfigRequirementDisplay({
        kind: "scope",
        key: "im:message",
        scopeType: "tenant",
        required: true,
        present: false,
      }),
    ).toEqual({
      label: "权限 im:message",
      detail: "",
    });

    expect(
      describeAutoConfigRequirementDisplay({
        kind: "event",
        key: "message.receive_v1",
        feature: "core_message_flow",
        required: true,
        present: false,
      }),
    ).toEqual({
      label: "事件 message.receive_v1",
      detail: "机器人基础消息能力",
    });
  });

  it("groups requirement rows by missing config and merges impact labels", () => {
    expect(
      groupAutoConfigRequirements([
        {
          kind: "scope",
          key: "bitable:app",
          scopeType: "tenant",
          feature: "team_bitable_resources",
          purpose: "多维表格资料",
          required: true,
          present: false,
        },
        {
          kind: "scope",
          key: "bitable:app",
          scopeType: "tenant",
          feature: "team_bitable_resources",
          purpose: "多维表格资料",
          required: true,
          present: false,
        },
        {
          kind: "scope",
          key: "im:message.group_msg",
          scopeType: "tenant",
          feature: "core_message_flow",
          required: true,
          present: false,
        },
      ]),
    ).toEqual([
      {
        key: "scope:tenant:bitable:app",
        kind: "scope",
        label: "权限 bitable:app",
        copyValue: "bitable:app",
        meta: "权限 · tenant",
        impacts: ["多维表格资料", "项目多维表格资料"],
      },
      {
        key: "scope:tenant:im:message.group_msg",
        kind: "scope",
        label: "权限 im:message.group_msg",
        copyValue: "im:message.group_msg",
        meta: "权限 · tenant",
        impacts: ["机器人基础消息能力"],
      },
    ]);
  });

  it("keeps onboarding stage tone mapping explicit in shared helpers", () => {
    expect(onboardingAutoConfigNoticeTone("complete")).toBe("good");
    expect(onboardingAutoConfigNoticeTone("deferred")).toBe("warn");
    expect(onboardingAutoConfigNoticeTone("blocked")).toBe("danger");
    expect(onboardingAutoConfigNoticeTone("pending")).toBe("warn");
  });

  it("maps blocking reasons through a user-facing allowlist", () => {
    expect(describeAutoConfigBlockingReason("feishu_read_failed")).toContain("读取飞书应用配置");
    expect(describeAutoConfigBlockingReason("permission_denied")).toContain("没有修改飞书应用配置的权限");
    expect(describeAutoConfigBlockingReason("credential_invalid")).toContain("凭证已经失效");
  });

  it("does not echo unknown internal blocking reasons into visible copy", () => {
    const rawReasons = [
      "feishu_api_error",
      "application.v6.application.get",
      "99992402 field validation failed",
    ];

    for (const reason of rawReasons) {
      const copy = describeAutoConfigBlockingReason(reason);
      expect(copy).not.toContain(reason);
      expect(copy).not.toContain("99992402");
      expect(copy).not.toContain("field validation failed");
      expect(copy).not.toContain("application.v6.application.get");
    }
  });

  it("maps extended manifest feature labels and auto-config fallback notices", () => {
    for (const [feature, expectedLabel] of [
      ["setup_app_management", "飞书应用自助配置与权限检查"],
      ["team_docx_resources", "项目云文档资料"],
      ["team_wiki_resources", "项目知识库空间"],
      ["project_member_invites", "项目群成员邀请"],
      ["project_navigation", "项目群信息读取"],
    ]) {
      expect(
        describeAutoConfigRequirementDisplay({
          kind: "scope",
          key: "test:scope",
          feature,
          required: false,
          present: false,
        }).detail,
      ).toBe(expectedLabel);
    }

    expect(noticeFromAutoConfigView(undefined)).toBeNull();
    expect(noticeFromAutoConfigView({ error: "boom" })).toEqual({
      tone: "warn",
      message: "已保存机器人，但暂时无法确认飞书配置结果。",
    });
    expect(
      noticeFromAutoConfigView({ plan: makeAutoConfigPlan(), error: "ignored" }),
    ).toBeNull();
  });

  it("exports full target manifest scopes whenever any scope is missing and builds event hints", () => {
    const plan = makeAutoConfigPlan({
      target: {
        scopeRequirements: [
          { scope: selfManageScopeKey, scopeType: "tenant", required: true },
          { scope: "im:message", scopeType: "tenant", required: true },
          { scope: "im:chat.members:write_only", scopeType: "tenant", required: false },
          { scope: "calendar:calendar:read", scopeType: "user", required: false },
        ],
        events: [],
        callbacks: [],
        policy: {},
      },
      diff: {
        configPatchRequired: true,
        abilityPatchRequired: false,
        missingScopes: [{ scope: selfManageScopeKey, scopeType: "tenant" }],
        extraScopes: [],
        missingEvents: [],
        extraEvents: [],
        missingCallbacks: [],
        extraCallbacks: [],
        callbackTypeMismatch: false,
        callbackRequestUrlMismatch: false,
        publishRequired: true,
      },
      current: {
        configuredScopes: [],
        configuredEvents: [],
        configuredCallbacks: [],
        eventsVerifiable: false,
        callbacksVerifiable: false,
      },
    });
    expect(hasMissingSelfManageScope(plan)).toBe(true);
    expect(buildFullScopesImportJSON(plan)).toBe(
      JSON.stringify(
        {
          scopes: {
            tenant: [
              selfManageScopeKey,
              "im:message",
              "im:chat.members:write_only",
            ],
            user: ["calendar:calendar:read"],
          },
        },
        null,
        2,
      ),
    );
    expect(describeEventCheckHint(plan)).toContain("缺少自管理权限");

    const unpublishedPlan = makeAutoConfigPlan({
      current: {
        configuredScopes: [{ scope: selfManageScopeKey, scopeType: "tenant" }],
        configuredEvents: [],
        configuredCallbacks: [],
        eventsVerifiable: false,
        callbacksVerifiable: true,
      },
    });
    expect(hasMissingSelfManageScope(unpublishedPlan)).toBe(false);
    expect(describeEventCheckHint(unpublishedPlan)).toContain("未检测到已发布版本");
    expect(describeEventCheckHint(makeAutoConfigPlan())).toBe("");
  });
});
