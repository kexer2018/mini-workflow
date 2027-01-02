package service

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"mini-workflow/internal/model"
)

func randHex(n int) string {
	b := make([]byte, (n+1)/2)
	if _, err := rand.Read(b); err != nil {
		return strings.Repeat("a", n)
	}
	return hex.EncodeToString(b)[:n]
}

func (s *Service) completeRun(run model.Run) error {
	switch run.Kind {
	case model.RunKindDecompose:
		return s.completeDecompose(run)
	case model.RunKindImplement:
		if run.Mode == model.RunModeFixFinding {
			return s.completeFixFindings(run)
		}
		return s.completeImplement(run)
	case model.RunKindReview:
		return s.completeReview(run)
	case model.RunKindDiagnose:
		return s.completeDiagnose(run)
	case model.RunKindRepoIndex:
		return s.completeRepoIndex(run)
	}
	return fmt.Errorf("unknown run kind %s", run.Kind)
}

func (s *Service) runEmitSucceeded(run model.Run, extra map[string]any) {
	if !s.markRunSucceeded(run.ID) {
		return
	}
	ev := map[string]any{
		"run_id": run.ID, "status": model.RunSucceeded, "kind": run.Kind, "mode": run.Mode,
		"task_id": run.TaskID, "requirement_id": run.RequirementID, "pull_request_id": run.PullRequestID,
		"comment_id": run.PlaceholderCommentID,
	}
	for k, v := range extra {
		ev[k] = v
	}
	s.Hub.Publish("run.updated", ev)
	s.Wake()
}

// ---------- decompose ----------

func buildTaskPayload(id string, d decomposeDraft, repoNames map[string]string) map[string]any {
	tp := map[string]any{
		"task_id": id, "id": id, "title": d.Title, "summary": d.Summary,
		"suggested_repo_id": d.RepoID, "suggested_repo_name": repoNames[d.RepoID],
		"score": d.Score, "reason": d.Reason, "human_edited": false, "source": "ai",
	}
	if len(d.ScopeIn) > 0 {
		tp["scope_in"] = d.ScopeIn
	}
	if len(d.ScopeOut) > 0 {
		tp["scope_out"] = d.ScopeOut
	}
	if len(d.Evidence) > 0 {
		tp["evidence"] = d.Evidence
	}
	if len(d.AcceptanceCriteria) > 0 {
		tp["acceptance_criteria"] = d.AcceptanceCriteria
	}
	if len(d.Verification) > 0 {
		tp["verification"] = d.Verification
	}
	if len(d.DependsOn) > 0 {
		tp["depends_on"] = d.DependsOn
	}
	if d.Risk != "" {
		tp["risk"] = d.Risk
	}
	if d.EstimatedFiles > 0 {
		tp["estimated_files"] = d.EstimatedFiles
	}
	if d.EstimatedLines > 0 {
		tp["estimated_lines"] = d.EstimatedLines
	}
	if d.SplitReason != "" {
		tp["split_reason"] = d.SplitReason
	}
	if d.SuggestedTestTimeoutSec > 0 {
		tp["suggested_test_timeout_sec"] = d.SuggestedTestTimeoutSec
	}
	if d.TestTimeoutSec > 0 {
		tp["test_timeout_sec"] = d.TestTimeoutSec
	}
	if d.TestTimeoutSource != "" {
		tp["test_timeout_source"] = d.TestTimeoutSource
	}
	if d.TestTimeoutReason != "" {
		tp["timeout_reason"] = d.TestTimeoutReason
	}
	return tp
}

func (s *Service) completeDecompose(run model.Run) error {
	var reqTitle, reqBody string
	if err := s.DB.QueryRow(`SELECT title,body_md FROM requirements WHERE id=?`, run.RequirementID).Scan(&reqTitle, &reqBody); err != nil {
		return err
	}
	repos, _ := s.requirementRepos(run.RequirementID)
	if len(repos) == 0 {
		repos, _ = s.ListRepos("", false, false)
	}
	asst, aerr := s.getAssistantForUser("req", run.Requester)
	if aerr != nil {
		return aerr
	}
	attachments := s.loadDecomposeAttachments(run.RequirementID, asst.SupportsVision)
	indexedRepos := []string{}
	fallbackRepos := []string{}
	branchWarnings := multiBranchWarnings(repos)
	for _, r := range repos {
		branch := uniqueBranches(r)[0]
		if status, _ := s.snapshotStatus(r.ID, branch); status == "ready" {
			indexedRepos = append(indexedRepos, r.Name)
		} else {
			fallbackRepos = append(fallbackRepos, r.Name)
		}
	}
	filesLoaded := false
	filesByRepo := map[string][]RepoSnapshotFile{}
	loadFiles := func() {
		if filesLoaded {
			return
		}
		filesLoaded = true
		for _, r := range repos {
			branch := uniqueBranches(r)[0]
			if files, ok := s.repoSnapshotFiles(r.ID, branch); ok {
				filesByRepo[r.ID] = files
			}
		}
	}
	var existing int
	_ = s.DB.QueryRow(`SELECT count(*) FROM tasks WHERE requirement_id=?`, run.RequirementID).Scan(&existing)
	outcome := decomposeOutcome{Feasibility: "ready"}
	engineName := "heuristic"
	fallbackReason := ""
	var agentMeta map[string]any
	var published []decomposeDraft
	var publishedIDs []string
	repoNames := map[string]string{}
	repoByID := map[string]model.Repository{}
	for _, r := range repos {
		repoNames[r.ID] = r.Name
		repoByID[r.ID] = r
	}
	if existing == 0 {
		s.emitRunProgress(run, 2, "读取仓库上下文与需求附件")
		if s.dshEnabled() {
			started := time.Now()
			out, meta, derr := s.dshDecompose(run, asst, reqTitle, reqBody, repos, attachments)
			if derr == nil {
				outcome = out
				agentMeta = meta
				engineName = "dsh"
			} else {
				if s.isCancelRequested(run.ID) {
					return errRunCancelled
				}
				fallbackReason = truncateRunes(derr.Error(), 300)
				slog.Warn("dsh decompose failed, falling back", "run_id", run.ID, "error", derr)
				if len(indexedRepos) == 0 {
					for _, r := range repos {
						s.enqueueRepoIndex(r.ID, run.RequirementID, uniqueBranches(r)[0], run.Requester)
					}
				}
				if agentMeta == nil {
					agentMeta = map[string]any{"engine": "dsh", "duration_ms": time.Since(started).Milliseconds(), "failed": true}
				}
			}
		}
		if engineName != "dsh" {
			loadFiles()
			llm, lerr := s.newLLMClient(asst)
			if lerr == nil {
				started := time.Now()
				out, lerr := s.llmDecompose(run, llm, asst, reqTitle, reqBody, repos, filesByRepo, attachments)
				if lerr != nil {
					return lerr
				}
				outcome = out
				engineName = "llm"
				agentMeta = map[string]any{
					"engine": "llm", "duration_ms": time.Since(started).Milliseconds(),
					"attachment_count": attachments.Count, "vision_images": attachments.VisionCount,
					"prompt_tokens": approxPromptTokens(s.assistantSystemPrompt(asst, "decompose")),
					"skills":        assistantSkillRefs(asst, "decompose"),
				}
			} else {
				var ae *APIError
				if errorsAs(lerr, &ae) && ae.Code == "LLM_NOT_CONFIGURED" {
					outcome = heuristicDecomposeOutcome(reqTitle, reqBody, repos, filesByRepo)
					engineName = "heuristic"
					agentMeta = map[string]any{"engine": "heuristic", "attachment_count": attachments.Count}
				} else {
					return lerr
				}
			}
		}
		for i := range outcome.Drafts {
			d := &outcome.Drafts[i]
			repo := repoByID[d.RepoID]
			sec, source, reason := s.suggestTestTimeout(repo, d.SuggestedTestTimeoutSec, d.TestTimeoutReason)
			d.TestTimeoutSec = sec
			d.SuggestedTestTimeoutSec = sec
			d.TestTimeoutSource = source
			d.TestTimeoutReason = reason
		}
		s.emitRunProgress(run, 3, "生成草稿任务与仓库建议")
		now := nowRFC()
		tx, err := s.DB.Begin()
		if err != nil {
			return err
		}
		rollback := true
		defer func() {
			if rollback {
				_ = tx.Rollback()
			}
		}()
		var existingTx int
		_ = tx.QueryRow(`SELECT count(*) FROM tasks WHERE requirement_id=?`, run.RequirementID).Scan(&existingTx)
		payloadTasks := []map[string]any{}
		if existingTx == 0 {
			for i, d := range outcome.Drafts {
				id, err := s.nextIDTx(tx, "t")
				if err != nil {
					return err
				}
				title := d.Title
				summary := d.Summary
				bodyMD := d.BodyMD
				if strings.TrimSpace(bodyMD) == "" {
					bodyMD = summary
				}
				_, err = tx.Exec(`INSERT INTO tasks(id,requirement_id,title,summary,body_md,status,source,human_edited,suggested_repo_id,suggested_score,suggested_reason,test_timeout_sec,suggested_test_timeout_sec,test_timeout_source,test_timeout_reason,sort_order,source_run_id,source_seq,created_at,updated_at) VALUES(?,?,?,?,?,?,?,0,?,?,?,?,?,?,?,?,?,?,?,?)`,
					id, run.RequirementID, title, summary, bodyMD, model.TaskDraft, "ai", d.RepoID, d.Score, d.Reason, d.TestTimeoutSec, d.SuggestedTestTimeoutSec, d.TestTimeoutSource, d.TestTimeoutReason, i, run.ID, i, now, now)
				if err != nil {
					return err
				}
				published = append(published, d)
				publishedIDs = append(publishedIDs, id)
				payloadTasks = append(payloadTasks, buildTaskPayload(id, d, repoNames))
			}
		}
		summaryText := fmt.Sprintf("识别到 %d 个候选任务,已按仓库维度给出建议(草稿,尚未创建 Issue)。", len(published))
		if fallbackReason != "" {
			summaryText += " 只读 Agent 拆解失败，已降级到基础拆解。"
		}
		switch outcome.Feasibility {
		case "needs_clarification":
			summaryText = "需求需要澄清，暂未生成任务草稿。"
			if outcome.Summary != "" {
				summaryText = outcome.Summary
			}
		case "infeasible":
			summaryText = "需求当前不可行，未生成任务草稿。"
			if outcome.Summary != "" {
				summaryText = outcome.Summary
			}
		}
		payload := map[string]any{
			"version": 1, "type": "decomposition",
			"summary":     summaryText,
			"tasks":       payloadTasks,
			"engine":      engineName,
			"feasibility": outcome.Feasibility,
			"repo_context": map[string]any{
				"indexed": indexedRepos, "fallback": fallbackRepos,
			},
			"attachments": map[string]any{
				"count": attachments.Count, "text": attachments.TextCount, "vision": attachments.VisionCount,
			},
		}
		if outcome.Summary != "" {
			payload["analysis"] = outcome.Summary
		}
		if len(outcome.Questions) > 0 {
			payload["questions"] = outcome.Questions
		}
		if agentMeta != nil {
			payload["agent"] = agentMeta
		}
		if fallbackReason != "" {
			payload["fallback_reason"] = fallbackReason
			payload["degraded"] = true
		}
		if len(branchWarnings) > 0 {
			payload["warnings"] = branchWarnings
		}
		if run.PlaceholderCommentID != "" {
			if _, err := tx.Exec(`UPDATE comments SET state='done', payload=?, updated_at=? WHERE id=?`, jstr(payload), now, run.PlaceholderCommentID); err != nil {
				return err
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		rollback = false
		for _, id := range publishedIDs {
			s.Hub.Publish("task.updated", map[string]any{"task_id": id, "requirement_id": run.RequirementID, "action": "created"})
		}
		if run.PlaceholderCommentID != "" {
			s.Hub.Publish("comment.updated", map[string]any{"comment_id": run.PlaceholderCommentID, "run_id": run.ID, "state": "done", "requirement_id": run.RequirementID})
		}
	} else if run.PlaceholderCommentID != "" {
		payload := map[string]any{
			"version": 1, "type": "decomposition",
			"summary": "该需求已有任务草稿，本轮不重复创建。", "tasks": []map[string]any{},
			"engine": engineName, "feasibility": outcome.Feasibility,
		}
		s.finishComment(run.PlaceholderCommentID, payload)
		s.Hub.Publish("comment.updated", map[string]any{"comment_id": run.PlaceholderCommentID, "run_id": run.ID, "state": "done", "requirement_id": run.RequirementID})
	}
	notifText := fmt.Sprintf("需求助手已完成拆解:%s(%d 个草稿任务)", reqTitle, len(published))
	switch outcome.Feasibility {
	case "needs_clarification":
		notifText = "需求助手需要澄清:" + reqTitle
	case "infeasible":
		notifText = "需求助手评估需求暂不可行:" + reqTitle
	}
	s.addNotification("run_finished", notifText, "/requirements/"+run.RequirementID)
	s.Hub.Publish("requirement.updated", map[string]any{"requirement_id": run.RequirementID})
	s.auditAs(run.Requester, "decompose.complete", "requirement", run.RequirementID, map[string]any{
		"tasks": len(published), "feasibility": outcome.Feasibility, "engine": engineName,
		"attachments": attachments.Count, "vision_images": attachments.VisionCount,
		"repo_indexed": indexedRepos, "repo_fallback": fallbackRepos,
	})
	durationMs := time.Since(parseRFC(run.StartedAt)).Milliseconds()
	if run.StartedAt == "" {
		durationMs = 0
	}
	s.mergeRunMeta(run.ID, map[string]any{
		"decompose": map[string]any{
			"engine": engineName, "feasibility": outcome.Feasibility, "task_count": len(published),
			"attachments": attachments.Count, "vision_images": attachments.VisionCount,
			"duration_ms": durationMs, "fallback": fallbackReason != "",
		},
	})
	s.runEmitSucceeded(run, map[string]any{"engine": engineName, "task_count": len(published)})
	return nil
}

func multiBranchWarnings(repos []model.Repository) []string {
	var out []string
	for _, r := range repos {
		branches := uniqueBranches(r)
		if len(branches) > 1 {
			out = append(out, fmt.Sprintf("仓库 %s 绑定了多个分支(%s),当前拆解仅使用第一个分支 %s;请拆分需求或重新绑定分支。", r.Name, strings.Join(branches, "、"), branches[0]))
		}
	}
	return out
}

func heuristicDecomposeOutcome(reqTitle, reqBody string, repos []model.Repository, filesByRepo map[string][]RepoSnapshotFile) decomposeOutcome {
	drafts := DecomposeDrafts(reqTitle, reqBody, repos, filesByRepo)
	multi := len(drafts) > 1
	for i := range drafts {
		d := &drafts[i]
		if d.Goal == "" {
			d.Goal = d.Summary
		}
		if multi && d.SplitReason == "" {
			d.SplitReason = "按关联仓库形成独立可交付变更"
		}
		if d.EstimatedFiles <= 0 {
			d.EstimatedFiles = 1
		}
		if d.EstimatedLines <= 0 {
			d.EstimatedLines = 60
		}
		if len(d.AcceptanceCriteria) == 0 {
			d.AcceptanceCriteria = []decomposeAC{{ID: "AC1", Text: "在 " + d.RepoID + " 中交付可验证的行为变更", Verify: "人工验证"}}
		}
		if d.BodyMD == "" {
			d.BodyMD = buildDecomposeBodyMD(d.Goal, d.ScopeIn, d.ScopeOut, d.Evidence, d.AcceptanceCriteria, d.Verification, d.DependsOn, d.Risk, d.EstimatedFiles, d.EstimatedLines, d.SplitReason)
		}
	}
	return decomposeOutcome{
		Feasibility: "ready",
		Summary:     "未配置 LLM，使用仓库元数据与索引摘要生成基础草稿任务。",
		Drafts:      drafts,
	}
}

func (s *Service) llmDecompose(run model.Run, llm *llmClient, asst model.Assistant, reqTitle, reqBody string, repos []model.Repository, filesByRepo map[string][]RepoSnapshotFile, attachments decomposeAttachmentContext) (decomposeOutcome, error) {
	ctx, cancel := s.runContext(run.ID, 2*time.Minute)
	defer cancel()
	var b strings.Builder
	remaining := decomposeUserBudgetTokens
	add := func(section string) bool {
		t := approxPromptTokens(section)
		if t > remaining {
			return false
		}
		b.WriteString(section)
		remaining -= t
		return true
	}
	add("需求标题: " + strings.TrimSpace(reqTitle) + "\n\n")
	add("需求正文:\n" + truncateToPromptBudget(strings.TrimSpace(reqBody), 3000) + "\n\n")
	if attachments.Text != "" {
		add("需求附件（已解析文本，可能已截断）:\n" + attachments.Text + "\n\n")
	}
	if attachments.VisionCount > 0 {
		add(fmt.Sprintf("附带 %d 张图片，请结合图片内容判断需求。\n\n", attachments.VisionCount))
	}
	add("候选仓库(任务只能分配给这些仓库；evidence 只能引用列出的已索引文件路径):\n")
	for _, r := range repos {
		header := fmt.Sprintf("- repo_id=%s name=%s full_name=%s lang=%s default_branch=%s description=%s\n",
			r.ID, r.Name, r.FullName, r.Lang, r.DefaultBranch, r.Description)
		if !add(header) {
			add("...(其余仓库因 token 预算省略)\n")
			break
		}
		if r.ReadmeSummary != "" {
			add("  readme: " + truncateRunes(r.ReadmeSummary, 300) + "\n")
		}
		files := filesByRepo[r.ID]
		if len(files) == 0 {
			add("  (无索引快照；不要伪造 evidence，在 risk 中说明未读取源码)\n")
			continue
		}
		omitted := 0
		for _, f := range files {
			line := fmt.Sprintf("  - %s [%s] %s", f.Path, f.Kind, truncateRunes(f.Summary, 160))
			if len(f.Symbols) > 0 {
				line += " symbols: " + strings.Join(f.Symbols, ",")
			}
			if !add(line + "\n") {
				omitted = len(files) - 1
				break
			}
		}
		if omitted > 0 {
			add(fmt.Sprintf("  ...(其余 %d 个文件因 token 预算省略)\n", omitted))
		}
	}
	user := b.String()
	system := s.assistantSystemPrompt(asst, "decompose")
	system += "\n\n" + `只输出一个 JSON 对象，不要输出 Markdown 代码围栏或解释文字。遵循注入的《需求拆解与粒度控制》Skill：先判断可行性，在保证任务可独立合并的前提下尽量少拆，禁止按技术层拆。每个任务必须有 goal、summary、repo_id、estimated_files、estimated_lines、至少 1 条 acceptance_criteria；多任务时每条任务必须有 split_reason；evidence 只能填写候选仓库索引中列出的真实文件路径，没有索引时留空并在 risk 中说明未读取源码。可选为每个任务提供 suggested_test_timeout_sec(60-1800 秒)与 timeout_reason；后端会按全局默认值和历史 p90 校准。格式：{"feasibility":"ready|needs_clarification|infeasible","summary":"可行性/拆解概述","questions":["待澄清问题"],"tasks":[{"title":"任务标题","goal":"目标说明","summary":"一句话摘要","repo_id":"仓库 repo_id","estimated_files":2,"estimated_lines":80,"split_reason":"仅多任务时必填","scope_in":["范围内"],"scope_out":["不包含"],"evidence":["相对仓库根目录的索引路径"],"acceptance_criteria":[{"id":"AC1","text":"可观察行为","verify":"验证命令或人工检查步骤"}],"verification":["验证方式"],"depends_on":["依赖的任务标题"],"risk":"风险或待确认项","reason":"为什么这样拆"}]}。最多 10 个任务。`
	reply, err := llm.completeWithImages(ctx, system, user, attachments.Images)
	if err != nil {
		return decomposeOutcome{}, err
	}
	outcome, verr := parseLLMDecomposeResult(reply, repos, filesByRepo)
	if verr == nil {
		return outcome, nil
	}
	correction := "\n\n上一次回复未通过需求拆解契约校验：" + verr.Error() + "\n请基于候选仓库信息重新检查，遵守《需求拆解与粒度控制》Skill，只输出修正后的完整 JSON 对象（不要 Markdown 围栏）。"
	retryUser := user + correction
	if approxPromptTokens(retryUser) > decomposeUserBudgetTokens {
		keep := decomposeUserBudgetTokens - approxPromptTokens(correction) - 100
		if keep < 500 {
			keep = 500
		}
		retryUser = truncateToPromptBudget(user, keep) + correction
	}
	reply, err = llm.completeWithImages(ctx, system, retryUser, attachments.Images)
	if err != nil {
		return decomposeOutcome{}, err
	}
	outcome, verr = parseLLMDecomposeResult(reply, repos, filesByRepo)
	if verr != nil {
		return decomposeOutcome{}, errf(http.StatusBadGateway, "LLM_INVALID_DECOMPOSE", "LLM 拆解结果未通过契约校验: "+verr.Error())
	}
	return outcome, nil
}

// ---------- repo context helpers for LLM ----------

func (s *Service) branchForRequirementRepo(reqID, repoID, fallback string) string {
	if reqID != "" {
		if repos, err := s.requirementRepos(reqID); err == nil {
			for _, r := range repos {
				if r.ID == repoID && len(r.BoundBranches) > 0 {
					return r.BoundBranches[0]
				}
			}
		}
	}
	if fallback != "" {
		return fallback
	}
	return "main"
}

type llmFileChange struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

type llmCodeResult struct {
	Summary string          `json:"summary"`
	PRBody  string          `json:"pr_body"`
	Tests   string          `json:"tests"`
	Changes []llmFileChange `json:"changes"`
	Deletes []string        `json:"deletes"`
}

func cleanRepoRelativePath(p string) (string, error) {
	p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	p = strings.TrimPrefix(p, "./")
	if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, "..") {
		return "", fmt.Errorf("非法文件路径: %q", p)
	}
	return p, nil
}

func applyGiteaChanges(c *giteaClient, owner, repo, branch, message string, res llmCodeResult) (int, error) {
	if len(res.Changes) > 100 {
		return 0, fmt.Errorf("模型返回的变更文件过多(%d)", len(res.Changes))
	}
	applied := 0
	for _, ch := range res.Changes {
		p, err := cleanRepoRelativePath(ch.Path)
		if err != nil {
			return applied, err
		}
		if len(ch.Content) > 512<<10 {
			return applied, fmt.Errorf("文件 %s 超过 512KB 上限", p)
		}
		sha, exists, err := c.getContent(owner, repo, branch, p)
		if err != nil {
			return applied, giteaToAPIError(err)
		}
		useSHA := ""
		if exists {
			useSHA = sha
		}
		if err := c.putFile(owner, repo, branch, p, message, []byte(ch.Content), useSHA); err != nil {
			return applied, giteaToAPIError(err)
		}
		applied++
	}
	for _, d := range res.Deletes {
		p, err := cleanRepoRelativePath(d)
		if err != nil {
			return applied, err
		}
		sha, exists, err := c.getContent(owner, repo, branch, p)
		if err != nil {
			return applied, giteaToAPIError(err)
		}
		if !exists {
			continue
		}
		if err := c.deleteFile(owner, repo, branch, p, message, sha); err != nil {
			return applied, giteaToAPIError(err)
		}
		applied++
	}
	return applied, nil
}

func llmCodeSchemaHint() string {
	return "\n\n你必须只输出 JSON 对象,不要输出多余文字。格式:\n" +
		`{"summary":"改动摘要","pr_body":"PR 描述(markdown)","tests":"已运行/建议的测试说明","changes":[{"path":"相对路径","content":"完整的文件新内容"}],"deletes":["相对路径"]}` +
		"\nchanges 中给出文件的完整内容;不要修改二进制文件;最多 20 个文件。"
}

// ---------- implement ----------

func (s *Service) completeImplement(run model.Run) error {
	return s.completeImplementSandboxed(run)
}

func shortReq(id string) string {
	return strings.TrimPrefix(id, "req-")
}

// ---------- review ----------

type llmFinding struct {
	File       string `json:"file"`
	LineStart  int    `json:"line_start"`
	LineEnd    int    `json:"line_end"`
	Severity   string `json:"severity"`
	Body       string `json:"body"`
	Suggestion string `json:"suggestion"`
}

type llmReviewResult struct {
	Verdict  string       `json:"verdict"`
	Summary  string       `json:"summary"`
	Findings []llmFinding `json:"findings"`
}

func (s *Service) completeReview(run model.Run) error {
	base, err := s.loadPRBase(run.PullRequestID)
	if err != nil {
		return err
	}
	repo, err := s.getRepo(base.RepositoryID)
	if err != nil {
		return err
	}
	c, err := s.giteaForRepo(run.Requester, repo)
	if err != nil {
		return err
	}
	_, gp, files, err := s.syncPullFull(c, repo, base.Number)
	if err != nil {
		return err
	}
	asst, err := s.getAssistantForUser("review", run.Requester)
	if err != nil {
		return err
	}
	llm, err := s.newLLMClient(asst)
	if err != nil {
		return err
	}
	owner, name, err := splitRepoFullName(repo.FullName)
	if err != nil {
		return err
	}
	diffBytes, derr := c.getPullDiff(owner, name, base.Number)
	if derr != nil {
		return giteaToAPIError(derr)
	}
	diffText := string(diffBytes)
	if len(diffText) > 80<<10 {
		diffText = diffText[:80<<10] + "\n... (diff 已截断)"
	}
	changed := make([]string, 0, len(files))
	for _, f := range files {
		changed = append(changed, f.Path)
	}
	user := fmt.Sprintf("仓库: %s\nPR #%d: %s\nPR 描述:\n%s\n\n变更文件:\n%s\n\nUnified Diff:\n```diff\n%s\n```",
		repo.FullName, base.Number, gp.Title, gp.Body, strings.Join(changed, "\n"), diffText)
	system := s.assistantSystemPrompt(asst, "review")
	system += "\n\n只输出 JSON 对象,不要输出多余文字。格式: {\"verdict\":\"approved|changes_requested\",\"summary\":\"评审摘要\",\"findings\":[{\"file\":\"变更文件路径\",\"line_start\":1,\"line_end\":1,\"severity\":\"blocker|major|minor|nit\",\"body\":\"问题描述\",\"suggestion\":\"修复建议\"}]}。file 必须是变更文件之一。"
	reply, err := llm.complete(system, user)
	if err != nil {
		return err
	}
	var rv llmReviewResult
	if err := json.Unmarshal([]byte(extractJSON(reply)), &rv); err != nil {
		return errf(http.StatusBadGateway, "LLM_BAD_JSON", "LLM 返回的评审结果不是合法 JSON: "+err.Error())
	}
	changedSet := map[string]bool{}
	for _, f := range files {
		changedSet[f.Path] = true
	}
	verdict := strings.ToLower(strings.TrimSpace(rv.Verdict))
	if verdict != model.ReviewApproved && verdict != model.ReviewChangesRequested {
		verdict = model.ReviewApproved
	}
	reviewID := fmt.Sprintf("rr-%d", s.nextCounter("next_review_number"))
	now := nowRFC()
	head := gp.Head.SHA
	if _, err := s.DB.Exec(`INSERT INTO review_results(id,pr_id,run_id,head_sha,verdict,chunked,skipped_files,summary_md,created_at) VALUES(?,?,?,?,?,0,'[]',?,?)`,
		reviewID, run.PullRequestID, run.ID, head, verdict, rv.Summary, now); err != nil {
		return err
	}
	counts := map[string]int{"blocker": 0, "major": 0, "minor": 0, "nit": 0}
	idx := 0
	for _, f := range rv.Findings {
		if !changedSet[f.File] {
			continue
		}
		sev := strings.ToLower(strings.TrimSpace(f.Severity))
		if _, ok := counts[sev]; !ok {
			sev = "minor"
		}
		lineStart := f.LineStart
		if lineStart <= 0 {
			lineStart = 1
		}
		lineEnd := f.LineEnd
		if lineEnd < lineStart {
			lineEnd = lineStart
		}
		fid := s.nextID("f")
		if _, err := s.DB.Exec(`INSERT INTO findings(id,pr_id,review_result_id,severity,file_path,line_start,line_end,body_md,suggestion,status,src_index,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			fid, run.PullRequestID, reviewID, sev, f.File, lineStart, lineEnd, f.Body, f.Suggestion, model.FindingOpen, idx, now, now); err != nil {
			return err
		}
		idx++
		counts[sev]++
		s.Hub.Publish("finding.updated", map[string]any{"finding_id": fid, "pr_id": run.PullRequestID, "status": model.FindingOpen})
	}
	if counts["blocker"] > 0 || counts["major"] > 0 {
		verdict = model.ReviewChangesRequested
		_, _ = s.DB.Exec(`UPDATE review_results SET verdict=? WHERE id=?`, verdict, reviewID)
	}
	payload := map[string]any{
		"version": 1, "type": "review", "review_id": reviewID, "verdict": verdict,
		"counts": counts, "summary": rv.Summary, "head_sha": head, "files_count": len(files),
		"chunked": false, "skipped_files": []string{}, "review_run": run.ID,
	}
	if run.PlaceholderCommentID != "" {
		s.finishComment(run.PlaceholderCommentID, payload)
		s.Hub.Publish("comment.updated", map[string]any{"comment_id": run.PlaceholderCommentID, "run_id": run.ID, "state": "done", "pull_request_id": run.PullRequestID})
	}
	repoName := repo.Name
	if counts["blocker"] > 0 {
		s.addNotification("review_blocker", fmt.Sprintf("评审完成:%s #%d 有 %d 个 blocker", repoName, base.Number, counts["blocker"]), "/pulls/"+run.PullRequestID)
	} else {
		s.addNotification("run_finished", fmt.Sprintf("评审完成:%s #%d %s", repoName, base.Number, verdict), "/pulls/"+run.PullRequestID)
	}
	s.Hub.Publish("pull.updated", map[string]any{"pull_request_id": run.PullRequestID, "head_sha": head, "review_id": reviewID, "verdict": verdict})
	s.auditAs(run.Requester, "review.complete", "pull_request", run.PullRequestID, map[string]any{"review_id": reviewID, "verdict": verdict})
	s.runEmitSucceeded(run, nil)
	return nil
}

// ---------- diagnose ----------

type llmDiagnoseResult struct {
	Summary     string   `json:"summary"`
	RootCause   string   `json:"root_cause"`
	Evidence    []string `json:"evidence"`
	Suggestions []string `json:"suggestions"`
}

func (s *Service) completeDiagnose(run model.Run) error {
	base, err := s.loadPRBase(run.PullRequestID)
	if err != nil {
		return err
	}
	repo, err := s.getRepo(base.RepositoryID)
	if err != nil {
		return err
	}
	c, err := s.giteaForRepo(run.Requester, repo)
	if err != nil {
		return err
	}
	owner, name, err := splitRepoFullName(repo.FullName)
	if err != nil {
		return err
	}
	gp, err := c.getPull(owner, name, base.Number)
	if err != nil {
		return giteaToAPIError(err)
	}
	head := gp.Head.SHA
	checks := s.giteaChecks(c, repo, head)
	type failedCheck struct {
		Name        string
		Description string
		URL         string
	}
	var failed []failedCheck
	allNames := []string{}
	for _, ck := range checks {
		allNames = append(allNames, ck.Name+"="+ck.Conclusion)
		if ck.Status == "completed" && ck.Conclusion != "success" && ck.Conclusion != "neutral" {
			failed = append(failed, failedCheck{Name: ck.Name, URL: ck.URL})
		}
	}
	var payload map[string]any
	if len(failed) == 0 {
		evidence := []string{"commit " + head}
		if len(allNames) == 0 {
			evidence = append(evidence, "Gitea 未上报任何 commit status")
		} else {
			evidence = append(evidence, "commit statuses: "+strings.Join(allNames, ", "))
		}
		payload = map[string]any{
			"version": 1, "type": "diagnose", "check": "无失败检查", "run_id": "gitea-commit " + shortSHA(head),
			"summary":    "当前 head 没有失败的 Gitea commit status 检查。",
			"root_cause": "未发现失败检查。",
			"evidence":   evidence,
			"suggestions": []string{
				"若 CI 尚未触发,请在 Gitea 中确认工作流是否已运行",
				"检查完成后在 PR 页面点击刷新",
			},
		}
	} else {
		asst, aerr := s.getAssistantForUser("ops", run.Requester)
		if aerr != nil {
			return aerr
		}
		llm, lerr := s.newLLMClient(asst)
		if lerr != nil {
			return lerr
		}
		diffBytes, _ := c.getPullDiff(owner, name, base.Number)
		diffText := string(diffBytes)
		if len(diffText) > 40<<10 {
			diffText = diffText[:40<<10] + "\n... (diff 已截断)"
		}
		names := []string{}
		for _, f := range failed {
			names = append(names, f.Name)
		}
		user := fmt.Sprintf("仓库: %s\nPR #%d: %s\nhead_sha: %s\n失败检查: %s\n全部检查: %s\n\nPR Diff:\n```diff\n%s\n```",
			repo.FullName, base.Number, gp.Title, head, strings.Join(names, ", "), strings.Join(allNames, ", "), diffText)
		system := s.assistantSystemPrompt(asst, "diagnose")
		system += "\n\n只输出 JSON 对象: {\"summary\":\"诊断摘要\",\"root_cause\":\"根因\",\"evidence\":[\"...\"],\"suggestions\":[\"...\"]}"
		reply, lerr := llm.complete(system, user)
		if lerr != nil {
			return lerr
		}
		var dr llmDiagnoseResult
		if err := json.Unmarshal([]byte(extractJSON(reply)), &dr); err != nil {
			return errf(http.StatusBadGateway, "LLM_BAD_JSON", "LLM 返回的诊断结果不是合法 JSON: "+err.Error())
		}
		if dr.Evidence == nil {
			dr.Evidence = []string{}
		}
		if dr.Suggestions == nil {
			dr.Suggestions = []string{}
		}
		payload = map[string]any{
			"version": 1, "type": "diagnose", "check": strings.Join(names, ", "), "run_id": "gitea-commit " + shortSHA(head),
			"summary": dr.Summary, "root_cause": dr.RootCause, "evidence": dr.Evidence, "suggestions": dr.Suggestions,
		}
	}
	if run.PlaceholderCommentID != "" {
		s.finishComment(run.PlaceholderCommentID, payload)
		s.Hub.Publish("comment.updated", map[string]any{"comment_id": run.PlaceholderCommentID, "run_id": run.ID, "state": "done", "pull_request_id": run.PullRequestID})
	}
	s.addNotification("run_finished", fmt.Sprintf("运维助手完成 CI 诊断:%s #%d", repo.Name, base.Number), "/pulls/"+run.PullRequestID)
	s.Hub.Publish("pull.updated", map[string]any{"pull_request_id": run.PullRequestID})
	s.runEmitSucceeded(run, nil)
	return nil
}

// ---------- fix findings ----------

func (s *Service) completeFixFindings(run model.Run) error {
	return s.completeFixFindingsSandboxed(run)
}

// keep imports used while file evolves
var (
	_ = sql.ErrNoRows
	_ = path.Clean
	_ = strconv.Itoa
	_ = time.Second
)
