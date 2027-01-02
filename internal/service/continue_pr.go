package service

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"mini-workflow/internal/model"
)

func isContinuePRInstruction(text string) bool {
	lower := strings.ToLower(text)
	return strings.Contains(lower, "continue_pr") ||
		strings.Contains(lower, "continue pr") ||
		strings.Contains(lower, "继续pr") ||
		strings.Contains(lower, "继续 pr")
}

func (s *Service) findOpenPRForTaskRepo(taskID, repoID string) (prBase, error) {
	rows, err := s.DB.Query(`SELECT id FROM pull_requests WHERE task_id=? AND repository_id=? AND state='open' ORDER BY rowid DESC`, taskID, repoID)
	if err != nil {
		return prBase{}, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return prBase{}, errf(http.StatusConflict, "PR_REQUIRED", "该任务/仓库没有进行中的 open PR，无法 continue_pr")
	}
	if len(ids) > 1 {
		return prBase{}, errf(http.StatusConflict, "PR_AMBIGUOUS", "该任务/仓库存在多个 open PR，请在具体 PR 页面发起 continue_pr")
	}
	return s.loadPRBase(ids[0])
}

func (s *Service) enqueueContinuePR(base prBase, instruction, scopeType, scopeID, triggerCommentID string) (model.Run, *model.Comment, error) {
	instruction = strings.TrimSpace(instruction)
	if instruction == "" {
		return model.Run{}, nil, errf(http.StatusBadRequest, "INSTRUCTION_REQUIRED", "请填写继续修改 PR 的指令")
	}
	if len([]rune(instruction)) > 4000 {
		return model.Run{}, nil, errf(http.StatusBadRequest, "INSTRUCTION_TOO_LONG", "继续修改指令不超过 4000 字")
	}
	if base.State != model.PRStateOpen {
		return model.Run{}, nil, errf(http.StatusConflict, "PR_NOT_OPEN", "PR 不是 open 状态，无法继续修改")
	}
	if base.ID == "" || base.HeadRef == "" {
		return model.Run{}, nil, errf(http.StatusConflict, "PR_REQUIRED", "缺少 PR 信息，无法继续修改")
	}
	if s.activeRunExists(model.RunKindImplement, model.RunModeContinuePR, "", base.TaskID, base.RepositoryID, base.ID) {
		return model.Run{}, nil, activeRunConflictError(model.RunKindImplement, model.RunModeContinuePR)
	}
	if base.TaskID != "" && s.activeRunExists(model.RunKindImplement, model.RunModeNormal, "", base.TaskID, base.RepositoryID, "") {
		return model.Run{}, nil, errf(http.StatusConflict, "ACTIVE_RUN_EXISTS", "该任务/仓库已有进行中的开发 run，请等待完成")
	}
	reqID := ""
	if base.TaskID != "" {
		_ = s.DB.QueryRow(`SELECT requirement_id FROM tasks WHERE id=?`, base.TaskID).Scan(&reqID)
	}
	if scopeType == "" {
		scopeType, scopeID = "pull_request", base.ID
	}
	return s.enqueueRun(enqueueOpts{
		Kind: model.RunKindImplement, Mode: model.RunModeContinuePR,
		RequirementID: reqID, TaskID: base.TaskID, RepositoryID: base.RepositoryID, PullRequestID: base.ID,
		TriggerCommentID: triggerCommentID, Summary: "继续 PR #" + fmt.Sprintf("%d", base.Number),
		ScopeType: scopeType, ScopeID: scopeID, ReplyTo: triggerCommentID, Instruction: instruction,
	})
}

// ContinuePR is the human API/PR-comment entrypoint for continuing an existing
// open PR with an arbitrary instruction.
func (s *Service) ContinuePR(prID, instruction string) (CommentCreateResult, error) {
	base, err := s.loadPRBase(prID)
	if err != nil {
		return CommentCreateResult{}, err
	}
	instruction = strings.TrimSpace(instruction)
	if instruction == "" {
		return CommentCreateResult{}, errf(http.StatusBadRequest, "INSTRUCTION_REQUIRED", "请填写继续修改 PR 的指令")
	}
	if len([]rune(instruction)) > 4000 {
		return CommentCreateResult{}, errf(http.StatusBadRequest, "INSTRUCTION_TOO_LONG", "继续修改指令不超过 4000 字")
	}
	if base.State != model.PRStateOpen {
		return CommentCreateResult{}, errf(http.StatusConflict, "PR_NOT_OPEN", "PR 不是 open 状态，无法继续修改")
	}
	text := fmt.Sprintf("继续修改 PR #%d：%s", base.Number, instruction)
	c := model.Comment{
		ID: s.nextID("c"), ScopeType: "pull_request", ScopeID: prID,
		Author:  model.CommentAuthor{Type: "human", Username: s.actorUsername(), Name: s.actorName()},
		Payload: map[string]any{"version": 1, "type": "text", "body": text}, CreatedAt: nowRFC(),
	}
	s.insertComment(c)
	s.Hub.Publish("comment.created", map[string]any{"comment_id": c.ID, "scope_type": "pull_request", "scope_id": prID})
	run, placeholder, err := s.enqueueContinuePR(base, instruction, "pull_request", prID, c.ID)
	if err != nil {
		return CommentCreateResult{Comment: c}, err
	}
	s.audit("continue_pr.request", "pull_request", prID, map[string]any{"run_id": run.ID})
	s.Hub.Publish("pull.updated", map[string]any{"pull_request_id": prID, "run_id": run.ID, "head_sha": base.HeadSHA})
	return CommentCreateResult{Comment: c, Run: &run, PlaceholderComment: placeholder}, nil
}

// DispatchContinuePRFromTask is called from a task-scope comment after the
// human trigger comment has already been inserted.
func (s *Service) DispatchContinuePRFromTask(taskID, repoID, instruction, triggerCommentID string) (model.Run, *model.Comment, error) {
	base, err := s.findOpenPRForTaskRepo(taskID, repoID)
	if err != nil {
		return model.Run{}, nil, err
	}
	run, placeholder, err := s.enqueueContinuePR(base, instruction, "task", taskID, triggerCommentID)
	if err != nil {
		return model.Run{}, nil, err
	}
	s.audit("continue_pr.request", "pull_request", base.ID, map[string]any{"run_id": run.ID})
	s.Hub.Publish("pull.updated", map[string]any{"pull_request_id": base.ID, "run_id": run.ID, "head_sha": base.HeadSHA})
	return run, placeholder, nil
}

func (s *Service) runInstruction(run model.Run) string {
	if raw, ok := run.Meta["instruction"].(string); ok && strings.TrimSpace(raw) != "" {
		return strings.TrimSpace(raw)
	}
	if run.TriggerCommentID == "" {
		return ""
	}
	var payload string
	if err := s.DB.QueryRow(`SELECT payload FROM comments WHERE id=?`, run.TriggerCommentID).Scan(&payload); err != nil {
		return ""
	}
	var p map[string]any
	if err := json.Unmarshal([]byte(payload), &p); err != nil {
		return ""
	}
	body, _ := p["body"].(string)
	return strings.TrimSpace(body)
}

func buildDSHContinuePRPrompt(repo model.Repository, base prBase, baseSHA, instruction string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "仓库: %s\nPR #%d 标题: %s\n当前分支: %s\n基准提交: %s\n工作目录: /workspace（仓库根目录，不含 .git）\n\n",
		repo.FullName, base.Number, base.Title, base.HeadRef, baseSHA)
	if strings.TrimSpace(base.BodyMD) != "" {
		fmt.Fprintf(&b, "PR 描述:\n%s\n\n", truncateRunes(base.BodyMD, 4000))
	}
	fmt.Fprintf(&b, "人类要求继续修改的内容:\n%s\n\n", truncateRunes(instruction, 4000))
	b.WriteString("请基于当前 PR 分支继续完成上述修改：先阅读相关源码与测试，修改代码并运行测试/构建；不要 git commit/push，不要新建 PR，不要修改 .git；所有修改由宿主校验后以单个 fast-forward commit 追加到当前 PR 分支。最后用纯文本总结修改内容、测试命令和结果。")
	return b.String()
}

func (s *Service) completeContinuePRDSH(run model.Run) error {
	base, err := s.loadPRBase(run.PullRequestID)
	if err != nil {
		return err
	}
	if base.State != model.PRStateOpen {
		return errf(http.StatusConflict, "PR_NOT_OPEN", "PR 已关闭或已合并，无法继续修改")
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
	instruction := s.runInstruction(run)
	if instruction == "" {
		return errf(http.StatusBadRequest, "INSTRUCTION_REQUIRED", "缺少 continue_pr 指令")
	}
	// Pin the exact current PR head before doing any work. If the remote moved
	// after the run was queued, fail instead of applying the instruction to a
	// different commit.
	gpNow, gerr := c.getPull(owner, name, base.Number)
	if gerr != nil {
		return giteaToAPIError(gerr)
	}
	if gpNow.State != "" && gpNow.State != model.PRStateOpen {
		return errf(http.StatusConflict, "PR_NOT_OPEN", "PR 已关闭或已合并，无法继续修改")
	}
	expectedHead := strings.TrimSpace(base.HeadSHA)
	if expectedHead == "" {
		expectedHead = strings.TrimSpace(gpNow.Head.SHA)
	}
	if expectedHead != "" && gpNow.Head.SHA != "" && gpNow.Head.SHA != expectedHead {
		return errf(http.StatusConflict, "PR_HEAD_CHANGED", "PR 分支已更新，请刷新后重新发起 continue_pr")
	}
	if strings.TrimSpace(base.HeadRef) == "" {
		return errf(http.StatusConflict, "PR_REQUIRED", "PR 缺少 head 分支")
	}

	ms := milestones(run.Kind, run.Mode)
	ctx, cancel := s.runSandboxContext(run.ID)
	defer cancel()
	containerBaseURL := s.dshContainerBaseURL(llm.baseURL)
	lease, gitDir, baseSHA, err := s.prepareDSHRepo(ctx, run, repo, c, base.HeadRef, ms, containerBaseURL)
	if err != nil {
		return err
	}
	defer s.releaseDSHRepo(run, lease, gitDir)
	if expectedHead != "" && baseSHA != expectedHead {
		return errf(http.StatusConflict, "PR_HEAD_CHANGED", "PR 分支已更新，请刷新后重新发起 continue_pr")
	}

	systemPrompt := s.assistantSystemPrompt(asst, "implement") + "\n\n" + dshDevRules
	patchYAML := buildDSHDevPatch(llm.kind, containerBaseURL, llm.model, systemPrompt)
	prompt := buildDSHContinuePRPrompt(repo, base, baseSHA, instruction)
	testPlan := s.testTimeoutForRun(run)
	out, err := s.executeDSHDev(ctx, run, repo, lease, gitDir, baseSHA, ms, patchYAML, prompt, llm.apiKey, testPlan)
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return errRunCancelled
	}

	step7 := s.stepStart(run, ms, 7)
	commitTitle := "continue: " + truncateRunes(firstLine(instruction), 60)
	commitSHA, err := s.commitAndPushWorktree(ctx, lease.Workspace, gitDir, run.Requester, repo, c, base.HeadRef, commitTitle)
	if err != nil {
		s.stepFailed(run, ms, 7, step7, err.Error())
		return err
	}
	gp, cerr := c.getPull(owner, name, base.Number)
	if cerr != nil {
		s.stepFailed(run, ms, 7, step7, cerr.Error())
		return giteaToAPIError(cerr)
	}
	newHead := gp.Head.SHA
	if _, gp, _, serr := s.syncPullFull(c, repo, base.Number); serr != nil {
		s.stepFailed(run, ms, 7, step7, serr.Error())
		return serr
	} else if gp.Head.SHA != "" {
		newHead = gp.Head.SHA
	}
	loaded, _ := s.loadPRBase(run.PullRequestID)
	s.stepDone(run, ms, 7, step7, fmt.Sprintf("branch=%s commit=%s new_head=%s; DSH 修改 %d 个文件; mode=continue_pr", base.HeadRef, shortSHA(commitSHA), shortSHA(newHead), len(out.Files)))
	payload := map[string]any{
		"version": 1, "type": "dev_result", "is_fix": false, "mode": "continue_pr", "continued_pr": true,
		"summary": fmt.Sprintf("已在 %s 沙箱通过 DSH 按继续修改指令追加提交 %s（未新建 PR；旧评审将自动标记为 stale）。", lease.Mode, shortSHA(newHead)),
		"pr_id":   run.PullRequestID, "pr_number": base.Number, "repo_name": repo.Name, "branch": base.HeadRef,
		"commit_sha": commitSHA, "base_sha": baseSHA, "files_count": len(out.Files), "tests": out.TestSummary,
		"instruction":  truncateRunes(instruction, 1000),
		"issue_number": nil, "protected_hits": loaded.ProtectedHits, "sandbox_mode": lease.Mode, "sandbox_image": lease.Image,
		"engine": "dsh", "session_id": out.Result.SessionID, "tool_call_count": out.Result.ToolCallCount,
		"tokens": out.Result.Usage,
	}
	if run.PlaceholderCommentID != "" {
		s.finishComment(run.PlaceholderCommentID, payload)
		s.Hub.Publish("comment.updated", map[string]any{"comment_id": run.PlaceholderCommentID, "run_id": run.ID, "state": "done", "pull_request_id": run.PullRequestID})
	}
	s.addSystemComment("pull_request", run.PullRequestID, fmt.Sprintf("开发助手已通过 DSH 在 %s 沙箱中为 continue_pr 追加提交 %s（%s），变更 %d 个文件；测试：%s。之前的评审将标记为 stale，需人工重新评审。", lease.Mode, shortSHA(newHead), base.HeadRef, len(out.Files), out.TestSummary))
	notif := fmt.Sprintf("开发助手已完成 PR #%d 的继续修改：%s", base.Number, repo.Name)
	s.addNotification("run_finished", notif, "/pulls/"+run.PullRequestID)
	s.Hub.Publish("pull.updated", map[string]any{"pull_request_id": run.PullRequestID, "head_sha": newHead, "mode": model.RunModeContinuePR})
	if base.TaskID != "" {
		s.Hub.Publish("task.updated", map[string]any{"task_id": base.TaskID, "requirement_id": run.RequirementID, "action": "pr_updated"})
	}
	if run.RequirementID != "" {
		s.Hub.Publish("requirement.updated", map[string]any{"requirement_id": run.RequirementID})
	}
	s.mergeRunMeta(run.ID, map[string]any{"dev": map[string]any{
		"mode": model.RunModeContinuePR, "engine": "dsh", "session_id": out.Result.SessionID,
		"tool_call_count": out.Result.ToolCallCount, "tokens": out.Result.Usage,
		"commit_sha": commitSHA, "base_sha": baseSHA, "files": len(out.Files),
	}})
	s.auditAs(run.Requester, "continue_pr.complete", "pull_request", run.PullRequestID, map[string]any{
		"run_id": run.ID, "head_sha": newHead, "commit_sha": commitSHA, "mode": model.RunModeContinuePR,
		"sandbox_mode": lease.Mode, "engine": "dsh", "tests": out.TestSummary, "files": len(out.Files),
	})
	s.runEmitSucceeded(run, map[string]any{"pull_request_id": run.PullRequestID, "engine": "dsh", "mode": model.RunModeContinuePR})
	return nil
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}
