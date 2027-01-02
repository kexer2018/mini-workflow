package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"mini-workflow/internal/model"
	"mini-workflow/internal/sandbox"
)

const (
	dshProviderKeyEnv    = "WB_DSH_PROVIDER_KEY"
	dshMaxArchiveBytes   = 50 << 20
	dshMaxExtractBytes   = 100 << 20
	dshMaxArchiveEntries = 10000
	dshMaxRepos          = 8
	dshMaxTasks          = 10
	dshMaxTaskFiles      = 5
	dshMaxTaskLines      = 400
	dshEvidenceOverlap   = 0.6
)

type decomposeAC struct {
	ID     string `json:"id,omitempty"`
	Text   string `json:"text"`
	Verify string `json:"verify,omitempty"`
}

type decomposeACList []decomposeAC

func (l *decomposeACList) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || string(b) == "null" {
		*l = nil
		return nil
	}
	var raw []json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	out := make(decomposeACList, 0, len(raw))
	for _, item := range raw {
		item = bytes.TrimSpace(item)
		if len(item) == 0 {
			continue
		}
		if item[0] == '"' {
			var s string
			if err := json.Unmarshal(item, &s); err != nil {
				return err
			}
			out = append(out, decomposeAC{Text: s})
			continue
		}
		var ac decomposeAC
		if err := json.Unmarshal(item, &ac); err != nil {
			return err
		}
		out = append(out, ac)
	}
	*l = out
	return nil
}

type dshDecomposeTask struct {
	Title                   string          `json:"title"`
	Summary                 string          `json:"summary"`
	Goal                    string          `json:"goal"`
	RepoID                  string          `json:"repo_id"`
	EstimatedFiles          int             `json:"estimated_files"`
	EstimatedLines          int             `json:"estimated_lines"`
	SplitReason             string          `json:"split_reason"`
	ScopeIn                 []string        `json:"scope_in"`
	ScopeOut                []string        `json:"scope_out"`
	Evidence                []string        `json:"evidence"`
	AcceptanceCriteria      decomposeACList `json:"acceptance_criteria"`
	Verification            []string        `json:"verification"`
	DependsOn               []string        `json:"depends_on"`
	Risk                    string          `json:"risk"`
	Reason                  string          `json:"reason"`
	SuggestedTestTimeoutSec int             `json:"suggested_test_timeout_sec"`
	TimeoutReason           string          `json:"timeout_reason"`
}

type decomposeOutcome struct {
	Feasibility string
	Summary     string
	Questions   []string
	Drafts      []decomposeDraft
}

const dshDecomposeRules = `你正在执行只读需求拆解。工作区里是需求关联仓库的完整代码快照（每个仓库一个目录），你只能读取和搜索文件，不能修改文件、执行命令或询问用户。
必须先阅读各仓库的 README、目录结构、入口/路由/模型、已有测试，再决定如何拆解；不要只看目录名猜测。
必须遵循已注入的《需求拆解与粒度控制》Skill：先判断可行性；在保证任务可独立合并的前提下尽量少拆（默认 1-4 个任务）；禁止按技术层拆；合并/拆分规则与 evidence、规模估算要求以 Skill 为准。
- feasibility=needs_clarification：只输出 1-3 个关键 questions，tasks 必须为空数组，不要硬凑任务。
- feasibility=infeasible：tasks 必须为空数组，在 summary 说明与现状的冲突和可行替代方案。
- feasibility=ready：每个任务必须对应一个仓库、一个可独立评审合并的 PR；每个任务必须给出至少 1 条可验证验收标准、至少 1 个真实存在的工作区相对路径作为 evidence，以及 estimated_files/estimated_lines 规模估算。
- 任务预计超过 5 个核心文件或 400 行改动时必须继续拆分；输出多个任务时每个任务必须填写 split_reason，说明为什么值得独立成一个 PR；evidence 高度重叠的任务优先合并。
- 可选：根据改动规模与测试/构建命令预计耗时，为任务给出 suggested_test_timeout_sec（60-1800 秒）与 timeout_reason；后端会按全局默认值与历史测试 p90 校准，人类可修改。
- 不要输出无法从代码中确认的结论；不确定的内容写入 risk。
- 最终回复只输出一个 JSON 对象，不要输出 Markdown 代码围栏或解释文字。格式：
{"feasibility":"ready|needs_clarification|infeasible","summary":"可行性/拆解概述","questions":["待澄清问题"],"tasks":[{"title":"任务标题","goal":"目标说明","summary":"一句话摘要","repo_id":"仓库 repo_id","estimated_files":2,"estimated_lines":80,"split_reason":"仅多任务时必填","scope_in":["范围内"],"scope_out":["不包含"],"evidence":["相对仓库根目录的真实路径"],"acceptance_criteria":[{"id":"AC1","text":"可观察行为","verify":"验证命令或人工检查步骤"}],"verification":["验证方式"],"depends_on":["依赖的任务标题"],"risk":"风险或待确认项","reason":"为什么这样拆"}]}`

func (s *Service) dshDecompose(run model.Run, asst model.Assistant, reqTitle, reqBody string, repos []model.Repository, attachments decomposeAttachmentContext) (decomposeOutcome, map[string]any, error) {
	var zero decomposeOutcome
	if len(repos) == 0 {
		return zero, nil, fmt.Errorf("需求没有可用于拆解的仓库")
	}
	if len(repos) > dshMaxRepos {
		return zero, nil, fmt.Errorf("关联仓库超过 %d 个，无法一次读取全部仓库上下文", dshMaxRepos)
	}
	if s.Sandbox == nil || s.Sandbox.Mode() != "docker" {
		return zero, nil, errf(http.StatusServiceUnavailable, "DSH_SANDBOX_REQUIRED", "需求拆解 DSH 模式需要 Docker 沙箱；请启用 Docker 并构建带 DSH 的沙箱镜像，或设置 WB_DSH_DECOMPOSE=llm 回退")
	}
	llm, err := s.newLLMClient(asst)
	if err != nil {
		return zero, nil, err
	}
	containerBaseURL := s.dshContainerBaseURL(llm.baseURL)
	egress, eerr := s.dshEgressSettingsForURL(containerBaseURL)
	if eerr != nil {
		return zero, nil, eerr
	}
	timeout := s.Config.DSHTimeout
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	ctx, cancel := s.runContext(run.ID, timeout)
	defer cancel()
	tmpRoot := s.decomposeTmpRoot()
	if err := os.MkdirAll(tmpRoot, 0o755); err != nil {
		return zero, nil, fmt.Errorf("创建拆解临时目录失败: %w", err)
	}
	root, err := os.MkdirTemp(tmpRoot, "run-*")
	if err != nil {
		return zero, nil, fmt.Errorf("创建临时工作区失败: %w", err)
	}
	defer os.RemoveAll(root)
	workspace := filepath.Join(root, "workspace")
	configDir := filepath.Join(root, "config")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		return zero, nil, err
	}
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		return zero, nil, err
	}

	repoDirs, err := s.prepareDecomposeWorkspace(ctx, workspace, repos, run.Requester)
	if err != nil {
		return zero, nil, fmt.Errorf("准备只读仓库上下文失败: %w", err)
	}
	systemPrompt := buildDSHDecomposeSystemPrompt(s.assistantSystemPrompt(asst, "decompose"))
	if err := os.WriteFile(filepath.Join(configDir, "dsh-patch.yml"), []byte(buildDSHPatch(llm.kind, containerBaseURL, llm.model, systemPrompt)), 0o600); err != nil {
		return zero, nil, fmt.Errorf("写入 dsh 配置失败: %w", err)
	}
	prompt := buildDSHDecomposePrompt(reqTitle, reqBody, repos, repoDirs, attachments.Text)
	if attachments.VisionCount > 0 {
		prompt += fmt.Sprintf("\n附件中有 %d 张图片，只读 Agent 当前无法读取图片内容；请在需要图片信息时写入 risk/questions，不要猜测。\n", attachments.VisionCount)
	}

	absConfig, err := filepath.Abs(configDir)
	if err != nil {
		return zero, nil, err
	}
	lease, err := s.Sandbox.Acquire(ctx, sandbox.AcquireRequest{
		RunID:              run.ID,
		Image:              s.Config.SandboxImage,
		CPUCores:           s.Config.CPUQuota,
		MemoryMB:           int64(s.Config.MemPerSandboxGB) * 1024,
		NetworkMode:        egress.NetworkMode,
		ExecTmpfs:          true,
		TmpfsMB:            s.Config.DSHDevTmpfsMB,
		ReadOnlyWorkspace:  true,
		WorkspaceHostPath:  workspace,
		ExtraBinds:         []string{absConfig + ":/config:ro"},
		EgressAllow:        egress.EgressAllow,
		EgressAllowPrivate: egress.AllowPrivate,
		EgressNetwork:      egress.EgressNetwork,
		Labels: map[string]string{
			"wb.managed": "true", "wb.run_id": run.ID, "wb.agent": "dsh-decompose",
			"wb.host_id": s.Config.HostID, "wb.worker_id": s.Config.WorkerID,
			"wb.requirement_id": run.RequirementID, "wb.repository_id": "multi",
		},
	})
	if err != nil {
		if ctx.Err() != nil {
			return zero, nil, errRunCancelled
		}
		return zero, nil, errf(http.StatusBadGateway, "SANDBOX_ACQUIRE_FAILED", "创建拆解只读容器失败("+s.Sandbox.Mode()+"): "+err.Error())
	}
	defer s.releaseSandboxLease(run, lease)

	req := dshRunRequest{
		Bin:            s.Config.DSHDevBin,
		PatchPath:      "/config/dsh-patch.yml",
		ConfigDir:      "/config",
		HostConfigDir:  configDir,
		Workspace:      workspace,
		DSHHome:        dshSandboxHome,
		Prompt:         prompt,
		PermissionMode: "wb-readonly",
		APIKeyEnv:      dshProviderKeyEnv,
		APIKey:         llm.apiKey,
		Timeout:        timeout,
	}
	res, err := s.runDSHInSandbox(ctx, lease, req)
	if err != nil {
		return zero, nil, err
	}
	outcome, verr := parseDSHDecomposeResult(res.FinalText, repos, workspace, repoDirs)
	repairAttempts := 0
	if verr != nil {
		repairAttempts = 1
		req.SessionID = res.SessionID
		req.Prompt = "上一次回复未通过需求拆解契约校验：" + verr.Error() + "\n请基于同一工作区重新检查相关文件，遵守《需求拆解与粒度控制》Skill，只输出修正后的完整 JSON 对象（不要 Markdown 围栏）。"
		res, err = s.runDSHInSandbox(ctx, lease, req)
		if err != nil {
			return zero, nil, fmt.Errorf("任务契约修复重试失败: %v", err)
		}
		outcome, verr = parseDSHDecomposeResult(res.FinalText, repos, workspace, repoDirs)
		if verr != nil {
			return zero, nil, fmt.Errorf("拆解结果未通过校验: %w", verr)
		}
	}

	meta := map[string]any{
		"engine":                "dsh",
		"session_id":            res.SessionID,
		"duration_ms":           res.Duration.Milliseconds(),
		"tool_call_count":       res.ToolCallCount,
		"tools":                 uniqueToolNames(res.ToolCalls),
		"repair_attempts":       repairAttempts,
		"task_count":            len(outcome.Drafts),
		"feasibility":           outcome.Feasibility,
		"skills":                assistantSkillRefs(asst, "decompose"),
		"attachment_count":      attachments.Count,
		"attachment_text_chars": len([]rune(attachments.Text)),
		"sandbox_mode":          lease.Mode,
		"sandbox_image":         lease.Image,
	}
	if len(outcome.Questions) > 0 {
		meta["questions"] = outcome.Questions
	}
	return outcome, meta, nil
}

func uniqueToolNames(calls []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, c := range calls {
		if c != "" && !seen[c] {
			seen[c] = true
			out = append(out, c)
			if len(out) >= 12 {
				break
			}
		}
	}
	return out
}

func buildDSHDecomposeSystemPrompt(base string) string {
	base = strings.TrimSpace(base)
	if base == "" {
		return dshDecomposeRules
	}
	return base + "\n\n" + dshDecomposeRules
}

func buildDSHDecomposePrompt(reqTitle, reqBody string, repos []model.Repository, repoDirs map[string]string, attachmentText string) string {
	var b strings.Builder
	b.WriteString("需求标题: " + strings.TrimSpace(reqTitle) + "\n\n")
	b.WriteString("需求正文:\n" + truncateRunes(strings.TrimSpace(reqBody), 8000) + "\n\n")
	if strings.TrimSpace(attachmentText) != "" {
		b.WriteString("需求附件（已解析文本）:\n" + attachmentText + "\n\n")
	}
	b.WriteString("工作区仓库（已解压为只读快照，evidence 使用相对各仓库根目录的路径）:\n")
	for _, r := range repos {
		branch := r.DefaultBranch
		if len(r.BoundBranches) > 0 && r.BoundBranches[0] != "" {
			branch = r.BoundBranches[0]
		}
		fmt.Fprintf(&b, "- repo_id=%s name=%s full_name=%s branch=%s dir=%s\n", r.ID, r.Name, r.FullName, branch, repoDirs[r.ID])
	}
	b.WriteString("\n请先检查仓库结构、README、相关源码与测试，再输出符合契约的 JSON。")
	return b.String()
}

func repoWorkspaceDir(repo model.Repository, used map[string]bool) string {
	name := repo.Name
	if strings.TrimSpace(name) == "" {
		name = repo.FullName
	}
	name = strings.ToLower(strings.ReplaceAll(name, "/", "-"))
	var b strings.Builder
	for _, r := range name {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	dir := strings.Trim(b.String(), "-.")
	if dir == "" {
		dir = "repo"
	}
	if used[dir] {
		for i := 2; ; i++ {
			cand := fmt.Sprintf("%s-%d", dir, i)
			if !used[cand] {
				dir = cand
				break
			}
		}
	}
	used[dir] = true
	return dir
}

func (s *Service) prepareDecomposeWorkspace(ctx context.Context, workspace string, repos []model.Repository, requester string) (map[string]string, error) {
	dirs := map[string]string{}
	used := map[string]bool{}
	for _, repo := range repos {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		branch := repo.DefaultBranch
		if len(repo.BoundBranches) > 0 && repo.BoundBranches[0] != "" {
			branch = repo.BoundBranches[0]
		}
		if strings.TrimSpace(branch) == "" {
			branch = "main"
		}
		c, err := s.giteaForRepo(requester, repo)
		if err != nil {
			return nil, err
		}
		_, treeDir, release, err := s.acquireRepoTree(ctx, c, repo, branch)
		if err != nil {
			return nil, err
		}
		dirName := repoWorkspaceDir(repo, used)
		dest := filepath.Join(workspace, dirName)
		matErr := s.materializeRepoTree(treeDir, dest)
		release()
		if matErr != nil {
			return nil, fmt.Errorf("准备仓库 %s 只读工作区失败: %w", repo.FullName, matErr)
		}
		dirs[repo.ID] = dirName
	}
	return dirs, nil
}

func pathInside(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func flattenSingleTopDir(dest string) error {
	entries, err := os.ReadDir(dest)
	if err != nil {
		return err
	}
	if len(entries) != 1 || !entries[0].IsDir() {
		return nil
	}
	top := filepath.Join(dest, entries[0].Name())
	children, err := os.ReadDir(top)
	if err != nil {
		return err
	}
	for _, child := range children {
		if err := os.Rename(filepath.Join(top, child.Name()), filepath.Join(dest, child.Name())); err != nil {
			return err
		}
	}
	return os.Remove(top)
}

func buildDSHPatch(kind, baseURL, modelName, systemPrompt string) string {
	return buildDSHPatchMode(kind, baseURL, modelName, systemPrompt, false)
}

// buildDSHDevPatch is the writable development preset: workspace-write with
// approval never and tool-bash enabled so DSH can inspect, edit, and test code
// inside the outer sandbox container. Web/subagent tools stay disabled.
func buildDSHDevPatch(kind, baseURL, modelName, systemPrompt string) string {
	return buildDSHPatchMode(kind, baseURL, modelName, systemPrompt, true)
}

func buildDSHPatchMode(kind, baseURL, modelName, systemPrompt string, dev bool) string {
	api := "openai-completions"
	if strings.EqualFold(strings.TrimSpace(kind), "anthropic") {
		api = "anthropic-messages"
	}
	q := func(v string) string {
		raw, _ := json.Marshal(v)
		return string(raw)
	}
	var b strings.Builder
	b.WriteString("- insert:\n")
	b.WriteString("    - id: wb-llm\n")
	b.WriteString("      name: '@deepseek-ai/dsh-llm-pi-ai/provider'\n")
	b.WriteString("      config:\n")
	b.WriteString("        provider: wb-gateway\n")
	b.WriteString("        displayName: Mini Workflow\n")
	fmt.Fprintf(&b, "        apiKeyEnv: %s\n", dshProviderKeyEnv)
	fmt.Fprintf(&b, "        api: %s\n", api)
	fmt.Fprintf(&b, "        baseURL: %s\n", q(baseURL))
	b.WriteString("        models:\n")
	fmt.Fprintf(&b, "          - id: %s\n", q(modelName))
	b.WriteString("- id: agent-default-model\n")
	b.WriteString("  config:\n")
	b.WriteString("    provider: wb-gateway\n")
	fmt.Fprintf(&b, "    model: %s\n", q(modelName))
	b.WriteString("- id: permission\n")
	b.WriteString("  config:\n")
	b.WriteString("    presets:\n")
	b.WriteString("      wb-readonly:\n")
	b.WriteString("        sandbox: read-only\n")
	b.WriteString("        approval: never\n")
	if dev {
		b.WriteString("      wb-dev:\n")
		b.WriteString("        sandbox: workspace-write\n")
		b.WriteString("        approval: never\n")
		b.WriteString("    defaultPreset: wb-dev\n")
	} else {
		b.WriteString("    defaultPreset: wb-readonly\n")
	}
	b.WriteString("- id: system-prompt\n")
	b.WriteString("  config:\n")
	fmt.Fprintf(&b, "    personaPrefix: %s\n", q(systemPrompt))
	b.WriteString("- id: tool-registry-native\n")
	b.WriteString("  disabled: false\n")
	b.WriteString("- id: tool-registry-ptc\n")
	b.WriteString("  disabled: true\n")
	disabled := []string{"tool-pwsh", "tool-web", "tool-jobs", "tool-subagent", "tool-subagent-fork", "tool-agent-team"}
	if !dev {
		disabled = append([]string{"tool-bash"}, disabled...)
	}
	for _, id := range disabled {
		fmt.Fprintf(&b, "- id: %s\n  disabled: true\n", id)
	}
	return b.String()
}

type decomposeContractMode struct {
	maxTasks        int
	evidence        func(repoID string, raw []string) ([]string, error)
	requireEvidence func(repoID string) bool
}

func parseDSHDecomposeResult(text string, repos []model.Repository, workspace string, repoDirs map[string]string) (decomposeOutcome, error) {
	return parseDecomposeContract(text, repos, decomposeContractMode{
		maxTasks:        dshMaxTasks,
		requireEvidence: func(string) bool { return true },
		evidence: func(repoID string, raw []string) ([]string, error) {
			dir := repoDirs[repoID]
			if dir == "" {
				return nil, fmt.Errorf("仓库不在本次只读工作区中")
			}
			out, err := normalizeEvidence(raw, workspace, dir)
			if err != nil {
				return nil, err
			}
			if len(out) == 0 {
				return nil, fmt.Errorf("缺少 evidence")
			}
			return out, nil
		},
	})
}

// parseLLMDecomposeResult validates the fallback LLM path with the same
// feasibility/granularity/acceptance schema as DSH. Evidence can only point at
// files present in the indexed snapshot; when no snapshot exists the model is
// required to leave evidence empty rather than fabricate paths.
func parseLLMDecomposeResult(text string, repos []model.Repository, filesByRepo map[string][]RepoSnapshotFile) (decomposeOutcome, error) {
	allowed := map[string]map[string]bool{}
	for repoID, files := range filesByRepo {
		set := map[string]bool{}
		for _, f := range files {
			set[f.Path] = true
		}
		allowed[repoID] = set
	}
	return parseDecomposeContract(text, repos, decomposeContractMode{
		maxTasks: dshMaxTasks,
		requireEvidence: func(repoID string) bool {
			return len(allowed[repoID]) > 0
		},
		evidence: func(repoID string, raw []string) ([]string, error) {
			set := allowed[repoID]
			out := make([]string, 0, len(raw))
			seen := map[string]bool{}
			for _, ev := range raw {
				ev = strings.TrimSpace(strings.ReplaceAll(ev, "\\", "/"))
				ev = strings.TrimPrefix(ev, "./")
				if i := strings.LastIndex(ev, ":"); i > 0 && isDigits(ev[i+1:]) {
					ev = ev[:i]
				}
				if ev == "" {
					continue
				}
				if strings.HasPrefix(ev, "/") {
					return nil, fmt.Errorf("包含非法 evidence 路径: %s", ev)
				}
				for _, seg := range strings.Split(ev, "/") {
					if seg == ".." {
						return nil, fmt.Errorf("包含非法 evidence 路径: %s", ev)
					}
				}
				if len(set) == 0 {
					return nil, fmt.Errorf("当前没有索引快照，不应声称 evidence=%s", ev)
				}
				if !set[ev] {
					return nil, fmt.Errorf("evidence 不在已索引快照中: %s", ev)
				}
				if !seen[ev] {
					seen[ev] = true
					out = append(out, ev)
				}
			}
			if len(set) > 0 && len(out) == 0 {
				return nil, fmt.Errorf("缺少 evidence(可引用已索引文件路径)")
			}
			return out, nil
		},
	})
}

func parseDecomposeContract(text string, repos []model.Repository, mode decomposeContractMode) (decomposeOutcome, error) {
	var out decomposeOutcome
	var parsed struct {
		Feasibility string             `json:"feasibility"`
		Summary     string             `json:"summary"`
		Questions   []string           `json:"questions"`
		Tasks       []dshDecomposeTask `json:"tasks"`
	}
	raw := extractJSON(text)
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return out, fmt.Errorf("模型返回的任务拆解不是合法 JSON: %w", err)
	}
	out.Feasibility = strings.ToLower(strings.TrimSpace(parsed.Feasibility))
	if out.Feasibility == "" {
		out.Feasibility = "ready"
	}
	switch out.Feasibility {
	case "ready", "needs_clarification", "infeasible":
	default:
		return out, fmt.Errorf("feasibility 非法: %q", parsed.Feasibility)
	}
	out.Summary = truncateRunes(strings.TrimSpace(parsed.Summary), 1000)
	out.Questions = cleanList(parsed.Questions)
	if len(out.Questions) > 5 {
		out.Questions = out.Questions[:5]
	}
	for i := range out.Questions {
		out.Questions[i] = truncateRunes(out.Questions[i], 300)
	}
	if out.Feasibility != "ready" {
		if len(parsed.Tasks) > 0 {
			return out, fmt.Errorf("feasibility=%s 时不应返回 tasks", out.Feasibility)
		}
		if out.Feasibility == "needs_clarification" && len(out.Questions) == 0 {
			return out, fmt.Errorf("needs_clarification 至少需要 1 个 questions")
		}
		return out, nil
	}
	if len(parsed.Tasks) == 0 {
		return out, fmt.Errorf("没有返回任何任务")
	}
	maxTasks := mode.maxTasks
	if maxTasks <= 0 {
		maxTasks = dshMaxTasks
	}
	if len(parsed.Tasks) > maxTasks {
		return out, fmt.Errorf("任务数量超过上限 %d", maxTasks)
	}
	aliases := map[string]model.Repository{}
	for _, r := range repos {
		aliases[strings.ToLower(r.ID)] = r
		aliases[strings.ToLower(r.Name)] = r
		aliases[strings.ToLower(r.FullName)] = r
	}
	multi := len(parsed.Tasks) > 1
	out.Drafts = make([]decomposeDraft, 0, len(parsed.Tasks))
	for i, t := range parsed.Tasks {
		title := strings.TrimSpace(t.Title)
		if title == "" {
			return out, fmt.Errorf("第 %d 个任务缺少 title", i+1)
		}
		if len([]rune(title)) > 120 {
			title = string([]rune(title)[:120])
		}
		goal := strings.TrimSpace(t.Goal)
		summary := strings.TrimSpace(t.Summary)
		if goal == "" {
			goal = summary
		}
		if summary == "" {
			summary = goal
		}
		if goal == "" {
			return out, fmt.Errorf("任务「%s」缺少目标说明", title)
		}
		repoID := strings.TrimSpace(t.RepoID)
		repo, ok := aliases[strings.ToLower(repoID)]
		if !ok {
			return out, fmt.Errorf("任务「%s」引用了不存在的仓库 repo_id=%q", title, repoID)
		}
		evidence, err := mode.evidence(repo.ID, t.Evidence)
		if err != nil {
			return out, fmt.Errorf("任务「%s」%w", title, err)
		}
		if len(evidence) == 0 && mode.requireEvidence != nil && mode.requireEvidence(repo.ID) {
			return out, fmt.Errorf("任务「%s」缺少 evidence", title)
		}
		acs := make([]decomposeAC, 0, len(t.AcceptanceCriteria))
		for j, ac := range t.AcceptanceCriteria {
			textAC := strings.TrimSpace(ac.Text)
			if textAC == "" {
				continue
			}
			verify := strings.TrimSpace(ac.Verify)
			if verify == "" {
				verify = "人工验证"
			}
			id := strings.TrimSpace(ac.ID)
			if id == "" {
				id = fmt.Sprintf("AC%d", j+1)
			}
			acs = append(acs, decomposeAC{ID: id, Text: textAC, Verify: verify})
			if len(acs) >= 8 {
				break
			}
		}
		if len(acs) == 0 {
			return out, fmt.Errorf("任务「%s」至少需要 1 条 acceptance_criteria", title)
		}
		if t.EstimatedFiles <= 0 || t.EstimatedLines <= 0 {
			return out, fmt.Errorf("任务「%s」缺少 estimated_files/estimated_lines 规模估算", title)
		}
		if t.EstimatedFiles > dshMaxTaskFiles || t.EstimatedLines > dshMaxTaskLines {
			return out, fmt.Errorf("任务「%s」预计改动过大(约 %d 个核心文件/%d 行)，应拆分为可独立评审合并的任务", title, t.EstimatedFiles, t.EstimatedLines)
		}
		suggestedTimeout := t.SuggestedTestTimeoutSec
		if suggestedTimeout < 0 {
			suggestedTimeout = 0
		}
		timeoutReason := truncateRunes(strings.TrimSpace(t.TimeoutReason), 300)
		splitReason := strings.TrimSpace(t.SplitReason)
		if multi && splitReason == "" {
			return out, fmt.Errorf("任务「%s」缺少 split_reason(多个任务必须说明为什么值得独立成一个 PR，否则应合并)", title)
		}
		verifyList := cleanList(t.Verification)
		if len(verifyList) == 0 {
			for _, ac := range acs {
				verifyList = append(verifyList, ac.Verify)
			}
		}
		scopeIn := cleanList(t.ScopeIn)
		scopeOut := cleanList(t.ScopeOut)
		dependsOn := cleanList(t.DependsOn)
		risk := strings.TrimSpace(t.Risk)
		reason := strings.TrimSpace(t.Reason)
		if reason == "" {
			reason = "基于仓库上下文分析"
		}
		bodyMD := buildDecomposeBodyMD(goal, scopeIn, scopeOut, evidence, acs, verifyList, dependsOn, risk, t.EstimatedFiles, t.EstimatedLines, splitReason)
		if len([]rune(summary)) > 500 {
			summary = string([]rune(summary)[:500])
		}
		out.Drafts = append(out.Drafts, decomposeDraft{
			Title:                   title,
			Summary:                 summary,
			BodyMD:                  bodyMD,
			RepoID:                  repo.ID,
			Score:                   0.85,
			Reason:                  reason,
			ScopeIn:                 scopeIn,
			ScopeOut:                scopeOut,
			Evidence:                evidence,
			AcceptanceCriteria:      acs,
			Verification:            verifyList,
			DependsOn:               dependsOn,
			Risk:                    risk,
			EstimatedFiles:          t.EstimatedFiles,
			EstimatedLines:          t.EstimatedLines,
			SplitReason:             splitReason,
			SuggestedTestTimeoutSec: suggestedTimeout,
			TestTimeoutReason:       timeoutReason,
		})
	}
	for i := range len(out.Drafts) {
		for j := i + 1; j < len(out.Drafts); j++ {
			a, b := out.Drafts[i], out.Drafts[j]
			if a.RepoID != b.RepoID {
				continue
			}
			if evidenceOverlap(a.Evidence, b.Evidence) >= dshEvidenceOverlap {
				return out, fmt.Errorf("任务「%s」与「%s」的 evidence 高度重叠，应合并为同一任务或补充各自独立的改动面", a.Title, b.Title)
			}
		}
	}
	return out, nil
}

func evidenceOverlap(a, b []string) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	setA := make(map[string]struct{}, len(a))
	for _, p := range a {
		setA[p] = struct{}{}
	}
	setB := make(map[string]struct{}, len(b))
	inter := 0
	for _, p := range b {
		if _, ok := setB[p]; ok {
			continue
		}
		setB[p] = struct{}{}
		if _, ok := setA[p]; ok {
			inter++
		}
	}
	union := len(setA) + len(setB) - inter
	if union == 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

func cleanList(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func normalizeEvidence(in []string, workspace, dir string) ([]string, error) {
	root := filepath.Join(workspace, dir)
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, ev := range in {
		ev = strings.TrimSpace(strings.ReplaceAll(ev, "\\", "/"))
		ev = strings.TrimPrefix(ev, "./")
		if ev == "" {
			continue
		}
		if i := strings.LastIndex(ev, ":"); i > 0 && isDigits(ev[i+1:]) {
			ev = ev[:i]
		}
		if strings.HasPrefix(ev, dir+"/") {
			ev = strings.TrimPrefix(ev, dir+"/")
		}
		if strings.HasPrefix(ev, "/") {
			return nil, fmt.Errorf("包含非法 evidence 路径: %s", ev)
		}
		for _, seg := range strings.Split(ev, "/") {
			if seg == ".." {
				return nil, fmt.Errorf("包含非法 evidence 路径: %s", ev)
			}
		}
		target := filepath.Join(root, filepath.FromSlash(ev))
		if !pathInside(root, target) {
			return nil, fmt.Errorf("evidence 路径越界: %s", ev)
		}
		info, err := os.Stat(target)
		if err != nil || (!info.IsDir() && !info.Mode().IsRegular()) {
			return nil, fmt.Errorf("evidence 文件不存在: %s", ev)
		}
		if !seen[ev] {
			seen[ev] = true
			out = append(out, ev)
		}
	}
	return out, nil
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func buildDecomposeBodyMD(goal string, scopeIn, scopeOut, evidence []string, acs []decomposeAC, verification, dependsOn []string, risk string, estimatedFiles, estimatedLines int, splitReason string) string {
	var b strings.Builder
	b.WriteString("## 目标\n" + goal + "\n")
	if estimatedFiles > 0 || estimatedLines > 0 {
		fmt.Fprintf(&b, "\n## 规模估算\n- 约 %d 个核心文件 / %d 行改动\n", estimatedFiles, estimatedLines)
	}
	if splitReason != "" {
		b.WriteString("\n## 拆分理由\n" + splitReason + "\n")
	}
	if len(scopeIn) > 0 || len(scopeOut) > 0 {
		b.WriteString("\n## 范围\n")
		if len(scopeIn) > 0 {
			b.WriteString("- 包含：\n")
			for _, s := range scopeIn {
				b.WriteString("  - " + s + "\n")
			}
		}
		if len(scopeOut) > 0 {
			b.WriteString("- 不包含：\n")
			for _, s := range scopeOut {
				b.WriteString("  - " + s + "\n")
			}
		}
	}
	if len(evidence) > 0 {
		b.WriteString("\n## 证据\n")
		for _, e := range evidence {
			b.WriteString("- `" + e + "`\n")
		}
	}
	b.WriteString("\n## 验收标准\n")
	for _, ac := range acs {
		fmt.Fprintf(&b, "- [ ] %s: %s（验证：%s）\n", ac.ID, ac.Text, ac.Verify)
	}
	if len(verification) > 0 {
		b.WriteString("\n## 验证\n")
		for _, v := range verification {
			b.WriteString("- " + v + "\n")
		}
	}
	if len(dependsOn) > 0 {
		b.WriteString("\n## 依赖\n")
		for _, d := range dependsOn {
			b.WriteString("- " + d + "\n")
		}
	}
	if risk != "" {
		b.WriteString("\n## 风险\n" + risk + "\n")
	}
	return strings.TrimSpace(b.String())
}
