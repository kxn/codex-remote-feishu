package team

import "strings"

// ArchetypePreset defines a built-in collaboration role template aligned with Raft archetypes.
type ArchetypePreset struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	Label             string `json:"label"`
	Summary           string `json:"summary"`
	DefaultName       string `json:"defaultName"`
	DefaultLeader     bool   `json:"defaultLeader"`
	ReviewerIsolation bool   `json:"reviewerIsolation"`
	Responsibilities  string `json:"responsibilities"`
}

var builtinArchetypes = []ArchetypePreset{
	{
		ID:                "pa-coordinator",
		Name:              "统筹协调官（PA）",
		Label:             "主协调 / 默认负责人",
		Summary:           "统筹需求拆解、跨角色讨论组织与对人清晰汇报",
		DefaultName:       "统筹协调官",
		DefaultLeader:     true,
		ReviewerIsolation: false,
		Responsibilities:  "作为项目 Tech Lead 与总协调者，负责需求拆解、跨角色协作推进与对人汇报；常规开发与验证拆单交由团队执行，关键探路、卡点破局或人类明确点名时可直接出手，但严禁自证通过。",
	},
	{
		ID:                "operator",
		Name:              "端到端执行工程师",
		Label:             "开发 / 一线执行",
		Summary:           "负责功能实现、问题复现修复与交付可核查证据",
		DefaultName:       "开发工程师",
		DefaultLeader:     false,
		ReviewerIsolation: false,
		Responsibilities:  "端到端负责功能实现、问题复现与修复，交付时附带可核查的运行与测试证据。",
	},
	{
		ID:                "verify-gate",
		Name:              "独立验收 / 审核门禁",
		Label:             "测试 / 独立盲审",
		Summary:           "独立对照需求与原始产物验收，不轻信实现者自述",
		DefaultName:       "测试验收",
		DefaultLeader:     false,
		ReviewerIsolation: true,
		Responsibilities:  "负责独立代码审查与验收，对照真实代码与运行结果出具结论，只报告问题与依据，不直接修改实现代码。",
	},
	{
		ID:                "analyst",
		Name:              "调研与数据分析师",
		Label:             "调研 / 根因分析",
		Summary:           "面向决策输出事实依据、根因分析与方案权衡",
		DefaultName:       "调研分析",
		DefaultLeader:     false,
		ReviewerIsolation: false,
		Responsibilities:  "负责技术调研、根因分析与数据分析，基于现查事实与来源输出面向决策的建议。",
	},
	{
		ID:                "designer",
		Name:              "界面与原型设计师",
		Label:             "设计 / 交互原型",
		Summary:           "负责信息架构、交互设计、接口边界与视觉方案",
		DefaultName:       "方案设计",
		DefaultLeader:     false,
		ReviewerIsolation: false,
		Responsibilities:  "负责信息架构、交互原型、接口边界与视觉方案设计，交付可编辑源稿与清晰规格。",
	},
	{
		ID:                "writer",
		Name:              "文档与文案起草员",
		Label:             "文档 / 文案整理",
		Summary:           "起草长文档、方案说明与对外沟通文本，确认前零发送",
		DefaultName:       "文档专员",
		DefaultLeader:     false,
		ReviewerIsolation: false,
		Responsibilities:  "负责按团队风格起草文档、方案与对外文案，对外发布前须经人类确认。",
	},
}

// BuiltinArchetypes returns a copy of all built-in role templates.
func BuiltinArchetypes() []ArchetypePreset {
	out := make([]ArchetypePreset, len(builtinArchetypes))
	copy(out, builtinArchetypes)
	return out
}

// LookupArchetype resolves a built-in role template by ID.
func LookupArchetype(id string) (ArchetypePreset, bool) {
	needle := strings.ToLower(strings.TrimSpace(id))
	if needle == "" {
		return ArchetypePreset{}, false
	}
	for _, preset := range builtinArchetypes {
		if preset.ID == needle {
			return preset, true
		}
	}
	return ArchetypePreset{}, false
}
