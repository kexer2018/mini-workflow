package service

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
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

func (s *Service) completeDecompose(run model.Run) error {
	var reqTitle, reqBody string
	if err := s.DB.QueryRow(`SELECT title,body_md FROM requirements WHERE id=?`, run.RequirementID).Scan(&reqTitle, &reqBody); err != nil {
		return err
	}
	// 只在用户创建需求时绑定的仓库里匹配;旧需求没有绑定记录时回退到全部仓库。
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
	if existing == 0 {
		drafts := DecomposeDrafts(reqTitle, reqBody, repos, filesByRepo)
		repoNames := map[string]string{}
		for _, r := range repos {
			repoNames[r.ID] = r.Name
		}
		now := nowRFC()
		for i, d := range drafts {
			id := s.nextID("t")
			title := d.Title
			summary := d.Summary
			_, err := s.DB.Exec(`INSERT INTO tasks(id,requirement_id,title,summary,body_md,status,source,human_edited,suggested_repo_id,suggested_score,suggested_reason,sort_order,source_run_id,created_at,updated_at) VALUES(?,?,?,?,?,?,?,0,?,?,?,?,?,?,?)`,
				id, run.RequirementID, title, summary, summary, model.TaskDraft, "ai", d.RepoID, d.Score, d.Reason, i, run.ID, now, now)
			if err != nil {
				return err
			}
			created++
			payloadTasks = append(payloadTasks, map[string]any{
				"task_id": id, "id": id, "title": title, "summary": summary,
				"suggested_repo_id": d.RepoID, "suggested_repo_name": repoNames[d.RepoID],
				"score": d.Score, "reason": d.Reason, "human_edited": false, "source": "ai",
			})
			s.Hub.Publish("task.updated", map[string]any{"task_id": id, "requirement_id": run.RequirementID, "action": "created"})
		}
	}
	payload := map[string]any{
		"version": 1, "type": "decomposition",
		"summary": fmt.Sprintf("识别到 %d 个候选任务,已按仓库维度给出建议(草稿,尚未创建 Issue)。", created),
		"tasks":   payloadTasks,
		"repo_context": map[string]any{
			"indexed": indexedRepos, "fallback": fallbackRepos,
		},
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

func (s *Service) completeImplement(run model.Run) error {
	task, err := s.GetTask(run.TaskID)
	if err != nil {
		return err
	}
	repo, err := s.getRepo(run.RepositoryID)
	if err != nil {
		return err
	}
	files, script := BuildArtifact(repo.ID, task.Title, task.RequirementTitle)
	prNumber := s.nextCounter("next_pr_number")
	prID := fmt.Sprintf("pr-%d", prNumber)
	head := randHex(7)
	base := randHex(7)
	branch := fmt.Sprintf("req-%s/task-%s-r%s", shortReq(task.RequirementID), shortID(task.ID), randHex(8))
	protected := protectedHits(files, repo.ProtectedPaths)
	issueNo := 0
	for _, b := range task.Bindings {
		if b.RepositoryID == repo.ID {
			issueNo = b.IssueNumber
			break
		}
	}
	body := fmt.Sprintf("Closes #%d\n\n%s", issueNo, script.PRBody)
	now := nowRFC()
	_, err = s.DB.Exec(`INSERT INTO pull_requests(id,number,repository_id,task_id,title,body_md,head_ref,base_ref,head_sha,base_sha,state,mergeable,source,author_name,author_is_bot,protected_hits,created_at,updated_at,files,script)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		prID, prNumber, repo.ID, task.ID, "feat: "+task.Title, body, branch, repo.DefaultBranch, head, base,
		model.PRStateOpen, 1, "agent", "bot-dev", 1, jstr(protected), now, now, jstr(files), jstr(script))
	if err != nil {
		return err
	}
	s.createChecksForPR(prID, repo, head, prNumber)
	go s.simulateCI(prID, head, script.CIWillFail, 1100*time.Millisecond)
	payload := map[string]any{
		"version": 1, "type": "dev_result", "is_fix": false,
		"summary": script.Summary, "pr_id": prID, "pr_number": prNumber, "repo_name": repo.Name,
		"branch": branch, "files_count": len(files), "tests": script.Tests, "issue_number": issueNo,
		"protected_hits": protected,
	}
	if run.PlaceholderCommentID != "" {
		s.finishComment(run.PlaceholderCommentID, payload)
		s.Hub.Publish("comment.updated", map[string]any{"comment_id": run.PlaceholderCommentID, "run_id": run.ID, "state": "done", "requirement_id": run.RequirementID, "pull_request_id": prID})
	}
	s.addSystemComment("pull_request", prID, fmt.Sprintf("开发助手已创建 PR #%d(%s -> %s),分类:agent 实现。", prNumber, branch, repo.DefaultBranch))
	s.addNotification("run_finished", fmt.Sprintf("开发助手完成实现:%s -> PR #%d", task.Title, prNumber), "/pulls/"+prID)
	s.Hub.Publish("pull.updated", map[string]any{"pull_request_id": prID, "repository_id": repo.ID, "task_id": task.ID, "state": model.PRStateOpen, "head_sha": head})
	s.Hub.Publish("task.updated", map[string]any{"task_id": task.ID, "requirement_id": task.RequirementID, "action": "pr_created"})
	s.Hub.Publish("requirement.updated", map[string]any{"requirement_id": task.RequirementID})
	s.audit("pull_request.create", "pull_request", prID, map[string]any{"source": "agent", "run_id": run.ID})
	s.runEmitSucceeded(run, map[string]any{"pull_request_id": prID})
	return nil
}

func shortReq(id string) string {
	return strings.TrimPrefix(id, "req-")
}

func (s *Service) createChecksForPR(prID string, repo model.Repository, head string, prNumber int) {
	now := nowRFC()
	for i, name := range repo.RequiredChecks {
		id := s.nextID("chk")
		_, _ = s.DB.Exec(`INSERT INTO check_runs(id,pr_id,name,head_sha,status,conclusion,external_id,run_version,created_at,updated_at) VALUES(?,?,?,?,?,?,?,1,?,?)`,
			id, prID, name, head, "in_progress", "", fmt.Sprintf("run-%d-%d", 100+prNumber, i+1), now, now)
		s.Hub.Publish("check.updated", map[string]any{"check_id": id, "pull_request_id": prID, "head_sha": head, "status": "in_progress"})
	}
	if len(repo.RequiredChecks) == 0 {
		s.addSystemComment("pull_request", prID, "CI:该仓库未配置 required checks,跳过门禁检查。")
	}
}

func (s *Service) simulateCI(prID, head string, fail bool, delay time.Duration) {
	if delay <= 0 {
		delay = 900 * time.Millisecond
	}
	time.Sleep(delay)
	var state string
	if err := s.DB.QueryRow(`SELECT state FROM pull_requests WHERE id=?`, prID).Scan(&state); err != nil || state != model.PRStateOpen {
		return
	}
	var number int
	var repoID string
	_ = s.DB.QueryRow(`SELECT number,repository_id FROM pull_requests WHERE id=?`, prID).Scan(&number, &repoID)
	repoName := repoID
	_ = s.DB.QueryRow(`SELECT name FROM repositories WHERE id=?`, repoID).Scan(&repoName)
	rows, err := s.DB.Query(`SELECT id,name FROM check_runs WHERE pr_id=? AND head_sha=? AND status IN ('in_progress','queued')`, prID, head)
	if err != nil {
		return
	}
	type ck struct{ id, name string }
	var checks []ck
	for rows.Next() {
		var c ck
		if rows.Scan(&c.id, &c.name) == nil {
			checks = append(checks, c)
		}
	}
	rows.Close()
	if len(checks) == 0 {
		return
	}
	parts := []string{}
	failed := []string{}
	for _, c := range checks {
		conclusion := "success"
		if fail && c.name == "unit-test" {
			conclusion = "failure"
			failed = append(failed, c.name)
		}
		_, _ = s.DB.Exec(`UPDATE check_runs SET status='completed', conclusion=?, updated_at=? WHERE id=?`, conclusion, nowRFC(), c.id)
		s.Hub.Publish("check.updated", map[string]any{"check_id": c.id, "pull_request_id": prID, "head_sha": head, "status": "completed", "conclusion": conclusion})
		if conclusion == "success" {
			parts = append(parts, c.name+" 成功")
		} else {
			parts = append(parts, c.name+" 失败")
		}
	}
	s.Hub.Publish("pull.updated", map[string]any{"pull_request_id": prID, "head_sha": head, "checks_completed": true})
	if len(failed) > 0 {
		s.addSystemComment("pull_request", prID, fmt.Sprintf("CI 运行完成:%s(run #%d)", strings.Join(parts, " / "), 100+number))
		s.addNotification("ci_result", fmt.Sprintf("CI 失败:%s #%d · %s 未通过", repoName, number, strings.Join(failed, ", ")), "/pulls/"+prID)
	} else {
		s.addSystemComment("pull_request", prID, fmt.Sprintf("CI 运行完成:全部检查通过 %s(run #%d)", strings.Join(parts, " / "), 100+number))
	}
}

func (s *Service) completeReview(run model.Run) error {
	var number int
	var repoID, taskID, head string
	var filesJSON, scriptJSON string
	err := s.DB.QueryRow(`SELECT number,repository_id,task_id,head_sha,files,script FROM pull_requests WHERE id=?`, run.PullRequestID).Scan(&number, &repoID, &taskID, &head, &filesJSON, &scriptJSON)
	if err == sql.ErrNoRows {
		return fmt.Errorf("PR 不存在")
	}
	if err != nil {
		return err
	}
	var script PRScript
	_ = json.Unmarshal([]byte(scriptJSON), &script)
	rv := script.Review
	if rv.Verdict == "" {
		rv = ReviewScript{Verdict: model.ReviewApproved, Summary: "未发现阻断问题。", Findings: []ScriptFinding{}}
	}
	// normalize verdict for review_result
	verdict := rv.Verdict
	if verdict == "" {
		verdict = model.ReviewApproved
	}
	reviewID := fmt.Sprintf("rr-%d", s.nextCounter("next_review_number"))
	now := nowRFC()
	_, err = s.DB.Exec(`INSERT INTO review_results(id,pr_id,run_id,head_sha,verdict,chunked,skipped_files,summary_md,created_at) VALUES(?,?,?,?,?,0,'[]',?,?)`,
		reviewID, run.PullRequestID, run.ID, head, verdict, rv.Summary, now)
	if err != nil {
		return err
	}
	counts := map[string]int{"blocker": 0, "major": 0, "minor": 0, "nit": 0}
	for i, f := range rv.Findings {
		fid := s.nextID("f")
		lineEnd := f.LineEnd
		if lineEnd == 0 {
			lineEnd = f.LineStart
		}
		_, err = s.DB.Exec(`INSERT INTO findings(id,pr_id,review_result_id,severity,file_path,line_start,line_end,body_md,suggestion,status,src_index,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			fid, run.PullRequestID, reviewID, f.Severity, f.File, f.LineStart, lineEnd, f.Body, f.Suggestion, model.FindingOpen, i, now, now)
		if err != nil {
			return err
		}
		counts[f.Severity]++
		s.Hub.Publish("finding.updated", map[string]any{"finding_id": fid, "pr_id": run.PullRequestID, "status": model.FindingOpen})
	}
	fileCount := 0
	var files []model.DiffFile
	if json.Unmarshal([]byte(filesJSON), &files) == nil {
		fileCount = len(files)
	}
	payload := map[string]any{
		"version": 1, "type": "review", "review_id": reviewID, "verdict": verdict,
		"counts": counts, "summary": rv.Summary, "head_sha": head, "files_count": fileCount,
		"chunked": false, "skipped_files": []string{}, "review_run": run.ID,
	}
	if run.PlaceholderCommentID != "" {
		s.finishComment(run.PlaceholderCommentID, payload)
		s.Hub.Publish("comment.updated", map[string]any{"comment_id": run.PlaceholderCommentID, "run_id": run.ID, "state": "done", "pull_request_id": run.PullRequestID})
	}
	repoName := repoID
	_ = s.DB.QueryRow(`SELECT name FROM repositories WHERE id=?`, repoID).Scan(&repoName)
	if counts["blocker"] > 0 {
		s.addNotification("review_blocker", fmt.Sprintf("评审完成:%s #%d 有 %d 个 blocker", repoName, number, counts["blocker"]), "/pulls/"+run.PullRequestID)
	} else {
		s.addNotification("run_finished", fmt.Sprintf("评审完成:%s #%d 评审通过", repoName, number), "/pulls/"+run.PullRequestID)
	}
	s.Hub.Publish("pull.updated", map[string]any{"pull_request_id": run.PullRequestID, "head_sha": head, "review_id": reviewID, "verdict": verdict})
	s.audit("review.complete", "pull_request", run.PullRequestID, map[string]any{"review_id": reviewID, "verdict": verdict})
	s.runEmitSucceeded(run, nil)
	return nil
}

func (s *Service) completeDiagnose(run model.Run) error {
	var number int
	var repoID string
	if err := s.DB.QueryRow(`SELECT number,repository_id FROM pull_requests WHERE id=?`, run.PullRequestID).Scan(&number, &repoID); err != nil {
		return err
	}
	repoName := repoID
	_ = s.DB.QueryRow(`SELECT name FROM repositories WHERE id=?`, repoID).Scan(&repoName)
	var checkName, conclusion string
	err := s.DB.QueryRow(`SELECT name,conclusion FROM check_runs WHERE pr_id=? AND status='completed' AND conclusion!='success' ORDER BY rowid DESC LIMIT 1`, run.PullRequestID).Scan(&checkName, &conclusion)
	check := "无失败检查"
	summary := "当前没有失败的 CI 检查;若存在偶发失败,请人工确认后重跑。"
	rootCause := "未发现失败 job;无需修复。"
	evidence := []string{}
	suggestions := []string{"等待 CI 完成或刷新检查状态", "若确有失败,请人类点击重跑或修复代码"}
	if err == nil {
		check = checkName
		summary = "失败与代码逻辑无关:测试依赖下载阶段被缓存代理重置连接。"
		rootCause = "`go test` 在拉取依赖时连接缓存代理被重置(dial tcp 10.0.8.21:8081: connection reset by peer),测试进程以退出码 1 中断。"
		evidence = []string{
			"GOPROXY=http://proxy.wb:8081(容器 egress 唯一出口)",
			"12:04:17 dial tcp 10.0.8.21:8081: connection reset by peer",
			"go test ./..." + checkName + ": exit status 1",
		}
		suggestions = []string{
			"由人类点击「人工重跑」重跑失败检查(该失败与代码无关,重跑预期通过)",
			"若连续失败:检查 runner 到缓存代理的连通性与代理并发容量",
			"运维助手没有 rerun 工具,重跑必须由人类触发并写审计",
		}
	}
	payload := map[string]any{
		"version": 1, "type": "diagnose", "check": check, "run_id": fmt.Sprintf("run #%d", 100+number),
		"summary": summary, "root_cause": rootCause, "evidence": evidence, "suggestions": suggestions,
	}
	if run.PlaceholderCommentID != "" {
		s.finishComment(run.PlaceholderCommentID, payload)
		s.Hub.Publish("comment.updated", map[string]any{"comment_id": run.PlaceholderCommentID, "run_id": run.ID, "state": "done", "pull_request_id": run.PullRequestID})
	}
	s.addNotification("run_finished", fmt.Sprintf("运维助手完成 CI 诊断:%s #%d", repoName, number), "/pulls/"+run.PullRequestID)
	s.Hub.Publish("pull.updated", map[string]any{"pull_request_id": run.PullRequestID})
	s.runEmitSucceeded(run, nil)
	return nil
}

func (s *Service) completeFixFindings(run model.Run) error {
	var number int
	var repoID, taskID, head, baseRef, filesJSON, scriptJSON, state string
	err := s.DB.QueryRow(`SELECT number,repository_id,task_id,head_sha,base_ref,files,script,state FROM pull_requests WHERE id=?`, run.PullRequestID).Scan(&number, &repoID, &taskID, &head, &baseRef, &filesJSON, &scriptJSON, &state)
	if err == sql.ErrNoRows {
		return fmt.Errorf("PR 不存在")
	}
	if err != nil {
		return err
	}
	if state != model.PRStateOpen {
		return fmt.Errorf("PR 已关闭,无法追加修复提交")
	}
	var files []model.DiffFile
	_ = json.Unmarshal([]byte(filesJSON), &files)
	var script PRScript
	_ = json.Unmarshal([]byte(scriptJSON), &script)
	// load fixing findings
	rows, err := s.DB.Query(`SELECT id,severity,file_path,line_start,line_end,src_index FROM findings WHERE fix_run_id=? AND status=? ORDER BY rowid`, run.ID, model.FindingFixing)
	if err != nil {
		return err
	}
	type fixF struct {
		id, severity, file string
		lineStart, lineEnd int
		srcIndex           int
	}
	var selected []fixF
	srcIdx := map[int]bool{}
	for rows.Next() {
		var f fixF
		if rows.Scan(&f.id, &f.severity, &f.file, &f.lineStart, &f.lineEnd, &f.srcIndex) == nil {
			selected = append(selected, f)
			srcIdx[f.srcIndex] = true
		}
	}
	rows.Close()
	if len(selected) == 0 {
		return fmt.Errorf("没有处于 fixing 状态的审查意见")
	}
	newHead := randHex(7)
	// append fix marker lines to touched files (mock patch)
	touched := map[string]bool{}
	for _, f := range selected {
		if touched[f.file] {
			continue
		}
		touched[f.file] = true
		for i := range files {
			if files[i].Path != f.file {
				continue
			}
			maxN := 0
			for _, l := range files[i].Lines {
				if l.N != nil && *l.N > maxN {
					maxN = *l.N
				}
			}
			n := maxN + 1
			files[i].Lines = append(files[i].Lines, model.DiffLine{T: "add", N: &n, X: fmt.Sprintf("// wb-fix: apply accepted review suggestion at %s:%d (%s)", f.file, f.lineStart, f.id)})
			files[i].Additions++
		}
	}
	remaining := []ScriptFinding{}
	remainingCounts := map[string]int{"blocker": 0, "major": 0, "minor": 0, "nit": 0}
	for i, sf := range script.Review.Findings {
		if srcIdx[i] {
			continue
		}
		remaining = append(remaining, sf)
		remainingCounts[sf.Severity]++
	}
	verdict := model.ReviewChangesRequested
	if remainingCounts["blocker"] == 0 {
		verdict = model.ReviewApproved
	}
	summary := "已按接受建议修复;未发现 blocker"
	if len(remaining) > 0 {
		summary = fmt.Sprintf("已按接受建议修复;未发现 blocker,仍有 %d 条非阻断建议。", len(remaining))
	} else {
		summary = "已按接受建议修复全部问题;未发现剩余问题。"
	}
	script.Review = ReviewScript{Verdict: verdict, Summary: summary, Findings: remaining}
	script.CIWillFail = false
	script.Tests = "go test ./... 通过(沙箱内)"
	var repo model.Repository
	repo, _ = s.getRepo(repoID)
	protected := protectedHits(files, repo.ProtectedPaths)
	now := nowRFC()
	_, err = s.DB.Exec(`UPDATE pull_requests SET head_sha=?, files=?, script=?, protected_hits=?, updated_at=? WHERE id=?`,
		newHead, jstr(files), jstr(script), jstr(protected), now, run.PullRequestID)
	if err != nil {
		return err
	}
	for _, f := range selected {
		_, _ = s.DB.Exec(`UPDATE findings SET status=?, fixed_commit_sha=?, accepted_by=?, accepted_at=?, resolved_by=?, resolved_at=?, updated_at=? WHERE id=?`,
			model.FindingAccepted, newHead, s.actorUsername(), now, s.actorUsername(), now, now, f.id)
		s.Hub.Publish("finding.updated", map[string]any{"finding_id": f.id, "pr_id": run.PullRequestID, "status": model.FindingAccepted})
	}
	// new checks for new head, CI passes after fix
	s.createChecksForPR(run.PullRequestID, repo, newHead, number)
	go s.simulateCI(run.PullRequestID, newHead, false, 1000*time.Millisecond)
	branch := ""
	_ = s.DB.QueryRow(`SELECT head_ref FROM pull_requests WHERE id=?`, run.PullRequestID).Scan(&branch)
	payload := map[string]any{
		"version": 1, "type": "dev_result", "is_fix": true,
		"summary": fmt.Sprintf("已按 %d 项审查建议应用修改,并在当前 PR 分支追加提交 %s(未新建 PR)。", len(selected), newHead),
		"pr_id":   run.PullRequestID, "pr_number": number, "repo_name": repo.Name, "branch": branch,
		"files_count": len(files), "tests": script.Tests, "fixed_findings": len(selected), "issue_number": nil,
		"protected_hits": protected,
	}
	if run.PlaceholderCommentID != "" {
		s.finishComment(run.PlaceholderCommentID, payload)
		s.Hub.Publish("comment.updated", map[string]any{"comment_id": run.PlaceholderCommentID, "run_id": run.ID, "state": "done", "pull_request_id": run.PullRequestID})
	}
	s.addSystemComment("pull_request", run.PullRequestID, fmt.Sprintf("开发助手已按审查建议推送修复提交 fix commit %s(基于 %s,追加到当前 PR 分支,未新建 PR);旧评审已过期,请手动唤起评审助手重新评审", newHead, head))
	s.addNotification("run_finished", fmt.Sprintf("修复提交已推送:%s #%d · 请手动重新评审", repo.Name, number), "/pulls/"+run.PullRequestID)
	s.Hub.Publish("pull.updated", map[string]any{"pull_request_id": run.PullRequestID, "head_sha": newHead, "repository_id": repoID, "task_id": taskID})
	if taskID != "" {
		s.Hub.Publish("task.updated", map[string]any{"task_id": taskID, "action": "fix_pushed"})
	}
	s.audit("fix_findings.complete", "pull_request", run.PullRequestID, map[string]any{"new_head": newHead, "findings": len(selected)})
	_ = baseRef
	s.runEmitSucceeded(run, map[string]any{"pull_request_id": run.PullRequestID, "new_head_sha": newHead})
	return nil
}
