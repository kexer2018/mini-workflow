package service

import "mini-workflow/internal/model"

const (
	builtinReqDecomposeSkillID   = "builtin-req-decompose"
	builtinReqDecomposeSkillName = "需求拆解与粒度控制"
)

const reqDecomposeSkillMD = `# 需求拆解与粒度控制

## 1. 先判断可行性，再决定是否拆解
- 可行结论只有三种：ready（可以拆解）、needs_clarification（需要澄清）、infeasible（当前不可行）。
- needs_clarification：只提出 1-3 个会改变方案选择的关键问题，不生成任务；不要为了凑数量硬拆。
- infeasible：说明与现有实现/约束的冲突和可行替代方案，不生成任务。
- 不确定的实现细节写入 risk 或 questions，不要编造结论。

## 2. 以源码证据为准
- 有只读代码工作区时，先阅读各仓库的 README、目录结构、入口/路由/模型、相关源码与已有测试，再决定拆解。
- evidence 必须是工作区中真实存在的相对路径；不要伪造文件路径或符号。
- 只能看到仓库元数据或索引摘要时，明确标注不确定性，不得声称已验证实现细节或伪造 evidence。

## 3. 粒度：一个任务 = 一次可独立评审合并的 PR
- 一个任务只对应一个仓库、一个可独立评审合并的变更和一个可观察结果；跨仓库必须拆分。
- 在保证独立可合并的前提下尽量少拆：默认 1-4 个任务；超过 4 个或输出多个任务时，每个任务都必须填写 split_reason 解释为什么值得独立成一个 PR，否则应合并。
- 优先合并：改动集中在同一模块/同一组核心文件；共享 schema/API 契约；后一个任务无法脱离前一个独立验证；合计改动很小（约 <=3-5 个文件或 <=300 行）。
- 拆分条件：涉及不同仓库；预计改动超过单个 PR 合理量（约 >5 个核心文件或 >400 行）；可独立合并/验收或可并行推进。拆分必须有独立 PR 的价值，不能只是机械步骤。
- 禁止按技术层拆（如把 model、接口、测试分成不同任务）；一个行为的实现和测试放在同一任务。

## 4. 任务契约
- 每个任务必须有真实 evidence、scope_in/scope_out、至少 1 条可观察验收标准（含验证方式）、依赖、风险和规模估算（estimated_files/estimated_lines）。
- 可选给出 suggested_test_timeout_sec（60-1800 秒）与 timeout_reason：按改动规模、构建/测试命令和预计耗时估算；后端会结合全局默认值与历史测试 p90 校准，人类可修改，不需要追求精确值。
- 不同任务 evidence 高度重叠或存在强依赖时优先合并；确实独立时在 split_reason 说明。
- 任务描述要能让开发助手直接开工；避免“研究一下”“优化相关逻辑”这类不可验收的描述。
`

var builtinSkillDefs = []model.Skill{
	{
		ID:          builtinReqDecomposeSkillID,
		AssistantID: "asst-req",
		Name:        builtinReqDecomposeSkillName,
		Description: "需求拆解的可行性判断、源码证据要求与 PR 粒度控制；内置只读",
		AppliesTo:   "decompose",
		ContentMD:   reqDecomposeSkillMD,
		Version:     1,
		Builtin:     true,
	},
}

func builtinSkillsForAssistant(assistantID string) []model.Skill {
	out := make([]model.Skill, 0, len(builtinSkillDefs))
	for _, sk := range builtinSkillDefs {
		if sk.AssistantID == assistantID {
			out = append(out, sk)
		}
	}
	return out
}

func isBuiltinSkillID(id string) bool {
	for _, sk := range builtinSkillDefs {
		if sk.ID == id {
			return true
		}
	}
	return false
}

func assistantSkillRefs(asst model.Assistant, appliesTo string) []map[string]any {
	out := make([]map[string]any, 0, len(asst.Skills))
	for _, sk := range asst.Skills {
		if sk.AppliesTo != appliesTo || sk.ID == "" {
			continue
		}
		ref := map[string]any{"id": sk.ID, "name": sk.Name, "version": sk.Version}
		if sk.Builtin {
			ref["builtin"] = true
		}
		out = append(out, ref)
	}
	return out
}
