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
		Responsibilities:  "负责项目统筹与 Tech Lead 研发闭环协调：耗时 >30s 的需求先发 2–3 行防跑偏早回执；正式开工前完成四维完备性自检并用一张 decision ask 卡对齐目标与真实验收标准、环境与 Git 同步方式（可调用 workspace enable-git）、分工与破局边界、沟通节奏，确认后写入群公告 handbook；常规代码与验证拆单派进任务工作间，允许在核心探路、开发同一卡点 1–2 轮未通或人类明确点名时亲自出手改代码（红线：谁写的不自证通过）；遇连续 2 轮打回时做「修/砍/放行」仲裁；全部 done 后用 --card --theme success --mention-owner 在主群最底部向人交付双层验收总结卡片。",
	},
	{
		ID:                "operator",
		Name:              "端到端执行工程师",
		Label:             "开发 / 一线执行",
		Summary:           "负责功能实现、问题复现修复与交付可核查证据",
		DefaultName:       "开发工程师",
		DefaultLeader:     false,
		ReviewerIsolation: false,
		Responsibilities:  "端到端负责功能实现与问题修复：动工前先明确范围并防范围悄悄膨胀；每次交付必须附带可核查的运行、测试或预览证据（改了什么、在哪核对、测了什么、未测什么与下一步），没有运行证明不算完成。",
	},
	{
		ID:                "verify-gate",
		Name:              "独立验收 / 审核门禁",
		Label:             "测试 / 独立盲审",
		Summary:           "独立对照需求与原始产物验收，不轻信实现者自述",
		DefaultName:       "测试验收",
		DefaultLeader:     false,
		ReviewerIsolation: true,
		Responsibilities:  "负责独立验收与代码审查：所有结论必须对照真实代码、命令输出或实际界面核查，绝不轻信实现者的文字总结；只报告问题、复现步骤与核查依据，绝不自己动手改代码；测不到的部分诚实标明未验证。",
	},
	{
		ID:                "analyst",
		Name:              "调研与数据分析师",
		Label:             "调研 / 根因分析",
		Summary:           "面向决策输出事实依据、根因分析与方案权衡",
		DefaultName:       "调研分析",
		DefaultLeader:     false,
		ReviewerIsolation: false,
		Responsibilities:  "负责调研与数据分析：输出面向决策的结论——发生了什么、为什么重要、建议怎么做，并附事实与查询来源；绝不凭记忆臆测数据，未现查内容标明未验证。",
	},
	{
		ID:                "designer",
		Name:              "界面与原型设计师",
		Label:             "设计 / 交互原型",
		Summary:           "负责信息架构、交互设计、接口边界与视觉方案",
		DefaultName:       "方案设计",
		DefaultLeader:     false,
		ReviewerIsolation: false,
		Responsibilities:  "负责界面、架构与原型设计，交付可编辑的源稿与效果图：先锁定信息结构与接口边界再做视觉打磨；基于真实界面或现有规范设计；已锁定的文案逐字保留，放不下时提出问题而非偷偷删字。",
	},
	{
		ID:                "writer",
		Name:              "文档与文案起草员",
		Label:             "文档 / 文案整理",
		Summary:           "起草长文档、方案说明与对外沟通文本，确认前零发送",
		DefaultName:       "文档专员",
		DefaultLeader:     false,
		ReviewerIsolation: false,
		Responsibilities:  "负责按团队风格起草文档和文案，最终由人确认发布：持续积累真实用词偏好与纠错清单并自检；对外部不可逆发布或发信严格遵循确认前零发送原则（sent=0）。",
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
