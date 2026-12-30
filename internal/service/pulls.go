package service

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"mini-workflow/internal/model"
)

// ---------- PR loading helpers ----------
type prBase struct {
	ID             string
	Number         int
	RepositoryID   string
	TaskID         string
	Title          string
	BodyMD         string
	HeadRef        string
	BaseRef        string
	HeadSHA        string
	BaseSHA        string
	State          string
	Mergeable      bool
	MergeCommitSHA string
	Source         string
	AuthorName     string
	AuthorIsBot    bool
	ProtectedHits  []string
	MergedBy       string
	MergedAt       string
	CreatedAt      string
	UpdatedAt      string
	Files          []model.DiffFile
	Script         PRScript
}

func (s *Service) loadPRBase(id string) (prBase, error) {
	var p prBase
	var mergeable, isBot int
	var protected, files, script, created, updated string
	err := s.DB.QueryRow(`SELECT id,number,repository_id,task_id,title,body_md,head_ref,base_ref,head_sha,base_sha,state,mergeable,merge_commit_sha,source,author_name,author_is_bot,protected_hits,merged_by,merged_at,created_at,updated_at,files,script FROM pull_requests WHERE id=?`, id).
		Scan(&p.ID, &p.Number, &p.RepositoryID, &p.TaskID, &p.Title, &p.BodyMD, &p.HeadRef, &p.BaseRef, &p.HeadSHA, &p.BaseSHA, &p.State, &mergeable, &p.MergeCommitSHA, &p.Source, &p.AuthorName, &isBot, &protected, &p.MergedBy, &p.MergedAt, &created, &updated, &files, &script)
	if err == sql.ErrNoRows {
		return p, errf(http.StatusNotFound, "PR_NOT_FOUND", "PR 不存在")
	}
	if err != nil {
		return p, err
	}
	p.Mergeable = i2b(mergeable)
	p.AuthorIsBot = i2b(isBot)
	p.CreatedAt = created
	p.UpdatedAt = updated
	_ = json.Unmarshal([]byte(protected), &p.ProtectedHits)
	if p.ProtectedHits == nil {
		p.ProtectedHits = []string{}
	}
	_ = json.Unmarshal([]byte(files), &p.Files)
	if p.Files == nil {
		p.Files = []model.DiffFile{}
	}
	_ = json.Unmarshal([]byte(script), &p.Script)
	return p, nil
}

func (s *Service) prFieldsForModel(base prBase) (model.PullRequest, error) {
	repo, err := s.getRepo(base.RepositoryID)
	if err != nil {
		return model.PullRequest{}, err
	}
	pr := model.PullRequest{
		ID: base.ID, Number: base.Number, RepositoryID: base.RepositoryID,
		Repository: model.PRRepositoryRef{ID: repo.ID, Name: repo.Name, FullName: repo.FullName},
		TaskID:     base.TaskID, Title: base.Title, BodyMD: base.BodyMD,
		HeadRef: base.HeadRef, BaseRef: base.BaseRef, HeadSHA: base.HeadSHA, BaseSHA: base.BaseSHA,
		State: base.State, Mergeable: base.Mergeable, MergeCommitSHA: base.MergeCommitSHA,
		Source: base.Source, Author: model.PRAuthor{Name: base.AuthorName, IsBot: base.AuthorIsBot},
		ProtectedHits: base.ProtectedHits, MergedBy: base.MergedBy, MergedAt: base.MergedAt,
		CreatedAt: base.CreatedAt, UpdatedAt: base.UpdatedAt,
	}
	if base.TaskID != "" {
		var title, reqID, reqTitle string
		if err := s.DB.QueryRow(`SELECT t.title,t.requirement_id,r.title FROM tasks t JOIN requirements r ON r.id=t.requirement_id WHERE t.id=?`, base.TaskID).Scan(&title, &reqID, &reqTitle); err == nil {
			pr.Task = &model.PRTaskRef{ID: base.TaskID, Title: title, RequirementID: reqID, RequirementTitle: reqTitle}
		}
	}
	return pr, nil
}

// latestReview returns latest review with findings; stale computed against current head.
func (s *Service) latestReview(prID, currentHead string) (*model.ReviewDetail, error) {
	var rv model.ReviewDetail
	var chunked int
	var skipped string
	err := s.DB.QueryRow(`SELECT id,pr_id,run_id,head_sha,verdict,chunked,skipped_files,summary_md,created_at FROM review_results WHERE pr_id=? ORDER BY rowid DESC LIMIT 1`, prID).
		Scan(&rv.ID, &rv.PRID, &rv.RunID, &rv.HeadSHA, &rv.Verdict, &chunked, &skipped, &rv.SummaryMD, &rv.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rv.Chunked = i2b(chunked)
	_ = json.Unmarshal([]byte(skipped), &rv.SkippedFiles)
	if rv.SkippedFiles == nil {
		rv.SkippedFiles = []string{}
	}
	rv.Findings = s.findingsForReview(rv.ID, prID)
	rv.Counts = map[string]int{"blocker": 0, "major": 0, "minor": 0, "nit": 0}
	for _, f := range rv.Findings {
		rv.Counts[f.Severity]++
		if f.Severity == "blocker" && f.Status == model.FindingOpen {
			rv.OpenBlockers++
			if rv.FirstOpenBlockerID == "" {
				rv.FirstOpenBlockerID = f.ID
			}
		}
	}
	rv.Stale = rv.HeadSHA != currentHead
	return &rv, nil
}

func (s *Service) findingsForReview(reviewID, prID string) []model.Finding {
	rows, err := s.DB.Query(`SELECT id,pr_id,review_result_id,severity,file_path,line_start,line_end,body_md,suggestion,status,resolved_by,resolved_at,resolution_note,fix_run_id,fixed_commit_sha,accepted_by,accepted_at,created_at FROM findings WHERE review_result_id=? ORDER BY src_index, rowid`, reviewID)
	if err != nil {
		return []model.Finding{}
	}
	defer rows.Close()
	out := []model.Finding{}
	for rows.Next() {
		var f model.Finding
		if err := rows.Scan(&f.ID, &f.PRID, &f.ReviewResultID, &f.Severity, &f.File, &f.LineStart, &f.LineEnd, &f.BodyMD, &f.Suggestion, &f.Status, &f.ResolvedBy, &f.ResolvedAt, &f.ResolutionNote, &f.FixRunID, &f.FixedCommitSHA, &f.AcceptedBy, &f.AcceptedAt, &f.CreatedAt); err == nil {
			out = append(out, f)
		}
	}
	return out
}

func (s *Service) checksForPRHead(prID, head string) []model.Check {
	rows, err := s.DB.Query(`SELECT id,pr_id,name,head_sha,status,conclusion,run_version FROM check_runs WHERE pr_id=? AND head_sha=? ORDER BY rowid`, prID, head)
	if err != nil {
		return []model.Check{}
	}
	defer rows.Close()
	out := []model.Check{}
	for rows.Next() {
		var c model.Check
		if err := rows.Scan(&c.ID, &c.PRID, &c.Name, &c.HeadSHA, &c.Status, &c.Conclusion, &c.RunVersion); err == nil {
			out = append(out, c)
		}
	}
	return out
}

func (s *Service) allReviews(prID, currentHead string) []model.ReviewDetail {
	rows, err := s.DB.Query(`SELECT id,pr_id,run_id,head_sha,verdict,chunked,skipped_files,summary_md,created_at FROM review_results WHERE pr_id=? ORDER BY rowid DESC`, prID)
	if err != nil {
		return []model.ReviewDetail{}
	}
	defer rows.Close()
	out := []model.ReviewDetail{}
	for rows.Next() {
		var rv model.ReviewDetail
		var chunked int
		var skipped string
		if err := rows.Scan(&rv.ID, &rv.PRID, &rv.RunID, &rv.HeadSHA, &rv.Verdict, &chunked, &skipped, &rv.SummaryMD, &rv.CreatedAt); err != nil {
			continue
		}
		rv.Chunked = i2b(chunked)
		_ = json.Unmarshal([]byte(skipped), &rv.SkippedFiles)
		if rv.SkippedFiles == nil {
			rv.SkippedFiles = []string{}
		}
		rv.Findings = s.findingsForReview(rv.ID, rv.PRID)
		rv.Counts = map[string]int{"blocker": 0, "major": 0, "minor": 0, "nit": 0}
		for _, f := range rv.Findings {
			rv.Counts[f.Severity]++
			if f.Severity == "blocker" && f.Status == model.FindingOpen {
				rv.OpenBlockers++
				if rv.FirstOpenBlockerID == "" {
					rv.FirstOpenBlockerID = f.ID
				}
			}
		}
		rv.Stale = rv.HeadSHA != currentHead
		out = append(out, rv)
	}
	return out
}

// ---------- gate ----------
func (s *Service) computeGate(pr model.PullRequest, repo model.Repository, review *model.ReviewDetail, checks []model.Check, protectedAck bool, evaluatedAt string) model.Gate {
	rows := []model.GateRow{}
	reasons := []string{}
	add := func(key, state, label, detail, findingID string) {
		rows = append(rows, model.GateRow{Key: key, State: state, Label: label, Detail: detail, FindingID: findingID})
		if state != "ok" {
			reasons = append(reasons, detail)
		}
	}
	source := "server"
	if source == "" {
		source = "projection"
	}
	actor := s.currentUser()
	add("actor_human", "ok", "操作者:人类", fmt.Sprintf("%s · admin / repo write(非 bot)", actor.Username), "")
	if pr.State == model.PRStateOpen && pr.Mergeable {
		add("pr_mergeable", "ok", "PR 可合并", fmt.Sprintf("open · %s -> %s", pr.HeadRef, pr.BaseRef), "")
	} else if pr.State == model.PRStateOpen {
		add("pr_mergeable", "bad", "PR 可合并", "存在合并冲突", "")
	} else {
		add("pr_mergeable", "pending", "PR 可合并", fmt.Sprintf("PR 已%s", map[string]string{"merged": "合并", "closed": "关闭"}[pr.State]), "")
	}
	reviewFresh := false
	openBlockers := 0
	if review == nil {
		add("review_head", "pending", "最新评审覆盖当前 head_sha", "尚无评审结果,请 @评审助手 评审 PR", "")
	} else if review.HeadSHA != pr.HeadSHA {
		add("review_head", "bad", "最新评审覆盖当前 head_sha", fmt.Sprintf("评审 %s = 当前 %s,已过期", review.HeadSHA, pr.HeadSHA), "")
	} else if review.Verdict == model.ReviewInvalid {
		add("review_head", "bad", "最新评审覆盖当前 head_sha", "评审结果无效(invalid),需重新评审", "")
	} else {
		reviewFresh = true
		add("review_head", "ok", "最新评审覆盖当前 head_sha", fmt.Sprintf("%s · head %s", review.Verdict, shortSHA(pr.HeadSHA)), "")
		openBlockers = review.OpenBlockers
		if openBlockers > 0 {
			add("blockers", "bad", "无未解决的 blocker", fmt.Sprintf("仍有 %d 个 open blocker", openBlockers), review.FirstOpenBlockerID)
		} else {
			detail := "无 blocker"
			if review.Counts["blocker"] > 0 {
				detail = "已由人类标记解决或忽略(无 open blocker)"
			}
			add("blockers", "ok", "无未解决的 blocker", detail, "")
		}
	}
	// coverage row
	if !reviewFresh {
		add("review_coverage", "pending", "评审覆盖范围", "等待有效评审结果", "")
	} else if review.Chunked && !repo.AllowPartialReview {
		add("review_coverage", "bad", "评审覆盖范围", fmt.Sprintf("分块评审未覆盖全量(skipped %d 个文件),仓库 allow_partial_review=false", len(review.SkippedFiles)), "")
	} else if review.Chunked {
		add("review_coverage", "ok", "评审覆盖范围", "分块评审(仓库允许部分评审)", "")
	} else {
		add("review_coverage", "ok", "评审覆盖范围", "全量评审(未分块)", "")
	}
	// CI
	if len(repo.RequiredChecks) == 0 {
		add("checks", "ok", "CI 必过检查", "该仓库未配置 required checks", "")
	} else {
		inProgress := []string{}
		failed := []string{}
		missing := []string{}
		byName := map[string]model.Check{}
		for _, c := range checks {
			byName[c.Name] = c
		}
		for _, name := range repo.RequiredChecks {
			c, ok := byName[name]
			if !ok {
				missing = append(missing, name)
				continue
			}
			if c.Status != "completed" {
				inProgress = append(inProgress, name)
			} else if c.Conclusion != "success" {
				failed = append(failed, name)
			}
		}
		switch {
		case len(inProgress) > 0:
			add("checks", "pending", "CI 必过检查", "进行中 / 等待运行:"+strings.Join(inProgress, " / "), "")
		case len(failed) > 0:
			add("checks", "bad", "CI 必过检查", "未通过:"+strings.Join(failed, " / "), "")
		case len(missing) > 0:
			add("checks", "bad", "CI 必过检查", "缺少 / 等待触发:"+strings.Join(missing, " / "), "")
		default:
			add("checks", "ok", "CI 必过检查", "全部通过:"+strings.Join(repo.RequiredChecks, " / "), "")
		}
	}
	needsAck := len(pr.ProtectedHits) > 0
	if !needsAck {
		add("protected_paths", "ok", "受保护路径", "未命中受保护路径(无需确认)", "")
	} else if protectedAck {
		add("protected_paths", "ok", "受保护路径", "已由授权人类确认:"+strings.Join(pr.ProtectedHits, ", "), "")
	} else {
		add("protected_paths", "bad", "受保护路径", fmt.Sprintf("命中:%s,需 %s 角色人类勾选确认", strings.Join(pr.ProtectedHits, ", "), repo.ProtectedAckMinRole), "")
	}
	allowed := true
	for _, r := range rows {
		if r.State != "ok" {
			allowed = false
			break
		}
	}
	if needsAck && !protectedAck {
		allowed = false
	}
	_ = openBlockers
	return model.Gate{
		Allowed: allowed, Rows: rows, Reasons: reasons, NeedsAck: needsAck,
		AckAuthorized: s.currentUser().Role == model.RoleAdmin, EvaluatedAt: evaluatedAt, Source: "server",
	}
}

func shortSHA(s string) string {
	if len(s) > 7 {
		return s[:7]
	}
	return s
}

// ---------- PR API ----------
func (s *Service) GetPullRequest(id string) (model.PullRequest, error) {
	base, err := s.loadPRBase(id)
	if err != nil {
		return model.PullRequest{}, err
	}
	pr, err := s.prFieldsForModel(base)
	if err != nil {
		return model.PullRequest{}, err
	}
	repo, _ := s.getRepo(base.RepositoryID)
	lr, _ := s.latestReview(id, base.HeadSHA)
	reviews := s.allReviews(id, base.HeadSHA)
	checks := s.checksForPRHead(id, base.HeadSHA)
	pr.LatestReview = lr
	pr.Reviews = reviews
	pr.Checks = checks
	pr.ChecksBlock = &model.ChecksBlock{Required: repo.RequiredChecks, Items: checks}
	if lr != nil {
		pr.Review = &model.ReviewBrief{Verdict: lr.Verdict, HeadSHA: lr.HeadSHA, Stale: lr.Stale}
		pr.Findings = lr.Findings
	} else {
		pr.Findings = []model.Finding{}
	}
	gate := s.computeGate(pr, repo, lr, checks, false, nowRFC())
	pr.Gate = &gate
	diff := model.Diff{PRID: id, HeadSHA: base.HeadSHA, BaseSHA: base.BaseSHA, Truncated: false, Files: base.Files}
	for i := range diff.Files {
		add, del := 0, 0
		for _, l := range diff.Files[i].Lines {
			if l.T == "add" {
				add++
			} else if l.T == "del" {
				del++
			}
		}
		diff.Files[i].Additions = add
		diff.Files[i].Deletions = del
	}
	pr.Diff = &diff
	pr.Capabilities = &model.Capabilities{Checks: true, Rerun: true, Logs: true}
	return pr, nil
}

func (s *Service) GetPullDiff(id string) (model.Diff, error) {
	pr, err := s.GetPullRequest(id)
	if err != nil {
		return model.Diff{}, err
	}
	if pr.Diff == nil {
		return model.Diff{}, nil
	}
	return *pr.Diff, nil
}

func (s *Service) ListPullRequests(stateFilter, repoID, taskID string) ([]model.PullRequest, error) {
	q := `SELECT id FROM pull_requests WHERE 1=1`
	args := []any{}
	if stateFilter != "" {
		q += ` AND state=?`
		args = append(args, stateFilter)
	}
	if repoID != "" {
		q += ` AND repository_id=?`
		args = append(args, repoID)
	}
	if taskID != "" {
		q += ` AND task_id=?`
		args = append(args, taskID)
	}
	q += ` ORDER BY rowid DESC`
	rows, err := s.DB.Query(q, args...)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	out := []model.PullRequest{}
	for _, id := range ids {
		base, err := s.loadPRBase(id)
		if err != nil {
			continue
		}
		pr, err := s.prFieldsForModel(base)
		if err != nil {
			continue
		}
		// list view only needs basic fields + latest review brief + checks
		lr, _ := s.latestReview(id, base.HeadSHA)
		if lr != nil {
			pr.Review = &model.ReviewBrief{Verdict: lr.Verdict, HeadSHA: lr.HeadSHA, Stale: lr.Stale}
		}
		pr.Checks = s.checksForPRHead(id, base.HeadSHA)
		pr.Diff = nil
		out = append(out, pr)
	}
	return out, nil
}

type RefreshResult struct {
	PullRequest model.PullRequest `json:"pull_request"`
}

func (s *Service) RefreshPull(id string) (model.PullRequest, error) {
	base, err := s.loadPRBase(id)
	if err != nil {
		return model.PullRequest{}, err
	}
	_, _ = s.DB.Exec(`UPDATE pull_requests SET mergeable=1, updated_at=? WHERE id=?`, nowRFC(), id)
	base.Mergeable = true
	s.Hub.Publish("pull.updated", map[string]any{"pull_request_id": id, "head_sha": base.HeadSHA, "refreshed": true})
	return s.GetPullRequest(id)
}

// ---------- findings ----------
func (s *Service) loadFinding(id string) (model.Finding, error) {
	var f model.Finding
	err := s.DB.QueryRow(`SELECT id,pr_id,review_result_id,severity,file_path,line_start,line_end,body_md,suggestion,status,resolved_by,resolved_at,resolution_note,fix_run_id,fixed_commit_sha,accepted_by,accepted_at,created_at FROM findings WHERE id=?`, id).
		Scan(&f.ID, &f.PRID, &f.ReviewResultID, &f.Severity, &f.File, &f.LineStart, &f.LineEnd, &f.BodyMD, &f.Suggestion, &f.Status, &f.ResolvedBy, &f.ResolvedAt, &f.ResolutionNote, &f.FixRunID, &f.FixedCommitSHA, &f.AcceptedBy, &f.AcceptedAt, &f.CreatedAt)
	if err == sql.ErrNoRows {
		return f, errf(http.StatusNotFound, "FINDING_NOT_FOUND", "审查意见不存在")
	}
	return f, err
}

func (s *Service) SetFindingStatus(id, status, reason string) (model.Finding, *model.Comment, error) {
	if status != model.FindingOpen && status != model.FindingResolved && status != model.FindingDismissed {
		return model.Finding{}, nil, errf(http.StatusBadRequest, "INVALID_STATUS", "不支持的 finding 状态")
	}
	f, err := s.loadFinding(id)
	if err != nil {
		return f, nil, err
	}
	base, err := s.loadPRBase(f.PRID)
	if err != nil {
		return f, nil, err
	}
	if base.State != model.PRStateOpen {
		return f, nil, errf(http.StatusConflict, "PR_NOT_OPEN", "PR 不是 open 状态")
	}
	lr, _ := s.latestReview(f.PRID, base.HeadSHA)
	if lr == nil || lr.ID != f.ReviewResultID || lr.HeadSHA != base.HeadSHA {
		return f, nil, errf(http.StatusConflict, "REVIEW_STALE", "评审已过期(stale),请重新评审后再处理 finding")
	}
	if f.Status == model.FindingAccepted || f.Status == model.FindingFixing {
		return f, nil, errf(http.StatusConflict, "FINDING_FIXING_OR_ACCEPTED", "该意见正在/已被开发助手修复,不能人工 resolve/dismiss/reopen")
	}
	if status == model.FindingOpen {
		if f.Status != model.FindingResolved && f.Status != model.FindingDismissed {
			return f, nil, errf(http.StatusConflict, "INVALID_TRANSITION", "该意见当前不可重新打开")
		}
	} else if f.Status != model.FindingOpen {
		return f, nil, errf(http.StatusConflict, "INVALID_TRANSITION", "该意见当前状态不可标记")
	}
	now := nowRFC()
	resolvedBy, resolvedAt := s.actorUsername(), now
	if status == model.FindingOpen {
		resolvedBy, resolvedAt = "", ""
	}
	_, err = s.DB.Exec(`UPDATE findings SET status=?, resolved_by=?, resolved_at=?, resolution_note=?, updated_at=? WHERE id=?`,
		status, resolvedBy, resolvedAt, strings.TrimSpace(reason), now, id)
	if err != nil {
		return f, nil, err
	}
	label := fmt.Sprintf("%s · %s:%d", f.Severity, f.File, f.LineStart)
	text := s.actorName() + " 重新打开审查意见(" + label + ")"
	action := "finding.reopen"
	if status == model.FindingResolved {
		text = s.actorName() + " 标记审查意见已解决(" + label + ")"
		action = "finding.resolve"
	} else if status == model.FindingDismissed {
		text = s.actorName() + " 忽略审查意见(" + label + ")"
		action = "finding.dismiss"
	}
	c := s.addSystemComment("pull_request", f.PRID, text)
	s.audit(action, "finding", id, map[string]any{"reason": reason})
	s.Hub.Publish("finding.updated", map[string]any{"finding_id": id, "pr_id": f.PRID, "status": status})
	s.Hub.Publish("pull.updated", map[string]any{"pull_request_id": f.PRID})
	updated, _ := s.loadFinding(id)
	return updated, &c, nil
}

// FixFindings implements accept-fix: creates a fix_findings run on the current PR branch.
func (s *Service) FixFindings(prID string, findingIDs []string) (CommentCreateResult, error) {
	base, err := s.loadPRBase(prID)
	if err != nil {
		return CommentCreateResult{}, err
	}
	if base.State != model.PRStateOpen {
		return CommentCreateResult{}, errf(http.StatusConflict, "PR_NOT_OPEN", "PR 不是 open 状态,无法接受修改")
	}
	lr, _ := s.latestReview(prID, base.HeadSHA)
	if lr == nil || lr.HeadSHA != base.HeadSHA {
		return CommentCreateResult{}, errf(http.StatusConflict, "REVIEW_STALE", "当前评审已过期,请先手动重新评审")
	}
	idSet := map[string]bool{}
	for _, id := range findingIDs {
		idSet[id] = true
	}
	selected := []model.Finding{}
	for _, f := range lr.Findings {
		if idSet[f.ID] && f.Status == model.FindingOpen && strings.TrimSpace(f.Suggestion) != "" && f.ReviewResultID == lr.ID {
			selected = append(selected, f)
		}
	}
	if len(selected) == 0 {
		return CommentCreateResult{}, errf(http.StatusConflict, "FINDING_NOT_FIXABLE", "没有可接受修改的审查意见")
	}
	if s.activeRunExists(model.RunKindImplement, model.RunModeFixFinding, "", "", base.RepositoryID, prID) {
		return CommentCreateResult{}, errf(http.StatusConflict, "ACTIVE_RUN_EXISTS", "开发助手正在执行中,请稍候")
	}
	if base.TaskID != "" {
		if s.activeRunExists(model.RunKindImplement, model.RunModeNormal, "", base.TaskID, base.RepositoryID, "") {
			return CommentCreateResult{}, errf(http.StatusConflict, "ACTIVE_RUN_EXISTS", "该任务/仓库已有进行中的开发 run,请稍候")
		}
	}
	labels := make([]string, 0, len(selected))
	reqID := ""
	if base.TaskID != "" {
		_ = s.DB.QueryRow(`SELECT requirement_id FROM tasks WHERE id=?`, base.TaskID).Scan(&reqID)
	}
	for _, f := range selected {
		labels = append(labels, fmt.Sprintf("%s %s:%d", strings.Title(f.Severity), f.File, f.LineStart))
	}
	text := fmt.Sprintf("接受修改建议(%d 项):%s → 交给开发助手在当前 PR 分支追加提交", len(selected), strings.Join(labels, "、"))
	c := model.Comment{
		ID: s.nextID("c"), ScopeType: "pull_request", ScopeID: prID,
		Author:  model.CommentAuthor{Type: "human", Username: s.actorUsername(), Name: s.actorName()},
		Payload: map[string]any{"version": 1, "type": "text", "body": text}, CreatedAt: nowRFC(),
	}
	s.insertComment(c)
	s.Hub.Publish("comment.created", map[string]any{"comment_id": c.ID, "scope_type": "pull_request", "scope_id": prID})
	ids := make([]string, 0, len(selected))
	for _, f := range selected {
		ids = append(ids, f.ID)
	}
	run, placeholder, err := s.enqueueRun(enqueueOpts{
		Kind: model.RunKindImplement, Mode: model.RunModeFixFinding,
		RequirementID: reqID, TaskID: base.TaskID, RepositoryID: base.RepositoryID, PullRequestID: prID,
		TriggerCommentID: c.ID, Summary: base.Title, ScopeType: "pull_request", ScopeID: prID, ReplyTo: c.ID, FindingIDs: ids,
	})
	if err != nil {
		return CommentCreateResult{Comment: c}, err
	}
	now := nowRFC()
	for _, f := range selected {
		_, _ = s.DB.Exec(`UPDATE findings SET status=?, fix_run_id=?, updated_at=? WHERE id=?`, model.FindingFixing, run.ID, now, f.ID)
		s.Hub.Publish("finding.updated", map[string]any{"finding_id": f.ID, "pr_id": prID, "status": model.FindingFixing})
	}
	s.audit("fix_findings.accept", "pull_request", prID, map[string]any{"run_id": run.ID, "findings": ids})
	s.Hub.Publish("pull.updated", map[string]any{"pull_request_id": prID, "run_id": run.ID, "head_sha": base.HeadSHA})
	return CommentCreateResult{Comment: c, Run: &run, PlaceholderComment: placeholder}, nil
}

// ---------- checks rerun ----------
type CheckRerunItem struct {
	CheckID    string `json:"check_id"`
	Name       string `json:"name"`
	OK         bool   `json:"ok"`
	RunVersion int    `json:"run_version"`
	Error      string `json:"error,omitempty"`
}

type CheckRerunResult struct {
	Results []CheckRerunItem `json:"results"`
}

func (s *Service) RerunChecks(prID string, checkIDs []string) (CheckRerunResult, error) {
	base, err := s.loadPRBase(prID)
	if err != nil {
		return CheckRerunResult{}, err
	}
	if base.State != model.PRStateOpen {
		return CheckRerunResult{}, errf(http.StatusConflict, "PR_NOT_OPEN", "PR 不是 open 状态,无法重跑")
	}
	checks := s.checksForPRHead(prID, base.HeadSHA)
	for _, c := range checks {
		if c.Status != "completed" {
			return CheckRerunResult{}, errf(http.StatusConflict, "CHECK_RUNNING", "CI 正在运行中,请稍候")
		}
	}
	idset := map[string]bool{}
	for _, id := range checkIDs {
		idset[id] = true
	}
	var picked []model.Check
	for _, c := range checks {
		if c.Conclusion == "success" || c.Status != "completed" {
			continue
		}
		if len(idset) > 0 && !idset[c.ID] {
			continue
		}
		picked = append(picked, c)
	}
	if len(picked) == 0 {
		return CheckRerunResult{}, errf(http.StatusConflict, "NO_FAILED_CHECKS", "没有失败的 CI 检查可重跑")
	}
	res := CheckRerunResult{Results: []CheckRerunItem{}}
	names := []string{}
	now := nowRFC()
	for _, c := range picked {
		newVer := c.RunVersion + 1
		_, _ = s.DB.Exec(`UPDATE check_runs SET status='in_progress', conclusion='', run_version=?, updated_at=? WHERE id=?`, newVer, now, c.ID)
		res.Results = append(res.Results, CheckRerunItem{CheckID: c.ID, Name: c.Name, OK: true, RunVersion: newVer})
		names = append(names, c.Name)
		s.Hub.Publish("check.updated", map[string]any{"check_id": c.ID, "pull_request_id": prID, "head_sha": base.HeadSHA, "status": "in_progress", "run_version": newVer})
	}
	repoName := base.RepositoryID
	_ = s.DB.QueryRow(`SELECT name FROM repositories WHERE id=?`, base.RepositoryID).Scan(&repoName)
	s.addSystemComment("pull_request", prID, fmt.Sprintf("%s 人工重跑了 %d 项失败检查(%s) · 已写审计", s.actorName(), len(picked), strings.Join(names, ", ")))
	s.addNotification("run_finished", fmt.Sprintf("已触发 CI 重跑:%s #%d(%s)", repoName, base.Number, strings.Join(names, ", ")), "/pulls/"+prID)
	s.audit("checks.rerun", "pull_request", prID, map[string]any{"checks": names})
	s.Hub.Publish("pull.updated", map[string]any{"pull_request_id": prID, "head_sha": base.HeadSHA})
	go s.simulateCI(prID, base.HeadSHA, false, 1000*time.Millisecond)
	return res, nil
}

// ---------- merge ----------
func (s *Service) MergePR(prID string, protectedAck bool, overrideReview bool, overrideReason string) (model.PullRequest, error) {
	base, err := s.loadPRBase(prID)
	if err != nil {
		return model.PullRequest{}, err
	}
	if base.State != model.PRStateOpen {
		return model.PullRequest{}, errf(http.StatusConflict, "PR_NOT_OPEN", "PR 不是 open 状态")
	}
	pr, err := s.GetPullRequest(prID)
	if err != nil {
		return pr, err
	}
	repo, _ := s.getRepo(base.RepositoryID)
	lr, _ := s.latestReview(prID, base.HeadSHA)
	checks := s.checksForPRHead(prID, base.HeadSHA)
	gate := s.computeGate(pr, repo, lr, checks, protectedAck, nowRFC())
	// optional admin review override (default disabled; explicit reason required)
	if !gate.Allowed && overrideReview && s.currentUser().Role == model.RoleAdmin && strings.TrimSpace(overrideReason) != "" {
		// allow only if all non-review rows are ok (no CI/merge conflicts/protected ack missing? keep protected ack required if hits)
		blockedByOther := false
		for _, r := range gate.Rows {
			if (r.Key == "actor_human" || r.Key == "pr_mergeable") && r.State != "ok" {
				blockedByOther = true
			}
			if r.Key == "checks" && r.State != "ok" {
				blockedByOther = true
			}
			if r.Key == "protected_paths" && r.State != "ok" {
				blockedByOther = true
			}
		}
		if !blockedByOther && !(gate.NeedsAck && !protectedAck) {
			gate.Allowed = true
			gate.Reasons = []string{}
			gate.Rows = append(gate.Rows, model.GateRow{Key: "override_review", State: "ok", Label: "评审覆盖(管理员 override)", Detail: "override_reason: " + strings.TrimSpace(overrideReason)})
			s.audit("merge.override_review", "pull_request", prID, map[string]any{"reason": overrideReason})
		}
	}
	if !gate.Allowed {
		return pr, errf(http.StatusConflict, "GATE_REJECTED", "合并门禁未通过", map[string]any{"reasons": gate.Reasons, "rows": gate.Rows, "gate": gate})
	}
	now := nowRFC()
	mergeSHA := randHex(7)
	_, err = s.DB.Exec(`UPDATE pull_requests SET state=?, merge_commit_sha=?, merged_by=?, merged_at=?, updated_at=? WHERE id=?`,
		model.PRStateMerged, mergeSHA, s.actorUsername(), now, now, prID)
	if err != nil {
		return pr, err
	}
	// close linked issues (explicit CloseIssue) for task/repo
	if base.TaskID != "" {
		_, _ = s.DB.Exec(`UPDATE task_bindings SET issue_state=? WHERE task_id=? AND repository_id=? AND issue_state<>?`,
			model.IssueClosed, base.TaskID, base.RepositoryID, model.IssueClosed)
		s.Hub.Publish("binding.updated", map[string]any{"task_id": base.TaskID, "repository_id": base.RepositoryID, "issue_state": model.IssueClosed})
	}
	repoName := repo.Name
	s.addSystemComment("pull_request", prID, fmt.Sprintf("%s 合并 PR #%d(%s -> %s,merge commit %s);门禁复核通过,关联 Issue 已显式关闭。", s.actorName(), base.Number, base.HeadRef, base.BaseRef, mergeSHA))
	if base.TaskID != "" {
		task, _ := s.GetTask(base.TaskID)
		reqID := task.RequirementID
		if reqID != "" {
			s.addSystemComment("requirement", reqID, fmt.Sprintf("任务「%s」状态:已完成(全部绑定仓库的 Issue 已关闭)", task.Title))
			s.Hub.Publish("requirement.updated", map[string]any{"requirement_id": reqID})
		}
		s.Hub.Publish("task.updated", map[string]any{"task_id": base.TaskID, "requirement_id": reqID, "action": "merged"})
	}
	s.addNotification("pr_merged", fmt.Sprintf("已合并 PR #%d:%s -> %s", base.Number, repoName, base.BaseRef), "/pulls/"+prID)
	s.audit("merge", "pull_request", prID, map[string]any{"protected_ack": protectedAck, "merge_commit_sha": mergeSHA})
	s.Hub.Publish("pull.updated", map[string]any{"pull_request_id": prID, "state": model.PRStateMerged, "head_sha": base.HeadSHA, "merge_commit_sha": mergeSHA})
	return s.GetPullRequest(prID)
}

// ---------- manual PR from branch ----------
type ManualPRInput struct {
	HeadBranch string `json:"head_branch"`
	BaseBranch string `json:"base_branch"`
	TaskID     string `json:"task_id"`
	Title      string `json:"title"`
	BodyMD     string `json:"body_md"`
}

func manualArtifact(repoID, headRef string) ([]model.DiffFile, PRScript) {
	if repoID == "repo-web" && strings.Contains(headRef, "refund") {
		lines := []model.DiffLine{
			line("ctx", iptr(30), iptr(30), "  const [amount, setAmount] = useState('');"),
			line("del", iptr(31), nil, "  const tip = '退款金额不支持小数';"),
			line("add", nil, iptr(31), "  const tip = '退款金额最多保留两位小数';"),
			line("add", nil, iptr(32), "  const invalid = Number(amount) <= 0 || !/^\\d+(\\.\\d{1,2})?$/.test(amount);"),
		}
		return []model.DiffFile{diffFile("src/pages/RefundPage.tsx", "modified", lines)}, PRScript{
			Summary: "修复退款申请页提示文案与金额输入校验(手动分支)。",
			PRBody:  "- 修复提示文案\n- 增加金额两位小数校验",
			Tests:   "typecheck 通过",
			Review:  ReviewScript{Verdict: model.ReviewApproved, Summary: "手动分支变更范围小,未发现阻断问题。", Findings: []ScriptFinding{}},
		}
	}
	lines := []model.DiffLine{
		line("add", nil, iptr(1), "# Manual branch change"),
		line("add", nil, iptr(2), ""),
		line("add", nil, iptr(3), "Created from branch `"+headRef+"` via workbench."),
	}
	return []model.DiffFile{diffFile("CHANGELOG.md", "modified", lines)}, PRScript{
		Summary: "手动分支变更。", PRBody: "- 手动分支提交", Tests: "无需测试",
		Review: ReviewScript{Verdict: model.ReviewApproved, Summary: "手动分支变更,未发现阻断问题。", Findings: []ScriptFinding{}},
	}
}

func (s *Service) CreateManualPR(repoID string, in ManualPRInput) (model.PullRequest, error) {
	repo, err := s.getRepo(repoID)
	if err != nil {
		return model.PullRequest{}, err
	}
	head := strings.TrimSpace(in.HeadBranch)
	baseRef := strings.TrimSpace(in.BaseBranch)
	if baseRef == "" {
		baseRef = repo.DefaultBranch
	}
	if head == "" {
		return model.PullRequest{}, errf(http.StatusBadRequest, "BRANCH_REQUIRED", "请选择源分支")
	}
	if head == repo.DefaultBranch || head == baseRef {
		return model.PullRequest{}, errf(http.StatusBadRequest, "INVALID_BRANCH", "源分支不能是默认/Base 分支")
	}
	exists := false
	for _, b := range repo.Branches {
		if b == head {
			exists = true
		}
	}
	if !exists {
		return model.PullRequest{}, errf(http.StatusBadRequest, "BRANCH_NOT_FOUND", "源分支不存在,请先 push 分支后重试")
	}
	if baseRef != repo.DefaultBranch {
		return model.PullRequest{}, errf(http.StatusBadRequest, "INVALID_BASE", "Base 分支必须为仓库默认分支")
	}
	var existingID string
	if err := s.DB.QueryRow(`SELECT id FROM pull_requests WHERE repository_id=? AND head_ref=? AND state IN ('open','merged') ORDER BY rowid DESC LIMIT 1`, repoID, head).Scan(&existingID); err == nil && existingID != "" {
		return model.PullRequest{}, errf(http.StatusConflict, "PR_EXISTS", "该源分支已有进行中的 PR", map[string]any{"pr_id": existingID})
	}
	taskID := strings.TrimSpace(in.TaskID)
	title := strings.TrimSpace(in.Title)
	body := strings.TrimSpace(in.BodyMD)
	if taskID != "" {
		var taskTitle, reqID, reqTitle string
		err := s.DB.QueryRow(`SELECT t.title,t.requirement_id,r.title FROM tasks t JOIN requirements r ON r.id=t.requirement_id WHERE t.id=?`, taskID).Scan(&taskTitle, &reqID, &reqTitle)
		if err == sql.ErrNoRows {
			return model.PullRequest{}, errf(http.StatusBadRequest, "TASK_NOT_FOUND", "关联任务不存在")
		}
		if title == "" {
			title = "feat: " + taskTitle
		}
		if body == "" {
			body = "关联任务:" + taskTitle + "\n需求:" + reqTitle
		}
		var issueNo int
		if err := s.DB.QueryRow(`SELECT issue_number FROM task_bindings WHERE task_id=? AND repository_id=? ORDER BY rowid DESC LIMIT 1`, taskID, repoID).Scan(&issueNo); err == nil && issueNo > 0 {
			body = fmt.Sprintf("Closes #%d\n\n%s", issueNo, body)
		}
	} else {
		if title == "" {
			title = "chore: " + head
		}
		if body == "" {
			body = "从分支 `" + head + "` 手动创建(不产生 agent run)。"
		}
	}
	files, script := manualArtifact(repoID, head)
	protected := protectedHits(files, repo.ProtectedPaths)
	number := s.nextCounter("next_pr_number")
	prID := fmt.Sprintf("pr-%d", number)
	headSHA := randHex(7)
	baseSHA := randHex(7)
	now := nowRFC()
	_, err = s.DB.Exec(`INSERT INTO pull_requests(id,number,repository_id,task_id,title,body_md,head_ref,base_ref,head_sha,base_sha,state,mergeable,source,author_name,author_is_bot,protected_hits,created_at,updated_at,files,script)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		prID, number, repoID, taskID, title, body, head, baseRef, headSHA, baseSHA,
		model.PRStateOpen, 1, "manual", s.actorName(), 0, jstr(protected), now, now, jstr(files), jstr(script))
	if err != nil {
		return model.PullRequest{}, err
	}
	s.createChecksForPR(prID, repo, headSHA, number)
	go s.simulateCI(prID, headSHA, false, 1000*time.Millisecond)
	s.addSystemComment("pull_request", prID, fmt.Sprintf("%s 从分支 `%s` 创建 PR #%d(manual,不产生 agent run)。", s.actorName(), head, number))
	s.audit("pull_request.create", "pull_request", prID, map[string]any{"source": "manual", "head_branch": head})
	s.Hub.Publish("pull.updated", map[string]any{"pull_request_id": prID, "repository_id": repoID, "task_id": taskID, "state": model.PRStateOpen, "head_sha": headSHA, "source": "manual"})
	if taskID != "" {
		var reqID string
		_ = s.DB.QueryRow(`SELECT requirement_id FROM tasks WHERE id=?`, taskID).Scan(&reqID)
		s.Hub.Publish("task.updated", map[string]any{"task_id": taskID, "requirement_id": reqID, "action": "pr_created"})
		if reqID != "" {
			s.Hub.Publish("requirement.updated", map[string]any{"requirement_id": reqID})
		}
	}
	return s.GetPullRequest(prID)
}
