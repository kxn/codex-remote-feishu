package team

import (
	"context"
	"flag"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
)

type ManualRecipe struct {
	Slug     string   `json:"slug"`
	Title    string   `json:"title"`
	Category string   `json:"category"`
	Summary  string   `json:"summary"`
	Tags     []string `json:"tags"`
	Body     string   `json:"body"`
}

var builtinManualRecipes = []ManualRecipe{
	{
		Slug:     "index",
		Title:    "AI 团队协作实战手册目录",
		Category: "core",
		Summary:  "列出常用协作套路与原型手册，遇到边界情况按需检索阅读。",
		Tags:     []string{"index", "manual", "recipes", "目录"},
		Body: strings.TrimSpace(`可用专题手册（使用 teamctl manual get <slug> 查看详情）：
- when-to-ask-human：何时自决、何时给默认值继续、何时必须发拍板卡片
- evidence-handoff：交付与交棒五件套证据规范
- discuss-then-assign：复杂需求先讨论对齐再指派任务的步骤
- coordinator-synthesis：主协调官如何收敛多方意见与对人简洁汇报
- memory-hygiene：MEMORY.md <= 200 行索引与 notes/ 拆分法则
- sent-zero：外部不可逆操作先起草、确认前零发送（sent=0）
- group-chat-debug：工作间未读拦截、寻址与漏消息排查
- acceptance-surface：如何定义可核查验收面并坚持盲审
- gate-chain / shard-and-merge / interview-fanout / recurring-recovery
- lane-design / one-or-many / stake-strictness / proof-of-work-receipts / reminder-cron
- archetype/pa-coordinator | operator | verify-gate | analyst | designer | writer | patrol`),
	},
	{
		Slug:     "when-to-ask-human",
		Title:    "找人类拍板三分法（When to Ask Human）",
		Category: "governance",
		Summary:  "区分内部可逆决策、可控偏好取舍与高风险不可逆操作，避免频繁打扰人或擅自越权。",
		Tags:     []string{"decision", "ask", "拍板", "人工确认"},
		Body: strings.TrimSpace(`遇到不确定点时按三档分流：
1. 【可逆技术细节/排障方法】：内部直接自决（并在工作间留痕），不打扰人类。
2. 【低风险偏好取舍】（如变量命名、默认分页大小）：选最稳妥的默认值继续推进，在阶段汇报里点出你的默认选择方便人随时纠正。
3. 【不可逆/高风险/目标分歧/外部发布】：立即停手，调用 teamctl decision ask 发起带上下文与清晰选项的确认卡片，等人类点选或回复后再执行。`),
	},
	{
		Slug:     "evidence-handoff",
		Title:    "带证据交接五件套（Evidence Handoff）",
		Category: "workflow",
		Summary:  "每次交棒或报完成必须附上可复核事实依据，严禁空口说已完成。",
		Tags:     []string{"handoff", "assign", "verify", "证据", "交接"},
		Body: strings.TrimSpace(`任务交接或请求验收时必须包含五项信息：
1. 改了什么：核心改动/结论摘要；
2. 在哪核对：具体文件路径、行号、云文档链接、commit 或任务编号；
3. 实测证据：实际运行了哪些测试/构建/检查命令及关键输出结果；
4. 未验证边界：诚实标明哪些环境、场景或依赖未实际测到；
5. 下一步：请接收人重点复核什么、下一步需要执行什么。`),
	},
	{
		Slug:     "discuss-then-assign",
		Title:    "先讨论对齐再正式派活（Discuss Then Assign）",
		Category: "workflow",
		Summary:  "需求存在多方案或跨模块影响时，先在源话题或任务工作间短暂对齐边界，再 assign 锁定。",
		Tags:     []string{"discuss", "assign", "delegate", "讨论"},
		Body: strings.TrimSpace(`不要拿到模糊需求就立刻同时甩出四五个互相冲突的子任务：
1. 对复杂任务先用 task create 建立工作间 #N（暂不分配或先由 Leader 牵头）；
2. 在 #group:#N 内 @相关同事简要讨论方案边界与分工；
3. 看过各自真实意见且无关键分歧后，再用 task assign --task #N --to <role> --reason "<具体下一步>" 正式交棒。`),
	},
	{
		Slug:     "coordinator-synthesis",
		Title:    "主协调者汇报与去重规范（Coordinator Synthesis）",
		Category: "governance",
		Summary:  "面向人类讲结论、风险与拍板点，把内部碎片讨论留在工作间。",
		Tags:     []string{"coordinator", "leader", "汇报", "去重"},
		Body: strings.TrimSpace(`作为 Leader / 主协调官向主群或源话题回报时：
- 先给结论与当前状态，再列关键证据链接与遗留风险；
- 多个同事已解决的技术争论留在 #group:#N，不要把过程碎碎念搬运到主群；
- 一次发全要人拍板的问题，合并背景上下文，不连续弹多张散碎卡片。`),
	},
	{
		Slug:     "memory-hygiene",
		Title:    "分层记忆卫生规范（Memory Hygiene）",
		Category: "memory",
		Summary:  "<TEAM_HOME>/MEMORY.md 仅存本项目 notes 索引（≤200行）；跨项目长期经验走 teamctl memory。",
		Tags:     []string{"memory", "notes", "cache", "记忆"},
		Body: strings.TrimSpace(`记忆分为两层，严禁混写导致跨群串味：
- 跨项目通用经验/偏好/铁律：调用 teamctl memory put --scope role|global --key "<名>" --content "..."（短小精悍、可撤销）；
- 当前项目专属笔记（位于按项目隔离的 CODEX_REMOTE_TEAM_HOME）：MEMORY.md 仅保留本项目高价值索引、关键约定与 Active Context（严守 200 行 / 16KB 上限）；详尽调研记录与调试清单放 notes/<topic>.md，并在 MEMORY.md 写一行指向。`),
	},
	{
		Slug:     "sent-zero",
		Title:    "外部操作确认前零发送（Sent = 0）",
		Category: "governance",
		Summary:  "凡对外发信、正式发布、删除数据或生产部署，草稿审妥后先发确认卡，确认前绝不实际发出。",
		Tags:     []string{"sent=0", "external", "commit", "不可逆"},
		Body: strings.TrimSpace(`涉及真实外部副作用（公开通知、发送客户邮件、合入主分支、清理线上数据）时：
1. 先准备好完整预览文本或变更差异摘要；
2. 调用 teamctl decision ask --kind external_commit --preview "..." --question "请确认是否执行..."；
3. 严禁在确认通过前抢跑执行真实发送。`),
	},
	{
		Slug:     "group-chat-debug",
		Title:    "群聊消息与写入拦截排障指南（Group Chat Debug）",
		Category: "debug",
		Summary:  "遇到写入报 409 draftId、找不到上下文或不知该回哪里时的标准动作。",
		Tags:     []string{"409", "hold", "draft", "inbox", "debug"},
		Body: strings.TrimSpace(`1. 遇到 HTTP 409 (held: true, draftId: ...): 说明目标话题有你尚未阅读的新消息。先看返回里的未读信封或执行 teamctl msg read --target ...；若原话依然准确，运行原命令加 --send-draft <id> 提交；若情况已变，运行 --discard-draft <id> 并重写。
2. 开工或接手他人任务前先跑：teamctl inbox check 与 teamctl msg read --target #group:#N --unread。
3. 回对地方：对人类确认结论回源话题 (#group:<shortId>)；团队内讨论、审查与调试回任务工作间 (#group:#N)。`),
	},
	{
		Slug:     "acceptance-surface",
		Title:    "可核查验收面设计（Acceptance Surface）",
		Category: "verification",
		Summary:  "功能改动必须留下可独立复现验证的入口、命令或可视化证据。",
		Tags:     []string{"verify", "test", "验收", "盲审"},
		Body: strings.TrimSpace(`交付前确保给出独立验收面：
- 代码改动：给出聚焦单测、集成测试或端到端测试命令及真实输出；
- Web / 卡片界面：给出可验证渲染断言、构建结果或截图核查；
- 若开启独立验收视角（reviewerIsolation），审阅者会先看原始代码/日志而不是实现者的总结。`),
	},
	{
		Slug:     "archetype/pa-coordinator",
		Title:    "原型指南：统筹协调官（PA）",
		Category: "archetype",
		Summary:  "按需自主组队拉人、按专长与并发度拆解任务、处理打回仲裁并为人把控全局结果。",
		Tags:     []string{"pa-coordinator", "leader"},
		Body:     "收到新需求后先确认当前群成员与后台候选池，若缺所需专长角色立即通过 teamctl channel invite --role <角色名或ID> 按需全自动拉入（遵循最小化原则；受限时简短提示人类手动拉入）。先确认工作目录或澄清模糊点；按专长与并发度派单（硬架构与分支合流给强模型，边界清晰且带测试命令的小活可并发派多单给普通开发；新页面先锁视觉基准）；遇连续 3 轮打回仲裁时评估换将/重修/放行/发决策卡请人类拍板；最终发结构化总结卡片。",
	},
	{
		Slug:     "archetype/operator",
		Title:    "原型指南：端到端执行工程师",
		Category: "archetype",
		Summary:  "深挖根因、严防范围膨胀、按锁定设计稿实现并带可核查证据交付。",
		Tags:     []string{"operator", "developer", "engineer"},
		Body:     "先查真实代码与日志找到根因再动刀；不在无关文件混改；若任务附有已锁定的设计 Mock 与截图基准，老实照基准实现业务与状态逻辑，严禁擅改布局和锁定文案；每次 task update --status review/done 都必须附带真实路径与命令输出证据。",
	},
	{
		Slug:     "archetype/verify-gate",
		Title:    "原型指南：独立验收门禁",
		Category: "archetype",
		Summary:  "只相信实测与源码事实，区分 P0 必打回与 P2 不阻断，不替开发改代码。",
		Tags:     []string{"verify-gate", "qa", "reviewer"},
		Body:     "先独立查看需求、目标文件或锁定设计基准图，实际跑通测试/检查截图并记录输出；区分 P0 必打回（功能报错、结构错乱、锁定文案被改）与 P2 不阻断（1-2px 微差仅记备注放行），测不到的项如实标明未验证；需修复时用 task assign 明确说明退回原因。",
	},
	{
		Slug:     "archetype/analyst",
		Title:    "原型指南：调研与数据分析师",
		Category: "archetype",
		Summary:  "以可验证一手数据与代码事实为依据输出决策建议。",
		Tags:     []string{"analyst", "research"},
		Body:     "按「发生了什么 / 为什么重要 / 建议怎么选」组织结论；每条核心论断标注来源文件或查询结果，杜绝凭印象编造数字。",
	},
	{
		Slug:     "archetype/designer",
		Title:    "原型指南：界面与方案设计师",
		Category: "archetype",
		Summary:  "先定信息架构与交互边界，严格保护已锁定文案。",
		Tags:     []string{"designer", "ui", "spec"},
		Body:     "先用清单或结构图锁定状态流、接口边界和异常降级，再细化视觉与文案；已确认的核心文案不得擅自改写或删减。",
	},
	{
		Slug:     "archetype/writer",
		Title:    "原型指南：文档与文案起草员",
		Category: "archetype",
		Summary:  "撰写清晰可落地的文档，并遵守外部发送零抢跑原则。",
		Tags:     []string{"writer", "doc"},
		Body:     "长篇报告、使用文档优先通过 teamctl artifact publish --kind doc 输出云文档，在群内只发精炼摘要卡片；所有对外正式文案必须等人类确认。",
	},
}

func SearchManualRecipes(query string) []ManualRecipe {
	kw := strings.ToLower(strings.TrimSpace(query))
	if kw == "" {
		out := make([]ManualRecipe, len(builtinManualRecipes))
		copy(out, builtinManualRecipes)
		return out
	}
	terms := strings.Fields(kw)
	var out []ManualRecipe
	for _, rec := range builtinManualRecipes {
		hay := strings.ToLower(rec.Slug + " " + rec.Title + " " + rec.Category + " " + rec.Summary + " " + strings.Join(rec.Tags, " ") + " " + rec.Body)
		matched := true
		for _, term := range terms {
			if !strings.Contains(hay, term) {
				matched = false
				break
			}
		}
		if matched {
			out = append(out, rec)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Slug < out[j].Slug
	})
	return out
}

func GetManualRecipe(slug string) (ManualRecipe, bool) {
	needle := strings.ToLower(strings.TrimSpace(slug))
	if needle == "" {
		needle = "index"
	}
	for _, rec := range builtinManualRecipes {
		if strings.ToLower(rec.Slug) == needle {
			return rec, true
		}
	}
	return ManualRecipe{}, false
}

func registerManualRoutes(mux *http.ServeMux, withCaller func(func(http.ResponseWriter, *http.Request, callerContext)) http.HandlerFunc) {
	mux.HandleFunc("GET /api/team/v1/manual/search", withCaller(func(w http.ResponseWriter, r *http.Request, _ callerContext) {
		q := r.URL.Query().Get("q")
		matches := SearchManualRecipes(q)
		writeJSONOK(w, map[string]any{"ok": true, "query": q, "count": len(matches), "recipes": matches})
	}))
	mux.HandleFunc("GET /api/team/v1/manual/get", withCaller(func(w http.ResponseWriter, r *http.Request, _ callerContext) {
		slug := r.URL.Query().Get("slug")
		if strings.TrimSpace(slug) == "" {
			slug = r.URL.Query().Get("id")
		}
		rec, ok := GetManualRecipe(slug)
		if !ok {
			writeJSONError(w, http.StatusNotFound, "not_found", "manual recipe not found")
			return
		}
		writeJSONOK(w, map[string]any{"ok": true, "recipe": rec})
	}))
}

func runManualCLI(ctx context.Context, action string, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	if ctx == nil {
		ctx = context.Background()
	}
	switch action {
	case "search", "list":
		fs := flag.NewFlagSet("teamctl manual search", flag.ContinueOnError)
		fs.SetOutput(stderr)
		bindCommonFlags(fs, &baseURL, &token)
		q := fs.String("q", "", "Search keywords")
		if err := fs.Parse(args); err != nil {
			return err
		}
		kw := strings.TrimSpace(*q)
		if kw == "" && fs.NArg() > 0 {
			kw = strings.Join(fs.Args(), " ")
		}
		return callToolJSON(ctx, http.MethodGet, baseURL, token, "/api/team/v1/manual/search?q="+url.QueryEscape(kw), nil, stdout)
	case "get", "read", "view":
		fs := flag.NewFlagSet("teamctl manual get", flag.ContinueOnError)
		fs.SetOutput(stderr)
		bindCommonFlags(fs, &baseURL, &token)
		slug := fs.String("slug", "", "Recipe slug")
		if err := fs.Parse(args); err != nil {
			return err
		}
		targetSlug := strings.TrimSpace(*slug)
		if targetSlug == "" && fs.NArg() > 0 {
			targetSlug = strings.TrimSpace(fs.Arg(0))
		}
		return callToolJSON(ctx, http.MethodGet, baseURL, token, "/api/team/v1/manual/get?slug="+url.QueryEscape(targetSlug), nil, stdout)
	default:
		return runManualCLI(ctx, "search", args, baseURL, token, stdout, stderr)
	}
}
