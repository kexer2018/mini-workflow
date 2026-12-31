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
	"sort"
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
	s.markRunSucceeded(run.ID)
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

func (s *Service) completeDecompose(run model.Run) error {
	var reqTitle, reqBody string
	if err := s.DB.QueryRow(`SELECT title,body_md FROM requirements WHERE id=?`, run.RequirementID).Scan(&reqTitle, &reqBody); err != nil {
		return err
	}
	repos, _ := s.requirementRepos(run.RequirementID)
	if len(repos) == 0 {
		repos, _ = s.ListRepos("", false, false)
	}
	filesByRepo := map[string][]RepoSnapshotFile{}
	indexedRepos := []string{}
	fallbackRepos := []string{}
	for _, r := range repos {
		if files, ok := s.repoSnapshotFiles(r.ID); ok {
			filesByRepo[r.ID] = files
			indexedRepos = append(indexedRepos, r.Name)
		} else {
			fallbackRepos = append(fallbackRepos, r.Name)
		}
	}
	var existing int
	_ = s.DB.QueryRow(`SELECT count(*) FROM tasks WHERE requirement_id=?`, run.RequirementID).Scan(&existing)
	payloadTasks := []map[string]any{}
	created := 0
	engineName := "llm"
	fallbackReason := ""
	var agentMeta map[string]any
	if existing == 0 {
		asst, aerr := s.getAssistantForUser("req", run.Requester)
		if aerr != nil {
			return aerr
		}
		var drafts []decomposeDraft
		if strings.TrimSpace(s.Config.DSHBin) != "" {
			agentDrafts, meta, derr := s.dshDecompose(run, asst, reqTitle, reqBody, repos)
			if derr == nil {
				drafts = agentDrafts
				engineName = "dsh"
				agentMeta = meta
			} else {
				fallbackReason = truncateRunes(derr.Error(), 300)
				slog.Warn("dsh decompose failed, falling back", "run_id", run.ID, "error", derr)
			}
		}
		if engineName != "dsh" {
			llm, lerr := s.newLLMClient(asst)
			if lerr == nil {
				drafts, lerr = s.llmDecompose(llm, asst, reqTitle, reqBody, repos, filesByRepo)
				if lerr != nil {
					return lerr
				}
			} else {
				var ae *APIError
				if errorsAs(lerr, &ae) && ae.Code == "LLM_NOT_CONFIGURED" {
					drafts = DecomposeDrafts(reqTitle, reqBody, repos, filesByRepo)
					engineName = "heuristic"
				} else {
					return lerr
				}
			}
		}
		repoNames := map[string]string{}
		for _, r := range repos {
			repoNames[r.ID] = r.Name
		}
		now := nowRFC()
		for i, d := range drafts {
			id := s.nextID("t")
			title := d.Title
			summary := d.Summary
			bodyMD := d.BodyMD
			if strings.TrimSpace(bodyMD) == "" {
				bodyMD = summary
			}
			_, err := s.DB.Exec(`INSERT INTO tasks(id,requirement_id,title,summary,body_md,status,source,human_edited,suggested_repo_id,suggested_score,suggested_reason,sort_order,source_run_id,created_at,updated_at) VALUES(?,?,?,?,?,?,?,0,?,?,?,?,?,?,?)`,
				id, run.RequirementID, title, summary, bodyMD, model.TaskDraft, "ai", d.RepoID, d.Score, d.Reason, i, run.ID, now, now)
			if err != nil {
				return err
			}
			created++
			tp := map[string]any{
				"task_id": id, "id": id, "title": title, "summary": summary,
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
			payloadTasks = append(payloadTasks, tp)
			s.Hub.Publish("task.updated", map[string]any{"task_id": id, "requirement_id": run.RequirementID, "action": "created"})
		}
	}
	summaryText := fmt.Sprintf("识别到 %d 个候选任务,已按仓库维度给出建议(草稿,尚未创建 Issue)。", created)
	if fallbackReason != "" {
		summaryText += " 只读 Agent 拆解失败，已降级到基础拆解。"
	}
	payload := map[string]any{
		"version": 1, "type": "decomposition",
		"summary": summaryText,
		"tasks":   payloadTasks,
		"engine":  engineName,
		"repo_context": map[string]any{
			"indexed": indexedRepos, "fallback": fallbackRepos,
		},
	}
	if agentMeta != nil {
		payload["agent"] = agentMeta
	}
	if fallbackReason != "" {
		payload["fallback_reason"] = fallbackReason
	}
	if run.PlaceholderCommentID != "" {
		s.finishComment(run.PlaceholderCommentID, payload)
		s.Hub.Publish("comment.updated", map[string]any{"comment_id": run.PlaceholderCommentID, "run_id": run.ID, "state": "done", "requirement_id": run.RequirementID})
	}
	s.addNotification("run_finished", fmt.Sprintf("需求助手已完成拆解:%s(%d 个草稿任务)", reqTitle, created), "/requirements/"+run.RequirementID)
	s.Hub.Publish("requirement.updated", map[string]any{"requirement_id": run.RequirementID})
	s.audit("decompose.complete", "requirement", run.RequirementID, map[string]any{"tasks": created})
	s.runEmitSucceeded(run, nil)
	return nil
}

type llmDecomposeResult struct {
	Tasks []struct {
		Title   string `json:"title"`
		Summary string `json:"summary"`
		RepoID  string `json:"repo_id"`
		Reason  string `json:"reason"`
	} `json:"tasks"`
}

func (s *Service) llmDecompose(llm *llmClient, asst model.Assistant, reqTitle, reqBody string, repos []model.Repository, filesByRepo map[string][]RepoSnapshotFile) ([]decomposeDraft, error) {
	var b strings.Builder
	b.WriteString("候选仓库(任务只能分配给这些仓库):\n")
	for _, r := range repos {
		b.WriteString(fmt.Sprintf("- repo_id=%s name=%s full_name=%s lang=%s default_branch=%s description=%s\n",
			r.ID, r.Name, r.FullName, r.Lang, r.DefaultBranch, r.Description))
		if r.ReadmeSummary != "" {
			b.WriteString("  readme: " + truncateRunes(r.ReadmeSummary, 300) + "\n")
		}
		for _, f := range filesByRepo[r.ID] {
			line := fmt.Sprintf("  - %s [%s] %s", f.Path, f.Kind, truncateRunes(f.Summary, 160))
			if len(f.Symbols) > 0 {
				line += " symbols: " + strings.Join(f.Symbols, ",")
			}
			b.WriteString(line + "\n")
		}
	}
	user := fmt.Sprintf("需求标题: %s\n\n需求正文:\n%s\n\n%s", reqTitle, reqBody, b.String())
	system := s.assistantSystemPrompt(asst, "decompose")
	system += "\n\n只输出 JSON 对象,不要输出多余文字。格式: {\"tasks\":[{\"title\":\"任务标题\",\"summary\":\"任务说明\",\"repo_id\":\"仓库 repo_id\",\"reason\":\"建议理由\"}]}。最多 8 个任务。"
	reply, err := llm.complete(system, user)
	if err != nil {
		return nil, err
	}
	var parsed llmDecomposeResult
	if err := json.Unmarshal([]byte(extractJSON(reply)), &parsed); err != nil {
		return nil, errf(http.StatusBadGateway, "LLM_BAD_JSON", "LLM 返回的任务拆解不是合法 JSON: "+err.Error())
	}
	repoAlias := map[string]model.Repository{}
	for _, r := range repos {
		repoAlias[strings.ToLower(r.ID)] = r
		repoAlias[strings.ToLower(r.Name)] = r
		repoAlias[strings.ToLower(r.FullName)] = r
	}
	out := []decomposeDraft{}
	for _, t := range parsed.Tasks {
		title := strings.TrimSpace(t.Title)
		summary := strings.TrimSpace(t.Summary)
		if title == "" || summary == "" {
			continue
		}
		if len([]rune(title)) > 120 {
			title = string([]rune(title)[:120])
		}
		if len([]rune(summary)) > 500 {
			summary = string([]rune(summary)[:500])
		}
		repoID := ""
		if r, ok := repoAlias[strings.ToLower(strings.TrimSpace(t.RepoID))]; ok {
			repoID = r.ID
		}
		score := 0.5
		if repoID != "" {
			score = 0.85
		}
		reason := strings.TrimSpace(t.Reason)
		if reason == "" {
			reason = "模型建议"
		}
		out = append(out, decomposeDraft{Title: title, Summary: summary, RepoID: repoID, Score: score, Reason: reason})
		if len(out) >= 8 {
			break
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("LLM 未返回有效的任务拆解结果")
	}
	return out, nil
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

// collectRepoContext fetches a bounded tree listing and relevant file contents
// from Gitea for LLM prompting.
func (s *Service) collectRepoContext(c *giteaClient, repo model.Repository, branch, query string, maxFiles, maxBytes int) (treeText, filesText string, err error) {
	owner, name, err := splitRepoFullName(repo.FullName)
	if err != nil {
		return "", "", err
	}
	br, err := c.getBranch(owner, name, branch)
	if err != nil {
		return "", "", giteaToAPIError(err)
	}
	entries, err := c.listTree(owner, name, br.Commit.ID)
	if err != nil {
		return "", "", giteaToAPIError(err)
	}
	terms := requirementTerms(query)
	allPaths := make([]string, 0, len(entries))
	type candidate struct {
		path  string
		score int
	}
	var cands []candidate
	for _, e := range entries {
		if e.Type != "blob" || !isIndexablePath(e.Path) || e.Size > 512<<10 {
			continue
		}
		allPaths = append(allPaths, e.Path)
		pri := indexFilePriority(e.Path)
		if pri > 5 {
			continue
		}
		score := (5 - pri) * 10
		lp := strings.ToLower(e.Path)
		for _, t := range terms {
			if strings.Contains(lp, t) {
				score += 5
			}
		}
		cands = append(cands, candidate{path: e.Path, score: score})
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].score == cands[j].score {
			return cands[i].path < cands[j].path
		}
		return cands[i].score > cands[j].score
	})
	if len(allPaths) > 300 {
		allPaths = allPaths[:300]
	}
	treeText = strings.Join(allPaths, "\n")
	var fb strings.Builder
	total := 0
	used := 0
	for _, cand := range cands {
		if used >= maxFiles || total >= maxBytes {
			break
		}
		raw, rerr := c.getRawFile(owner, name, br.Commit.ID, cand.path)
		if rerr != nil || len(raw) == 0 {
			continue
		}
		if len(raw) > 48<<10 {
			raw = raw[:48<<10]
		}
		if total+len(raw) > maxBytes {
			raw = raw[:maxBytes-total]
		}
		fb.WriteString("### " + cand.path + "\n```\n" + string(raw) + "\n```\n\n")
		total += len(raw)
		used++
	}
	return treeText, fb.String(), nil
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
	task, err := s.GetTask(run.TaskID)
	if err != nil {
		return err
	}
	repo, err := s.getRepo(run.RepositoryID)
	if err != nil {
		return err
	}
	c, err := s.giteaForRepo(run.Requester, repo)
	if err != nil {
		return err
	}
	asst, err := s.getAssistantForUser("dev", run.Requester)
	if err != nil {
		return err
	}
	llm, err := s.newLLMClient(asst)
	if err != nil {
		return err
	}
	baseBranch := s.branchForRequirementRepo(task.RequirementID, repo.ID, repo.DefaultBranch)
	owner, name, err := splitRepoFullName(repo.FullName)
	if err != nil {
		return err
	}
	var reqTitle, reqBody string
	_ = s.DB.QueryRow(`SELECT title,body_md FROM requirements WHERE id=?`, task.RequirementID).Scan(&reqTitle, &reqBody)
	treeText, filesText, err := s.collectRepoContext(c, repo, baseBranch, task.Title+" "+task.Summary, 20, 80<<10)
	if err != nil {
		return err
	}
	user := fmt.Sprintf("仓库: %s\n基准分支: %s\n\n需求: %s\n%s\n\n任务: %s\n任务说明: %s\n任务正文:\n%s\n\n仓库文件树:\n%s\n\n相关文件内容:\n%s",
		repo.FullName, baseBranch, reqTitle, truncateRunes(reqBody, 4000), task.Title, task.Summary, task.BodyMD, treeText, filesText)
	system := s.assistantSystemPrompt(asst, "implement") + llmCodeSchemaHint()
	reply, err := llm.complete(system, user)
	if err != nil {
		return err
	}
	var res llmCodeResult
	if err := json.Unmarshal([]byte(extractJSON(reply)), &res); err != nil {
		return errf(http.StatusBadGateway, "LLM_BAD_JSON", "LLM 返回的代码变更不是合法 JSON: "+err.Error())
	}
	if len(res.Changes) == 0 && len(res.Deletes) == 0 {
		return fmt.Errorf("模型未返回任何文件变更")
	}
	branch := fmt.Sprintf("req-%s/task-%s-%s", shortReq(task.RequirementID), shortID(task.ID), randHex(8))
	if err := c.createBranch(owner, name, branch, baseBranch); err != nil {
		return giteaToAPIError(err)
	}
	applied, err := applyGiteaChanges(c, owner, name, branch, "feat: "+task.Title, res)
	if err != nil {
		return err
	}
	issueNo := 0
	for _, b := range task.Bindings {
		if b.RepositoryID == repo.ID {
			issueNo = b.IssueNumber
			break
		}
	}
	prBody := strings.TrimSpace(res.PRBody)
	if prBody == "" {
		prBody = strings.TrimSpace(res.Summary)
	}
	if issueNo > 0 {
		prBody = fmt.Sprintf("Closes #%d\n\n%s", issueNo, prBody)
	}
	gp, err := c.createPull(owner, name, branch, baseBranch, "feat: "+task.Title, prBody)
	if err != nil {
		return giteaToAPIError(err)
	}
	prID := prIDFor(repo.ID, gp.Number)
	s.upsertGiteaPR(repo, gp, task.ID, "agent")
	_, gp, files, serr := s.syncPullFull(c, repo, gp.Number)
	if serr != nil {
		return serr
	}
	base, _ := s.loadPRBase(prID)
	payload := map[string]any{
		"version": 1, "type": "dev_result", "is_fix": false,
		"summary": res.Summary, "pr_id": prID, "pr_number": gp.Number, "repo_name": repo.Name,
		"branch": branch, "files_count": len(files), "tests": res.Tests, "issue_number": issueNo,
		"protected_hits": base.ProtectedHits,
	}
	if run.PlaceholderCommentID != "" {
		s.finishComment(run.PlaceholderCommentID, payload)
		s.Hub.Publish("comment.updated", map[string]any{"comment_id": run.PlaceholderCommentID, "run_id": run.ID, "state": "done", "requirement_id": run.RequirementID, "pull_request_id": prID})
	}
	s.addSystemComment("pull_request", prID, fmt.Sprintf("开发助手已在 Gitea 创建 PR #%d(%s -> %s),变更 %d 个文件。", gp.Number, branch, baseBranch, applied))
	s.addNotification("run_finished", fmt.Sprintf("开发助手完成实现:%s -> PR #%d", task.Title, gp.Number), "/pulls/"+prID)
	s.Hub.Publish("pull.updated", map[string]any{"pull_request_id": prID, "repository_id": repo.ID, "task_id": task.ID, "state": model.PRStateOpen, "head_sha": gp.Head.SHA})
	s.Hub.Publish("task.updated", map[string]any{"task_id": task.ID, "requirement_id": task.RequirementID, "action": "pr_created"})
	s.Hub.Publish("requirement.updated", map[string]any{"requirement_id": task.RequirementID})
	s.audit("pull_request.create", "pull_request", prID, map[string]any{"source": "agent", "run_id": run.ID, "gitea_pr": gp.Number})
	s.runEmitSucceeded(run, map[string]any{"pull_request_id": prID})
	return nil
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
	s.audit("review.complete", "pull_request", run.PullRequestID, map[string]any{"review_id": reviewID, "verdict": verdict})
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
	base, err := s.loadPRBase(run.PullRequestID)
	if err != nil {
		return err
	}
	if base.State != model.PRStateOpen {
		return fmt.Errorf("PR 已关闭,无法追加修复提交")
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
	asst, err := s.getAssistantForUser("dev", run.Requester)
	if err != nil {
		return err
	}
	llm, err := s.newLLMClient(asst)
	if err != nil {
		return err
	}
	rows, err := s.DB.Query(`SELECT id,severity,file_path,line_start,line_end,body_md,suggestion FROM findings WHERE fix_run_id=? AND status=? ORDER BY rowid`, run.ID, model.FindingFixing)
	if err != nil {
		return err
	}
	type fixF struct {
		id, severity, file, body, suggestion string
		lineStart, lineEnd                   int
	}
	var selected []fixF
	fileSet := map[string]bool{}
	for rows.Next() {
		var f fixF
		if rows.Scan(&f.id, &f.severity, &f.file, &f.lineStart, &f.lineEnd, &f.body, &f.suggestion) == nil {
			selected = append(selected, f)
			fileSet[f.file] = true
		}
	}
	rows.Close()
	if len(selected) == 0 {
		return fmt.Errorf("没有处于 fixing 状态的审查意见")
	}
	var findingsText strings.Builder
	for _, f := range selected {
		findingsText.WriteString(fmt.Sprintf("- [%s] %s:%d-%d %s\n  建议: %s\n", f.severity, f.file, f.lineStart, f.lineEnd, f.body, f.suggestion))
	}
	var filesText strings.Builder
	for fp := range fileSet {
		raw, rerr := c.getRawFile(owner, name, base.HeadRef, fp)
		if rerr != nil {
			continue
		}
		if len(raw) > 64<<10 {
			raw = raw[:64<<10]
		}
		filesText.WriteString("### " + fp + "\n```\n" + string(raw) + "\n```\n\n")
	}
	user := fmt.Sprintf("仓库: %s\nPR #%d 当前分支: %s\n\n需要修复的审查意见:\n%s\n当前文件内容:\n%s",
		repo.FullName, base.Number, base.HeadRef, findingsText.String(), filesText.String())
	system := s.assistantSystemPrompt(asst, "implement") + llmCodeSchemaHint()
	reply, err := llm.complete(system, user)
	if err != nil {
		return err
	}
	var res llmCodeResult
	if err := json.Unmarshal([]byte(extractJSON(reply)), &res); err != nil {
		return errf(http.StatusBadGateway, "LLM_BAD_JSON", "LLM 返回的修复变更不是合法 JSON: "+err.Error())
	}
	if len(res.Changes) == 0 && len(res.Deletes) == 0 {
		return fmt.Errorf("模型未返回任何修复变更")
	}
	applied, err := applyGiteaChanges(c, owner, name, base.HeadRef, "fix: apply accepted review suggestions", res)
	if err != nil {
		return err
	}
	gp, err := c.getPull(owner, name, base.Number)
	if err != nil {
		return giteaToAPIError(err)
	}
	newHead := gp.Head.SHA
	now := nowRFC()
	for _, f := range selected {
		_, _ = s.DB.Exec(`UPDATE findings SET status=?, fixed_commit_sha=?, accepted_by=?, accepted_at=?, resolved_by=?, resolved_at=?, updated_at=? WHERE id=?`,
			model.FindingAccepted, newHead, s.actorUsername(), now, s.actorUsername(), now, now, f.id)
		s.Hub.Publish("finding.updated", map[string]any{"finding_id": f.id, "pr_id": run.PullRequestID, "status": model.FindingAccepted})
	}
	_, gp, files, serr := s.syncPullFull(c, repo, base.Number)
	if serr != nil {
		return serr
	}
	loaded, _ := s.loadPRBase(run.PullRequestID)
	payload := map[string]any{
		"version": 1, "type": "dev_result", "is_fix": true,
		"summary": fmt.Sprintf("已按 %d 项审查建议在 Gitea 追加提交 %s(未新建 PR)。", len(selected), shortSHA(newHead)),
		"pr_id":   run.PullRequestID, "pr_number": gp.Number, "repo_name": repo.Name, "branch": base.HeadRef,
		"files_count": len(files), "tests": res.Tests, "fixed_findings": len(selected), "applied": applied,
		"issue_number": nil, "protected_hits": loaded.ProtectedHits,
	}
	if run.PlaceholderCommentID != "" {
		s.finishComment(run.PlaceholderCommentID, payload)
		s.Hub.Publish("comment.updated", map[string]any{"comment_id": run.PlaceholderCommentID, "run_id": run.ID, "state": "done", "pull_request_id": run.PullRequestID})
	}
	s.addNotification("run_finished", fmt.Sprintf("开发助手已修复 %d 项审查建议:%s #%d", len(selected), repo.Name, base.Number), "/pulls/"+run.PullRequestID)
	s.Hub.Publish("pull.updated", map[string]any{"pull_request_id": run.PullRequestID, "head_sha": newHead})
	s.Hub.Publish("finding.updated", map[string]any{"pr_id": run.PullRequestID})
	s.audit("fix_findings.complete", "pull_request", run.PullRequestID, map[string]any{"run_id": run.ID, "head_sha": newHead, "findings": len(selected)})
	s.runEmitSucceeded(run, nil)
	return nil
}

// keep imports used while file evolves
var (
	_ = sql.ErrNoRows
	_ = path.Clean
	_ = strconv.Itoa
	_ = time.Second
)
