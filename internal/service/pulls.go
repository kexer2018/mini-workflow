package service

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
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
}

func (s *Service) loadPRBase(id string) (prBase, error) {
	var p prBase
	var mergeable, isBot int
	var protected, files, created, updated string
	err := s.DB.QueryRow(`SELECT id,number,repository_id,task_id,title,body_md,head_ref,base_ref,head_sha,base_sha,state,mergeable,merge_commit_sha,source,author_name,author_is_bot,protected_hits,merged_by,merged_at,created_at,updated_at,files FROM pull_requests WHERE id=?`, id).
		Scan(&p.ID, &p.Number, &p.RepositoryID, &p.TaskID, &p.Title, &p.BodyMD, &p.HeadRef, &p.BaseRef, &p.HeadSHA, &p.BaseSHA, &p.State, &mergeable, &p.MergeCommitSHA, &p.Source, &p.AuthorName, &isBot, &protected, &p.MergedBy, &p.MergedAt, &created, &updated, &files)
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

// ---------- Gitea PR sync ----------

var closesRe = regexp.MustCompile(`(?i)(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?)\s+#(\d+)`)

func giteaPRState(p giteaPull) string {
	if p.Merged {
		return model.PRStateMerged
	}
	if strings.EqualFold(p.State, "closed") {
		return model.PRStateClosed
	}
	return model.PRStateOpen
}

func giteaTime(t string) string {
	if strings.TrimSpace(t) == "" {
		return ""
	}
	for _, layout := range []string{time.RFC3339, time.RFC3339Nano, "2006-01-02T15:04:05Z07:00"} {
		if parsed, err := time.Parse(layout, t); err == nil {
			return parsed.UTC().Format(time.RFC3339)
		}
	}
	return t
}

func prIDFor(repoID string, number int) string {
	return fmt.Sprintf("pr-%s-%d", repoID, number)
}

// upsertGiteaPR mirrors one Gitea pull request into the local projection and
// returns its local id.
func (s *Service) upsertGiteaPR(repo model.Repository, gp giteaPull, taskID, source string) string {
	id := prIDFor(repo.ID, gp.Number)
	state := giteaPRState(gp)
	author := ""
	if gp.User != nil {
		author = gp.User.Login
	}
	mergedBy := ""
	if gp.MergedBy != nil {
		mergedBy = gp.MergedBy.Login
	}
	if taskID == "" {
		if m := closesRe.FindStringSubmatch(gp.Body); len(m) > 1 {
			if n, _ := strconv.Atoi(m[1]); n > 0 {
				_ = s.DB.QueryRow(`SELECT task_id FROM task_bindings WHERE repository_id=? AND issue_number=? ORDER BY rowid DESC LIMIT 1`, repo.ID, n).Scan(&taskID)
			}
		}
	}
	if source == "" {
		source = "external"
	}
	_, _ = s.DB.Exec(`INSERT INTO pull_requests(id,number,repository_id,task_id,title,body_md,head_ref,base_ref,head_sha,base_sha,state,mergeable,merge_commit_sha,source,author_name,author_is_bot,protected_hits,merged_by,merged_at,created_at,updated_at,files,script)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,0,'[]',?,?,?,?,'[]','{}')
		ON CONFLICT(id) DO UPDATE SET title=excluded.title, body_md=excluded.body_md, head_ref=excluded.head_ref, base_ref=excluded.base_ref,
			head_sha=excluded.head_sha, base_sha=excluded.base_sha, state=excluded.state, mergeable=excluded.mergeable,
			merge_commit_sha=excluded.merge_commit_sha, author_name=excluded.author_name, merged_by=excluded.merged_by,
			merged_at=excluded.merged_at, updated_at=excluded.updated_at`,
		id, gp.Number, repo.ID, taskID, gp.Title, gp.Body, gp.Head.Ref, gp.Base.Ref, gp.Head.SHA, gp.Base.SHA,
		state, b2i(gp.Mergeable), gp.MergeCommitSHA, source, author, mergedBy, giteaTime(gp.MergedAt),
		giteaTime(gp.CreatedAt), giteaTime(gp.UpdatedAt))
	return id
}

func (s *Service) syncRepoPRs(c *giteaClient, repo model.Repository) error {
	owner, name, err := splitRepoFullName(repo.FullName)
	if err != nil {
		return err
	}
	pulls, err := c.listPulls(owner, name, "all")
	if err != nil {
		return giteaToAPIError(err)
	}
	for _, gp := range pulls {
		s.upsertGiteaPR(repo, gp, "", "")
	}
	return nil
}

// SyncAllPulls refreshes the local PR projection from Gitea for all known repos.
func (s *Service) SyncAllPulls() error {
	c, err := s.giteaClientForUser(s.actorUsername(), "")
	if err != nil {
		return err
	}
	repos, err := s.ListRepos("", false, false)
	if err != nil {
		return err
	}
	var firstErr error
	for _, repo := range repos {
		if repo.FullName == "" {
			continue
		}
		if err := s.syncRepoPRs(c, repo); err != nil {
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

// syncPullFull fetches PR metadata, diff and protected hits from Gitea.
func (s *Service) syncPullFull(c *giteaClient, repo model.Repository, number int) (string, giteaPull, []model.DiffFile, error) {
	owner, name, err := splitRepoFullName(repo.FullName)
	if err != nil {
		return "", giteaPull{}, nil, err
	}
	gp, err := c.getPull(owner, name, number)
	if err != nil {
		return "", giteaPull{}, nil, giteaToAPIError(err)
	}
	id := s.upsertGiteaPR(repo, gp, "", "")
	diffBytes, derr := c.getPullDiff(owner, name, number)
	files := []model.DiffFile{}
	if derr == nil {
		files = parseUnifiedDiff(diffBytes)
	}
	protected := protectedHits(files, repo.ProtectedPaths)
	_, _ = s.DB.Exec(`UPDATE pull_requests SET files=?, protected_hits=?, updated_at=? WHERE id=?`,
		jstr(files), jstr(protected), nowRFC(), id)
	return id, gp, files, nil
}

func (s *Service) giteaChecks(c *giteaClient, repo model.Repository, sha string) []model.Check {
	owner, name, err := splitRepoFullName(repo.FullName)
	if err != nil || sha == "" {
		return []model.Check{}
	}
	st, err := c.combinedStatus(owner, name, sha)
	if err != nil {
		return []model.Check{}
	}
	out := make([]model.Check, 0, len(st.Statuses))
	for _, cs := range st.Statuses {
		name := cs.Context
		if name == "" {
			name = fmt.Sprintf("status-%d", cs.ID)
		}
		status, conclusion := "in_progress", ""
		switch strings.ToLower(cs.Status) {
		case "success":
			status, conclusion = "completed", "success"
		case "failure", "error":
			status, conclusion = "completed", "failure"
		case "warning":
			status, conclusion = "completed", "neutral"
		}
		out = append(out, model.Check{
			ID: fmt.Sprintf("gs-%d", cs.ID), Name: name, HeadSHA: sha,
			Status: status, Conclusion: conclusion, RunVersion: 1, URL: cs.TargetURL,
		})
	}
	return out
}

func parseHunkHeader(ln string) (int, int) {
	fields := strings.Fields(ln)
	var oldStart, newStart int
	for _, f := range fields {
		if strings.HasPrefix(f, "-") {
			part := strings.TrimPrefix(f, "-")
			if i := strings.Index(part, ","); i >= 0 {
				part = part[:i]
			}
			oldStart, _ = strconv.Atoi(part)
		}
		if strings.HasPrefix(f, "+") {
			part := strings.TrimPrefix(f, "+")
			if i := strings.Index(part, ","); i >= 0 {
				part = part[:i]
			}
			newStart, _ = strconv.Atoi(part)
		}
	}
	return oldStart, newStart
}

// parseUnifiedDiff converts a Gitea .diff payload into structured DiffFiles.
func parseUnifiedDiff(data []byte) []model.DiffFile {
	files := []model.DiffFile{}
	lines := strings.Split(string(data), "\n")
	var cur *model.DiffFile
	oldLine, newLine := 0, 0
	inHunk := false
	for _, ln := range lines {
		if strings.HasPrefix(ln, "diff --git ") {
			if cur != nil && cur.Path != "" {
				files = append(files, *cur)
			}
			cur = &model.DiffFile{Status: "modified", Lines: []model.DiffLine{}}
			inHunk = false
			continue
		}
		if cur == nil {
			continue
		}
		if inHunk {
			switch {
			case strings.HasPrefix(ln, "+"):
				n := newLine
				newLine++
				cur.Lines = append(cur.Lines, model.DiffLine{T: "add", N: &n, X: ln[1:]})
				cur.Additions++
			case strings.HasPrefix(ln, "-"):
				o := oldLine
				oldLine++
				cur.Lines = append(cur.Lines, model.DiffLine{T: "del", O: &o, X: ln[1:]})
				cur.Deletions++
			case strings.HasPrefix(ln, " "):
				o, n := oldLine, newLine
				oldLine++
				newLine++
				cur.Lines = append(cur.Lines, model.DiffLine{T: "ctx", O: &o, N: &n, X: ln[1:]})
			case strings.HasPrefix(ln, "@@ "):
				oldLine, newLine = parseHunkHeader(ln)
			case strings.HasPrefix(ln, "\\"):
				// "\ No newline at end of file"
			}
			continue
		}
		switch {
		case strings.HasPrefix(ln, "new file mode"):
			cur.Status = "added"
		case strings.HasPrefix(ln, "deleted file mode"):
			cur.Status = "deleted"
		case strings.HasPrefix(ln, "rename from "):
			cur.Status = "renamed"
		case strings.HasPrefix(ln, "Binary files"):
			cur.Binary = true
		case strings.HasPrefix(ln, "+++ "):
			p := strings.TrimPrefix(ln, "+++ ")
			p = strings.TrimPrefix(p, "b/")
			if p != "/dev/null" {
				cur.Path = p
			}
		case strings.HasPrefix(ln, "@@ "):
			inHunk = true
			oldLine, newLine = parseHunkHeader(ln)
		}
	}
	if cur != nil && cur.Path != "" {
		files = append(files, *cur)
	}
	return files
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
	actor := s.currentUser()
	add("actor_human", "ok", "操作者:人类", fmt.Sprintf("%s · %s(非 bot)", actor.Username, actor.Role), "")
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
	if !reviewFresh {
		add("review_coverage", "pending", "评审覆盖范围", "等待有效评审结果", "")
	} else if review.Chunked && !repo.AllowPartialReview {
		add("review_coverage", "bad", "评审覆盖范围", fmt.Sprintf("分块评审未覆盖全量(skipped %d 个文件),仓库 allow_partial_review=false", len(review.SkippedFiles)), "")
	} else if review.Chunked {
		add("review_coverage", "ok", "评审覆盖范围", "分块评审(仓库允许部分评审)", "")
	} else {
		add("review_coverage", "ok", "评审覆盖范围", "全量评审(未分块)", "")
	}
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
	repo, err := s.getRepo(base.RepositoryID)
	if err != nil {
		return model.PullRequest{}, err
	}
	c, err := s.giteaForRepo(s.actorUsername(), repo)
	if err != nil {
		return model.PullRequest{}, err
	}
	if _, _, _, serr := s.syncPullFull(c, repo, base.Number); serr != nil {
		var ae *APIError
		if errorsAs(serr, &ae) && ae.Code == "GITEA_NOT_FOUND" {
			return model.PullRequest{}, errf(http.StatusNotFound, "PR_NOT_FOUND", "PR 在 Gitea 中不存在")
		}
		return model.PullRequest{}, serr
	}
	base, err = s.loadPRBase(id)
	if err != nil {
		return model.PullRequest{}, err
	}
	pr, err := s.prFieldsForModel(base)
	if err != nil {
		return model.PullRequest{}, err
	}
	lr, _ := s.latestReview(id, base.HeadSHA)
	reviews := s.allReviews(id, base.HeadSHA)
	checks := s.giteaChecks(c, repo, base.HeadSHA)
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
	pr.Diff = &diff
	pr.Capabilities = &model.Capabilities{Checks: true, Rerun: false, Logs: true}
	return pr, nil
}

func errorsAs(err error, target **APIError) bool {
	if ae, ok := err.(*APIError); ok {
		*target = ae
		return true
	}
	return false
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

func (s *Service) pullListWhere(stateFilter, repoID, taskID string) (string, []any) {
	where := ` WHERE 1=1`
	args := []any{}
	if stateFilter != "" {
		where += ` AND state=?`
		args = append(args, stateFilter)
	}
	if repoID != "" {
		where += ` AND repository_id=?`
		args = append(args, repoID)
	}
	if taskID != "" {
		where += ` AND task_id=?`
		args = append(args, taskID)
	}
	return where, args
}

func (s *Service) pullListIDs(stateFilter, repoID, taskID string, limit, offset int) ([]string, int, error) {
	where, args := s.pullListWhere(stateFilter, repoID, taskID)
	var total int
	if err := s.DB.QueryRow(`SELECT count(*) FROM pull_requests`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	q := `SELECT id FROM pull_requests` + where + ` ORDER BY updated_at DESC, rowid DESC`
	queryArgs := append([]any{}, args...)
	if limit > 0 {
		q += ` LIMIT ? OFFSET ?`
		queryArgs = append(queryArgs, limit, offset)
	}
	rows, err := s.DB.Query(q, queryArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	return ids, total, rows.Err()
}

func (s *Service) hydratePullRequests(ids []string) ([]model.PullRequest, error) {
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

func (s *Service) ListPullRequests(stateFilter, repoID, taskID string) ([]model.PullRequest, error) {
	ids, _, err := s.pullListIDs(stateFilter, repoID, taskID, 0, 0)
	if err != nil {
		return nil, err
	}
	return s.hydratePullRequests(ids)
}

func (s *Service) ListPullRequestsPage(stateFilter, repoID, taskID string, page, pageSize int) (PullListResult, error) {
	where, args := s.pullListWhere(stateFilter, repoID, taskID)
	var total int
	if err := s.DB.QueryRow(`SELECT count(*) FROM pull_requests`+where, args...).Scan(&total); err != nil {
		return PullListResult{}, err
	}
	page, pageSize, pages := normalizePagination(page, pageSize, listDefaultPageSize, listMaxPageSize, total)
	res := PullListResult{Items: []model.PullRequest{}, Total: total, Page: page, PageSize: pageSize, TotalPages: pages}
	if total == 0 {
		return res, nil
	}
	q := `SELECT id FROM pull_requests` + where + ` ORDER BY updated_at DESC, rowid DESC LIMIT ? OFFSET ?`
	queryArgs := append(append([]any{}, args...), pageSize, (page-1)*pageSize)
	rows, err := s.DB.Query(q, queryArgs...)
	if err != nil {
		return PullListResult{}, err
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	res.Items, err = s.hydratePullRequests(ids)
	return res, err
}

type RefreshResult struct {
	PullRequest model.PullRequest `json:"pull_request"`
}

func (s *Service) RefreshPull(id string) (model.PullRequest, error) {
	pr, err := s.GetPullRequest(id)
	if err != nil {
		return model.PullRequest{}, err
	}
	s.Hub.Publish("pull.updated", map[string]any{"pull_request_id": id, "head_sha": pr.HeadSHA, "refreshed": true})
	return pr, nil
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

// RerunChecks re-reads commit statuses from Gitea. Gitea's REST API does not
// expose a way to re-trigger commit status contexts, so a failed check cannot
// be rerun from the workbench; the user must rerun the workflow in Gitea.
func (s *Service) RerunChecks(prID string, checkIDs []string) (CheckRerunResult, error) {
	base, err := s.loadPRBase(prID)
	if err != nil {
		return CheckRerunResult{}, err
	}
	if base.State != model.PRStateOpen {
		return CheckRerunResult{}, errf(http.StatusConflict, "PR_NOT_OPEN", "PR 不是 open 状态,无法重跑")
	}
	repo, err := s.getRepo(base.RepositoryID)
	if err != nil {
		return CheckRerunResult{}, err
	}
	c, err := s.giteaForRepo(s.actorUsername(), repo)
	if err != nil {
		return CheckRerunResult{}, err
	}
	checks := s.giteaChecks(c, repo, base.HeadSHA)
	hasFailed := false
	for _, ck := range checks {
		if ck.Status == "completed" && ck.Conclusion != "success" {
			hasFailed = true
		}
	}
	if !hasFailed {
		return CheckRerunResult{}, errf(http.StatusConflict, "NO_FAILED_CHECKS", "没有失败的 CI 检查可重跑")
	}
	return CheckRerunResult{}, errf(http.StatusConflict, "GITEA_RERUN_UNSUPPORTED", "Gitea commit status 需在 Gitea 中重新触发工作流；请在 Gitea 重跑后点击刷新")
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
	repo, err := s.getRepo(base.RepositoryID)
	if err != nil {
		return pr, err
	}
	base, _ = s.loadPRBase(prID)
	lr, _ := s.latestReview(prID, base.HeadSHA)
	c, err := s.giteaForRepo(s.actorUsername(), repo)
	if err != nil {
		return pr, err
	}
	checks := s.giteaChecks(c, repo, base.HeadSHA)
	gate := s.computeGate(pr, repo, lr, checks, protectedAck, nowRFC())
	if !gate.Allowed && overrideReview && s.currentUser().Role == model.RoleAdmin && strings.TrimSpace(overrideReason) != "" {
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
	owner, name, err := splitRepoFullName(repo.FullName)
	if err != nil {
		return pr, err
	}
	if err := c.mergePull(owner, name, base.Number, base.HeadSHA, base.Title); err != nil {
		return pr, giteaToAPIError(err)
	}
	mergeSHA := ""
	now := nowRFC()
	if _, gp, _, serr := s.syncPullFull(c, repo, base.Number); serr == nil {
		mergeSHA = gp.MergeCommitSHA
		if mergeSHA == "" {
			mergeSHA = gp.Head.SHA
		}
	}
	// close linked issue in Gitea
	if base.TaskID != "" {
		var issueNo int
		if err := s.DB.QueryRow(`SELECT issue_number FROM task_bindings WHERE task_id=? AND repository_id=? ORDER BY rowid DESC LIMIT 1`, base.TaskID, base.RepositoryID).Scan(&issueNo); err == nil && issueNo > 0 {
			if err := c.editIssue(owner, name, issueNo, map[string]any{"state": "closed"}); err == nil {
				_, _ = s.DB.Exec(`UPDATE task_bindings SET issue_state=? WHERE task_id=? AND repository_id=? AND issue_state<>?`,
					model.IssueClosed, base.TaskID, base.RepositoryID, model.IssueClosed)
				s.Hub.Publish("binding.updated", map[string]any{"task_id": base.TaskID, "repository_id": base.RepositoryID, "issue_state": model.IssueClosed})
			}
		}
	}
	s.addSystemComment("pull_request", prID, fmt.Sprintf("%s 合并 PR #%d(%s -> %s,merge commit %s);门禁复核通过,关联 Issue 已关闭。", s.actorName(), base.Number, base.HeadRef, base.BaseRef, mergeSHA))
	if base.TaskID != "" {
		task, _ := s.GetTask(base.TaskID)
		reqID := task.RequirementID
		if reqID != "" {
			s.addSystemComment("requirement", reqID, fmt.Sprintf("任务「%s」已合并 PR #%d。", task.Title, base.Number))
			s.Hub.Publish("requirement.updated", map[string]any{"requirement_id": reqID})
		}
		s.Hub.Publish("task.updated", map[string]any{"task_id": base.TaskID, "requirement_id": reqID, "action": "merged"})
	}
	s.addNotification("pr_merged", fmt.Sprintf("已合并 PR #%d:%s -> %s", base.Number, repo.Name, base.BaseRef), "/pulls/"+prID)
	s.audit("merge", "pull_request", prID, map[string]any{"protected_ack": protectedAck, "merge_commit_sha": mergeSHA})
	s.Hub.Publish("pull.updated", map[string]any{"pull_request_id": prID, "state": model.PRStateMerged, "head_sha": base.HeadSHA, "merge_commit_sha": mergeSHA})
	_ = now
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
	if baseRef != repo.DefaultBranch {
		return model.PullRequest{}, errf(http.StatusBadRequest, "INVALID_BASE", "Base 分支必须为仓库默认分支")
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
	c, err := s.giteaForRepo(s.actorUsername(), repo)
	if err != nil {
		return model.PullRequest{}, err
	}
	owner, name, err := splitRepoFullName(repo.FullName)
	if err != nil {
		return model.PullRequest{}, err
	}
	// 已有进行中的 PR 时直接提示
	if existing, lerr := c.listPulls(owner, name, "open"); lerr == nil {
		for _, gp := range existing {
			if gp.Head.Ref == head {
				id := s.upsertGiteaPR(repo, gp, "", "")
				return model.PullRequest{}, errf(http.StatusConflict, "PR_EXISTS", "该源分支已有进行中的 PR", map[string]any{"pr_id": id})
			}
		}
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
	gp, err := c.createPull(owner, name, head, baseRef, title, body)
	if err != nil {
		return model.PullRequest{}, giteaToAPIError(err)
	}
	id := prIDFor(repo.ID, gp.Number)
	s.upsertGiteaPR(repo, gp, taskID, "manual")
	if _, _, _, err := s.syncPullFull(c, repo, gp.Number); err != nil {
		return model.PullRequest{}, err
	}
	s.addSystemComment("pull_request", id, fmt.Sprintf("%s 从分支 `%s` 在 Gitea 创建 PR #%d。", s.actorName(), head, gp.Number))
	s.audit("pull_request.create", "pull_request", id, map[string]any{"source": "manual", "head_branch": head, "gitea_pr": gp.Number})
	s.Hub.Publish("pull.updated", map[string]any{"pull_request_id": id, "repository_id": repoID, "task_id": taskID, "state": gp.State, "head_sha": gp.Head.SHA, "source": "manual"})
	if taskID != "" {
		var reqID string
		_ = s.DB.QueryRow(`SELECT requirement_id FROM tasks WHERE id=?`, taskID).Scan(&reqID)
		s.Hub.Publish("task.updated", map[string]any{"task_id": taskID, "requirement_id": reqID, "action": "pr_created"})
		if reqID != "" {
			s.Hub.Publish("requirement.updated", map[string]any{"requirement_id": reqID})
		}
	}
	return s.GetPullRequest(id)
}
