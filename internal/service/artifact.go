package service

import (
	"fmt"
	"math"
	"path"
	"sort"
	"strings"

	"mini-workflow/internal/model"
)

// ---------- mock artifact / review scripts (mirrors prototype design) ----------
type ScriptFinding struct {
	File       string `json:"file"`
	LineStart  int    `json:"line_start"`
	LineEnd    int    `json:"line_end"`
	Severity   string `json:"severity"`
	Body       string `json:"body"`
	Suggestion string `json:"suggestion"`
}

type ReviewScript struct {
	Verdict  string          `json:"verdict"`
	Summary  string          `json:"summary"`
	Findings []ScriptFinding `json:"findings"`
}

type PRScript struct {
	Summary    string       `json:"summary"`
	PRBody     string       `json:"pr_body"`
	Tests      string       `json:"tests"`
	CIWillFail bool         `json:"ci_will_fail"`
	Review     ReviewScript `json:"review"`
}

func iptr(n int) *int { return &n }

func line(t string, o, n *int, x string) model.DiffLine {
	return model.DiffLine{T: t, O: o, N: n, X: x}
}

func diffFile(path, status string, lines []model.DiffLine) model.DiffFile {
	f := model.DiffFile{Path: path, Status: status, Lines: lines}
	for _, l := range lines {
		if l.T == "add" {
			f.Additions++
		} else if l.T == "del" {
			f.Deletions++
		}
	}
	return f
}

func isRefundText(s string) bool {
	return strings.Contains(s, "退款") || strings.Contains(strings.ToLower(s), "refund")
}

// BuildArtifact generates mock diff files + review script based on repo/task title.
func BuildArtifact(repoID, taskTitle, reqTitle string) ([]model.DiffFile, PRScript) {
	isRefund := isRefundText(taskTitle + reqTitle)
	if repoID == "repo-web" {
		pagePath := "src/pages/FeaturePage.tsx"
		apiPath := "src/api/feature.ts"
		comp, call, doneText := "FeaturePage", "applyFeature", "变更已提交"
		if isRefund {
			pagePath, apiPath, comp, call, doneText = "src/pages/RefundPage.tsx", "src/api/refund.ts", "RefundPage", "partialRefund", "退款申请已提交"
		}
		pageLines := []model.DiffLine{
			line("ctx", iptr(18), iptr(18), "export function "+comp+"() {"),
			line("ctx", iptr(19), iptr(19), "  const [amount, setAmount] = useState('');"),
			line("ctx", iptr(20), iptr(20), "  const [submitting, setSubmitting] = useState(false);"),
			line("ctx", iptr(21), iptr(21), "  const order = useOrder();"),
			line("add", nil, iptr(22), ""),
			line("add", nil, iptr(23), "  const submit = async () => {"),
			line("add", nil, iptr(24), "    setSubmitting(true);"),
			line("add", nil, iptr(25), "    await "+call+"Api."+call+"(order.id, amount);"),
			line("add", nil, iptr(26), "    toast.success('"+doneText+"');"),
			line("add", nil, iptr(27), "    setSubmitting(false);"),
			line("add", nil, iptr(28), "  };"),
		}
		apiLines := []model.DiffLine{
			line("ctx", iptr(5), iptr(5), "import { request } from './client';"),
			line("add", nil, iptr(6), "export function "+call+"(orderId: string, amount: string) {"),
			line("add", nil, iptr(7), "  return request.post('/api/refunds/partial', { orderId, amount });"),
			line("add", nil, iptr(8), "}"),
		}
		summary := "实现「" + taskTitle + "」前端页面与接口调用。"
		if isRefund {
			summary = "实现退款申请页部分金额输入与明细展示,并补充 API 封装。"
		}
		return []model.DiffFile{
				diffFile(pagePath, "modified", pageLines),
				diffFile(apiPath, "modified", apiLines),
			}, PRScript{
				Summary: summary,
				PRBody:  "- 在沙箱内完成实现并通过 typecheck\n- 变更文件:" + pagePath + "、" + apiPath,
				Tests:   "typecheck 通过(沙箱内)",
				Review: ReviewScript{
					Verdict: model.ReviewApproved,
					Summary: "未发现阻断问题;有 1 条可选的交互健壮性建议。",
					Findings: []ScriptFinding{{
						File: pagePath, LineStart: 23, LineEnd: 28, Severity: "minor",
						Body:       "`submit` 缺少 `try / finally`:接口异常时 `submitting` 会一直为 `true`;同时金额输入未在输入时做最小金额与小数位校验。",
						Suggestion: "用 try/finally 包裹请求,并基于 amount 值禁用非法提交",
					}},
				},
			}
	}

	if repoID == "repo-infra" {
		p := ".gitea/workflows/ci.yml"
		lines := []model.DiffLine{
			line("ctx", iptr(8), iptr(8), "name: ci"),
			line("ctx", iptr(9), iptr(9), "on: [push, pull_request]"),
			line("ctx", iptr(10), iptr(10), "jobs:"),
			line("del", iptr(11), nil, "  unit-test:"),
			line("add", nil, iptr(11), "  refund-test:"),
			line("add", nil, iptr(12), "    runs-on: ubuntu-latest"),
			line("add", nil, iptr(13), "    steps:"),
			line("add", nil, iptr(14), "      - uses: actions/checkout@v4"),
			line("add", nil, iptr(15), "      - run: go test ./internal/refund -race"),
		}
		return []model.DiffFile{diffFile(p, "modified", lines)}, PRScript{
			Summary: "补充 CI 单测 job(修改 .gitea/workflows/ci.yml)。",
			PRBody:  "- 新增单测 job\n- 变更受保护路径 .gitea/workflows/ci.yml,需人类确认后合并",
			Tests:   "workflow 语法校验通过(沙箱内)",
			Review: ReviewScript{
				Verdict: model.ReviewApproved,
				Summary: "变更命中受保护路径(CI workflow);无 blocker,但合并前必须由人类确认。",
				Findings: []ScriptFinding{{
					File: p, LineStart: 11, LineEnd: 15, Severity: "major",
					Body:       "修改了 CI workflow(受保护路径):新增 job 未固定 action 版本 digest,且 PR 触发的工作流可能接触仓库 secrets。合并前需人类确认受保护路径变更。",
					Suggestion: "将 actions/checkout@v4 固定到具体 commit digest,并确认 secrets 不对 PR 工作流暴露",
				}},
			},
		}
	}

	// repo-api (default)
	pkg := "feature"
	svcPath, testPath := "internal/feature/service.go", "internal/feature/service_test.go"
	fn, recVar, findCall, saveCall, errName := "ApplyFeature", "rec", "Find", "Save", "ErrInvalidAmount"
	fields := "id string, delta int64"
	cond := "delta <= 0 || rec.Balance-float64(rec.Used) < delta"
	applyStmt := "rec.Used += delta"
	doc := "// ApplyFeature 应用业务变更(含参数校验)。"
	blockerBody := "参数校验与 `Save` 不在同一事务,且未加行锁;并发请求可能覆盖更新。建议在同一事务内 `SELECT ... FOR UPDATE` 后再校验并写入。"
	blockerSug := "将 Find(ForUpdate) → 校验 → Save 包进同一事务"
	majorBody := "变更数值使用 `float64` 参与计算,存在精度误差;建议全链路改用整数最小单位。"
	majorSug := "将核心数值字段与比较统一改为整数类型"
	nitBody := "测试名称未体现业务场景,失败时难以定位。建议按行为命名并补充边界用例。"
	nitSug := "重命名测试函数并补充零值与越界用例"
	if isRefund {
		pkg = "refund"
		svcPath, testPath = "internal/refund/service.go", "internal/refund/service_test.go"
		fn, recVar, findCall, saveCall, errName = "PartialRefund", "order", "FindOrder", "SaveOrder", "ErrInvalidRefundAmount"
		fields = "orderID string, amountCents int64"
		cond = "amountCents <= 0 || order.PaidCents-float64(order.RefundedCents) < amountCents"
		applyStmt = "order.RefundedCents += amountCents"
		doc = "// PartialRefund 对订单发起部分金额退款。"
		blockerBody = "金额校验与 `SaveOrder` 不在同一事务,且未加行锁;并发退款请求可能超退。建议在同一事务内 `SELECT ... FOR UPDATE` 后再校验并写入。"
		blockerSug = "将 FindOrder(ForUpdate) → 校验 → SaveOrder 包进同一事务"
		majorBody = "退款金额使用 `float64` 参与计算,存在精度误差;建议全链路改用分(int64)。"
		majorSug = "将金额字段与比较统一改为以「分」为单位的 int64"
		nitBody = "测试名称未体现退款业务场景(`TestPartialRefund1`),失败时难以定位。建议按行为命名并补充边界用例。"
		nitSug = "重命名为 TestPartialRefund_RejectsOverRefund 并补充零金额/超退用例"
	}
	svcLines := []model.DiffLine{
		line("ctx", iptr(28), iptr(28), "package "+pkg),
		line("ctx", iptr(29), iptr(29), ""),
		line("ctx", iptr(30), iptr(30), "type Service struct {"),
		line("ctx", iptr(31), iptr(31), "\trepo Repository"),
		line("ctx", iptr(32), iptr(32), "}"),
		line("ctx", iptr(33), iptr(33), ""),
		line("del", iptr(34), nil, "// Refund 对订单发起整单退款。"),
		line("add", nil, iptr(34), doc),
		line("add", nil, iptr(35), "func (s *Service) "+fn+"(ctx context.Context, "+fields+") error {"),
		line("add", nil, iptr(36), "\t"+recVar+", err := s.repo."+findCall+"(ctx, "+map[bool]string{true: "orderID", false: "id"}[isRefund]+")"),
		line("add", nil, iptr(37), "\tif err != nil {"),
		line("add", nil, iptr(38), "\t\treturn err"),
		line("add", nil, iptr(39), "\t}"),
		line("add", nil, iptr(40), "\tif "+cond+" {"),
		line("add", nil, iptr(41), "\t\treturn "+errName),
		line("add", nil, iptr(42), "\t}"),
		line("add", nil, iptr(43), "\t"+applyStmt),
		line("add", nil, iptr(44), "\treturn s.repo."+saveCall+"(ctx, "+recVar+")"),
		line("add", nil, iptr(45), "}"),
	}
	testFn := "TestApplyFeature1"
	if isRefund {
		testFn = "TestPartialRefund1"
	}
	testLines := []model.DiffLine{
		line("ctx", iptr(10), iptr(10), "package "+pkg),
		line("ctx", iptr(11), iptr(11), ""),
		line("ctx", iptr(12), iptr(12), "func "+testFn+"(t *testing.T) {"),
		line("add", nil, iptr(13), "\tsvc := newTestService(t)"),
		line("add", nil, iptr(14), "\tif err := svc."+fn+"(ctx, \"o-1\", 500); err != nil {"),
		line("add", nil, iptr(15), "\t\tt.Fatalf(\"unexpected err: %v\", err)"),
		line("add", nil, iptr(16), "\t}"),
		line("ctx", iptr(13), iptr(17), "}"),
	}
	return []model.DiffFile{diffFile(svcPath, "modified", svcLines), diffFile(testPath, "modified", testLines)}, PRScript{
		Summary:    "实现「" + taskTitle + "」核心逻辑与单元测试。",
		PRBody:     "- 在沙箱内完成实现并通过测试\n- 变更文件:" + svcPath + "、" + testPath,
		Tests:      "go test ./... 通过(沙箱内)",
		CIWillFail: true,
		Review: ReviewScript{
			Verdict: model.ReviewChangesRequested,
			Summary: "发现 1 个 blocker:" + blockerBody + " 另有 1 个 major 与 1 个 nit。",
			Findings: []ScriptFinding{
				{File: svcPath, LineStart: 43, LineEnd: 44, Severity: "blocker", Body: blockerBody, Suggestion: blockerSug},
				{File: svcPath, LineStart: 40, LineEnd: 40, Severity: "major", Body: majorBody, Suggestion: majorSug},
				{File: testPath, LineStart: 13, LineEnd: 14, Severity: "nit", Body: nitBody, Suggestion: nitSug},
			},
		},
	}
}

func countFindings(fs []ScriptFinding) map[string]int {
	out := map[string]int{"blocker": 0, "major": 0, "minor": 0, "nit": 0}
	for _, f := range fs {
		out[f.Severity]++
	}
	return out
}

func matchProtected(patterns []string, filePath string) bool {
	for _, p := range patterns {
		if p == filePath {
			return true
		}
		if strings.HasSuffix(p, "/**") {
			prefix := strings.TrimSuffix(p, "/**") + "/"
			if strings.HasPrefix(filePath, prefix) {
				return true
			}
		}
		if ok, _ := path.Match(p, filePath); ok {
			return true
		}
	}
	return false
}

func protectedHits(files []model.DiffFile, patterns []string) []string {
	out := []string{}
	for _, f := range files {
		if matchProtected(patterns, f.Path) {
			out = append(out, f.Path)
		}
	}
	return out
}

type decomposeDraft struct {
	Title   string
	Summary string
	RepoID  string
	Score   float64
	Reason  string
}

var requirementStopBigrams = map[string]bool{
	"支持": true, "用户": true, "可以": true, "需要": true, "实现": true, "进行": true,
	"并且": true, "以及": true, "当前": true, "目前": true, "功能": true, "需求": true,
	"任务": true, "期望": true, "能力": true, "场景": true, "方式": true, "提供": true,
	"一个": true, "多个": true, "通过": true, "如果": true, "不能": true, "不会": true,
	"以上": true, "不超过": true,
}

// requirementTerms 抽取需求关键词:英文按词拆分,中文按 2-gram(对应文档中的 BM25 召回口径)。
func requirementTerms(text string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(t string) {
		if t != "" && !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	var cjk []rune
	var word []rune
	flushCJK := func() {
		for i := 0; i+1 < len(cjk); i++ {
			if bg := string(cjk[i : i+2]); !requirementStopBigrams[bg] {
				add(bg)
			}
		}
		cjk = cjk[:0]
	}
	flushWord := func() {
		if len(word) >= 2 {
			add(strings.ToLower(string(word)))
		}
		word = word[:0]
	}
	for _, r := range text {
		switch {
		case r >= 0x4e00 && r <= 0x9fff:
			flushWord()
			cjk = append(cjk, r)
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-':
			flushCJK()
			word = append(word, r)
		default:
			flushCJK()
			flushWord()
		}
	}
	flushCJK()
	flushWord()
	return out
}

type matchedRepo struct {
	Repo   model.Repository
	Role   string
	Score  float64
	Hits   []string
	Files  []string
	Reason string
}

func repoRole(r model.Repository) string {
	text := strings.ToLower(r.Name + " " + r.Lang + " " + r.Description + " " + strings.Join(r.Tags, " "))
	switch {
	case strings.Contains(text, "infra"), strings.Contains(text, "ci"), strings.Contains(text, "部署"), strings.Contains(text, "yaml"):
		return "infra"
	case strings.Contains(text, "react"), strings.Contains(text, "前端"), strings.Contains(text, "typescript"), strings.Contains(text, "javascript"):
		return "web"
	}
	return "api"
}

// matchRepos 用需求关键词对仓库元数据与已索引代码片段(路径/摘要/符号)打分,
// 模拟需求助手在候选集(用户绑定仓库)内的 BM25 召回;返回按分数降序排列的候选。
func matchRepos(title, body string, repos []model.Repository, filesByRepo map[string][]RepoSnapshotFile) []matchedRepo {
	terms := requirementTerms(title + " " + body)
	out := make([]matchedRepo, 0, len(repos))
	for _, r := range repos {
		parts := []string{
			r.Name, r.FullName, r.Lang, r.Description, strings.Join(r.Tags, " "),
			r.ReadmeSummary, strings.Join(r.TopFiles, " "),
		}
		var matchedFiles []string
		for _, f := range filesByRepo[r.ID] {
			fctx := strings.ToLower(f.Path + " " + f.Summary + " " + strings.Join(f.Symbols, " "))
			parts = append(parts, fctx)
			if f.Kind == "readme" {
				continue
			}
			for _, t := range terms {
				if strings.Contains(fctx, t) {
					matchedFiles = append(matchedFiles, f.Path)
					break
				}
			}
		}
		if len(matchedFiles) > 3 {
			matchedFiles = matchedFiles[:3]
		}
		ctx := strings.ToLower(strings.Join(parts, " "))
		var hits []string
		for _, t := range terms {
			if strings.Contains(ctx, t) {
				hits = append(hits, t)
			}
		}
		denom := len(terms)
		if denom > 8 {
			denom = 8
		}
		score := 0.5
		if len(hits) > 0 && denom > 0 {
			n := len(hits)
			if n > denom {
				n = denom
			}
			score = 0.58 + 0.4*float64(n)/float64(denom)
			if score > 0.97 {
				score = 0.97
			}
		}
		score = math.Round(score*100) / 100
		reasonParts := []string{}
		if len(hits) > 0 {
			shown := hits
			if len(shown) > 5 {
				shown = shown[:5]
			}
			reasonParts = append(reasonParts, "命中关键词:"+strings.Join(shown, "、"))
		} else {
			reasonParts = append(reasonParts, "用户需求绑定仓库")
		}
		if len(matchedFiles) > 0 {
			reasonParts = append(reasonParts, "命中代码:"+strings.Join(matchedFiles, ", "))
		}
		if r.ReadmeSummary != "" {
			reasonParts = append(reasonParts, "摘要:"+truncateRunes(r.ReadmeSummary, 42))
		}
		if len(matchedFiles) == 0 && len(r.TopFiles) > 0 {
			files := r.TopFiles
			if len(files) > 2 {
				files = files[:2]
			}
			reasonParts = append(reasonParts, "目录:"+strings.Join(files, ", "))
		}
		out = append(out, matchedRepo{Repo: r, Role: repoRole(r), Score: score, Hits: hits, Files: matchedFiles, Reason: strings.Join(reasonParts, "; ")})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Score > out[j].Score })
	return out
}

func repoFileHint(r model.Repository) string {
	if len(r.TopFiles) == 0 {
		return ""
	}
	files := r.TopFiles
	if len(files) > 2 {
		files = files[:2]
	}
	return "（参考 " + strings.Join(files, "、") + "）"
}

func matchedFileHint(m matchedRepo) string {
	if len(m.Files) > 0 {
		files := m.Files
		if len(files) > 2 {
			files = files[:2]
		}
		return "（涉及 " + strings.Join(files, "、") + "）"
	}
	return repoFileHint(m.Repo)
}

// DecomposeDrafts 只在传入的候选仓库(即用户创建需求时绑定的仓库)内做匹配与建议,
// 并优先引用已索引代码快照命中的文件。
func DecomposeDrafts(title, body string, repos []model.Repository, filesByRepo map[string][]RepoSnapshotFile) []decomposeDraft {
	matched := matchRepos(title, body, repos, filesByRepo)
	bestByRole := map[string]matchedRepo{}
	for _, m := range matched {
		if _, ok := bestByRole[m.Role]; !ok {
			bestByRole[m.Role] = m
		}
	}
	if isRefundText(title + body) {
		var out []decomposeDraft
		if m, ok := bestByRole["api"]; ok {
			out = append(out, decomposeDraft{
				"退款接口支持部分金额与多次退款",
				"在 " + m.Repo.Name + " 新增部分退款接口,金额以分存储,累计退款不超过实付金额,并发下不超退" + matchedFileHint(m) + "。",
				m.Repo.ID, m.Score, m.Reason,
			})
		}
		if m, ok := bestByRole["web"]; ok {
			out = append(out, decomposeDraft{
				"退款申请页支持输入部分金额并展示明细",
				"在 " + m.Repo.Name + " 的退款申请页支持输入部分退款金额、展示可退余额与退款明细状态" + matchedFileHint(m) + "。",
				m.Repo.ID, m.Score, m.Reason,
			})
		}
		if m, ok := bestByRole["infra"]; ok {
			out = append(out, decomposeDraft{
				"为退款服务补充 CI 检查与 workflow 配置",
				"在 " + m.Repo.Name + " 中新增退款服务 race 单测 job,确保并发退款回归" + matchedFileHint(m) + "。",
				m.Repo.ID, m.Score, m.Reason,
			})
		}
		if len(out) > 0 {
			return out
		}
	}
	t := title
	if len([]rune(t)) > 20 {
		t = string([]rune(t)[:20])
	}
	out := make([]decomposeDraft, 0, len(matched))
	for _, m := range matched {
		if len(out) >= 12 {
			break
		}
		titlePrefix, summary := "后端接口与数据模型:", "在 "+m.Repo.Name+" 中补充「"+title+"」相关的接口、数据模型与参数校验"
		switch m.Role {
		case "web":
			titlePrefix, summary = "前端页面与交互:", "在 "+m.Repo.Name+" 中补充「"+title+"」相关的页面交互与后端接口调用"
		case "infra":
			titlePrefix, summary = "测试与 CI 检查:", "在 "+m.Repo.Name+" 中为「"+title+"」补充自动化测试与 CI 检查"
		}
		out = append(out, decomposeDraft{
			Title:   titlePrefix + t,
			Summary: summary + matchedFileHint(m) + "。",
			RepoID:  m.Repo.ID,
			Score:   m.Score,
			Reason:  m.Reason,
		})
	}
	return out
}

func milestones(kind, mode string) []string {
	if kind == model.RunKindImplement && mode == model.RunModeFixFinding {
		return []string{
			"校验 PR head 与 finding 状态",
			"读取接受建议并生成 patch",
			"sandbox_exec 运行相关测试",
			"fast-forward 追加提交到当前 PR 分支(不新建 PR)",
			"更新 PR head_sha、触发 CI 并标记旧评审过期",
		}
	}
	switch kind {
	case model.RunKindDecompose:
		return []string{"读取需求正文与附件", "等待/读取仓库代码索引并召回片段", "调用 propose_tasks 生成草稿任务", "校验任务结构与建议仓库置信度"}
	case model.RunKindRepoIndex:
		return []string{"拉取仓库快照(浅克隆)", "提取目录树 / README / 清单与关键符号", "切分并写入快照索引"}
	case model.RunKindImplement:
		return []string{"获取沙箱槽位(lease 2m,host_id=default)", "宿主 clone 并注入 base_sha 仓库快照", "检索代码并组装上下文(Skill 固定版本)", "apply_patch / write_file(受保护路径工具层校验)", "sandbox_exec 运行测试(egress 仅缓存代理)", "CollectPatch -> 宿主 push 分支", "CreatePR 并写入 pull_request 投影"}
	case model.RunKindReview:
		return []string{"读取 PR diff(文件清单 + 行号映射)", "按 token 预算裁剪上下文(未触发分块)", "调用 write_findings 输出结构化审查意见", "对照 diff 校验 file / line 并写入 review_result"}
	case model.RunKindDiagnose:
		return []string{"读取 CI run 与失败 job 日志(zip 归档解析)", "对照 PR diff 判断失败原因", "生成诊断结论与建议(无 rerun 工具)"}
	}
	return []string{"准备", "执行", "完成"}
}

func assistantName(key string) string {
	switch key {
	case "req":
		return "需求助手"
	case "dev":
		return "开发助手"
	case "review":
		return "评审助手"
	case "ops":
		return "运维助手"
	case "index":
		return "索引器"
	}
	return key
}

func assistantBot(key string) string {
	switch key {
	case "req":
		return "bot-requirement"
	case "dev":
		return "bot-dev"
	case "review":
		return "bot-review"
	case "ops":
		return "bot-ops"
	case "index":
		return "bot-index"
	}
	return key
}

func assistantKeyForKind(kind string) string {
	switch kind {
	case model.RunKindDecompose:
		return "req"
	case model.RunKindImplement:
		return "dev"
	case model.RunKindReview:
		return "review"
	case model.RunKindDiagnose:
		return "ops"
	case model.RunKindRepoIndex:
		return "index"
	}
	return "req"
}

func runKindLabel(kind string) string {
	switch kind {
	case model.RunKindDecompose:
		return "需求拆解"
	case model.RunKindImplement:
		return "代码实现"
	case model.RunKindReview:
		return "代码评审"
	case model.RunKindDiagnose:
		return "CI 诊断"
	case model.RunKindRepoIndex:
		return "仓库索引"
	}
	return kind
}

func shortID(id string) string {
	if i := strings.LastIndex(id, "-"); i >= 0 && i+1 < len(id) {
		return id[i+1:]
	}
	return id
}

func randomSHA(prefix string, n int) string {
	// deterministic-ish suffix based on tool-safe random from nextID callers
	_ = fmt.Sprintf
	return prefix
}
