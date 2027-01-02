package service

import (
	"archive/zip"
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"

	"mini-workflow/internal/model"
)

type UploadFile struct {
	Filename string
	Size     int64
	MimeType string
	Kind     string
	Content  []byte
}

type RepoBindingInput struct {
	RepoID   string   `json:"repo_id"`
	Branches []string `json:"branches,omitempty"`
}

type RequirementDetailResponse struct {
	Requirement model.RequirementListItem `json:"requirement"`
	Attachments []model.Attachment        `json:"attachments"`
	Repos       []model.Repository        `json:"repos"`
	Progress    model.RequirementProgress `json:"progress"`
	Tasks       []model.Task              `json:"tasks"`
	CanEdit     bool                      `json:"can_edit"`
}

type TaskResult struct {
	Task    model.Task     `json:"task"`
	Comment *model.Comment `json:"comment,omitempty"`
	Sync    *TaskSyncInfo  `json:"sync,omitempty"`
}

type TaskSyncInfo struct {
	IssueUpdateQueued bool     `json:"issue_update_queued"`
	BindingIDs        []string `json:"binding_ids"`
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "..."
}

func fileKindOf(filename, mime string) string {
	ext := strings.ToLower(filename)
	if i := strings.LastIndex(ext, "."); i >= 0 {
		ext = ext[i+1:]
	}
	switch ext {
	case "png", "jpg", "jpeg", "webp":
		return "png"
	case "pdf":
		return "pdf"
	case "docx", "doc":
		return "docx"
	case "md", "txt", "markdown":
		return "md"
	}
	if strings.HasPrefix(mime, "image/") {
		return "png"
	}
	if ext == "" {
		return "file"
	}
	return ext
}

// ---------- task derivation ----------
type taskSignals struct {
	bindings     []model.BindingDetail
	activeRun    bool
	openPR       bool
	anyPR        bool
	allClosed    bool
	hasOpenIssue bool
	allSubmitted bool
}

func (s *Service) taskSignals(taskID string) taskSignals {
	return s.taskSignalsBatch([]string{taskID})[taskID]
}

func sqlPlaceholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// taskSignalsBatch loads bindings, active runs and latest PRs for many tasks
// with a fixed number of queries instead of 3+ queries per task.
func (s *Service) taskSignalsBatch(taskIDs []string) map[string]taskSignals {
	out := map[string]taskSignals{}
	if len(taskIDs) == 0 {
		return out
	}
	for _, id := range taskIDs {
		out[id] = taskSignals{bindings: []model.BindingDetail{}}
	}
	args := make([]any, len(taskIDs))
	for i, id := range taskIDs {
		args[i] = id
	}
	ph := sqlPlaceholders(len(taskIDs))
	bindings := map[string][]model.BindingDetail{}
	if rows, err := s.DB.Query(`SELECT b.task_id,b.id,b.repository_id,r.name,r.full_name,b.issue_number,b.issue_state,b.issue_sync_error,b.created_at
		FROM task_bindings b JOIN repositories r ON r.id=b.repository_id WHERE b.task_id IN (`+ph+`) ORDER BY b.rowid`, args...); err == nil {
		for rows.Next() {
			var tid string
			var b model.BindingDetail
			var issueNo int
			if rows.Scan(&tid, &b.ID, &b.RepositoryID, &b.RepositoryName, &b.FullName, &issueNo, &b.IssueState, &b.IssueSyncError, &b.CreatedAt) == nil {
				b.TaskID = tid
				b.IssueNumber = issueNo
				bindings[tid] = append(bindings[tid], b)
			}
		}
		rows.Close()
	}
	activeRunID := map[string]string{}
	if rows, err := s.DB.Query(`SELECT task_id,id FROM agent_runs WHERE kind='implement' AND status IN ('queued','running') AND task_id IN (`+ph+`) ORDER BY rowid`, args...); err == nil {
		for rows.Next() {
			var tid, id string
			if rows.Scan(&tid, &id) == nil {
				activeRunID[tid] = id
			}
		}
		rows.Close()
	}
	type prKey struct{ taskID, repoID string }
	latestPR := map[prKey]struct {
		id, state string
		number    int
	}{}
	if rows, err := s.DB.Query(`SELECT task_id,repository_id,id,number,state FROM pull_requests WHERE task_id IN (`+ph+`) ORDER BY rowid`, args...); err == nil {
		for rows.Next() {
			var k prKey
			var id, state string
			var number int
			if rows.Scan(&k.taskID, &k.repoID, &id, &number, &state) == nil {
				latestPR[k] = struct {
					id, state string
					number    int
				}{id: id, state: state, number: number}
			}
		}
		rows.Close()
	}
	for _, tid := range taskIDs {
		sig := taskSignals{bindings: bindings[tid]}
		if sig.bindings == nil {
			sig.bindings = []model.BindingDetail{}
		}
		sig.activeRun = activeRunID[tid] != ""
		allClosed := len(sig.bindings) > 0
		hasOpenIssue := false
		allSubmitted := len(sig.bindings) > 0
		for i := range sig.bindings {
			b := &sig.bindings[i]
			if b.IssueState == model.IssueOpen || b.IssueState == model.IssueClosed {
				hasOpenIssue = true
			}
			if b.IssueState != model.IssueClosed {
				allClosed = false
			}
			pr, ok := latestPR[prKey{tid, b.RepositoryID}]
			if ok {
				sig.anyPR = true
				if pr.state == model.PRStateOpen {
					sig.openPR = true
					b.OpenPRID = pr.id
					b.OpenPRNumber = pr.number
				}
				b.ActiveRunID = ""
			}
			if b.IssueState != model.IssueClosed && !ok {
				allSubmitted = false
			}
			if activeRunID[tid] != "" && b.IssueState == model.IssueOpen {
				b.ActiveRunID = activeRunID[tid]
			}
		}
		sig.allClosed = allClosed
		sig.hasOpenIssue = hasOpenIssue
		sig.allSubmitted = allSubmitted
		out[tid] = sig
	}
	return out
}

func deriveStatusAndStage(storedStatus string, sig taskSignals) (status, stage string) {
	if storedStatus == model.TaskClosed {
		return model.TaskClosed, "merged"
	}
	if len(sig.bindings) == 0 {
		return model.TaskDraft, "draft"
	}
	if sig.activeRun {
		status = model.TaskInProgress
	} else if sig.allClosed {
		status = model.TaskDone
	} else if !sig.hasOpenIssue {
		status = model.TaskDraft
	} else if sig.openPR {
		status = model.TaskInReview
	} else {
		status = model.TaskOpen
	}
	// requirement stage (separate from canonical status)
	switch {
	case !sig.hasOpenIssue:
		stage = "draft"
	case sig.allClosed:
		stage = "merged"
	case sig.allSubmitted:
		stage = "pr_submitted"
	case sig.activeRun:
		stage = "dev"
	default:
		stage = "dev"
	}
	return status, stage
}

func (s *Service) taskDetailFromRow(id, reqID, reqTitle, title, summary, body, storedStatus, source string, humanEdited int, editedBy, editedAt, sugRepoID string, sugScore float64, sugReason string, testTimeoutSec, suggestedTestTimeoutSec int, testTimeoutSource, testTimeoutReason, created, updated string) (model.Task, error) {
	sig := s.taskSignals(id)
	status, stage := deriveStatusAndStage(storedStatus, sig)
	t := model.Task{
		ID: id, RequirementID: reqID, RequirementTitle: reqTitle, Title: title, Summary: summary, BodyMD: body,
		Status: status, RequirementStage: stage, Source: source, HumanEdited: i2b(humanEdited),
		TestTimeoutSec: testTimeoutSec, SuggestedTestTimeoutSec: suggestedTestTimeoutSec,
		TestTimeoutSource: testTimeoutSource, TestTimeoutReason: testTimeoutReason,
		EditedBy: editedBy, EditedAt: editedAt, Bindings: sig.bindings, CreatedAt: created, UpdatedAt: updated,
		Progress: model.TaskProgress{
			DevStarted:  sig.activeRun || sig.anyPR || sig.allClosed,
			PRSubmitted: sig.anyPR || sig.allClosed,
			Done:        sig.allClosed,
		},
	}
	if sugRepoID != "" {
		repoName := sugRepoID
		_ = s.DB.QueryRow(`SELECT name FROM repositories WHERE id=?`, sugRepoID).Scan(&repoName)
		t.Suggestion = &model.TaskSuggestion{RepoID: sugRepoID, RepoName: repoName, Score: sugScore, Reason: sugReason}
	}
	return t, nil
}

func (s *Service) tasksForRequirement(reqID string) ([]model.Task, error) {
	m, err := s.tasksForRequirements([]string{reqID})
	if err != nil {
		return nil, err
	}
	if out := m[reqID]; out != nil {
		return out, nil
	}
	return []model.Task{}, nil
}

// tasksForRequirements loads tasks and all derived signals for one or many
// requirements with a constant number of SQL queries.
func (s *Service) tasksForRequirements(reqIDs []string) (map[string][]model.Task, error) {
	out := map[string][]model.Task{}
	if len(reqIDs) == 0 {
		return out, nil
	}
	args := make([]any, len(reqIDs))
	for i, id := range reqIDs {
		args[i] = id
		out[id] = []model.Task{}
	}
	ph := sqlPlaceholders(len(reqIDs))
	titles := map[string]string{}
	if rows, err := s.DB.Query(`SELECT id,title FROM requirements WHERE id IN (`+ph+`)`, args...); err == nil {
		for rows.Next() {
			var id, title string
			if rows.Scan(&id, &title) == nil {
				titles[id] = title
			}
		}
		rows.Close()
	}
	type rawTaskRow struct {
		id, rid, title, summary, body, status, source, editedBy, editedAt, sugRepoID, sugReason string
		testTimeoutSource, testTimeoutReason, created, updated                                  string
		humanEdited, testTimeoutSec, suggestedTestTimeoutSec                                    int
		sugScore                                                                                float64
	}
	rows, err := s.DB.Query(`SELECT id,requirement_id,title,summary,body_md,status,source,human_edited,edited_by,edited_at,suggested_repo_id,suggested_score,suggested_reason,test_timeout_sec,suggested_test_timeout_sec,test_timeout_source,test_timeout_reason,created_at,updated_at FROM tasks WHERE requirement_id IN (`+ph+`) ORDER BY requirement_id, sort_order, rowid`, args...)
	if err != nil {
		return nil, err
	}
	var raws []rawTaskRow
	taskIDs := []string{}
	repoIDs := []string{}
	seenRepo := map[string]bool{}
	for rows.Next() {
		var r rawTaskRow
		if err := rows.Scan(&r.id, &r.rid, &r.title, &r.summary, &r.body, &r.status, &r.source, &r.humanEdited, &r.editedBy, &r.editedAt, &r.sugRepoID, &r.sugScore, &r.sugReason, &r.testTimeoutSec, &r.suggestedTestTimeoutSec, &r.testTimeoutSource, &r.testTimeoutReason, &r.created, &r.updated); err != nil {
			rows.Close()
			return nil, err
		}
		raws = append(raws, r)
		taskIDs = append(taskIDs, r.id)
		if r.sugRepoID != "" && !seenRepo[r.sugRepoID] {
			seenRepo[r.sugRepoID] = true
			repoIDs = append(repoIDs, r.sugRepoID)
		}
	}
	rows.Close()
	signals := s.taskSignalsBatch(taskIDs)
	repoNames := map[string]string{}
	if len(repoIDs) > 0 {
		rargs := make([]any, len(repoIDs))
		for i, id := range repoIDs {
			rargs[i] = id
		}
		if rrows, rerr := s.DB.Query(`SELECT id,name FROM repositories WHERE id IN (`+sqlPlaceholders(len(repoIDs))+`)`, rargs...); rerr == nil {
			for rrows.Next() {
				var id, name string
				if rrows.Scan(&id, &name) == nil {
					repoNames[id] = name
				}
			}
			rrows.Close()
		}
	}
	for _, r := range raws {
		sig := signals[r.id]
		if sig.bindings == nil {
			sig.bindings = []model.BindingDetail{}
		}
		status, stage := deriveStatusAndStage(r.status, sig)
		t := model.Task{
			ID: r.id, RequirementID: r.rid, RequirementTitle: titles[r.rid], Title: r.title, Summary: r.summary, BodyMD: r.body,
			Status: status, RequirementStage: stage, Source: r.source, HumanEdited: i2b(r.humanEdited),
			TestTimeoutSec: r.testTimeoutSec, SuggestedTestTimeoutSec: r.suggestedTestTimeoutSec,
			TestTimeoutSource: r.testTimeoutSource, TestTimeoutReason: r.testTimeoutReason,
			EditedBy: r.editedBy, EditedAt: r.editedAt, Bindings: sig.bindings, CreatedAt: r.created, UpdatedAt: r.updated,
			Progress: model.TaskProgress{
				DevStarted:  sig.activeRun || sig.anyPR || sig.allClosed,
				PRSubmitted: sig.anyPR || sig.allClosed,
				Done:        sig.allClosed,
			},
		}
		if r.sugRepoID != "" {
			repoName := repoNames[r.sugRepoID]
			if repoName == "" {
				repoName = r.sugRepoID
			}
			t.Suggestion = &model.TaskSuggestion{RepoID: r.sugRepoID, RepoName: repoName, Score: r.sugScore, Reason: r.sugReason}
		}
		out[r.rid] = append(out[r.rid], t)
	}
	return out, nil
}

func (s *Service) requirementProgress(tasks []model.Task) model.RequirementProgress {
	p := model.RequirementProgress{Total: len(tasks), Counts: map[string]int{"draft": 0, "open": 0, "in_progress": 0, "in_review": 0, "done": 0, "closed": 0}}
	for _, t := range tasks {
		p.Counts[t.Status]++
		if t.Status == model.TaskDone || t.Status == model.TaskClosed {
			p.Done++
		}
		if t.RequirementStage == "pr_submitted" || t.RequirementStage == "merged" {
			p.SubmittedPR++
		}
	}
	if p.Total > 0 {
		p.Percent = int(float64(p.SubmittedPR) / float64(p.Total) * 100)
	}
	return p
}

func (s *Service) requirementCounts(reqID string, tasks []model.Task) model.RequirementCounts {
	c := model.RequirementCounts{Tasks: len(tasks)}
	_ = s.DB.QueryRow(`SELECT count(DISTINCT p.id) FROM pull_requests p JOIN tasks t ON t.id=p.task_id WHERE t.requirement_id=?`, reqID).Scan(&c.PRs)
	_ = s.DB.QueryRow(`SELECT count(*) FROM comments c WHERE c.author_type <> 'system' AND ((c.scope_type='requirement' AND c.scope_id=?) OR (c.scope_type='task' AND c.scope_id IN (SELECT id FROM tasks WHERE requirement_id=?)))`, reqID, reqID).Scan(&c.Comments)
	return c
}

func (s *Service) requirementCountsBatch(reqIDs []string, tasksByReq map[string][]model.Task) map[string]model.RequirementCounts {
	out := map[string]model.RequirementCounts{}
	if len(reqIDs) == 0 {
		return out
	}
	for _, id := range reqIDs {
		out[id] = model.RequirementCounts{Tasks: len(tasksByReq[id])}
	}
	args := make([]any, len(reqIDs))
	for i, id := range reqIDs {
		args[i] = id
	}
	ph := sqlPlaceholders(len(reqIDs))
	if rows, err := s.DB.Query(`SELECT t.requirement_id, count(DISTINCT p.id) FROM pull_requests p JOIN tasks t ON t.id=p.task_id WHERE t.requirement_id IN (`+ph+`) GROUP BY t.requirement_id`, args...); err == nil {
		for rows.Next() {
			var id string
			var n int
			if rows.Scan(&id, &n) == nil {
				c := out[id]
				c.PRs = n
				out[id] = c
			}
		}
		rows.Close()
	}
	commentArgs := append(append([]any{}, args...), args...)
	if rows, err := s.DB.Query(`SELECT rid, count(*) FROM (
		SELECT c.id, c.scope_id AS rid FROM comments c WHERE c.author_type<>'system' AND c.scope_type='requirement' AND c.scope_id IN (`+ph+`)
		UNION ALL
		SELECT c.id, t.requirement_id AS rid FROM comments c JOIN tasks t ON t.id=c.scope_id WHERE c.author_type<>'system' AND c.scope_type='task' AND t.requirement_id IN (`+ph+`)
	) GROUP BY rid`, commentArgs...); err == nil {
		for rows.Next() {
			var id string
			var n int
			if rows.Scan(&id, &n) == nil {
				c := out[id]
				c.Comments = n
				out[id] = c
			}
		}
		rows.Close()
	}
	return out
}

func displayReqStatus(persisted string, tasks []model.Task) string {
	if persisted == "closed" {
		return "closed"
	}
	if len(tasks) == 0 {
		return "pending_decompose"
	}
	for _, t := range tasks {
		if t.Status != model.TaskDone && t.Status != model.TaskClosed {
			return "in_progress"
		}
	}
	return "done"
}

// ---------- requirements API ----------
type RequirementListResult struct {
	Items    []model.RequirementListItem `json:"items"`
	Total    int                         `json:"total"`
	Page     int                         `json:"page"`
	PageSize int                         `json:"page_size"`
}

func (s *Service) ListRequirements(q string, page, pageSize int) (RequirementListResult, error) {
	if page < 1 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	if pageSize > 100 {
		pageSize = 100
	}
	q = strings.TrimSpace(q)
	where := ""
	var args []any
	if q != "" {
		like := "%" + q + "%"
		where = `WHERE (id LIKE ? OR title LIKE ? OR body_md LIKE ?)`
		args = append(args, like, like, like)
	}
	var total int
	if err := s.DB.QueryRow(`SELECT count(*) FROM requirements `+where, args...).Scan(&total); err != nil {
		return RequirementListResult{}, err
	}
	queryArgs := append(append([]any{}, args...), pageSize, (page-1)*pageSize)
	rows, err := s.DB.Query(`SELECT id,title,body_md,author_id,author_name,status,created_at FROM requirements `+where+` ORDER BY rowid DESC LIMIT ? OFFSET ?`, queryArgs...)
	if err != nil {
		return RequirementListResult{}, err
	}
	defer rows.Close()
	type rawReq struct{ id, title, body, authorID, authorName, status, created string }
	var raws []rawReq
	for rows.Next() {
		var x rawReq
		if err := rows.Scan(&x.id, &x.title, &x.body, &x.authorID, &x.authorName, &x.status, &x.created); err != nil {
			return RequirementListResult{}, err
		}
		raws = append(raws, x)
	}
	out := RequirementListResult{Items: []model.RequirementListItem{}, Total: total, Page: page, PageSize: pageSize}
	reqIDs := make([]string, 0, len(raws))
	for _, x := range raws {
		reqIDs = append(reqIDs, x.id)
	}
	tasksByReq, _ := s.tasksForRequirements(reqIDs)
	countsByReq := s.requirementCountsBatch(reqIDs, tasksByReq)
	for _, x := range raws {
		tasks := tasksByReq[x.id]
		progress := s.requirementProgress(tasks)
		counts := countsByReq[x.id]
		out.Items = append(out.Items, model.RequirementListItem{
			ID: x.id, Title: x.title, Excerpt: truncateRunes(strings.ReplaceAll(x.body, "\n", " "), 96),
			Status: x.status, DisplayStatus: displayReqStatus(x.status, tasks),
			Author:    model.AuthorRef{ID: x.authorID, Name: x.authorName, Username: x.authorName},
			CreatedAt: x.created, Counts: counts, Progress: progress,
		})
	}
	return out, nil
}

func (s *Service) GetRequirement(id string) (RequirementDetailResponse, error) {
	var resp RequirementDetailResponse
	var title, body, authorID, authorName, status, created string
	err := s.DB.QueryRow(`SELECT id,title,body_md,author_id,author_name,status,created_at FROM requirements WHERE id=?`, id).
		Scan(&id, &title, &body, &authorID, &authorName, &status, &created)
	if err == sql.ErrNoRows {
		return resp, errf(http.StatusNotFound, "REQUIREMENT_NOT_FOUND", "需求不存在")
	}
	if err != nil {
		return resp, err
	}
	atts, _ := s.attachmentsForRequirement(id)
	if atts == nil {
		atts = []model.Attachment{}
	}
	tasks, _ := s.tasksForRequirement(id)
	if tasks == nil {
		tasks = []model.Task{}
	}
	progress := s.requirementProgress(tasks)
	counts := s.requirementCounts(id, tasks)
	resp.Requirement = model.RequirementListItem{
		ID: id, Title: title, BodyMD: body, Excerpt: truncateRunes(strings.ReplaceAll(body, "\n", " "), 96),
		Status: status, DisplayStatus: displayReqStatus(status, tasks),
		Author:    model.AuthorRef{ID: authorID, Name: authorName, Username: authorName},
		CreatedAt: created, Counts: counts, Progress: progress,
	}
	repos, _ := s.requirementRepos(id)
	if repos == nil {
		repos = []model.Repository{}
	}
	editable := len(tasks) == 0
	if editable {
		var active int
		_ = s.DB.QueryRow(`SELECT count(*) FROM agent_runs WHERE requirement_id=? AND kind='decompose' AND status IN ('queued','running')`, id).Scan(&active)
		editable = active == 0
	}
	resp.Attachments = atts
	resp.Repos = repos
	resp.Progress = progress
	resp.Tasks = tasks
	resp.CanEdit = editable
	return resp, nil
}

// requirementRepos returns the repositories bound to the requirement at creation
// time (ordered by binding order). Empty means a legacy requirement without a
// repo set; callers fall back to all repositories.
func (s *Service) requirementRepos(reqID string) ([]model.Repository, error) {
	rows, err := s.DB.Query(`SELECT repository_id, branches FROM requirement_repos WHERE requirement_id=? ORDER BY rowid`, reqID)
	if err != nil {
		return nil, err
	}
	type bound struct {
		id       string
		branches []string
	}
	var list []bound
	for rows.Next() {
		var id, brJSON string
		if rows.Scan(&id, &brJSON) == nil {
			var brs []string
			_ = json.Unmarshal([]byte(brJSON), &brs)
			list = append(list, bound{id: id, branches: brs})
		}
	}
	rows.Close()
	var out []model.Repository
	for _, b := range list {
		r, err := s.getRepo(b.id)
		if err != nil {
			continue
		}
		r.BoundBranches = b.branches
		if len(r.BoundBranches) == 0 {
			r.BoundBranches = []string{r.DefaultBranch}
		}
		out = append(out, r)
	}
	return out, nil
}

func (s *Service) attachmentsForRequirement(reqID string) ([]model.Attachment, error) {
	rows, err := s.DB.Query(`SELECT id,kind,filename,size_bytes,mime_type,parse_status,parse_error,parsed_at,created_at,(content IS NOT NULL AND length(content)>0) FROM attachments WHERE requirement_id=? ORDER BY rowid`, reqID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Attachment
	for rows.Next() {
		var a model.Attachment
		var hasContent int
		if err := rows.Scan(&a.ID, &a.Kind, &a.Filename, &a.SizeBytes, &a.MimeType, &a.ParseStatus, &a.ParseError, &a.ParsedAt, &a.CreatedAt, &hasContent); err == nil {
			a.HasContent = hasContent > 0
			out = append(out, a)
		}
	}
	if out == nil {
		out = []model.Attachment{}
	}
	return out, nil
}

func (s *Service) CreateRequirement(title, body string, repoBindings []RepoBindingInput, files []UploadFile) (RequirementDetailResponse, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return RequirementDetailResponse{}, errf(http.StatusBadRequest, "TITLE_REQUIRED", "请填写需求标题")
	}
	if utf8.RuneCountInString(title) > 120 {
		return RequirementDetailResponse{}, errf(http.StatusBadRequest, "TITLE_TOO_LONG", "需求标题不超过 120 字")
	}
	if len(files) > 12 {
		return RequirementDetailResponse{}, errf(http.StatusBadRequest, "TOO_MANY_FILES", "一次最多上传 12 个附件")
	}
	bindings, err := s.validateRepoBindings(repoBindings)
	if err != nil {
		return RequirementDetailResponse{}, err
	}
	id := fmt.Sprintf("req-%d", s.nextCounter("next_req_number"))
	now := nowRFC()
	u := s.currentUser()
	_, err = s.DB.Exec(`INSERT INTO requirements(id,title,body_md,author_id,author_name,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)`,
		id, title, strings.TrimSpace(body), u.ID, u.Username, "open", now, now)
	if err != nil {
		return RequirementDetailResponse{}, err
	}
	for _, b := range bindings {
		brJSON := "[]"
		if len(b.Branches) > 0 {
			raw, _ := json.Marshal(b.Branches)
			brJSON = string(raw)
		}
		if _, err := s.DB.Exec(`INSERT INTO requirement_repos(requirement_id,repository_id,branches,created_at) VALUES(?,?,?,?)`, id, b.RepoID, brJSON, now); err != nil {
			return RequirementDetailResponse{}, err
		}
	}
	for _, f := range files {
		if f.Size > 20<<20 || len(f.Content) > 20<<20 {
			return RequirementDetailResponse{}, errf(http.StatusBadRequest, "FILE_TOO_LARGE", "单个附件不超过 20MB")
		}
		kind := f.Kind
		if kind == "" {
			kind = fileKindOf(f.Filename, f.MimeType)
		}
		parseStatus := "pending"
		if kind == "png" || strings.HasPrefix(f.MimeType, "image/") {
			parseStatus = "skipped"
		}
		attID := s.nextID("att")
		_, _ = s.DB.Exec(`INSERT INTO attachments(id,requirement_id,kind,filename,size_bytes,mime_type,parse_status,parse_error,parsed_at,created_at,content) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
			attID, id, kind, f.Filename, f.Size, f.MimeType, parseStatus, "", "", now, f.Content)
		if parseStatus == "pending" {
			go s.parseAttachmentAsync(id, attID, f.Filename, kind, f.Content)
		}
	}
	s.audit("requirement.create", "requirement", id, map[string]any{"attachments": len(files), "repos": bindings})
	s.Hub.Publish("requirement.created", map[string]any{"requirement_id": id})
	s.Hub.Publish("requirement.updated", map[string]any{"requirement_id": id})
	return s.GetRequirement(id)
}

func (s *Service) validateRepoBindings(repoBindings []RepoBindingInput) ([]RepoBindingInput, error) {
	seenRepo := map[string]int{}
	bindings := []RepoBindingInput{}
	for _, b := range repoBindings {
		rid := strings.TrimSpace(b.RepoID)
		if rid == "" {
			continue
		}
		repo, err := s.getRepo(rid)
		if err != nil {
			return nil, errf(http.StatusBadRequest, "INVALID_REPO", "仓库不存在: "+rid)
		}
		seenBranch := map[string]bool{}
		var branches []string
		for _, br := range b.Branches {
			br = strings.TrimSpace(br)
			if br == "" || seenBranch[br] {
				continue
			}
			valid := false
			for _, avail := range repo.Branches {
				if avail == br {
					valid = true
					break
				}
			}
			if !valid {
				return nil, errf(http.StatusBadRequest, "INVALID_BRANCH", "分支不存在: "+rid+"@"+br)
			}
			seenBranch[br] = true
			branches = append(branches, br)
		}
		if len(branches) == 0 {
			return nil, errf(http.StatusBadRequest, "BRANCH_REQUIRED", "请为仓库选择一个分支: "+rid)
		}
		if len(branches) > 1 {
			return nil, errf(http.StatusBadRequest, "MULTIPLE_BRANCHES_UNSUPPORTED", "每个仓库只能绑定一个分支,多分支需求请拆分为多个需求: "+rid)
		}
		if idx, ok := seenRepo[rid]; ok {
			if bindings[idx].Branches[0] != branches[0] {
				return nil, errf(http.StatusBadRequest, "MULTIPLE_BRANCHES_UNSUPPORTED", "每个仓库只能绑定一个分支,多分支需求请拆分为多个需求: "+rid)
			}
			continue
		}
		seenRepo[rid] = len(bindings)
		bindings = append(bindings, RepoBindingInput{RepoID: rid, Branches: branches})
	}
	if len(bindings) == 0 {
		return nil, errf(http.StatusBadRequest, "REPO_REQUIRED", "请至少绑定一个代码仓库")
	}
	return bindings, nil
}

type RequirementPatch struct {
	Title               *string             `json:"title"`
	BodyMD              *string             `json:"body_md"`
	RepoBindings        *[]RepoBindingInput `json:"repo_bindings"`
	RemoveAttachmentIDs []string            `json:"remove_attachment_ids"`
	Files               []UploadFile        `json:"files"`
}

// requirementLockReason rejects edits/deletes once decomposition has started:
// any task means the requirement was already decomposed; an active decompose
// run means it is about to be.
func (s *Service) requirementLockReason(id string) error {
	var exists int
	if err := s.DB.QueryRow(`SELECT count(*) FROM requirements WHERE id=?`, id).Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		return errf(http.StatusNotFound, "REQUIREMENT_NOT_FOUND", "需求不存在")
	}
	var tasks int
	_ = s.DB.QueryRow(`SELECT count(*) FROM tasks WHERE requirement_id=?`, id).Scan(&tasks)
	if tasks > 0 {
		return errf(http.StatusConflict, "REQUIREMENT_DECOMPOSED", "需求已拆解，无法修改或删除")
	}
	var active int
	_ = s.DB.QueryRow(`SELECT count(*) FROM agent_runs WHERE requirement_id=? AND kind='decompose' AND status IN ('queued','running')`, id).Scan(&active)
	if active > 0 {
		return errf(http.StatusConflict, "REQUIREMENT_DECOMPOSING", "需求助手正在拆解中，暂不能修改或删除")
	}
	return nil
}

func (s *Service) UpdateRequirement(id string, p RequirementPatch) (RequirementDetailResponse, error) {
	if err := s.requirementLockReason(id); err != nil {
		return RequirementDetailResponse{}, err
	}
	var title, body string
	err := s.DB.QueryRow(`SELECT title,body_md FROM requirements WHERE id=?`, id).Scan(&title, &body)
	if err == sql.ErrNoRows {
		return RequirementDetailResponse{}, errf(http.StatusNotFound, "REQUIREMENT_NOT_FOUND", "需求不存在")
	}
	if err != nil {
		return RequirementDetailResponse{}, err
	}
	if p.Title != nil {
		title = strings.TrimSpace(*p.Title)
	}
	if p.BodyMD != nil {
		body = strings.TrimSpace(*p.BodyMD)
	}
	if title == "" {
		return RequirementDetailResponse{}, errf(http.StatusBadRequest, "TITLE_REQUIRED", "请填写需求标题")
	}
	if utf8.RuneCountInString(title) > 120 {
		return RequirementDetailResponse{}, errf(http.StatusBadRequest, "TITLE_TOO_LONG", "需求标题不超过 120 字")
	}
	if len(body) > 20000 {
		return RequirementDetailResponse{}, errf(http.StatusBadRequest, "BODY_TOO_LONG", "需求描述不超过 20000 字符")
	}
	var bindings []RepoBindingInput
	if p.RepoBindings != nil {
		validated, err := s.validateRepoBindings(*p.RepoBindings)
		if err != nil {
			return RequirementDetailResponse{}, err
		}
		bindings = validated
	}
	for _, f := range p.Files {
		if f.Size > 20<<20 || len(f.Content) > 20<<20 {
			return RequirementDetailResponse{}, errf(http.StatusBadRequest, "FILE_TOO_LARGE", "单个附件不超过 20MB")
		}
	}
	type pendingAttachment struct {
		id, filename, parseStatus string
	}
	now := nowRFC()
	var newAttachments []pendingAttachment
	for _, f := range p.Files {
		kind := f.Kind
		if kind == "" {
			kind = fileKindOf(f.Filename, f.MimeType)
		}
		parseStatus := "pending"
		if kind == "png" || strings.HasPrefix(f.MimeType, "image/") {
			parseStatus = "skipped"
		}
		newAttachments = append(newAttachments, pendingAttachment{id: s.nextID("att"), filename: f.Filename, parseStatus: parseStatus})
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return RequirementDetailResponse{}, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE requirements SET title=?,body_md=?,updated_at=? WHERE id=?`, title, body, now, id); err != nil {
		return RequirementDetailResponse{}, err
	}
	if p.RepoBindings != nil {
		if _, err := tx.Exec(`DELETE FROM requirement_repos WHERE requirement_id=?`, id); err != nil {
			return RequirementDetailResponse{}, err
		}
		for _, b := range bindings {
			raw, _ := json.Marshal(b.Branches)
			if _, err := tx.Exec(`INSERT INTO requirement_repos(requirement_id,repository_id,branches,created_at) VALUES(?,?,?,?)`, id, b.RepoID, string(raw), now); err != nil {
				return RequirementDetailResponse{}, err
			}
		}
	}
	if len(p.RemoveAttachmentIDs) > 0 {
		ph := strings.TrimSuffix(strings.Repeat("?,", len(p.RemoveAttachmentIDs)), ",")
		args := []any{id}
		for _, aid := range p.RemoveAttachmentIDs {
			args = append(args, aid)
		}
		if _, err := tx.Exec(`DELETE FROM attachments WHERE requirement_id=? AND id IN (`+ph+`)`, args...); err != nil {
			return RequirementDetailResponse{}, err
		}
	}
	for i, f := range p.Files {
		pa := newAttachments[i]
		kind := f.Kind
		if kind == "" {
			kind = fileKindOf(f.Filename, f.MimeType)
		}
		if _, err := tx.Exec(`INSERT INTO attachments(id,requirement_id,kind,filename,size_bytes,mime_type,parse_status,parse_error,parsed_at,created_at,content) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
			pa.id, id, kind, f.Filename, f.Size, f.MimeType, pa.parseStatus, "", "", now, f.Content); err != nil {
			return RequirementDetailResponse{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return RequirementDetailResponse{}, err
	}
	for _, pa := range newAttachments {
		if pa.parseStatus == "pending" {
			go s.parseAttachmentAsync(id, pa.id, pa.filename, "", nil)
		}
	}
	auditMeta := map[string]any{"title": title, "attachments_added": len(p.Files), "attachments_removed": len(p.RemoveAttachmentIDs)}
	if p.RepoBindings != nil {
		auditMeta["repos"] = bindings
	}
	s.audit("requirement.update", "requirement", id, auditMeta)
	s.Hub.Publish("requirement.updated", map[string]any{"requirement_id": id})
	return s.GetRequirement(id)
}

func (s *Service) DeleteRequirement(id string) error {
	if err := s.requirementLockReason(id); err != nil {
		return err
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmts := []struct {
		q    string
		args []any
	}{
		{`DELETE FROM attachments WHERE requirement_id=?`, []any{id}},
		{`DELETE FROM requirement_repos WHERE requirement_id=?`, []any{id}},
		{`DELETE FROM comments WHERE scope_type='requirement' AND scope_id=?`, []any{id}},
		{`DELETE FROM run_steps WHERE run_id IN (SELECT id FROM agent_runs WHERE requirement_id=?)`, []any{id}},
		{`DELETE FROM agent_runs WHERE requirement_id=?`, []any{id}},
		{`DELETE FROM notifications WHERE route=?`, []any{"/requirements/" + id}},
		{`DELETE FROM requirements WHERE id=?`, []any{id}},
	}
	for _, st := range stmts {
		if _, err := tx.Exec(st.q, st.args...); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.audit("requirement.delete", "requirement", id, nil)
	s.Hub.Publish("requirement.updated", map[string]any{"requirement_id": id, "deleted": true})
	return nil
}

func (s *Service) GetAttachmentContent(id string) (model.Attachment, []byte, error) {
	var a model.Attachment
	var data []byte
	err := s.DB.QueryRow(`SELECT filename,mime_type,content FROM attachments WHERE id=?`, id).Scan(&a.Filename, &a.MimeType, &data)
	if err == sql.ErrNoRows {
		return a, nil, errf(http.StatusNotFound, "ATTACHMENT_NOT_FOUND", "附件不存在")
	}
	if err != nil {
		return a, nil, err
	}
	if len(data) == 0 {
		return a, nil, errf(http.StatusNotFound, "ATTACHMENT_CONTENT_MISSING", "该附件没有可预览的文件内容")
	}
	return a, data, nil
}

// parseAttachmentAsync inspects the stored attachment bytes for text/docx and
// records a real parse status (no simulated outcomes).
func (s *Service) parseAttachmentAsync(reqID, attID, filename, kind string, content []byte) {
	_, _ = s.DB.Exec(`UPDATE attachments SET parse_status='parsing' WHERE id=?`, attID)
	s.Hub.Publish("attachment.updated", map[string]any{"attachment_id": attID, "requirement_id": reqID, "parse_status": "parsing"})
	var data []byte
	if len(content) == 0 {
		if kind == "" {
			_ = s.DB.QueryRow(`SELECT content, kind FROM attachments WHERE id=?`, attID).Scan(&data, &kind)
		} else {
			_ = s.DB.QueryRow(`SELECT content FROM attachments WHERE id=?`, attID).Scan(&data)
		}
	}
	result := parseAttachmentData(filename, kind, data)
	if result != "" {
		_, _ = s.DB.Exec(`UPDATE attachments SET parse_status='failed', parse_error=? WHERE id=?`, result, attID)
		s.Hub.Publish("attachment.updated", map[string]any{"attachment_id": attID, "requirement_id": reqID, "parse_status": "failed", "parse_error": result})
		return
	}
	_, _ = s.DB.Exec(`UPDATE attachments SET parse_status='ready', parse_error='', parsed_at=? WHERE id=?`, nowRFC(), attID)
	s.Hub.Publish("attachment.updated", map[string]any{"attachment_id": attID, "requirement_id": reqID, "parse_status": "ready"})
}

func parseAttachmentData(filename, kind string, data []byte) string {
	if len(data) == 0 {
		return "附件内容为空"
	}
	switch {
	case kind == "md" || kind == "txt" || strings.HasSuffix(strings.ToLower(filename), ".md") || strings.HasSuffix(strings.ToLower(filename), ".txt"):
		if !utf8.Valid(data) {
			return "文本文件不是合法 UTF-8"
		}
		return ""
	case kind == "docx" || strings.HasSuffix(strings.ToLower(filename), ".docx"):
		zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return "docx 文件损坏: " + err.Error()
		}
		for _, f := range zr.File {
			if f.Name == "word/document.xml" {
				rc, err := f.Open()
				if err != nil {
					return "无法读取 docx 正文"
				}
				xmlBytes, _ := io.ReadAll(io.LimitReader(rc, 8<<20))
				rc.Close()
				text := stripXMLTags(string(xmlBytes))
				if strings.TrimSpace(text) == "" {
					return "docx 中未找到文本内容"
				}
				return ""
			}
		}
		return "docx 缺少 word/document.xml"
	case kind == "png" || strings.HasPrefix(kind, "image"):
		return ""
	case kind == "pdf":
		return "暂不支持 PDF 文本解析"
	default:
		if utf8.Valid(data) {
			return ""
		}
		return "不支持解析该文件类型: " + kind
	}
}

var xmlTagRe = regexp.MustCompile(`<[^>]+>`)

func stripXMLTags(s string) string {
	s = strings.ReplaceAll(s, "&amp;", "&")
	s = strings.ReplaceAll(s, "&lt;", "<")
	s = strings.ReplaceAll(s, "&gt;", ">")
	return xmlTagRe.ReplaceAllString(s, " ")
}

// ---------- tasks ----------
type TaskCreateInput struct {
	Title          string `json:"title"`
	Summary        string `json:"summary"`
	BodyMD         string `json:"body_md"`
	TestTimeoutSec int    `json:"test_timeout_sec"`
}

func (s *Service) CreateTask(reqID string, in TaskCreateInput) (TaskResult, error) {
	if _, err := s.GetRequirement(reqID); err != nil {
		return TaskResult{}, err
	}
	title := strings.TrimSpace(in.Title)
	summary := strings.TrimSpace(in.Summary)
	body := strings.TrimSpace(in.BodyMD)
	if title == "" {
		return TaskResult{}, errf(http.StatusBadRequest, "TITLE_REQUIRED", "请填写任务标题")
	}
	if utf8.RuneCountInString(title) > 120 {
		return TaskResult{}, errf(http.StatusBadRequest, "TITLE_TOO_LONG", "任务标题不超过 120 字")
	}
	if utf8.RuneCountInString(summary) > 500 {
		return TaskResult{}, errf(http.StatusBadRequest, "SUMMARY_TOO_LONG", "任务说明不超过 500 字")
	}
	if len(body) > 20000 {
		return TaskResult{}, errf(http.StatusBadRequest, "BODY_TOO_LONG", "任务描述不超过 20000 字符")
	}
	if err := s.validateTestTimeout(in.TestTimeoutSec); err != nil {
		return TaskResult{}, err
	}
	timeoutSource := ""
	if in.TestTimeoutSec > 0 {
		timeoutSource = testTimeoutSourceManual
	}
	var maxOrder int
	_ = s.DB.QueryRow(`SELECT COALESCE(MAX(sort_order),0) FROM tasks WHERE requirement_id=?`, reqID).Scan(&maxOrder)
	id := s.nextID("t")
	now := nowRFC()
	_, err := s.DB.Exec(`INSERT INTO tasks(id,requirement_id,title,summary,body_md,status,source,human_edited,test_timeout_sec,test_timeout_source,sort_order,created_at,updated_at) VALUES(?,?,?,?,?,?,?,0,?,?,?,?,?)`,
		id, reqID, title, summary, body, model.TaskDraft, "manual", in.TestTimeoutSec, timeoutSource, maxOrder+1, now, now)
	if err != nil {
		return TaskResult{}, err
	}
	c := s.addSystemComment("requirement", reqID, fmt.Sprintf("%s 手动新增任务「%s」(source=manual,status=draft,尚未绑定仓库)。", s.actorName(), title))
	s.audit("task.create", "task", id, map[string]any{"requirement_id": reqID, "source": "manual"})
	s.Hub.Publish("task.updated", map[string]any{"task_id": id, "requirement_id": reqID, "action": "created"})
	req, _ := s.GetRequirement(reqID)
	t := s.findTaskIn(req.Tasks, id)
	return TaskResult{Task: t, Comment: &c}, nil
}

func (s *Service) findTaskIn(tasks []model.Task, id string) model.Task {
	for _, t := range tasks {
		if t.ID == id {
			return t
		}
	}
	return model.Task{}
}

func (s *Service) GetTask(id string) (model.Task, error) {
	var reqID, reqTitle string
	err := s.DB.QueryRow(`SELECT t.requirement_id, r.title FROM tasks t JOIN requirements r ON r.id=t.requirement_id WHERE t.id=?`, id).Scan(&reqID, &reqTitle)
	if err == sql.ErrNoRows {
		return model.Task{}, errf(http.StatusNotFound, "TASK_NOT_FOUND", "任务不存在")
	}
	if err != nil {
		return model.Task{}, err
	}
	var title, summary, body, status, source, editedBy, editedAt, sugRepoID, sugReason, created, updated string
	var timeoutSource, timeoutReason string
	var humanEdited, timeoutSec, suggestedTimeoutSec int
	var sugScore float64
	err = s.DB.QueryRow(`SELECT title,summary,body_md,status,source,human_edited,edited_by,edited_at,suggested_repo_id,suggested_score,suggested_reason,test_timeout_sec,suggested_test_timeout_sec,test_timeout_source,test_timeout_reason,created_at,updated_at FROM tasks WHERE id=?`, id).
		Scan(&title, &summary, &body, &status, &source, &humanEdited, &editedBy, &editedAt, &sugRepoID, &sugScore, &sugReason, &timeoutSec, &suggestedTimeoutSec, &timeoutSource, &timeoutReason, &created, &updated)
	if err != nil {
		return model.Task{}, err
	}
	return s.taskDetailFromRow(id, reqID, reqTitle, title, summary, body, status, source, humanEdited, editedBy, editedAt, sugRepoID, sugScore, sugReason, timeoutSec, suggestedTimeoutSec, timeoutSource, timeoutReason, created, updated)
}

type TaskPatch struct {
	Title          *string `json:"title"`
	Summary        *string `json:"summary"`
	BodyMD         *string `json:"body_md"`
	TestTimeoutSec *int    `json:"test_timeout_sec"`
}

func (s *Service) UpdateTask(id string, p TaskPatch) (TaskResult, error) {
	var reqID, oldTitle, oldSummary, oldBody, storedStatus, oldTimeoutSource string
	var oldTimeoutSec int
	err := s.DB.QueryRow(`SELECT requirement_id,title,summary,body_md,status,test_timeout_sec,test_timeout_source FROM tasks WHERE id=?`, id).Scan(&reqID, &oldTitle, &oldSummary, &oldBody, &storedStatus, &oldTimeoutSec, &oldTimeoutSource)
	if err == sql.ErrNoRows {
		return TaskResult{}, errf(http.StatusNotFound, "TASK_NOT_FOUND", "任务不存在")
	}
	if err != nil {
		return TaskResult{}, err
	}
	cur, _ := s.GetTask(id)
	if cur.Status == model.TaskDone || cur.Status == model.TaskClosed {
		return TaskResult{}, errf(http.StatusConflict, "TASK_LOCKED", "已完成 / 已关闭的任务不可编辑")
	}
	title, summary, body := oldTitle, oldSummary, oldBody
	if p.Title != nil {
		title = strings.TrimSpace(*p.Title)
	}
	if p.Summary != nil {
		summary = strings.TrimSpace(*p.Summary)
	}
	if p.BodyMD != nil {
		body = strings.TrimSpace(*p.BodyMD)
	}
	if title == "" {
		return TaskResult{}, errf(http.StatusBadRequest, "TITLE_REQUIRED", "请填写任务标题")
	}
	if utf8.RuneCountInString(title) > 120 {
		return TaskResult{}, errf(http.StatusBadRequest, "TITLE_TOO_LONG", "任务标题不超过 120 字")
	}
	if utf8.RuneCountInString(summary) > 500 {
		return TaskResult{}, errf(http.StatusBadRequest, "SUMMARY_TOO_LONG", "任务说明不超过 500 字")
	}
	if len(body) > 20000 {
		return TaskResult{}, errf(http.StatusBadRequest, "BODY_TOO_LONG", "任务描述不超过 20000 字符")
	}
	timeoutSec, timeoutSource := oldTimeoutSec, oldTimeoutSource
	if p.TestTimeoutSec != nil {
		if err := s.validateTestTimeout(*p.TestTimeoutSec); err != nil {
			return TaskResult{}, err
		}
		v := *p.TestTimeoutSec
		if v != oldTimeoutSec {
			timeoutSec = v
			if v == 0 {
				timeoutSource = ""
			} else {
				timeoutSource = testTimeoutSourceManual
			}
		} else if v == 0 {
			timeoutSource = ""
		}
	}
	contentChanged := title != oldTitle || summary != oldSummary || body != oldBody
	timeoutChanged := timeoutSec != oldTimeoutSec
	if !contentChanged && !timeoutChanged {
		return TaskResult{Task: cur}, nil
	}
	now := nowRFC()
	_, err = s.DB.Exec(`UPDATE tasks SET title=?,summary=?,body_md=?,test_timeout_sec=?,test_timeout_source=?,human_edited=1,edited_by=?,edited_at=?,updated_at=? WHERE id=?`,
		title, summary, body, timeoutSec, timeoutSource, s.currentUser().Username, now, now, id)
	if err != nil {
		return TaskResult{}, err
	}
	msgParts := []string{}
	if contentChanged {
		titlePart := fmt.Sprintf("「%s」->「%s」", oldTitle, title)
		if oldTitle == title {
			titlePart = fmt.Sprintf("「%s」", title)
		}
		msgParts = append(msgParts, "标题/说明已更新 "+titlePart)
	}
	if timeoutChanged {
		oldLabel := "继承默认"
		if oldTimeoutSec > 0 {
			oldLabel = fmt.Sprintf("%d 秒", oldTimeoutSec)
		}
		newLabel := "继承默认"
		if timeoutSec > 0 {
			newLabel = fmt.Sprintf("%d 秒", timeoutSec)
		}
		msgParts = append(msgParts, fmt.Sprintf("测试超时 %s -> %s", oldLabel, newLabel))
	}
	msg := fmt.Sprintf("%s 编辑任务「%s」:%s", s.actorName(), title, strings.Join(msgParts, ";"))
	bindingIDs := []string{}
	bound := contentChanged && len(cur.Bindings) > 0
	syncErrors := []string{}
	// 仅在标题/说明变化时同步更新 Gitea 中已创建的 Issue
	for _, b := range cur.Bindings {
		if !contentChanged {
			break
		}
		if b.IssueState == model.IssueOpen {
			bindingIDs = append(bindingIDs, b.ID)
		}
		if b.IssueState != model.IssueOpen || b.IssueNumber == 0 {
			continue
		}
		repo, rerr := s.getRepo(b.RepositoryID)
		if rerr != nil {
			continue
		}
		c, cerr := s.giteaForRepo(s.actorUsername(), repo)
		if cerr != nil {
			syncErrors = append(syncErrors, b.RepositoryName+": "+apiErrText(cerr))
			continue
		}
		owner, name, serr := splitRepoFullName(repo.FullName)
		if serr != nil {
			syncErrors = append(syncErrors, b.RepositoryName+": "+apiErrText(serr))
			continue
		}
		issueBody := s.buildIssueBody(reqID, id, body, summary)
		if err := c.editIssue(owner, name, b.IssueNumber, map[string]any{"title": title, "body": issueBody}); err != nil {
			msg2 := apiErrText(giteaToAPIError(err))
			syncErrors = append(syncErrors, b.RepositoryName+": "+msg2)
			_, _ = s.DB.Exec(`UPDATE task_bindings SET issue_sync_error=? WHERE id=?`, msg2, b.ID)
		} else {
			_, _ = s.DB.Exec(`UPDATE task_bindings SET issue_sync_error='' WHERE id=?`, b.ID)
		}
	}
	if bound {
		if len(syncErrors) > 0 {
			msg += ";Gitea Issue 同步失败:" + strings.Join(syncErrors, ";")
		} else {
			msg += ";已同步更新 Gitea Issue"
		}
	}
	msg += "。"
	c := s.addSystemComment("requirement", reqID, msg)
	s.audit("task.update", "task", id, map[string]any{"binding_ids": bindingIDs, "test_timeout_sec": timeoutSec, "test_timeout_source": timeoutSource})
	s.Hub.Publish("task.updated", map[string]any{"task_id": id, "requirement_id": reqID, "action": "updated"})
	updated, _ := s.GetTask(id)
	sync := &TaskSyncInfo{IssueUpdateQueued: len(bindingIDs) > 0, BindingIDs: bindingIDs}
	if !contentChanged {
		sync = nil
	}
	return TaskResult{Task: updated, Comment: &c, Sync: sync}, nil
}

func (s *Service) DeleteTask(id string) error {
	var reqID, title string
	err := s.DB.QueryRow(`SELECT requirement_id,title FROM tasks WHERE id=?`, id).Scan(&reqID, &title)
	if err == sql.ErrNoRows {
		return errf(http.StatusNotFound, "TASK_NOT_FOUND", "任务不存在")
	}
	if err != nil {
		return err
	}
	var bindings, prs, runs int
	_ = s.DB.QueryRow(`SELECT count(*) FROM task_bindings WHERE task_id=?`, id).Scan(&bindings)
	_ = s.DB.QueryRow(`SELECT count(*) FROM pull_requests WHERE task_id=?`, id).Scan(&prs)
	_ = s.DB.QueryRow(`SELECT count(*) FROM agent_runs WHERE task_id=?`, id).Scan(&runs)
	if bindings > 0 || prs > 0 || runs > 0 {
		return errf(http.StatusConflict, "TASK_NOT_DELETABLE", "已绑定 Issue / 已产生 run 的任务不可删除")
	}
	if _, err := s.DB.Exec(`DELETE FROM tasks WHERE id=?`, id); err != nil {
		return err
	}
	s.addSystemComment("requirement", reqID, fmt.Sprintf("%s 删除草稿任务「%s」(未绑定仓库;audit task.delete)。", s.actorName(), title))
	s.audit("task.delete", "task", id, map[string]any{"title": title})
	s.Hub.Publish("task.updated", map[string]any{"task_id": id, "requirement_id": reqID, "action": "deleted"})
	return nil
}

func (s *Service) ListTasksCompact() ([]model.TaskCompact, error) {
	rows, err := s.DB.Query(`SELECT t.id,t.title,t.requirement_id,r.title,t.status FROM tasks t JOIN requirements r ON r.id=t.requirement_id ORDER BY t.rowid DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type compactRow struct {
		t      model.TaskCompact
		stored string
	}
	var all []compactRow
	taskIDs := []string{}
	for rows.Next() {
		var r compactRow
		if err := rows.Scan(&r.t.ID, &r.t.Title, &r.t.RequirementID, &r.t.RequirementTitle, &r.stored); err == nil {
			all = append(all, r)
			taskIDs = append(taskIDs, r.t.ID)
		}
	}
	rows.Close()
	signals := s.taskSignalsBatch(taskIDs)
	out := make([]model.TaskCompact, 0, len(all))
	for _, r := range all {
		sig := signals[r.t.ID]
		status, _ := deriveStatusAndStage(r.stored, sig)
		r.t.Status = status
		out = append(out, r.t)
	}
	return out, nil
}

// ---------- bindings ----------
type BindingConfirmItem struct {
	TaskID        string   `json:"task_id"`
	RepositoryIDs []string `json:"repository_ids"`
}

type BindingConfirmResult struct {
	Bindings []model.BindingDetail `json:"bindings"`
	Comment  *model.Comment        `json:"comment,omitempty"`
}

type createdBinding struct {
	ID     string
	TaskID string
	RepoID string
}

func (s *Service) ConfirmBindings(reqID string, items []BindingConfirmItem) (BindingConfirmResult, error) {
	if _, err := s.GetRequirement(reqID); err != nil {
		return BindingConfirmResult{}, err
	}
	// Serialize confirmation and write the bindings in one transaction so two
	// concurrent clicks (or a stale second tab) can never create two bindings
	// — and therefore two Gitea issues — for the same task/repository.
	s.bindMu.Lock()
	defer s.bindMu.Unlock()
	tx, err := s.DB.Begin()
	if err != nil {
		return BindingConfirmResult{}, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	var planned []createdBinding
	seen := map[string]bool{}
	for _, it := range items {
		if it.TaskID == "" {
			continue
		}
		var taskReq string
		terr := tx.QueryRow(`SELECT requirement_id FROM tasks WHERE id=?`, it.TaskID).Scan(&taskReq)
		if terr != nil || taskReq != reqID {
			return BindingConfirmResult{}, errf(http.StatusBadRequest, "INVALID_TASK", "任务不存在或不属于该需求")
		}
		var boundCount int
		_ = tx.QueryRow(`SELECT count(*) FROM task_bindings WHERE task_id=?`, it.TaskID).Scan(&boundCount)
		for _, repoID := range it.RepositoryIDs {
			if _, rerr := s.getRepo(repoID); rerr != nil {
				return BindingConfirmResult{}, errf(http.StatusBadRequest, "INVALID_REPO", "仓库不存在")
			}
			var exists int
			_ = tx.QueryRow(`SELECT count(*) FROM task_bindings WHERE task_id=? AND repository_id=?`, it.TaskID, repoID).Scan(&exists)
			if exists > 0 {
				continue
			}
			if boundCount > 0 {
				return BindingConfirmResult{}, errf(http.StatusConflict, "TASK_BINDING_LOCKED", "任务已绑定仓库，绑定后不可更改；如需其他仓库请新建任务")
			}
			key := it.TaskID + "|" + repoID
			if seen[key] {
				continue
			}
			seen[key] = true
			planned = append(planned, createdBinding{TaskID: it.TaskID, RepoID: repoID})
		}
	}
	if len(planned) == 0 {
		return BindingConfirmResult{}, errf(http.StatusBadRequest, "NO_NEW_BINDINGS", "没有新的绑定需要创建")
	}
	created := make([]createdBinding, 0, len(planned))
	for i := range planned {
		id, ierr := s.nextIDTx(tx, "b")
		if ierr != nil {
			return BindingConfirmResult{}, ierr
		}
		_, ierr = tx.Exec(`INSERT INTO task_bindings(id,task_id,repository_id,issue_state,created_at) VALUES(?,?,?,?,?)`,
			id, planned[i].TaskID, planned[i].RepoID, model.IssueCreating, nowRFC())
		if ierr != nil {
			if strings.Contains(strings.ToLower(ierr.Error()), "unique") || strings.Contains(strings.ToLower(ierr.Error()), "constraint") {
				return BindingConfirmResult{}, errf(http.StatusConflict, "TASK_BINDING_LOCKED", "任务已绑定仓库，绑定后不可更改；如需其他仓库请新建任务")
			}
			return BindingConfirmResult{}, ierr
		}
		planned[i].ID = id
		created = append(created, planned[i])
	}
	if err := tx.Commit(); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") || strings.Contains(strings.ToLower(err.Error()), "constraint") {
			return BindingConfirmResult{}, errf(http.StatusConflict, "TASK_BINDING_LOCKED", "任务已绑定仓库，绑定后不可更改；如需其他仓库请新建任务")
		}
		return BindingConfirmResult{}, err
	}
	committed = true
	c := s.addSystemComment("requirement", reqID, fmt.Sprintf("已确认 %d 条任务×仓库绑定:正在 Gitea 中创建 Issue(issue_state=creating)...", len(created)))
	for _, cb := range created {
		s.Hub.Publish("binding.updated", map[string]any{"binding_id": cb.ID, "task_id": cb.TaskID, "requirement_id": reqID, "issue_state": model.IssueCreating})
		s.Hub.Publish("task.updated", map[string]any{"task_id": cb.TaskID, "requirement_id": reqID, "action": "binding_creating"})
	}
	s.audit("binding.confirm", "requirement", reqID, map[string]any{"count": len(created)})
	go s.completeIssueCreation(reqID, created, s.actorUsername())
	// return creating bindings
	res := BindingConfirmResult{Comment: &c}
	detail, _ := s.GetRequirement(reqID)
	for _, t := range detail.Tasks {
		for _, b := range t.Bindings {
			for _, cb := range created {
				if b.ID == cb.ID {
					res.Bindings = append(res.Bindings, b)
				}
			}
		}
	}
	if res.Bindings == nil {
		res.Bindings = []model.BindingDetail{}
	}
	return res, nil
}

func apiErrText(err error) string {
	if err == nil {
		return ""
	}
	if ae, ok := err.(*APIError); ok {
		return ae.Message
	}
	return err.Error()
}

func (s *Service) buildIssueBody(reqID, taskID, body, summary string) string {
	base := strings.TrimSpace(body)
	if base == "" {
		base = strings.TrimSpace(summary)
	}
	var reqTitle string
	_ = s.DB.QueryRow(`SELECT title FROM requirements WHERE id=?`, reqID).Scan(&reqTitle)
	parts := []string{}
	if base != "" {
		parts = append(parts, base)
	}
	meta := []string{}
	if reqTitle != "" {
		meta = append(meta, "需求: "+reqTitle+" ("+reqID+")")
	}
	if taskID != "" {
		meta = append(meta, "任务: "+taskID)
	}
	meta = append(meta, "由 Mini Workflow 创建")
	if reqID != "" && taskID != "" {
		meta = append(meta, taskIssueMarker(reqID, taskID))
	}
	if len(meta) > 0 {
		parts = append(parts, "---\n"+strings.Join(meta, "\n"))
	}
	return strings.Join(parts, "\n\n")
}

func taskIssueMarker(reqID, taskID string) string {
	return fmt.Sprintf("<!-- wb:req=%s wb:task=%s -->", reqID, taskID)
}

// issueMatchesTask recognizes an issue created by this workbench for the same
// requirement task, both with the hidden marker and with the legacy footer
// written before the marker existed. Reusing that issue makes issue creation
// idempotent: a re-confirmed binding (for example after a lost local row or a
// timeout whose response never arrived) attaches to the existing issue instead
// of opening a duplicate.
func issueMatchesTask(body, reqID, taskID string) bool {
	if strings.TrimSpace(reqID) == "" || strings.TrimSpace(taskID) == "" {
		return false
	}
	if strings.Contains(body, taskIssueMarker(reqID, taskID)) {
		return true
	}
	return strings.Contains(body, " ("+reqID+")") && strings.Contains(body, "\n任务: "+taskID+"\n")
}

// completeIssueCreation creates the real Gitea issues for newly confirmed task
// bindings and records success/failure on each binding. It is idempotent: an
// issue already carrying this task's marker in Gitea is reused, never recreated.
func (s *Service) completeIssueCreation(reqID string, created []createdBinding, actorUsername string) {
	s.issueMu.Lock()
	defer s.issueMu.Unlock()
	createdLabels := []string{}
	for _, cb := range created {
		var state string
		if err := s.DB.QueryRow(`SELECT issue_state FROM task_bindings WHERE id=?`, cb.ID).Scan(&state); err != nil || state != model.IssueCreating {
			continue
		}
		var title, body, summary, taskID string
		if err := s.DB.QueryRow(`SELECT t.id,t.title,t.body_md,t.summary FROM tasks t WHERE t.id=?`, cb.TaskID).Scan(&taskID, &title, &body, &summary); err != nil {
			continue
		}
		repo, rerr := s.getRepo(cb.RepoID)
		if rerr != nil {
			s.failBindingIssue(cb, reqID, "仓库不存在")
			continue
		}
		c, cerr := s.giteaForRepo(actorUsername, repo)
		if cerr != nil {
			s.failBindingIssue(cb, reqID, apiErrText(cerr))
			continue
		}
		owner, name, serr := splitRepoFullName(repo.FullName)
		if serr != nil {
			s.failBindingIssue(cb, reqID, apiErrText(serr))
			continue
		}
		existing, lerr := c.listIssues(owner, name)
		if lerr != nil {
			s.failBindingIssue(cb, reqID, apiErrText(giteaToAPIError(lerr)))
			continue
		}
		var issue giteaIssue
		found := false
		for _, iss := range existing {
			if issueMatchesTask(iss.Body, reqID, taskID) {
				issue = iss
				found = true
				break
			}
		}
		if !found {
			issueBody := s.buildIssueBody(reqID, taskID, body, summary)
			var ierr error
			issue, ierr = c.createIssue(owner, name, title, issueBody)
			if ierr != nil {
				s.failBindingIssue(cb, reqID, apiErrText(giteaToAPIError(ierr)))
				continue
			}
		}
		issueState := model.IssueOpen
		if strings.EqualFold(strings.TrimSpace(issue.State), "closed") {
			issueState = model.IssueClosed
		}
		_, _ = s.DB.Exec(`UPDATE task_bindings SET issue_number=?, issue_external_id=?, issue_state=?, issue_created_at=?, issue_sync_error='' WHERE id=?`,
			issue.Number, fmt.Sprintf("%d", issue.ID), issueState, nowRFC(), cb.ID)
		createdLabels = append(createdLabels, fmt.Sprintf("%s#%d", repo.Name, issue.Number))
		s.Hub.Publish("binding.updated", map[string]any{"binding_id": cb.ID, "task_id": cb.TaskID, "requirement_id": reqID, "issue_state": issueState, "issue_number": issue.Number})
		s.Hub.Publish("task.updated", map[string]any{"task_id": cb.TaskID, "requirement_id": reqID, "action": "issue_created"})
	}
	if len(createdLabels) > 0 {
		s.addSystemComment("requirement", reqID, fmt.Sprintf("已在 Gitea 创建/关联 Issue:%s。", strings.Join(createdLabels, "、")))
		s.addNotification("run_finished", fmt.Sprintf("已创建 %d 个 Issue:%s", len(createdLabels), strings.Join(createdLabels, "、")), "/requirements/"+reqID)
		s.Hub.Publish("requirement.updated", map[string]any{"requirement_id": reqID})
	}
}

func (s *Service) failBindingIssue(cb createdBinding, reqID, msg string) {
	_, _ = s.DB.Exec(`UPDATE task_bindings SET issue_state=?, issue_sync_error=? WHERE id=?`, model.IssueFailed, msg, cb.ID)
	s.Hub.Publish("binding.updated", map[string]any{"binding_id": cb.ID, "task_id": cb.TaskID, "requirement_id": reqID, "issue_state": model.IssueFailed, "issue_sync_error": msg})
	s.Hub.Publish("task.updated", map[string]any{"task_id": cb.TaskID, "requirement_id": reqID, "action": "issue_failed"})
}

func (s *Service) SyncTaskIssues(taskID string) (TaskResult, error) {
	task, err := s.GetTask(taskID)
	if err != nil {
		return TaskResult{}, err
	}
	var failed []createdBinding
	s.bindMu.Lock()
	for _, b := range task.Bindings {
		if b.IssueState != model.IssueFailed {
			continue
		}
		// Conditional claim: only one concurrent retry may flip failed->creating.
		res, uerr := s.DB.Exec(`UPDATE task_bindings SET issue_state=?, issue_sync_error='' WHERE id=? AND issue_state=?`, model.IssueCreating, b.ID, model.IssueFailed)
		if uerr != nil {
			continue
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue
		}
		failed = append(failed, createdBinding{ID: b.ID, TaskID: taskID, RepoID: b.RepositoryID})
	}
	s.bindMu.Unlock()
	if len(failed) == 0 {
		return TaskResult{}, errf(http.StatusConflict, "NO_FAILED_BINDINGS", "没有需要重试的 Issue")
	}
	c := s.addSystemComment("requirement", task.RequirementID, "重试同步 Issue(issue_state=failed -> creating,重新调用 Gitea CreateIssue)...")
	go s.completeIssueCreation(task.RequirementID, failed, s.actorUsername())
	s.Hub.Publish("task.updated", map[string]any{"task_id": taskID, "requirement_id": task.RequirementID, "action": "issue_sync_retry"})
	cur, _ := s.GetTask(taskID)
	return TaskResult{Task: cur, Comment: &c}, nil
}

// ---------- comments ----------
type CommentQuery struct {
	RequirementID string
	ScopeType     string
	ScopeID       string
	Limit         int
	BeforeID      string
	AfterID       string
}

type CommentPage struct {
	Items         []model.Comment `json:"items"`
	NextCursor    string          `json:"next_cursor,omitempty"`
	HasMore       bool            `json:"has_more"`
	NewerCursor   string          `json:"newer_cursor,omitempty"`
	HasMoreNewer  bool            `json:"has_more_newer"`
	Total         int             `json:"total"`
	ActivityCount int             `json:"activity_count"`
}

type CommentCreateResult struct {
	Comment            model.Comment  `json:"comment"`
	Run                *model.Run     `json:"run,omitempty"`
	PlaceholderComment *model.Comment `json:"placeholder_comment,omitempty"`
}

func commentExcerpt(payload map[string]any) string {
	if payload == nil {
		return ""
	}
	if b, ok := payload["body"].(string); ok && b != "" {
		return truncateRunes(strings.Join(strings.Fields(b), " "), 54)
	}
	if t, _ := payload["type"].(string); t != "" {
		return "(结构化内容)"
	}
	return ""
}

func (s *Service) ListComments(q CommentQuery) ([]model.Comment, error) {
	page, err := s.ListCommentsPage(q)
	if err != nil {
		return nil, err
	}
	return page.Items, nil
}

func (s *Service) ListCommentsPage(q CommentQuery) (CommentPage, error) {
	if q.BeforeID != "" && q.AfterID != "" {
		return CommentPage{}, errf(http.StatusBadRequest, "INVALID_CURSOR", "before 和 after 不能同时使用")
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 200
	}
	if limit > 500 {
		limit = 500
	}
	baseWhere := `WHERE scope_type=? AND scope_id=?`
	baseArgs := []any{q.ScopeType, q.ScopeID}
	if q.RequirementID != "" {
		baseWhere = `WHERE ((scope_type='requirement' AND scope_id=?) OR (scope_type='task' AND scope_id IN (SELECT id FROM tasks WHERE requirement_id=?)))`
		baseArgs = []any{q.RequirementID, q.RequirementID}
	}
	page := CommentPage{}
	if err := s.DB.QueryRow(`SELECT count(*), COALESCE(SUM(CASE WHEN author_type='system' THEN 1 ELSE 0 END),0) FROM comments `+baseWhere, baseArgs...).Scan(&page.Total, &page.ActivityCount); err != nil {
		return CommentPage{}, err
	}
	query := `SELECT id,scope_type,scope_id,author_type,author_key,author_name,author_bot,state,run_id,reply_to_id,payload,created_at FROM comments ` + baseWhere
	args := append([]any{}, baseArgs...)
	ascending := false
	switch {
	case q.AfterID != "":
		query += ` AND rowid > COALESCE((SELECT rowid FROM comments WHERE id=?), 0)`
		args = append(args, q.AfterID)
		query += ` ORDER BY rowid ASC LIMIT ?`
		ascending = true
	case q.BeforeID != "":
		query += ` AND rowid < COALESCE((SELECT rowid FROM comments WHERE id=?), 9223372036854775807)`
		args = append(args, q.BeforeID)
		query += ` ORDER BY rowid DESC LIMIT ?`
	default:
		query += ` ORDER BY rowid DESC LIMIT ?`
	}
	args = append(args, limit+1)
	rows, err := s.DB.Query(query, args...)
	if err != nil {
		return CommentPage{}, err
	}
	comments := []model.Comment{}
	for rows.Next() {
		var c model.Comment
		var authorType, authorKey, authorName, authorBot, state, runID, replyToID, payload, created string
		if err := rows.Scan(&c.ID, &c.ScopeType, &c.ScopeID, &authorType, &authorKey, &authorName, &authorBot, &state, &runID, &replyToID, &payload, &created); err != nil {
			rows.Close()
			return CommentPage{}, err
		}
		c.Author = model.CommentAuthor{Type: authorType, Key: authorKey, Name: authorName, Bot: authorBot, IsBot: authorType == "assistant"}
		if authorType == "human" && c.Author.Username == "" {
			c.Author.Username = authorName
		}
		c.State = state
		c.RunID = runID
		c.ReplyToID = replyToID
		c.CreatedAt = created
		_ = json.Unmarshal([]byte(payload), &c.Payload)
		if c.Payload == nil {
			c.Payload = map[string]any{}
		}
		comments = append(comments, c)
	}
	rows.Close()
	hasMore := false
	if ascending {
		if len(comments) > limit {
			page.HasMoreNewer = true
			comments = comments[:limit]
		}
	} else {
		hasMore = len(comments) > limit
		if hasMore {
			comments = comments[:limit]
		}
		// reverse DESC -> chronological ASC
		for i, j := 0, len(comments)-1; i < j; i, j = i+1, j-1 {
			comments[i], comments[j] = comments[j], comments[i]
		}
	}
	page.HasMore = hasMore
	if hasMore && len(comments) > 0 {
		page.NextCursor = comments[0].ID
	}
	if len(comments) > 0 {
		page.NewerCursor = comments[len(comments)-1].ID
	}
	byID := map[string]model.Comment{}
	repliesByTarget := map[string][]model.ReplyRef{}
	for _, c := range comments {
		byID[c.ID] = c
		if c.ReplyToID != "" {
			repliesByTarget[c.ReplyToID] = append(repliesByTarget[c.ReplyToID], model.ReplyRef{ID: c.ID, AuthorName: c.Author.Name, AuthorType: c.Author.Type})
		}
	}
	taskIDSet := map[string]bool{}
	runIDSet := map[string]bool{}
	for _, c := range comments {
		if c.RunID != "" {
			runIDSet[c.RunID] = true
		}
		if t, _ := c.Payload["type"].(string); t == "decomposition" {
			if raw, ok := c.Payload["tasks"].([]any); ok {
				for _, item := range raw {
					if m, ok := item.(map[string]any); ok {
						id, _ := m["task_id"].(string)
						if id == "" {
							id, _ = m["id"].(string)
						}
						if id != "" {
							taskIDSet[id] = true
						}
					}
				}
			}
		}
	}
	taskIDs := make([]string, 0, len(taskIDSet))
	for id := range taskIDSet {
		taskIDs = append(taskIDs, id)
	}
	runIDs := make([]string, 0, len(runIDSet))
	for id := range runIDSet {
		runIDs = append(runIDs, id)
	}
	taskBasics := s.taskBasicsBatch(taskIDs)
	var qinfo map[string]queueInfo
	if hasQueuedRun(comments) {
		qinfo = s.queueSnapshot()
	}
	runSummaries := s.runSummariesBatch(runIDs, qinfo)
	for i := range comments {
		c := &comments[i]
		if c.ReplyToID != "" {
			if t, ok := byID[c.ReplyToID]; ok {
				c.ReplyTo = &model.ReplySnapshot{ID: t.ID, AuthorName: t.Author.Name, Excerpt: commentExcerpt(t.Payload), CreatedAt: t.CreatedAt}
			} else if t, err := s.loadComment(c.ReplyToID); err == nil {
				c.ReplyTo = &model.ReplySnapshot{ID: t.ID, AuthorName: t.Author.Name, Excerpt: commentExcerpt(t.Payload), CreatedAt: t.CreatedAt}
			}
		}
		c.Replies = repliesByTarget[c.ID]
		if t, _ := c.Payload["type"].(string); t == "decomposition" {
			s.applyCommentTaskBasics(c, taskBasics)
		}
		if c.RunID != "" {
			c.RunSummary = runSummaries[c.RunID]
		}
	}
	if comments == nil {
		comments = []model.Comment{}
	}
	page.Items = comments
	return page, nil
}

type commentTaskBasic struct {
	title, summary, source string
	humanEdited            bool
}

func (s *Service) taskBasicsBatch(ids []string) map[string]commentTaskBasic {
	out := map[string]commentTaskBasic{}
	if len(ids) == 0 {
		return out
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := s.DB.Query(`SELECT id,title,summary,source,human_edited FROM tasks WHERE id IN (`+sqlPlaceholders(len(ids))+`)`, args...)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var b commentTaskBasic
		var edited int
		if rows.Scan(&id, &b.title, &b.summary, &b.source, &edited) == nil {
			b.humanEdited = edited != 0
			out[id] = b
		}
	}
	return out
}

func (s *Service) applyCommentTaskBasics(c *model.Comment, basics map[string]commentTaskBasic) {
	raw, ok := c.Payload["tasks"].([]any)
	if !ok {
		return
	}
	live := []map[string]any{}
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id, _ := m["task_id"].(string)
		if id == "" {
			id, _ = m["id"].(string)
		}
		if id == "" {
			continue
		}
		b, ok := basics[id]
		if !ok {
			continue
		}
		m["task_id"] = id
		m["id"] = id
		m["title"] = b.title
		m["summary"] = b.summary
		m["source"] = b.source
		m["human_edited"] = b.humanEdited
		live = append(live, m)
	}
	c.Payload["tasks"] = live
}

func (s *Service) enrichCommentPayload(c *model.Comment) {
	t, _ := c.Payload["type"].(string)
	if t != "decomposition" {
		return
	}
	raw, ok := c.Payload["tasks"].([]any)
	if !ok {
		return
	}
	ids := []string{}
	for _, item := range raw {
		if m, ok := item.(map[string]any); ok {
			id, _ := m["task_id"].(string)
			if id == "" {
				id, _ = m["id"].(string)
			}
			if id != "" {
				ids = append(ids, id)
			}
		}
	}
	s.applyCommentTaskBasics(c, s.taskBasicsBatch(ids))
}

func (s *Service) getCommentByRun(runID string) *model.Comment {
	rows, err := s.DB.Query(`SELECT id,scope_type,scope_id,author_type,author_key,author_name,author_bot,state,run_id,reply_to_id,payload,created_at FROM comments WHERE run_id=? AND payload LIKE '%"type":"stream"%' LIMIT 1`, runID)
	_ = rows
	_ = err
	return nil
}

func (s *Service) loadComment(id string) (*model.Comment, error) {
	var c model.Comment
	var authorType, authorKey, authorName, authorBot, state, runID, replyToID, payload, created string
	err := s.DB.QueryRow(`SELECT id,scope_type,scope_id,author_type,author_key,author_name,author_bot,state,run_id,reply_to_id,payload,created_at FROM comments WHERE id=?`, id).
		Scan(&c.ID, &c.ScopeType, &c.ScopeID, &authorType, &authorKey, &authorName, &authorBot, &state, &runID, &replyToID, &payload, &created)
	if err != nil {
		return nil, err
	}
	c.Author = model.CommentAuthor{Type: authorType, Key: authorKey, Name: authorName, Bot: authorBot, IsBot: authorType == "assistant"}
	c.State = state
	c.RunID = runID
	c.ReplyToID = replyToID
	c.CreatedAt = created
	_ = json.Unmarshal([]byte(payload), &c.Payload)
	return &c, nil
}

var repoParamRe = regexp.MustCompile(`(?:repo|仓库)\s*[=:：]\s*([A-Za-z0-9_\-./]+)`)

func (s *Service) CreateComment(scopeType, scopeID, bodyMD, replyToID string) (CommentCreateResult, error) {
	bodyMD = strings.TrimSpace(bodyMD)
	if bodyMD == "" {
		return CommentCreateResult{}, errf(http.StatusBadRequest, "EMPTY_COMMENT", "请输入评论内容")
	}
	if utf8.RuneCountInString(bodyMD) > 4000 {
		return CommentCreateResult{}, errf(http.StatusBadRequest, "COMMENT_TOO_LONG", "评论不超过 4000 字")
	}
	// validate scope exists
	switch scopeType {
	case "requirement":
		if _, err := s.GetRequirement(scopeID); err != nil {
			return CommentCreateResult{}, err
		}
	case "task":
		if _, err := s.GetTask(scopeID); err != nil {
			return CommentCreateResult{}, err
		}
	case "pull_request":
		var n int
		_ = s.DB.QueryRow(`SELECT count(*) FROM pull_requests WHERE id=?`, scopeID).Scan(&n)
		if n == 0 {
			return CommentCreateResult{}, errf(http.StatusNotFound, "PR_NOT_FOUND", "PR 不存在")
		}
	default:
		return CommentCreateResult{}, errf(http.StatusBadRequest, "INVALID_SCOPE", "无效的评论 scope")
	}
	if replyToID != "" {
		var n int
		if err := s.DB.QueryRow(`SELECT count(*) FROM comments WHERE id=? AND scope_type=? AND scope_id=?`, replyToID, scopeType, scopeID).Scan(&n); err != nil || n == 0 {
			return CommentCreateResult{}, errf(http.StatusBadRequest, "REPLY_TARGET_INVALID", "回复的评论不存在或不属于当前对话")
		}
	}
	u := s.currentUser()
	c := model.Comment{
		ID: s.nextID("c"), ScopeType: scopeType, ScopeID: scopeID,
		Author:    model.CommentAuthor{Type: "human", Username: u.Username, Name: u.DisplayName},
		ReplyToID: replyToID,
		Payload:   map[string]any{"version": 1, "type": "text", "body": bodyMD},
		CreatedAt: nowRFC(),
	}
	s.insertComment(c)
	s.Hub.Publish("comment.created", map[string]any{
		"comment_id": c.ID, "scope_type": scopeType, "scope_id": scopeID,
		"requirement_id": s.requirementIDForScope(scopeType, scopeID),
	})
	res := CommentCreateResult{Comment: c}
	lower := strings.ToLower(bodyMD)
	switch scopeType {
	case "requirement":
		if strings.Contains(bodyMD, "需求助手") || strings.Contains(lower, "bot-requirement") || strings.Contains(lower, "/decompose") {
			tasks, _ := s.tasksForRequirement(scopeID)
			if len(tasks) > 0 {
				g := s.addAssistantText(scopeType, scopeID, "req", "该需求已有任务,本轮不重复创建。请在任务卡片中编辑 / 删除草稿任务、手动新增任务,或调整仓库绑定。", c.ID)
				_ = g
				return res, nil
			}
			run, placeholder, err := s.enqueueRun(enqueueOpts{
				Kind: model.RunKindDecompose, RequirementID: scopeID, TriggerCommentID: c.ID,
				Summary: "需求拆解", ScopeType: scopeType, ScopeID: scopeID, ReplyTo: c.ID,
			})
			if err != nil {
				g := s.addAssistantText(scopeType, scopeID, "req", "需求助手已在执行中,请等待本轮拆解完成。", c.ID)
				_ = g
				return res, nil
			}
			res.Run = &run
			res.PlaceholderComment = placeholder
		} else if strings.Contains(bodyMD, "开发助手") || strings.Contains(lower, "bot-dev") {
			s.addAssistantText(scopeType, scopeID, "dev", "请在任务卡片选择绑定仓库后再派发 @开发助手;需求页时间线会聚合展示任务 scope 的 run。", c.ID)
		} else if strings.Contains(bodyMD, "评审助手") || strings.Contains(lower, "bot-review") {
			s.addAssistantText(scopeType, scopeID, "review", "请在具体 PR 页面 @评审助手 发起评审(review_result 需绑定 PR 与 head_sha)。", c.ID)
		} else if strings.Contains(bodyMD, "运维助手") || strings.Contains(lower, "bot-ops") {
			s.addAssistantText(scopeType, scopeID, "ops", "请在 PR 页面 @运维助手 诊断 CI 失败。", c.ID)
		}
	case "task":
		if strings.Contains(bodyMD, "开发助手") || strings.Contains(lower, "bot-dev") {
			task, err := s.GetTask(scopeID)
			if err != nil {
				return res, err
			}
			var chosen *model.BindingDetail
			m := repoParamRe.FindStringSubmatch(bodyMD)
			if len(m) > 1 {
				param := m[1]
				for i := range task.Bindings {
					b := &task.Bindings[i]
					if b.RepositoryID == param || b.RepositoryName == param || b.FullName == param {
						chosen = b
						break
					}
				}
			} else if len(task.Bindings) == 1 {
				chosen = &task.Bindings[0]
			}
			if chosen == nil {
				s.addAssistantText(scopeType, scopeID, "dev", "请指定仓库(例如 `repo=repo-api`)或使用任务卡片的「派发 @开发助手」。", c.ID)
				return res, nil
			}
			if isContinuePRInstruction(bodyMD) {
				run, placeholder, cerr := s.DispatchContinuePRFromTask(scopeID, chosen.RepositoryID, bodyMD, c.ID)
				if cerr != nil {
					var ae *APIError
					if ok := asAPIError(cerr, &ae); ok {
						s.addAssistantText(scopeType, scopeID, "dev", ae.Message, c.ID)
						return res, nil
					}
					return res, cerr
				}
				res.Run = &run
				res.PlaceholderComment = placeholder
				return res, nil
			}
			if chosen.IssueState != model.IssueOpen {
				s.addAssistantText(scopeType, scopeID, "dev", "Issue 尚未创建完成或已关闭,当前不能派发。", c.ID)
				return res, nil
			}
			run, placeholder, err := s.DispatchImplement(scopeType, scopeID, task, chosen.RepositoryID, &c, bodyMD, 0)
			if err != nil {
				var ae *APIError
				if ok := asAPIError(err, &ae); ok {
					s.addAssistantText(scopeType, scopeID, "dev", ae.Message, c.ID)
					return res, nil
				}
				return res, err
			}
			res.Run = &run
			res.PlaceholderComment = placeholder
		}
	case "pull_request":
		if strings.Contains(bodyMD, "评审助手") || strings.Contains(lower, "bot-review") {
			run, placeholder, err := s.enqueueRun(enqueueOpts{
				Kind: model.RunKindReview, PullRequestID: scopeID, TriggerCommentID: c.ID,
				Summary: "PR 评审", ScopeType: scopeType, ScopeID: scopeID, ReplyTo: c.ID,
			})
			if err != nil {
				s.addAssistantText(scopeType, scopeID, "review", err.(*APIError).Message, c.ID)
				return res, nil
			}
			res.Run = &run
			res.PlaceholderComment = placeholder
		} else if strings.Contains(bodyMD, "运维助手") || strings.Contains(lower, "bot-ops") {
			run, placeholder, err := s.enqueueRun(enqueueOpts{
				Kind: model.RunKindDiagnose, PullRequestID: scopeID, TriggerCommentID: c.ID,
				Summary: "CI 诊断", ScopeType: scopeType, ScopeID: scopeID, ReplyTo: c.ID,
			})
			if err != nil {
				s.addAssistantText(scopeType, scopeID, "ops", err.(*APIError).Message, c.ID)
				return res, nil
			}
			res.Run = &run
			res.PlaceholderComment = placeholder
		} else if strings.Contains(bodyMD, "开发助手") || strings.Contains(lower, "bot-dev") {
			if isContinuePRInstruction(bodyMD) {
				base, berr := s.loadPRBase(scopeID)
				if berr != nil {
					return res, berr
				}
				run, placeholder, cerr := s.enqueueContinuePR(base, bodyMD, "pull_request", scopeID, c.ID)
				if cerr != nil {
					var ae *APIError
					if ok := asAPIError(cerr, &ae); ok {
						s.addAssistantText(scopeType, scopeID, "dev", ae.Message, c.ID)
						return res, nil
					}
					return res, cerr
				}
				res.Run = &run
				res.PlaceholderComment = placeholder
				return res, nil
			}
			s.addAssistantText(scopeType, scopeID, "dev", "PR 上的修改请使用「接受审查建议修复」或 `@开发助手 continue_pr <修改指令>` 继续修改当前 PR。", c.ID)
		}
	}
	return res, nil
}

func (s *Service) addAssistantText(scopeType, scopeID, assistantKey, body, replyToID string) model.Comment {
	key := assistantKey
	c := model.Comment{
		ID: s.nextID("c"), ScopeType: scopeType, ScopeID: scopeID,
		Author:    model.CommentAuthor{Type: "assistant", Key: key, Name: assistantName(key), Bot: assistantBot(key), IsBot: true},
		ReplyToID: replyToID,
		Payload:   map[string]any{"version": 1, "type": "text", "body": body},
		CreatedAt: nowRFC(),
	}
	s.insertComment(c)
	s.Hub.Publish("comment.created", map[string]any{
		"comment_id": c.ID, "scope_type": scopeType, "scope_id": scopeID,
		"requirement_id": s.requirementIDForScope(scopeType, scopeID),
	})
	return c
}

func asAPIError(err error, out **APIError) bool {
	if ae, ok := err.(*APIError); ok {
		*out = ae
		return true
	}
	return false
}
