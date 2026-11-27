import { describe, expect, it } from "vitest";
import {
  appendOrReplaceProfileItem,
  formatProfileReferenceLabel,
  maxProfileTextLengthMessage,
  referenceKindLabel,
  removeProfileItem,
  requiredProfileFieldMessage,
} from "./ProfileEditorShared";

describe("ProfileEditorShared", () => {
  it("appends, replaces, and removes profile items by stable IDs", () => {
    const profiles = [
      { id: "default", name: "Default" },
      { id: "team", name: "Team" },
    ];

    expect(
      appendOrReplaceProfileItem(profiles, { id: "team-v2", name: "Team v2" }, "team"),
    ).toEqual([
      { id: "default", name: "Default" },
      { id: "team-v2", name: "Team v2" },
    ]);
    expect(appendOrReplaceProfileItem(profiles, { id: "team", name: "Team 2" })).toEqual([
      { id: "default", name: "Default" },
      { id: "team", name: "Team 2" },
    ]);
    expect(appendOrReplaceProfileItem(profiles, { id: "extra", name: "Extra" })).toEqual([
      { id: "default", name: "Default" },
      { id: "team", name: "Team" },
      { id: "extra", name: "Extra" },
    ]);
    expect(removeProfileItem(profiles, "team")).toEqual([{ id: "default", name: "Default" }]);
  });

  it("keeps profile validation wording centralized without choosing required fields", () => {
    expect(requiredProfileFieldMessage("", "名称")).toBe("请填写名称。");
    expect(requiredProfileFieldMessage("", "API Key")).toBe("请填写 API Key。");
    expect(requiredProfileFieldMessage(" Team ", "名称")).toBe("");
    expect(maxProfileTextLengthMessage("abcdef", 5, "指令")).toBe("指令最多 5 字符。");
    expect(maxProfileTextLengthMessage("abcde", 5, "指令")).toBe("");
  });

  it("maps profile reference kinds consistently including team roles", () => {
    expect(referenceKindLabel("team_role")).toBe("AI 团队角色");
    expect(referenceKindLabel("bot_default")).toBe("机器人");
    expect(referenceKindLabel("active_instance")).toBe("会话");
    expect(referenceKindLabel("queue_item")).toBe("队列");
    expect(
      formatProfileReferenceLabel(
        { kind: "team_role", name: "Architect", reason: "profile_in_use" },
        true,
      ),
    ).toBe("AI 团队角色 · Architect · 正在使用");
    expect(
      formatProfileReferenceLabel({ kind: "bot_default", name: "/secret/path" }, false),
    ).toBe("机器人");
  });
});
