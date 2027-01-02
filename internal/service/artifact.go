package service

import (
	"math"
	"path"
	"sort"
	"strings"

	"mini-workflow/internal/model"
)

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
	Title                   string        `json:"title"`
	Goal                    string        `json:"goal,omitempty"`
	Summary                 string        `json:"summary"`
	BodyMD                  string        `json:"body_md,omitempty"`
	RepoID                  string        `json:"repo_id"`
	Score                   float64       `json:"score"`
	Reason                  string        `json:"reason"`
	ScopeIn                 []string      `json:"scope_in,omitempty"`
	ScopeOut                []string      `json:"scope_out,omitempty"`
	Evidence                []string      `json:"evidence,omitempty"`
	AcceptanceCriteria      []decomposeAC `json:"acceptance_criteria,omitempty"`
	Verification            []string      `json:"verification,omitempty"`
	DependsOn               []string      `json:"depends_on,omitempty"`
	Risk                    string        `json:"risk,omitempty"`
	EstimatedFiles          int           `json:"estimated_files,omitempty"`
	EstimatedLines          int           `json:"estimated_lines,omitempty"`
	SplitReason             string        `json:"split_reason,omitempty"`
	SuggestedTestTimeoutSec int           `json:"suggested_test_timeout_sec,omitempty"`
	TestTimeoutReason       string        `json:"timeout_reason,omitempty"`
	TestTimeoutSec          int           `json:"test_timeout_sec,omitempty"`
	TestTimeoutSource       string        `json:"test_timeout_source,omitempty"`
}

var requirementStopBigrams = map[string]bool{
	"支持": true, "用户": true, "可以": true, "需要": true, "实现": true, "进行": true,
	"并且": true, "以及": true, "当前": true, "目前": true, "功能": true, "需求": true,
	"任务": true, "期望": true, "能力": true, "场景": true, "方式": true, "提供": true,
	"一个": true, "多个": true, "通过": true, "如果": true, "不能": true, "不会": true,
	"以上": true, "不超过": true,
}

// requirementTerms 抽取需求关键词:英文按词拆分,中文按 2-gram。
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

// matchRepos 用需求关键词对仓库元数据与已索引代码片段(路径/摘要/符号)打分。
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

// DecomposeDrafts is the deterministic fallback when no LLM is configured: it
// matches the requirement against the real indexed repo metadata/files and
// emits one draft task per candidate repository.
func DecomposeDrafts(title, body string, repos []model.Repository, filesByRepo map[string][]RepoSnapshotFile) []decomposeDraft {
	matched := matchRepos(title, body, repos, filesByRepo)
	t := title
	if len([]rune(t)) > 20 {
		t = string([]rune(t)[:20])
	}
	out := make([]decomposeDraft, 0, len(matched))
	for _, m := range matched {
		if len(out) >= dshMaxTasks {
			break
		}
		titlePrefix, summary := "后端接口与数据模型:", "在 "+m.Repo.Name+" 中补充「"+title+"」相关的接口、数据模型与参数校验"
		verify := "人工验证接口行为与回归测试"
		switch m.Role {
		case "web":
			titlePrefix, summary = "前端页面与交互:", "在 "+m.Repo.Name+" 中补充「"+title+"」相关的页面交互与后端接口调用"
			verify = "人工验证页面交互并运行前端构建"
		case "infra":
			titlePrefix, summary = "测试与 CI 检查:", "在 "+m.Repo.Name+" 中为「"+title+"」补充自动化测试与 CI 检查"
			verify = "运行新增测试/CI 检查"
		}
		evidence := make([]string, 0, len(m.Files))
		seenEvidence := map[string]bool{}
		for _, p := range m.Files {
			if !seenEvidence[p] {
				seenEvidence[p] = true
				evidence = append(evidence, p)
			}
		}
		splitReason := ""
		if len(matched) > 1 {
			splitReason = "按关联仓库形成独立可交付变更"
		}
		out = append(out, decomposeDraft{
			Title:    titlePrefix + t,
			Goal:     summary + matchedFileHint(m) + "。",
			Summary:  summary + matchedFileHint(m) + "。",
			RepoID:   m.Repo.ID,
			Score:    m.Score,
			Reason:   m.Reason,
			ScopeIn:  []string{summary},
			ScopeOut: []string{"不涉及未绑定仓库与无关模块"},
			Evidence: evidence,
			AcceptanceCriteria: []decomposeAC{{
				ID: "AC1", Text: "完成「" + title + "」在 " + m.Repo.Name + " 中的变更并交付可验证结果", Verify: verify,
			}},
			Verification:   []string{verify},
			EstimatedFiles: 1,
			EstimatedLines: 60,
			SplitReason:    splitReason,
			Risk:           "未配置 LLM，本任务由确定性关键词匹配生成，实施前需人工确认范围。",
		})
	}
	return out
}

func milestones(kind, mode string) []string {
	if kind == model.RunKindImplement && mode == model.RunModeContinuePR {
		return []string{
			"准备沙箱并检出 PR 分支",
			"读取 PR 上下文与继续修改指令",
			"调用开发助手生成后续变更",
			"在沙箱应用变更并校验受保护路径",
			"在沙箱运行测试/构建",
			"回收 patch 并复核变更",
			"追加提交到 PR 分支并更新 PR 时间线",
		}
	}
	if kind == model.RunKindImplement && mode == model.RunModeFixFinding {
		return []string{
			"准备沙箱并检出 PR 分支",
			"读取审查意见与相关文件",
			"调用开发助手生成修复变更",
			"在沙箱应用修复并校验受保护路径",
			"在沙箱运行测试/构建",
			"回收 patch 并复核修复变更",
			"推送提交到 PR 分支并更新 findings",
		}
	}
	switch kind {
	case model.RunKindDecompose:
		return []string{"读取需求正文、附件与仓库列表", "读取已索引仓库快照", "生成草稿任务与仓库建议", "校验任务结构与建议仓库"}
	case model.RunKindRepoIndex:
		return []string{"读取 Gitea 分支与文件树", "读取 README / 清单 / 关键文件并提取符号", "写入快照索引"}
	case model.RunKindImplement:
		return []string{
			"准备沙箱并克隆仓库分支",
			"读取仓库文件与上下文",
			"调用开发助手生成代码变更",
			"在沙箱应用变更并校验受保护路径",
			"在沙箱运行测试/构建",
			"回收 patch 并复核变更",
			"推送分支到 Gitea 并创建 PR",
		}
	case model.RunKindReview:
		return []string{"读取 Gitea PR diff", "调用模型输出结构化审查意见", "校验并写入 review_result"}
	case model.RunKindDiagnose:
		return []string{"读取 Gitea commit status 与 PR diff", "分析失败原因", "生成诊断结论与建议"}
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
