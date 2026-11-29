package team

import "strings"

func init() {
	builtinManualRecipes = append(builtinManualRecipes, extraManualRecipes...)
}

var extraManualRecipes = []ManualRecipe{
	{
		Slug:     "archetype/patrol",
		Title:    "原型指南：持续巡检官（Patrol Agent）",
		Category: "archetype",
		Summary:  "专注长周期监控健康/异常指标、定位根因并路由修复，自身不直接改代码。",
		Tags:     []string{"patrol", "monitor", "alert", "巡检", "监控"},
		Body: strings.TrimSpace(`1. 独立巡检边界：巡检角色绝不兼职开发修复——修 bug 的上下文会淹没巡检节奏，且不能自己当自己的裁判。
2. 自建周期闹钟：开工后用 teamctl reminder schedule --in 6h --repeat 6h --target #group:#N 保持固定巡检频率，绝不靠死等被唤醒。
3. 新鲜度先验：每次报告异常前先确认数据源本身是最新的，避免读到陈旧缓存发出误报。
4. 交棒五件套：发现问题后给出可复现证据、精准位置、根因判断与建议归属角色，通过 task create / assign 转给对应负责人。`),
	},
	{
		Slug:     "pattern/gate-chain",
		Title:    "模式：独立分镜把关链（Gate Chain）",
		Category: "pattern",
		Summary:  "高风险或对外发布产物必须经过多个单一焦点的独立关卡验证。",
		Tags:     []string{"gate", "review", "release", "把关", "门禁"},
		Body: strings.TrimSpace(`适用时机：内容/代码/配置要离开内部工作区，影响外部用户、资金、声誉或生产稳定性。
执行规则：
1. 明确产出者与把关者隔离：产出者绝不自证清白。
2. 为每道门禁指定单一视角（事实技术真实性、文风规范、界面渲染还原、安全边界），避免所有人“什么都看一点但都漏掉”。
3. 门禁只提明确缺陷与复现依据，不越俎代庖静默修改原件。
4. 若把关后修改了产物，必须基于最新版本号（vN+1）重新签字再请求人类最终放行。`),
	},
	{
		Slug:     "pattern/shard-and-merge",
		Title:    "模式：确定性分片并行与单一汇总（Shard & Merge）",
		Category: "pattern",
		Summary:  "同一套评审标准覆盖海量对象时，按 ID 分片并发后再用统一契约收口。",
		Tags:     []string{"shard", "parallel", "batch", "分片", "并发"},
		Body: strings.TrimSpace(`1. 开工前先定统一评判标准（Rubric）和输出 Schema，并做 1 个样本对齐。
2. 按确定性键/区间切分（如目录、模块或编号段），严禁模糊分工导致重复劳动或漏项。
3. 每个分片返回行级证据与明确计数，便于汇总者抽检而不必重看全量原文件。
4. 指定唯一汇总者校验总数守恒（输入=通过+打回+跳过），抽检各分片后再发终版结论。`),
	},
	{
		Slug:     "pattern/interview-fanout",
		Title:    "模式：并行访谈调研扇出（Interview Fanout）",
		Category: "pattern",
		Summary:  "让多个角色/子任务并发从不同侧面调研取证，再由统筹官收敛。",
		Tags:     []string{"fanout", "research", "parallel", "调研", "扇出"},
		Body: strings.TrimSpace(`当需求涉及多仓库、多维度比较或需要全面摸底时：
1. 为每个独立维度建独立任务（#N+1, #N+2, ...）并联派发，避免串行接力卡死吞吐。
2. 明确每条调研线只交实测依据、文件符号路径与反例，禁止只交抽象感想。
3. 统筹官收齐所有子任务汇报后对比冲突结论，用一次简洁总结交付人类拍板。`),
	},
	{
		Slug:     "pattern/recurring-recovery",
		Title:    "模式：长任务定时恢复与断点续接（Recurring Recovery）",
		Category: "pattern",
		Summary:  "跨小时或依赖外部构建/测试的长任务用 reminder 断点自检。",
		Tags:     []string{"recovery", "long-running", "reminder", "恢复", "断点"},
		Body: strings.TrimSpace(`1. 不在当前会话里用 sleep 死等几十分钟。先同步现状到工作间，再用 teamctl reminder schedule --in 15m 安排回检闹钟后正常结束本轮。
2. 在本项目隔离的 CODEX_REMOTE_TEAM_HOME/MEMORY.md 的「Active Context」段落记录任务编号、当前步骤与验收命令（不要污染全局 memory）。
3. 若重启/压缩恢复，先跑 teamctl task history --task <#N> 与 teamctl msg read --target #group:#N 核对实时状态再继续。`),
	},
	{
		Slug:     "decision/lane-design",
		Title:    "决策准则：何时拆分职责泳道（Lane Design）",
		Category: "decision",
		Summary:  "识别「探索研究 / 执行修改 / 独立验收」三类需要不同视角的泳道。",
		Tags:     []string{"lane", "role", "split", "职责", "分工"},
		Body: strings.TrimSpace(`不要按“读文件→写大纲→润色”机械拆流水线；应按失败风险隔离泳道：
- 需要同时写同批文件时：合为一个 Owner 避免合并冲突；
- 需要防止“自己改代码自己测通过”的盲区时：拆出独立 verify-gate（开启 reviewerIsolation）；
- 需要长期盯监控/告警时：独立巡检泳道防止被业务开发任务挤死。`),
	},
	{
		Slug:     "decision/one-or-many",
		Title:    "决策准则：单任务单兵 vs 多任务多角色（One or Many）",
		Category: "decision",
		Summary:  "判断何时让一个角色顺手做完，何时真正拆卡分派。",
		Tags:     []string{"one-or-many", "delegate", "scope", "拆任务"},
		Body: strings.TrimSpace(`- 单兵直接做完：改动集中在 1-3 个关联文件、5 分钟内可读完上下文并验证完毕时，直接执行比建三张子任务再交棒更快更省上下文。
- 必须拆出多任务/多角色：存在互相独立可并行的模块、需要跨专长（后端开发 vs UI 设计 vs 盲审测试）、或单任务规模已接近单次上下文容量阈值时。`),
	},
	{
		Slug:     "decision/stake-strictness",
		Title:    "决策准则：按风险等级定把关严格度（Stake Strictness）",
		Category: "decision",
		Summary:  "内部低风险快速试错，不可逆与对外发布必须严防死守。",
		Tags:     []string{"risk", "strict", "safety", "风险", "分级"},
		Body: strings.TrimSpace(`- 低风险/可回退（本地草稿、内部调研、单元补充）：按合理默认值直接干并汇报结果，别为小事频繁弹窗问人；
- 中高风险（跨模块重构、接口协议或数据库结构调整）：先发工作间方案对齐，再动手并附完整 -race 实测；
- 不可逆/对外风险（外部发信、生产配置修改、合入主干或推送远程）：必须通过 teamctl commit request 执行 sent=0 确认，等人类亲手点击。`),
	},
	{
		Slug:     "technique/proof-of-work-receipts",
		Title:    "技巧：向人交付的工作回执规范（Proof-of-Work Receipts）",
		Category: "technique",
		Summary:  "用绑到真实受理面的可审计凭证替换空洞的“已完成”声明。",
		Tags:     []string{"receipt", "proof", "evidence", "回执", "验收"},
		Body: strings.TrimSpace(`当你宣称修好、发布或测试通过时，调用 teamctl task receipt --task <#N> --surface "<验收面>" --proof "<实测证明>" 留下回执：
1. 明确写出验收面是什么（文件/接口/构建产物/云文档链接）；
2. 附上最小可复核证据（精确命令、关键输出行数、状态码或版本号）；
3. 单独列出「本次证明了什么」与「尚未覆盖/未测项」，绝不把静态编译或 mock 通过当成真实生产全过。`),
	},
	{
		Slug:     "technique/reminder-cron",
		Title:    "技巧：团队自建闹钟与周期唤醒（Reminders）",
		Category: "technique",
		Summary:  "利用持久化 reminder 安排定时回检，替代死等轮询与记忆赌博。",
		Tags:     []string{"reminder", "cron", "schedule", "定时", "提醒"},
		Body: strings.TrimSpace(`- 预约一次性自检：teamctl reminder schedule --in 15m --message "回查部署健康态" [--target #group:#N]
- 预约周期巡检：teamctl reminder schedule --in 2h --repeat 6h --message "巡检错误率与未处理卡点"
- 推迟/改期：teamctl reminder snooze --id <id> --in 30m；取消：teamctl reminder cancel --id <id>；看历史：teamctl reminder log
闹钟到点时会投递到你自己的收件箱唤醒你，同时在目标锚点留下可追溯记录。`),
	},
}
