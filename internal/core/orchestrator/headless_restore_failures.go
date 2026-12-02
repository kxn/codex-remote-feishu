package orchestrator

import (
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

type headlessRestoreFailureSpec struct {
	Code                    string
	NoticeCode              string
	LaunchAliases           []string
	Aliases                 []string
	Title                   string
	Text                    string
	GenericRestoreText      bool
	Terminal                bool
	Specificity             int
	IsHeadlessRestoreNotice bool
	RepairProfileBackend    agentproto.Backend
}

var headlessRestoreFailureSpecs = []headlessRestoreFailureSpec{
	{
		Code:                    "profile_definition_incomplete",
		LaunchAliases:           []string{"profile_definition_incomplete"},
		Title:                   "Codex Profile 不可用",
		Text:                    "当前 Codex Profile 缺少必需的模型或推理配置，请先完成配置后再恢复会话。",
		Terminal:                true,
		Specificity:             3,
		IsHeadlessRestoreNotice: true,
		RepairProfileBackend:    agentproto.BackendCodex,
	},
	{
		Code:                    "profile_secret_missing",
		LaunchAliases:           []string{"profile_secret_missing"},
		Title:                   "Codex Profile 不可用",
		Text:                    "当前 Codex Profile 缺少可用的 API Key，请先更新 Profile 后再恢复会话。",
		Terminal:                true,
		Specificity:             3,
		IsHeadlessRestoreNotice: true,
		RepairProfileBackend:    agentproto.BackendCodex,
	},
	{
		Code:                    "oauth_missing",
		LaunchAliases:           []string{"oauth_missing"},
		Title:                   "Codex 登录不可用",
		Text:                    "本机 Codex 当前没有可用的 ChatGPT 登录，请先重新登录后再恢复会话。",
		Terminal:                true,
		Specificity:             3,
		IsHeadlessRestoreNotice: true,
		RepairProfileBackend:    agentproto.BackendCodex,
	},
	{
		Code:                    "oauth_probe_unknown",
		LaunchAliases:           []string{"oauth_probe_unknown"},
		Title:                   "Codex 登录状态未知",
		Text:                    "暂时无法确认本机 Codex 的 ChatGPT 登录状态，请刷新状态后再试。",
		Terminal:                true,
		Specificity:             3,
		IsHeadlessRestoreNotice: true,
		RepairProfileBackend:    agentproto.BackendCodex,
	},
	{
		Code:                    "oauth_deployment_unsupported",
		LaunchAliases:           []string{"oauth_deployment_unsupported"},
		Title:                   "Codex 登录部署暂不支持",
		Text:                    "当前 ChatGPT 登录使用了暂不支持的自定义部署，请改用本机默认或官方部署。",
		Terminal:                true,
		Specificity:             3,
		IsHeadlessRestoreNotice: true,
		RepairProfileBackend:    agentproto.BackendCodex,
	},
	{
		Code:                    "codex_capability_unsupported",
		LaunchAliases:           []string{"codex_capability_unsupported"},
		Title:                   "Codex 版本不兼容",
		Text:                    "当前 Codex 版本不支持所需的 Profile 隔离能力，请先升级 Codex。",
		Terminal:                true,
		Specificity:             3,
		IsHeadlessRestoreNotice: true,
	},
	{
		Code:                    "codex_binary_unavailable",
		LaunchAliases:           []string{"codex_binary_unavailable"},
		Title:                   "Codex 运行环境不可用",
		Text:                    "找不到可用的 Codex 可执行文件，或 Codex 启动失败，请检查 Codex 安装与运行环境后重试。",
		Specificity:             2,
		IsHeadlessRestoreNotice: true,
	},
	{
		Code:                    "codex_probe_timeout",
		LaunchAliases:           []string{"codex_probe_timeout"},
		Title:                   "Codex 探测超时",
		Text:                    "Codex 能力探测超时，请稍后重试或重启服务。",
		Specificity:             2,
		IsHeadlessRestoreNotice: true,
	},
	{
		Code:                    "codex_probe_unavailable",
		LaunchAliases:           []string{"codex_probe_unavailable"},
		Title:                   "Codex 探测暂不可用",
		Text:                    "暂时无法完成 Codex 能力探测，请稍后重试。",
		Specificity:             2,
		IsHeadlessRestoreNotice: true,
	},
	{
		Code:                    "codex_probe_contract_mismatch",
		LaunchAliases:           []string{"codex_probe_contract_mismatch"},
		Title:                   "Codex 协议契约不匹配",
		Text:                    "Codex app-server 返回的协议契约与预期不一致，暂时无法确认兼容性。",
		Terminal:                true,
		Specificity:             3,
		IsHeadlessRestoreNotice: true,
	},
	{
		Code:                    "managed_model_catalog_missing",
		LaunchAliases:           []string{"managed_model_catalog_missing"},
		Title:                   "Codex Profile 不可用",
		Text:                    "当前运行目录无法准备 Codex 模型目录，请检查服务安装状态后再恢复会话。",
		Terminal:                true,
		Specificity:             3,
		IsHeadlessRestoreNotice: true,
		RepairProfileBackend:    agentproto.BackendCodex,
	},
	{
		Code:                    "profile_revision_unavailable",
		LaunchAliases:           []string{"profile_revision_unavailable"},
		Title:                   "Codex Profile 已变化",
		Text:                    "这个任务引用的 Codex Profile 版本已经不可用，请重新选择 Profile。",
		Terminal:                true,
		Specificity:             3,
		IsHeadlessRestoreNotice: true,
		RepairProfileBackend:    agentproto.BackendCodex,
	},
	{
		Code:                    "headless_restore_profile_unavailable",
		LaunchAliases:           []string{"codex_profile_prepare_failed", "profile_catalog_degraded", "profile_selection_conflict"},
		Aliases:                 []string{"profile_catalog_degraded", "profile_selection_conflict"},
		Title:                   "恢复失败",
		Text:                    "当前 Codex Profile 配置不可用，暂时无法恢复之前会话。请检查 Profile 设置后重试。",
		Terminal:                true,
		Specificity:             3,
		IsHeadlessRestoreNotice: true,
		RepairProfileBackend:    agentproto.BackendCodex,
	},
	{
		Code:                    "headless_restore_claude_profile_unavailable",
		LaunchAliases:           []string{"claude_profile_prepare_failed", "claude_settings_prepare_failed"},
		Title:                   "恢复失败",
		Text:                    "当前 Claude 配置不可用，暂时无法恢复之前会话。请检查 Claude 设置后重试。",
		Terminal:                true,
		Specificity:             3,
		IsHeadlessRestoreNotice: true,
		RepairProfileBackend:    agentproto.BackendClaude,
	},
	{
		Code:                    "headless_restore_opencode_profile_unavailable",
		LaunchAliases:           []string{"opencode_profile_prepare_failed"},
		Title:                   "恢复失败",
		Text:                    "当前 OpenCode Profile 配置不可用，暂时无法恢复之前会话。请检查 Profile 设置后重试。",
		Terminal:                true,
		Specificity:             3,
		IsHeadlessRestoreNotice: true,
		RepairProfileBackend:    agentproto.BackendOpenCode,
	},
	{
		Code: "headless_restore_deepseek_profile_unavailable",
		LaunchAliases: []string{
			"deepseek_profile_not_found",
			"deepseek_profile_prepare_failed",
			"deepseek_profile_compile_failed",
			"deepseek_launch_spec_invalid",
		},
		Title:                   "恢复失败",
		Text:                    "当前 DeepSeek Profile 配置不可用，暂时无法恢复之前会话。请检查 Profile 设置后重试。",
		Terminal:                true,
		Specificity:             3,
		IsHeadlessRestoreNotice: true,
		RepairProfileBackend:    agentproto.BackendDeepSeek,
	},
	{
		Code: "headless_restore_antigravity_profile_unavailable",
		LaunchAliases: []string{
			"antigravity_profile_not_found",
			"antigravity_profile_prepare_failed",
		},
		Title:                   "恢复失败",
		Text:                    "当前 Antigravity Profile 配置不可用，暂时无法恢复之前会话。请检查 Profile 设置后重试。",
		Terminal:                true,
		Specificity:             3,
		IsHeadlessRestoreNotice: true,
		RepairProfileBackend:    agentproto.BackendAntigravity,
	},
	{
		Code: "headless_restore_runtime_unavailable",
		LaunchAliases: []string{
			"headless_binary_missing",
			"headless_backend_missing",
			"headless_backend_unsupported",
			agentproto.ErrCodeOpenCodeBinaryNotFound,
			agentproto.ErrCodeAntigravityBinaryNotFound,
			agentproto.ErrCodeDeepSeekBinaryNotFound,
			agentproto.ErrCodeClaudeBinaryNotFound,
			agentproto.ErrCodeCodexBinaryNotFound,
			agentproto.ErrCodeOpenCodeAuthRequired,
			agentproto.ErrCodeAntigravityAuthRequired,
			agentproto.ErrCodeDeepSeekAuthRequired,
			agentproto.ErrCodeOpenCodeInvalidModel,
			agentproto.ErrCodeAntigravityInvalidModel,
			agentproto.ErrCodeDeepSeekInvalidModel,
			agentproto.ErrCodeAntigravityModelUnavailable,
			agentproto.ErrCodeDeepSeekModelUnavailable,
		},
		Title:                   "恢复失败",
		Text:                    "当前恢复环境未准备好，暂时无法恢复之前会话。请检查本地配置后重试。",
		Terminal:                true,
		Specificity:             2,
		IsHeadlessRestoreNotice: true,
	},
	{
		Code:                    "headless_restore_workspace_missing",
		LaunchAliases:           []string{"headless_workspace_missing"},
		Title:                   "恢复失败",
		Text:                    "之前会话的工作目录已经不存在，无法自动恢复。请发送 /list 重新选择工作区，或新建一个会话。",
		Terminal:                true,
		Specificity:             3,
		IsHeadlessRestoreNotice: true,
	},
	{
		Code:                    "headless_restore_workspace_busy",
		Aliases:                 []string{"workspace_busy"},
		GenericRestoreText:      true,
		IsHeadlessRestoreNotice: true,
	},
	{
		Code:                    "headless_restore_thread_busy",
		Aliases:                 []string{"thread_busy"},
		GenericRestoreText:      true,
		IsHeadlessRestoreNotice: true,
	},
	{
		Code:                    "headless_restore_thread_cwd_missing",
		Aliases:                 []string{"thread_cwd_missing"},
		Title:                   "恢复失败",
		Text:                    "之前的会话缺少可恢复的工作目录，暂时无法自动恢复，请稍后重试或尝试其他会话。",
		Terminal:                true,
		IsHeadlessRestoreNotice: true,
	},
	{
		Code:                    "headless_restore_thread_not_found",
		Aliases:                 []string{"thread_not_found"},
		Title:                   "恢复失败",
		Text:                    "暂时无法找到之前会话，请稍后重试或尝试其他会话。",
		IsHeadlessRestoreNotice: true,
	},
	{
		Code:                    "headless_restore_start_timeout",
		NoticeCode:              "headless_restore_start_failed",
		GenericRestoreText:      true,
		Specificity:             1,
		IsHeadlessRestoreNotice: true,
	},
	{
		Code:                    "headless_restore_start_failed",
		GenericRestoreText:      true,
		Specificity:             1,
		IsHeadlessRestoreNotice: true,
	},
	{
		Code:               "workspace_not_found",
		GenericRestoreText: true,
		Terminal:           true,
	},
	{
		Code:               "surface_resume_target_not_found",
		GenericRestoreText: true,
		Terminal:           true,
	},
	{
		Code:               "surface_resume_instance_not_found",
		GenericRestoreText: true,
		Terminal:           true,
	},
}

var (
	headlessRestoreSpecsByCode       map[string]headlessRestoreFailureSpec
	headlessRestoreNoticeCodes       map[string]bool
	headlessRestoreLaunchCodeMapping map[string]string
)

func init() {
	headlessRestoreSpecsByCode = make(map[string]headlessRestoreFailureSpec, len(headlessRestoreFailureSpecs)*2)
	headlessRestoreNoticeCodes = make(map[string]bool, len(headlessRestoreFailureSpecs))
	headlessRestoreLaunchCodeMapping = make(map[string]string, 32)
	for _, spec := range headlessRestoreFailureSpecs {
		headlessRestoreSpecsByCode[spec.Code] = spec
		if spec.IsHeadlessRestoreNotice {
			headlessRestoreNoticeCodes[spec.Code] = true
		}
		for _, alias := range spec.Aliases {
			headlessRestoreSpecsByCode[alias] = spec
		}
		for _, launchCode := range spec.LaunchAliases {
			headlessRestoreLaunchCodeMapping[launchCode] = spec.Code
		}
	}
}

func lookupHeadlessRestoreFailureSpec(code string) (headlessRestoreFailureSpec, bool) {
	spec, ok := headlessRestoreSpecsByCode[strings.TrimSpace(code)]
	return spec, ok
}

func headlessRestoreFailureNotice(code string) *control.Notice {
	spec, ok := lookupHeadlessRestoreFailureSpec(code)
	if !ok {
		return genericHeadlessRestoreFailureNotice("headless_restore_start_failed")
	}
	if spec.GenericRestoreText {
		noticeCode := xutil.FirstNonEmpty(spec.NoticeCode, spec.Code)
		if spec.Code == "workspace_not_found" || spec.Code == "surface_resume_target_not_found" || spec.Code == "surface_resume_instance_not_found" {
			noticeCode = "headless_restore_start_failed"
		}
		return genericHeadlessRestoreFailureNotice(noticeCode)
	}
	return &control.Notice{
		Code:  spec.Code,
		Title: spec.Title,
		Text:  spec.Text,
	}
}

func NoticeForHeadlessRestoreFailure(code string) *control.Notice {
	return headlessRestoreFailureNotice(code)
}

func HeadlessRestoreLaunchFailureCode(err error) string {
	problem := agentproto.ErrorInfoFromError(err, agentproto.ErrorInfo{})
	if mapped, ok := headlessRestoreLaunchCodeMapping[strings.TrimSpace(problem.Code)]; ok {
		return mapped
	}
	return "headless_restore_start_failed"
}

func IsHeadlessRestoreFailureNoticeCode(code string) bool {
	return headlessRestoreNoticeCodes[strings.TrimSpace(code)]
}

func IsTerminalSurfaceResumeFailure(code string) bool {
	spec, ok := lookupHeadlessRestoreFailureSpec(code)
	return ok && spec.Terminal
}

func SurfaceResumeFailureSpecificity(code string) int {
	spec, ok := lookupHeadlessRestoreFailureSpec(code)
	if !ok {
		return 0
	}
	return spec.Specificity
}

func isAutoRestoreProfileFailureCode(code string) (agentproto.Backend, bool) {
	spec, ok := lookupHeadlessRestoreFailureSpec(code)
	if !ok || spec.RepairProfileBackend == "" {
		return "", false
	}
	return spec.RepairProfileBackend, true
}
