package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"mini-workflow/internal/model"
)

type enqueueOpts struct {
	Kind             string
	Mode             string
	RequirementID    string
	TaskID           string
	RepositoryID     string
	Branch           string
	PullRequestID    string
	Requester        string
	TriggerCommentID string
	Summary          string
	ScopeType        string
	ScopeID          string
	ReplyTo          string
	FindingIDs       []string
	Instruction      string
	TestTimeoutSec   int
}

func (s *Service) needsSandboxForKind(kind string) bool {
	if kind == model.RunKindImplement {
		return true
	}
	// Containerized DSH requirement decomposition consumes a sandbox slot;
	// the LLM/heuristic fallback path does not.
	return kind == model.RunKindDecompose && s.dshEnabled()
}

func (s *Service) activeRunExists(kind, mode, requirementID, taskID, repoID, prID string) bool {
	var q string
	var args []any
	switch {
	case kind == model.RunKindDecompose:
		q = `SELECT count(*) FROM agent_runs WHERE status IN ('queued','running') AND kind='decompose' AND requirement_id=?`
		args = []any{requirementID}
	case kind == model.RunKindRepoIndex:
		q = `SELECT count(*) FROM agent_runs WHERE status IN ('queued','running') AND kind='repo_index' AND repository_id=?`
		args = []any{repoID}
	case kind == model.RunKindReview:
		q = `SELECT count(*) FROM agent_runs WHERE status IN ('queued','running') AND kind='review' AND pull_request_id=?`
		args = []any{prID}
	case kind == model.RunKindDiagnose:
		q = `SELECT count(*) FROM agent_runs WHERE status IN ('queued','running') AND kind='diagnose' AND pull_request_id=?`
		args = []any{prID}
	case kind == model.RunKindImplement && (mode == model.RunModeFixFinding || mode == model.RunModeContinuePR):
		q = `SELECT count(*) FROM agent_runs WHERE status IN ('queued','running') AND kind='implement' AND mode IN ('fix_findings','continue_pr') AND pull_request_id=?`
		args = []any{prID}
	default:
		q = `SELECT count(*) FROM agent_runs WHERE status IN ('queued','running') AND kind='implement' AND mode IN ('normal','continue_pr') AND task_id=? AND repository_id=?`
		args = []any{taskID, repoID}
	}
	var n int
	_ = s.DB.QueryRow(q, args...).Scan(&n)
	return n > 0
}

func activeRunConflictError(kind, mode string) *APIError {
	switch {
	case kind == model.RunKindDecompose:
		return errf(http.StatusConflict, "DECOMPOSE_ACTIVE", "需求助手正在拆解中(同一需求同时只允许一个拆解 run)")
	case kind == model.RunKindReview:
		return errf(http.StatusConflict, "REVIEW_ACTIVE", "评审助手正在评审中")
	case kind == model.RunKindDiagnose:
		return errf(http.StatusConflict, "DIAGNOSE_ACTIVE", "运维助手正在诊断中")
	case kind == model.RunKindImplement && mode == model.RunModeFixFinding:
		return errf(http.StatusConflict, "FIX_FINDINGS_ACTIVE", "该 PR 已有进行中的修复运行")
	case kind == model.RunKindImplement && mode == model.RunModeContinuePR:
		return errf(http.StatusConflict, "CONTINUE_PR_ACTIVE", "该 PR 已有进行中的继续修改或修复运行")
	default:
		return errf(http.StatusConflict, "ACTIVE_RUN_EXISTS", "同一目标同时只允许一个活跃 run,请等待当前 run 完成")
	}
}

func insertCommentTx(tx *sql.Tx, c model.Comment) error {
	_, err := tx.Exec(`INSERT INTO comments(id,scope_type,scope_id,author_type,author_key,author_name,author_bot,state,run_id,reply_to_id,payload,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		c.ID, c.ScopeType, c.ScopeID, c.Author.Type, c.Author.Key, c.Author.Name, c.Author.Bot, c.State, c.RunID, c.ReplyToID, jstr(c.Payload), c.CreatedAt, c.UpdatedAt)
	return err
}

func (s *Service) enqueueRun(opts enqueueOpts) (model.Run, *model.Comment, error) {
	if opts.Mode == "" {
		opts.Mode = model.RunModeNormal
	}
	if opts.RequirementID == "" && opts.TaskID != "" {
		_ = s.DB.QueryRow(`SELECT requirement_id FROM tasks WHERE id=?`, opts.TaskID).Scan(&opts.RequirementID)
	}
	if strings.TrimSpace(opts.Requester) == "" {
		opts.Requester = s.actorUsername()
	}
	if strings.TrimSpace(opts.Requester) == "" {
		return model.Run{}, nil, errf(http.StatusUnauthorized, "REQUESTER_REQUIRED", "无法确定操作者,请重新登录后重试")
	}
	if s.activeRunExists(opts.Kind, opts.Mode, opts.RequirementID, opts.TaskID, opts.RepositoryID, opts.PullRequestID) {
		return model.Run{}, nil, activeRunConflictError(opts.Kind, opts.Mode)
	}
	isIndex := opts.Kind == model.RunKindRepoIndex
	key := assistantKeyForKind(opts.Kind)
	ms := milestones(opts.Kind, opts.Mode)
	total := len(ms)
	now := nowRFC()
	meta := map[string]any{}
	if opts.Summary != "" {
		meta["summary"] = opts.Summary
	}
	if opts.Branch != "" {
		meta["branch"] = opts.Branch
	}
	if len(opts.FindingIDs) > 0 {
		meta["finding_ids"] = opts.FindingIDs
	}
	if strings.TrimSpace(opts.Instruction) != "" {
		meta["instruction"] = truncateRunes(strings.TrimSpace(opts.Instruction), 4000)
	}
	if opts.Kind == model.RunKindImplement {
		plan, terr := s.resolveTestTimeoutForEnqueue(opts)
		if terr != nil {
			return model.Run{}, nil, terr
		}
		meta["test_timeout_sec"] = plan.Seconds
		meta["test_timeout_source"] = plan.Source
	}
	scopeType, scopeID := opts.ScopeType, opts.ScopeID
	if !isIndex && scopeType == "" {
		switch {
		case opts.PullRequestID != "":
			scopeType, scopeID = "pull_request", opts.PullRequestID
		case opts.TaskID != "":
			scopeType, scopeID = "task", opts.TaskID
		default:
			scopeType, scopeID = "requirement", opts.RequirementID
		}
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return model.Run{}, nil, err
	}
	defer tx.Rollback()
	runID, err := s.nextIDTx(tx, "run")
	if err != nil {
		return model.Run{}, nil, err
	}
	var c model.Comment
	placeholderID := ""
	if !isIndex {
		c = model.Comment{
			ScopeType: scopeType, ScopeID: scopeID,
			Author: model.CommentAuthor{Type: "assistant", Key: key, Name: assistantName(key), Bot: assistantBot(key), IsBot: true},
			State:  "queued", RunID: runID, ReplyToID: opts.ReplyTo, Payload: s.streamPayload(opts.Kind, opts.Mode, ms, "queued", "prepare", 0, ""), CreatedAt: now, UpdatedAt: now,
		}
		cid, idErr := s.nextIDTx(tx, "c")
		if idErr != nil {
			return model.Run{}, nil, idErr
		}
		c.ID = cid
		placeholderID = cid
	}
	_, err = tx.Exec(`INSERT INTO agent_runs(id,kind,mode,assistant_key,requester,status,phase,needs_sandbox,worker_id,trigger_comment_id,placeholder_comment_id,requirement_id,task_id,repository_id,pull_request_id,step_count,max_steps_snapshot,latest_step,created_at,queued_at,meta)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,0,?,?,?,?,?)`,
		runID, opts.Kind, opts.Mode, key, opts.Requester, model.RunQueued, "prepare", b2i(s.needsSandboxForKind(opts.Kind)),
		"", opts.TriggerCommentID, placeholderID, opts.RequirementID, opts.TaskID, opts.RepositoryID, opts.PullRequestID, total, "", now, now, jstr(meta))
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return model.Run{}, nil, activeRunConflictError(opts.Kind, opts.Mode)
		}
		return model.Run{}, nil, err
	}
	if !isIndex {
		if err := insertCommentTx(tx, c); err != nil {
			return model.Run{}, nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return model.Run{}, nil, activeRunConflictError(opts.Kind, opts.Mode)
		}
		return model.Run{}, nil, err
	}
	if opts.Kind == model.RunKindDecompose {
		s.ensureRequirementRepoIndex(opts.RequirementID, opts.Requester)
	}
	if isIndex {
		run, lerr := s.loadRun(runID, nil, 0)
		if lerr != nil {
			return model.Run{}, nil, lerr
		}
		s.Hub.Publish("run.updated", map[string]any{"run_id": runID, "status": model.RunQueued, "kind": opts.Kind, "mode": opts.Mode, "repository_id": opts.RepositoryID})
		s.Wake()
		return run, nil, nil
	}
	s.Hub.Publish("comment.created", map[string]any{
		"comment_id": c.ID, "scope_type": c.ScopeType, "scope_id": c.ScopeID,
		"requirement_id": s.requirementIDForScope(c.ScopeType, c.ScopeID),
	})
	run, lerr := s.loadRun(runID, nil, 0)
	if lerr != nil {
		return model.Run{}, nil, lerr
	}
	run.CommentID = c.ID
	emitData := map[string]any{
		"run_id": runID, "status": model.RunQueued, "kind": opts.Kind, "mode": opts.Mode,
		"requirement_id": opts.RequirementID, "task_id": opts.TaskID, "repository_id": opts.RepositoryID,
		"pull_request_id": opts.PullRequestID, "comment_id": c.ID,
	}
	s.Hub.Publish("run.updated", emitData)
	if opts.TaskID != "" {
		s.Hub.Publish("task.updated", map[string]any{"task_id": opts.TaskID, "requirement_id": opts.RequirementID, "action": "run_queued"})
	}
	if opts.RequirementID != "" {
		s.Hub.Publish("requirement.updated", map[string]any{"requirement_id": opts.RequirementID})
	}
	s.Wake()
	return run, &c, nil
}

func (s *Service) streamPayload(kind, mode string, ms []string, state, phase string, stepIndex int, latest string) map[string]any {
	steps := make([]map[string]any, 0, len(ms))
	for i, label := range ms {
		st := "pending"
		if i < stepIndex {
			st = "done"
		} else if i == stepIndex && state == "running" {
			st = "active"
		}
		steps = append(steps, map[string]any{"key": fmt.Sprintf("step-%d", i+1), "label": label, "state": st})
	}
	return map[string]any{
		"version": 1, "type": "stream", "state": state, "run_kind": kind, "run_mode": mode,
		"phase": phase, "step_index": stepIndex, "step_total": len(ms), "latest_step": latest,
		"steps": steps,
	}
}

// DispatchImplement is the shared use-case for task quick-dispatch and task-scope @dev parsing.
func (s *Service) DispatchImplement(scopeType, scopeID string, task model.Task, repoID string, trigger *model.Comment, commentText string, testTimeoutSec int) (model.Run, *model.Comment, error) {
	var binding *model.BindingDetail
	for i := range task.Bindings {
		if task.Bindings[i].RepositoryID == repoID {
			b := task.Bindings[i]
			binding = &b
			break
		}
	}
	if binding == nil {
		return model.Run{}, nil, errf(http.StatusConflict, "ISSUE_REQUIRED", "该任务尚未绑定此仓库,请先创建 Issue")
	}
	switch binding.IssueState {
	case model.IssueCreating:
		return model.Run{}, nil, errf(http.StatusConflict, "ISSUE_CREATING", "Issue 正在创建中(issue_state=creating),请稍候再派发")
	case model.IssueFailed:
		return model.Run{}, nil, errf(http.StatusConflict, "ISSUE_FAILED", "Issue 创建失败,请先在任务卡片重试同步")
	case model.IssueClosed:
		return model.Run{}, nil, errf(http.StatusConflict, "ISSUE_CLOSED", "关联 Issue 已关闭,不能继续派发")
	}
	// open PR guard
	var prID string
	var prNo int
	err := s.DB.QueryRow(`SELECT id,number FROM pull_requests WHERE task_id=? AND repository_id=? AND state='open' ORDER BY rowid DESC LIMIT 1`, task.ID, repoID).Scan(&prID, &prNo)
	if err == nil {
		return model.Run{}, nil, errf(http.StatusConflict, "OPEN_PR_EXISTS", fmt.Sprintf("该任务已有进行中的 PR #%d,请在 PR 页继续修改/接受建议与评审", prNo), map[string]any{"pr_id": prID, "pr_number": prNo})
	}
	if s.activeRunExists(model.RunKindImplement, model.RunModeNormal, task.RequirementID, task.ID, repoID, "") {
		return model.Run{}, nil, errf(http.StatusConflict, "ACTIVE_RUN_EXISTS", "同一 task+binding 仅允许一个活跃 implement run,请等待当前 run 完成")
	}
	scopeType2 := scopeType
	scopeID2 := scopeID
	if scopeType2 == "" {
		scopeType2, scopeID2 = "task", task.ID
	}
	replyID := ""
	if trigger != nil {
		replyID = trigger.ID
	}
	return s.enqueueRun(enqueueOpts{
		Kind: model.RunKindImplement, Mode: model.RunModeNormal,
		RequirementID: task.RequirementID, TaskID: task.ID, RepositoryID: repoID,
		TriggerCommentID: replyID, Summary: task.Title,
		ScopeType: scopeType2, ScopeID: scopeID2, ReplyTo: replyID,
		TestTimeoutSec: testTimeoutSec,
	})
}

// QuickDispatch creates a human trigger comment on task scope and dispatches implement.
func (s *Service) QuickDispatch(taskID, repoID, commentText string, testTimeoutSec int) (CommentCreateResult, error) {
	task, err := s.GetTask(taskID)
	if err != nil {
		return CommentCreateResult{}, err
	}
	text := strings.TrimSpace(commentText)
	if text == "" {
		repo, err := s.getRepo(repoID)
		if err != nil {
			return CommentCreateResult{}, err
		}
		text = fmt.Sprintf("@开发助手 实现「%s」-> %s", task.Title, repo.Name)
	}
	c := model.Comment{
		ID: s.nextID("c"), ScopeType: "task", ScopeID: task.ID,
		Author:    model.CommentAuthor{Type: "human", Username: s.actorUsername(), Name: s.actorName()},
		Payload:   map[string]any{"version": 1, "type": "text", "body": text},
		CreatedAt: nowRFC(),
	}
	s.insertComment(c)
	s.Hub.Publish("comment.created", map[string]any{
		"comment_id": c.ID, "scope_type": "task", "scope_id": task.ID, "requirement_id": task.RequirementID,
	})
	run, placeholder, err := s.DispatchImplement("task", task.ID, task, repoID, &c, text, testTimeoutSec)
	if err != nil {
		return CommentCreateResult{Comment: c}, err
	}
	return CommentCreateResult{Comment: c, Run: &run, PlaceholderComment: placeholder}, nil
}

// ---------- queue ordering & snapshots ----------
type queueInfo struct {
	Position   int
	WaitReason string
}

type queueRow struct {
	ID            string
	Requester     string
	NeedsSandbox  bool
	CreatedAt     string
	RequirementID string
	TaskID        string
	PullRequestID string
	Kind          string
	Mode          string
}

type runSnapshot struct {
	queued         []queueRow // fair order
	positions      map[string]queueInfo
	requesterRun   map[string]int
	runningTotal   int
	sandboxRunning int
}

func fairQueueOrder(in []queueRow) []queueRow {
	if len(in) == 0 {
		return in
	}
	groups := map[string][]queueRow{}
	firstAt := map[string]string{}
	for _, r := range in {
		groups[r.Requester] = append(groups[r.Requester], r)
	}
	for k, list := range groups {
		sort.SliceStable(list, func(i, j int) bool {
			if list[i].CreatedAt == list[j].CreatedAt {
				return list[i].ID < list[j].ID
			}
			return list[i].CreatedAt < list[j].CreatedAt
		})
		groups[k] = list
		firstAt[k] = list[0].CreatedAt
	}
	requesters := make([]string, 0, len(groups))
	for k := range groups {
		requesters = append(requesters, k)
	}
	sort.Slice(requesters, func(i, j int) bool {
		a, b := requesters[i], requesters[j]
		if firstAt[a] == firstAt[b] {
			return a < b
		}
		return firstAt[a] < firstAt[b]
	})
	var out []queueRow
	for round := 0; ; round++ {
		added := false
		for _, req := range requesters {
			if round < len(groups[req]) {
				out = append(out, groups[req][round])
				added = true
			}
		}
		if !added {
			break
		}
	}
	return out
}

func (s *Service) snapshot() runSnapshot {
	snap := runSnapshot{positions: map[string]queueInfo{}, requesterRun: map[string]int{}}
	// running counts
	rows, err := s.DB.Query(`SELECT requester, needs_sandbox FROM agent_runs WHERE status='running'`)
	if err == nil {
		for rows.Next() {
			var req string
			var ns int
			if rows.Scan(&req, &ns) == nil {
				snap.requesterRun[req]++
				snap.runningTotal++
				if i2b(ns) {
					snap.sandboxRunning++
				}
			}
		}
		rows.Close()
	}
	// queued rows
	qrows, err := s.DB.Query(`SELECT id,requester,needs_sandbox,created_at,requirement_id,task_id,pull_request_id,kind,mode FROM agent_runs WHERE status='queued'`)
	var raw []queueRow
	if err == nil {
		for qrows.Next() {
			var r queueRow
			var ns int
			if qrows.Scan(&r.ID, &r.Requester, &ns, &r.CreatedAt, &r.RequirementID, &r.TaskID, &r.PullRequestID, &r.Kind, &r.Mode) == nil {
				r.NeedsSandbox = i2b(ns)
				raw = append(raw, r)
			}
		}
		qrows.Close()
	}
	ordered := fairQueueOrder(raw)
	snap.queued = ordered
	cap := s.hostCapacity()
	waitingIdx := map[string]bool{}
	for i, q := range ordered {
		reason := s.waitReasonForCached(q, snap, cap, waitingIdx)
		snap.positions[q.ID] = queueInfo{Position: i + 1, WaitReason: reason}
	}
	return snap
}

func (s *Service) waitReasonFor(q queueRow, snap runSnapshot, cap model.HostCapacity) string {
	return s.waitReasonForCached(q, snap, cap, map[string]bool{})
}

func (s *Service) waitReasonForCached(q queueRow, snap runSnapshot, cap model.HostCapacity, waitingIdx map[string]bool) string {
	if q.Kind == model.RunKindDecompose {
		waiting, ok := waitingIdx[q.RequirementID]
		if !ok {
			waiting = s.decomposeWaitingForIndex(q.RequirementID)
			waitingIdx[q.RequirementID] = waiting
		}
		if waiting {
			return "repo_index"
		}
	}
	if snap.requesterRun[q.Requester] >= s.Config.PerUserLimit {
		return "user_quota"
	}
	if q.NeedsSandbox && snap.sandboxRunning >= cap.MaxConcurrent {
		return "sandbox_slot"
	}
	if snap.runningTotal >= s.Config.ProviderMaxConcurrency {
		return "provider_semaphore"
	}
	if snap.runningTotal >= s.Config.WorkerMaxLocal {
		return "worker_busy"
	}
	// transient: next scheduler tick will claim; surface worker capacity reason in the meantime
	return "worker_busy"
}

func (s *Service) queueSnapshot() map[string]queueInfo {
	return s.snapshot().positions
}

func hasQueuedRun(comments []model.Comment) bool {
	for _, c := range comments {
		if c.RunID != "" {
			if t, _ := c.Payload["type"].(string); t == "stream" {
				return true
			}
		}
	}
	return false
}

// ---------- scheduler ----------
func (s *Service) schedulerLoop() {
	ticker := time.NewTicker(150 * time.Millisecond)
	reapTicker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	defer reapTicker.Stop()
	for {
		select {
		case <-ticker.C:
			s.heartbeat()
			s.maybeCleanupRepoCache()
			s.dispatchQueued()
		case <-reapTicker.C:
			s.reapStaleRuns()
		case <-s.wakeCh:
			s.dispatchQueued()
		}
	}
}

func (s *Service) dispatchQueued() {
	s.schedMu.Lock()
	defer s.schedMu.Unlock()
	cap := s.hostCapacity()
	snap := s.snapshot()
	if len(snap.queued) == 0 {
		return
	}
	claimedIDs := map[string]bool{}
	for {
		claimed := false
		for _, q := range snap.queued {
			if claimedIDs[q.ID] {
				continue
			}
			if q.Kind == model.RunKindDecompose && s.decomposeWaitingForIndex(q.RequirementID) {
				s.ensureRequirementRepoIndex(q.RequirementID, q.Requester)
				continue
			}
			if snap.requesterRun[q.Requester] >= s.Config.PerUserLimit {
				continue
			}
			if q.NeedsSandbox && snap.sandboxRunning >= cap.MaxConcurrent {
				continue
			}
			if snap.runningTotal >= s.Config.ProviderMaxConcurrency || snap.runningTotal >= s.Config.WorkerMaxLocal {
				continue
			}
			// claim with CAS
			now := nowRFC()
			res, err := s.DB.Exec(`UPDATE agent_runs SET status=?, phase='prepare', started_at=?, heartbeat_at=?, worker_id=?, step_count=0, latest_step=? WHERE id=? AND status=?`,
				model.RunRunning, now, now, s.Config.WorkerID, firstMilestone(q), q.ID, model.RunQueued)
			if err != nil {
				break
			}
			n, _ := res.RowsAffected()
			if n == 0 {
				claimedIDs[q.ID] = true
				continue
			}
			claimedIDs[q.ID] = true
			run, _ := s.loadRun(q.ID, nil, 0)
			if run.Kind == model.RunKindRepoIndex {
				branch := s.indexBranchForRun(run)
				s.setRepoSnapshotStatus(run.RepositoryID, branch, "indexing", "")
			}
			if run.PlaceholderCommentID != "" {
				ms := milestones(run.Kind, run.Mode)
				p := s.streamPayload(run.Kind, run.Mode, ms, "running", "prepare", 0, firstMilestone(q))
				s.updateCommentStream(run.PlaceholderCommentID, "running", p)
				s.Hub.Publish("comment.updated", map[string]any{"comment_id": run.PlaceholderCommentID, "run_id": run.ID, "state": "running"})
			}
			s.Hub.Publish("run.updated", map[string]any{"run_id": run.ID, "status": model.RunRunning, "kind": run.Kind, "mode": run.Mode, "task_id": run.TaskID, "requirement_id": run.RequirementID, "pull_request_id": run.PullRequestID, "comment_id": run.PlaceholderCommentID})
			if q.NeedsSandbox {
				s.upsertSandboxSlot(q.ID)
			}
			go s.executeRun(run.ID)
			snap.runningTotal++
			snap.requesterRun[q.Requester]++
			if q.NeedsSandbox {
				snap.sandboxRunning++
			}
			claimed = true
			break
		}
		if !claimed {
			return
		}
	}
}

func firstMilestone(q queueRow) string {
	mode := q.Mode
	if mode == "" {
		mode = model.RunModeNormal
	}
	ms := milestones(q.Kind, mode)
	if len(ms) > 0 {
		return ms[0]
	}
	return ""
}

func (s *Service) updateCommentStream(commentID, state string, payload map[string]any) {
	_, _ = s.DB.Exec(`UPDATE comments SET state=?, payload=?, updated_at=? WHERE id=?`, state, jstr(payload), nowRFC(), commentID)
}

func (s *Service) finishComment(commentID string, payload map[string]any) {
	if payload != nil {
		if _, ok := payload["run_id"]; !ok {
			var runID string
			if err := s.DB.QueryRow(`SELECT run_id FROM comments WHERE id=?`, commentID).Scan(&runID); err == nil && runID != "" {
				payload["run_id"] = runID
			}
		}
	}
	_, _ = s.DB.Exec(`UPDATE comments SET state='done', payload=?, updated_at=? WHERE id=?`, jstr(payload), nowRFC(), commentID)
}

func (s *Service) updateRunProgress(runID, phase string, step int, latest string) {
	_, _ = s.DB.Exec(`UPDATE agent_runs SET phase=?, step_count=?, latest_step=?, heartbeat_at=? WHERE id=?`, phase, step, latest, nowRFC(), runID)
}

func (s *Service) isCancelRequested(runID string) bool {
	var flag int
	_ = s.DB.QueryRow(`SELECT cancel_requested FROM agent_runs WHERE id=?`, runID).Scan(&flag)
	return flag != 0
}

func (s *Service) emitRunProgress(run model.Run, step int, latest string) {
	ms := milestones(run.Kind, run.Mode)
	if len(ms) == 0 {
		return
	}
	if step < 1 {
		step = 1
	}
	if step > len(ms) {
		step = len(ms)
	}
	phase := "execute"
	if step >= len(ms) {
		phase = "publish"
	}
	s.updateRunProgress(run.ID, phase, step, latest)
	if run.PlaceholderCommentID != "" {
		p := s.streamPayload(run.Kind, run.Mode, ms, "running", phase, step, latest)
		s.updateCommentStream(run.PlaceholderCommentID, "running", p)
		s.Hub.Publish("comment.updated", map[string]any{"comment_id": run.PlaceholderCommentID, "run_id": run.ID, "state": "running"})
	}
	s.Hub.Publish("run.updated", map[string]any{
		"run_id": run.ID, "status": model.RunRunning, "phase": phase, "step_index": step, "step_total": len(ms),
		"latest_step": latest, "kind": run.Kind, "mode": run.Mode, "task_id": run.TaskID,
		"requirement_id": run.RequirementID, "pull_request_id": run.PullRequestID, "comment_id": run.PlaceholderCommentID,
	})
}

func (s *Service) runContext(runID string, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	if runID == "" {
		return ctx, cancel
	}
	go func() {
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if s.isCancelRequested(runID) {
					cancel()
					return
				}
			}
		}
	}()
	return ctx, cancel
}

func (s *Service) executeRun(runID string) {
	run, err := s.loadRun(runID, nil, 0)
	if err != nil {
		return
	}
	if s.isCancelRequested(runID) {
		s.finalizeCancelledRun(runID)
		return
	}
	stopHeartbeat := make(chan struct{})
	go s.runHeartbeatLoop(runID, stopHeartbeat)
	defer close(stopHeartbeat)
	if run.Kind != model.RunKindImplement {
		ms := milestones(run.Kind, run.Mode)
		if len(ms) > 0 {
			s.emitRunProgress(run, 1, ms[0])
		}
	}
	if err := s.completeRun(run); err != nil {
		if errors.Is(err, errRunCancelled) || s.isCancelRequested(runID) {
			s.finalizeCancelledRun(runID)
			return
		}
		s.failRun(run, err)
	}
}

func (s *Service) markRunSucceeded(runID string) bool {
	res, err := s.DB.Exec(`UPDATE agent_runs SET status=?, phase='finalize', ended_at=?, latest_step='完成', heartbeat_at=? WHERE id=? AND status=?`,
		model.RunSucceeded, nowRFC(), nowRFC(), runID, model.RunRunning)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return false
	}
	s.releaseSandboxSlot(runID)
	return true
}

func (s *Service) failRun(run model.Run, err error) {
	msg := err.Error()
	phase := "execute"
	res, uerr := s.DB.Exec(`UPDATE agent_runs SET status=?, error=?, retryable=1, failed_phase=?, ended_at=?, latest_step=? WHERE id=? AND status=?`,
		model.RunFailed, msg, phase, nowRFC(), msg, run.ID, model.RunRunning)
	if uerr != nil {
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return
	}
	s.releaseSandboxSlot(run.ID)
	if run.PlaceholderCommentID != "" {
		s.finishComment(run.PlaceholderCommentID, map[string]any{
			"version": 1, "type": "text", "body": "运行失败:" + msg,
			"run_id": run.ID, "run_status": model.RunFailed, "error": msg, "failed_phase": phase,
		})
		s.Hub.Publish("comment.updated", map[string]any{"comment_id": run.PlaceholderCommentID, "run_id": run.ID, "state": "done"})
	}
	if run.Mode == model.RunModeFixFinding {
		s.resetFixingFindings(run.ID)
	}
	s.markRepoIndexFailed(run, msg)
	s.Hub.Publish("run.updated", map[string]any{"run_id": run.ID, "status": model.RunFailed, "error": msg, "kind": run.Kind, "task_id": run.TaskID, "requirement_id": run.RequirementID, "pull_request_id": run.PullRequestID, "comment_id": run.PlaceholderCommentID})
	s.Wake()
}

func (s *Service) resetFixingFindings(runID string) {
	rows, err := s.DB.Query(`SELECT id, pr_id FROM findings WHERE fix_run_id=? AND status=?`, runID, model.FindingFixing)
	if err != nil {
		return
	}
	type f struct{ id, pr string }
	var list []f
	for rows.Next() {
		var x f
		if rows.Scan(&x.id, &x.pr) == nil {
			list = append(list, x)
		}
	}
	rows.Close()
	for _, x := range list {
		_, _ = s.DB.Exec(`UPDATE findings SET status=?, fix_run_id='', updated_at=? WHERE id=?`, model.FindingOpen, nowRFC(), x.id)
		pr := x.pr
		s.addSystemComment("pull_request", pr, "修复 run 已取消/失败:findings fixing -> open(清 fix_run_id)。")
		s.Hub.Publish("finding.updated", map[string]any{"finding_id": x.id, "pr_id": pr, "status": model.FindingOpen})
	}
}

func (s *Service) finalizeCancelledRun(runID string) {
	run, err := s.loadRun(runID, nil, 0)
	if err != nil {
		return
	}
	if run.Status == model.RunCancelled || run.Status == model.RunSucceeded || run.Status == model.RunFailed {
		return
	}
	res, uerr := s.DB.Exec(`UPDATE agent_runs SET status=?, phase='finalize', ended_at=?, latest_step='已取消' WHERE id=? AND status IN ('queued','running')`, model.RunCancelled, nowRFC(), runID)
	if uerr != nil {
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return
	}
	s.releaseSandboxSlot(runID)
	if run.PlaceholderCommentID != "" {
		s.finishComment(run.PlaceholderCommentID, map[string]any{
			"version": 1, "type": "text", "body": "已取消执行(运行中收到取消请求)。",
			"run_id": run.ID, "run_status": model.RunCancelled,
		})
		s.Hub.Publish("comment.updated", map[string]any{"comment_id": run.PlaceholderCommentID, "run_id": run.ID, "state": "done"})
	}
	if run.Mode == model.RunModeFixFinding {
		s.resetFixingFindings(run.ID)
	}
	s.markRepoIndexFailed(run, "已取消")
	s.Hub.Publish("run.updated", map[string]any{"run_id": run.ID, "status": model.RunCancelled, "kind": run.Kind, "task_id": run.TaskID, "requirement_id": run.RequirementID, "pull_request_id": run.PullRequestID, "comment_id": run.PlaceholderCommentID})
	s.Wake()
}

func (s *Service) CancelRun(id string) (model.Run, error) {
	run, err := s.loadRun(id, nil, 0)
	if err != nil {
		return run, err
	}
	switch run.Status {
	case model.RunQueued:
		now := nowRFC()
		res, err := s.DB.Exec(`UPDATE agent_runs SET status=?, phase='finalize', ended_at=?, latest_step='已取消' WHERE id=? AND status=?`, model.RunCancelled, now, id, model.RunQueued)
		if err != nil {
			return run, err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return run, errf(http.StatusConflict, "RUN_ALREADY_STARTED", "排队 run 已被调度,请稍后刷新")
		}
		s.releaseSandboxSlot(id)
		if run.PlaceholderCommentID != "" {
			s.finishComment(run.PlaceholderCommentID, map[string]any{
				"version": 1, "type": "text", "body": "已取消排队(未开始执行,不消耗模型调用)。",
				"run_id": id, "run_status": model.RunCancelled,
			})
			s.Hub.Publish("comment.updated", map[string]any{"comment_id": run.PlaceholderCommentID, "run_id": id, "state": "done"})
		}
		if run.Mode == model.RunModeFixFinding {
			s.resetFixingFindings(id)
		}
		s.markRepoIndexFailed(run, "已取消")
		s.audit("run.cancel", "run", id, nil)
		s.Hub.Publish("run.updated", map[string]any{"run_id": id, "status": model.RunCancelled, "kind": run.Kind, "task_id": run.TaskID, "requirement_id": run.RequirementID, "pull_request_id": run.PullRequestID, "comment_id": run.PlaceholderCommentID})
		s.Wake()
		updated, _ := s.loadRun(id, nil, 0)
		return updated, nil
	case model.RunRunning:
		_, _ = s.DB.Exec(`UPDATE agent_runs SET cancel_requested=1 WHERE id=?`, id)
		s.audit("run.cancel", "run", id, map[string]any{"running": true})
		return run, nil
	default:
		return run, errf(http.StatusConflict, "RUN_TERMINAL", "run 已结束,无法取消")
	}
}

func (s *Service) runHeartbeatLoop(runID string, stop <-chan struct{}) {
	interval := s.Config.RunHeartbeatInterval
	if interval <= 0 {
		interval = 15 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			_, _ = s.DB.Exec(`UPDATE agent_runs SET heartbeat_at=? WHERE id=? AND status=?`, nowRFC(), runID, model.RunRunning)
		}
	}
}

func (s *Service) reapOwnStaleRuns() {
	s.reapRunningRuns(`status=? AND worker_id=?`, model.RunRunning, s.Config.WorkerID)
}

func (s *Service) reapStaleRuns() int {
	stale := s.Config.RunStaleAfter
	if stale <= 0 {
		stale = 2 * time.Minute
	}
	cutoff := time.Now().UTC().Add(-stale).Format(time.RFC3339)
	return s.reapRunningRuns(`status=? AND COALESCE(NULLIF(heartbeat_at,''), started_at) < ?`, model.RunRunning, cutoff)
}

func (s *Service) reapRunningRuns(where string, args ...any) int {
	rows, err := s.DB.Query(`SELECT id FROM agent_runs WHERE `+where+` LIMIT 100`, args...)
	if err != nil {
		return 0
	}
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	reaped := 0
	for _, id := range ids {
		if s.reapRun(id) {
			reaped++
		}
	}
	return reaped
}

func (s *Service) reapRun(runID string) bool {
	run, err := s.loadRun(runID, nil, 0)
	if err != nil || run.Status != model.RunRunning {
		return false
	}
	reason := "运行心跳超时或服务重启,任务已标记失败"
	res, err := s.DB.Exec(`UPDATE agent_runs SET status=?, phase='finalize', ended_at=?, latest_step=?, error=?, failed_phase='heartbeat', retryable=1 WHERE id=? AND status=?`,
		model.RunFailed, nowRFC(), "已回收过期运行", reason, runID, model.RunRunning)
	if err != nil {
		return false
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false
	}
	s.releaseSandboxSlot(runID)
	if run.PlaceholderCommentID != "" {
		s.finishComment(run.PlaceholderCommentID, map[string]any{
			"version": 1, "type": "text", "body": reason,
			"run_id": run.ID, "run_status": model.RunFailed, "error": reason, "failed_phase": "heartbeat",
		})
		s.Hub.Publish("comment.updated", map[string]any{"comment_id": run.PlaceholderCommentID, "run_id": run.ID, "state": "done"})
	}
	if run.Mode == model.RunModeFixFinding {
		s.resetFixingFindings(run.ID)
	}
	s.markRepoIndexFailed(run, reason)
	s.Hub.Publish("run.updated", map[string]any{"run_id": run.ID, "status": model.RunFailed, "error": reason, "kind": run.Kind, "task_id": run.TaskID, "requirement_id": run.RequirementID, "pull_request_id": run.PullRequestID, "comment_id": run.PlaceholderCommentID})
	s.auditAs(run.Requester, "run.reap", "run", run.ID, map[string]any{"reason": "stale_heartbeat"})
	s.Wake()
	return true
}

// loadRun loads one run and computes derived API fields. qinfo optional.
func (s *Service) loadRun(id string, qinfo map[string]queueInfo, _ int) (model.Run, error) {
	return s.scanRunRow(s.DB.QueryRow(`SELECT id,kind,mode,assistant_key,requester,status,phase,needs_sandbox,worker_id,trigger_comment_id,placeholder_comment_id,requirement_id,task_id,repository_id,pull_request_id,step_count,max_steps_snapshot,latest_step,created_at,queued_at,started_at,ended_at,heartbeat_at,error,retryable,failed_phase,meta,logs_expired,logs_truncated,logs_omitted FROM agent_runs WHERE id=?`, id), qinfo)
}

func scanRunFields(sc interface{ Scan(...any) error }) (model.Run, string, error) {
	var r model.Run
	var ns, retry, logsExpired, logsTruncated, logsOmitted int
	var trigger, placeholder, reqID, taskID, repoID, prID, queuedAt, startedAt, endedAt, heartbeat, errMsg, failedPhase, meta, created, latest string
	var stepCount, stepTotal int
	err := sc.Scan(&r.ID, &r.Kind, &r.Mode, &r.Assistant.Key, &r.Requester, &r.Status, &r.Phase, &ns, &r.WorkerID,
		&trigger, &placeholder, &reqID, &taskID, &repoID, &prID, &stepCount, &stepTotal, &latest,
		&created, &queuedAt, &startedAt, &endedAt, &heartbeat, &errMsg, &retry, &failedPhase, &meta,
		&logsExpired, &logsTruncated, &logsOmitted)
	if err != nil {
		return r, "", err
	}
	r.NeedsSandbox = i2b(ns)
	r.TriggerCommentID = trigger
	r.PlaceholderCommentID = placeholder
	r.CommentID = placeholder
	r.RequirementID = reqID
	r.TaskID = taskID
	r.RepositoryID = repoID
	r.PullRequestID = prID
	r.StepIndex = stepCount
	r.StepTotal = stepTotal
	r.LatestStep = latest
	r.CreatedAt = created
	r.QueuedAt = queuedAt
	r.StartedAt = startedAt
	r.EndedAt = endedAt
	r.HeartbeatAt = heartbeat
	r.Error = errMsg
	r.Retryable = i2b(retry)
	r.FailedPhase = failedPhase
	r.LogsExpired = i2b(logsExpired)
	r.LogsTruncated = i2b(logsTruncated)
	r.LogsOmitted = logsOmitted
	if startedAt != "" && endedAt != "" {
		r.DurationMs = parseRFC(endedAt).Sub(parseRFC(startedAt)).Milliseconds()
	}
	r.Assistant.Name = assistantName(r.Assistant.Key)
	r.Assistant.Bot = assistantBot(r.Assistant.Key)
	if meta != "" {
		var mm map[string]any
		if json.Unmarshal([]byte(meta), &mm) == nil {
			r.Meta = mm
			if raw, ok := mm["finding_ids"].([]any); ok {
				for _, x := range raw {
					if s, ok := x.(string); ok {
						r.FindingIDs = append(r.FindingIDs, s)
					}
				}
			}
			if v, ok := metaInt(mm["test_timeout_sec"]); ok && v > 0 {
				r.TestTimeoutSec = v
			}
			if s, ok := mm["test_timeout_source"].(string); ok {
				r.TestTimeoutSource = s
			}
			if s, ok := mm["test_command"].(string); ok {
				r.TestCommand = s
			}
		}
	}
	return r, meta, nil
}

func (s *Service) scanRunRow(sc interface{ Scan(...any) error }, qinfo map[string]queueInfo) (model.Run, error) {
	r, _, err := scanRunFields(sc)
	if err != nil {
		if err == sql.ErrNoRows {
			return r, errf(http.StatusNotFound, "RUN_NOT_FOUND", "run 不存在")
		}
		return r, err
	}
	s.enrichRun(&r, qinfo)
	return r, nil
}

func (s *Service) enrichRun(r *model.Run, qinfo map[string]queueInfo) {
	if r.Status == model.RunQueued {
		if qinfo == nil {
			qinfo = s.queueSnapshot()
		}
		if qi, ok := qinfo[r.ID]; ok {
			r.QueuePosition = qi.Position
			r.WaitReason = qi.WaitReason
		}
	}
	r.CanCancel = r.Status == model.RunQueued || r.Status == model.RunRunning
	if r.RepositoryID != "" {
		_ = s.DB.QueryRow(`SELECT name FROM repositories WHERE id=?`, r.RepositoryID).Scan(&r.RepositoryName)
	}
	// subject
	switch {
	case r.PullRequestID != "":
		var num int
		var title string
		var prRepo string
		var taskReqID string
		if err := s.DB.QueryRow(`SELECT number,title,repository_id,task_id FROM pull_requests WHERE id=?`, r.PullRequestID).Scan(&num, &title, &prRepo, &taskReqID); err == nil {
			repoName := prRepo
			_ = s.DB.QueryRow(`SELECT name FROM repositories WHERE id=?`, prRepo).Scan(&repoName)
			reqID, reqTitle := "", ""
			if taskReqID != "" {
				_ = s.DB.QueryRow(`SELECT requirement_id FROM tasks WHERE id=?`, taskReqID).Scan(&reqID)
				_ = s.DB.QueryRow(`SELECT title FROM requirements WHERE id=?`, reqID).Scan(&reqTitle)
			}
			r.Subject = model.RunSubject{
				Type: "pull_request", ID: r.PullRequestID, Title: fmt.Sprintf("PR #%d · %s", num, title),
				RequirementID: reqID, RequirementTitle: reqTitle, PRID: r.PullRequestID, Href: "/pulls/" + r.PullRequestID,
			}
			if r.RepositoryName == "" {
				r.RepositoryName = repoName
			}
		}
	case r.TaskID != "":
		var title, reqID, reqTitle string
		_ = s.DB.QueryRow(`SELECT title,requirement_id FROM tasks WHERE id=?`, r.TaskID).Scan(&title, &reqID)
		_ = s.DB.QueryRow(`SELECT title FROM requirements WHERE id=?`, reqID).Scan(&reqTitle)
		repoName := r.RepositoryID
		if r.RepositoryID != "" {
			_ = s.DB.QueryRow(`SELECT name FROM repositories WHERE id=?`, r.RepositoryID).Scan(&repoName)
		}
		r.Subject = model.RunSubject{
			Type: "task", ID: r.TaskID, Title: fmt.Sprintf("任务:%s · %s", title, reqTitle),
			RequirementID: reqID, RequirementTitle: reqTitle, Href: "/requirements/" + reqID,
		}
		if repoName != "" {
			r.Subject.Title = fmt.Sprintf("任务:%s · %s", title, repoName)
		}
	case r.RequirementID != "":
		var title string
		_ = s.DB.QueryRow(`SELECT title FROM requirements WHERE id=?`, r.RequirementID).Scan(&title)
		r.Subject = model.RunSubject{
			Type: "requirement", ID: r.RequirementID, Title: "需求:" + title,
			RequirementID: r.RequirementID, RequirementTitle: title, Href: "/requirements/" + r.RequirementID,
		}
	case r.RepositoryID != "":
		var name string
		_ = s.DB.QueryRow(`SELECT name FROM repositories WHERE id=?`, r.RepositoryID).Scan(&name)
		if name == "" {
			name = r.RepositoryID
		}
		r.Subject = model.RunSubject{Type: "repository", ID: r.RepositoryID, Title: "仓库:" + name}
	default:
		r.Subject = model.RunSubject{Type: "run", ID: r.ID, Title: runKindLabel(r.Kind)}
	}
}

func (s *Service) loadRunList(query string, args ...any) ([]model.Run, error) {
	rows, err := s.DB.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Run
	for rows.Next() {
		r, _, err := scanRunFields(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

type RunBoardQuery struct {
	RunningPage      int
	RunningPageSize  int
	QueuedPage       int
	QueuedPageSize   int
	TerminalPage     int
	TerminalPageSize int
}

func (s *Service) RunsBoard(terminalLimit int) model.RunBoard {
	if terminalLimit <= 0 {
		terminalLimit = 8
	}
	return s.RunsBoardPaged(RunBoardQuery{TerminalPage: 1, TerminalPageSize: terminalLimit})
}

func (s *Service) RunsBoardPaged(req RunBoardQuery) model.RunBoard {
	now := nowRFC()
	snap := s.snapshot()
	runCols := `id,kind,mode,assistant_key,requester,status,phase,needs_sandbox,worker_id,trigger_comment_id,placeholder_comment_id,requirement_id,task_id,repository_id,pull_request_id,step_count,max_steps_snapshot,latest_step,created_at,queued_at,started_at,ended_at,heartbeat_at,error,retryable,failed_phase,meta,logs_expired,logs_truncated,logs_omitted`

	queuedAll := []model.Run{}
	if queuedRows, err := s.loadRunList(`SELECT ` + runCols + ` FROM agent_runs WHERE status='queued'`); err == nil {
		pos := snap.positions
		queuedAll = make([]model.Run, 0, len(queuedRows))
		for _, r := range queuedRows {
			s.enrichRun(&r, pos)
			queuedAll = append(queuedAll, r)
		}
		sort.SliceStable(queuedAll, func(i, j int) bool {
			if queuedAll[i].QueuePosition == queuedAll[j].QueuePosition {
				return queuedAll[i].ID < queuedAll[j].ID
			}
			return queuedAll[i].QueuePosition < queuedAll[j].QueuePosition
		})
	}
	qTotal := len(queuedAll)
	qPageNo, qSize, qPages := normalizePagination(req.QueuedPage, req.QueuedPageSize, 10, listMaxPageSize, qTotal)
	q := []model.Run{}
	if qTotal > 0 {
		start := (qPageNo - 1) * qSize
		end := start + qSize
		if end > qTotal {
			end = qTotal
		}
		q = append(q, queuedAll[start:end]...)
	}

	var runningTotal int
	_ = s.DB.QueryRow(`SELECT count(*) FROM agent_runs WHERE status='running'`).Scan(&runningTotal)
	rPageNo, rSize, rPages := normalizePagination(req.RunningPage, req.RunningPageSize, 5, listMaxPageSize, runningTotal)
	running := []model.Run{}
	if runningTotal > 0 {
		if rows, err := s.loadRunList(`SELECT `+runCols+` FROM agent_runs WHERE status='running' ORDER BY started_at, rowid LIMIT ? OFFSET ?`, rSize, (rPageNo-1)*rSize); err == nil {
			running = rows
			for i := range running {
				s.enrichRun(&running[i], nil)
			}
		}
	}

	var terminalTotal int
	_ = s.DB.QueryRow(`SELECT count(*) FROM agent_runs WHERE status IN ('succeeded','failed','cancelled')`).Scan(&terminalTotal)
	tPageNo, tSize, tPages := normalizePagination(req.TerminalPage, req.TerminalPageSize, 10, listMaxPageSize, terminalTotal)
	terminal := []model.Run{}
	if terminalTotal > 0 {
		if rows, err := s.loadRunList(`SELECT `+runCols+` FROM agent_runs WHERE status IN ('succeeded','failed','cancelled') ORDER BY ended_at DESC, rowid DESC LIMIT ? OFFSET ?`, tSize, (tPageNo-1)*tSize); err == nil {
			terminal = rows
			for i := range terminal {
				s.enrichRun(&terminal[i], nil)
			}
		}
	}

	return model.RunBoard{
		ServerTime: now, Queued: q, Running: running, Terminal: terminal,
		QueuedPage:   model.PageMeta{Page: qPageNo, PageSize: qSize, Total: qTotal, TotalPages: qPages},
		RunningPage:  model.PageMeta{Page: rPageNo, PageSize: rSize, Total: runningTotal, TotalPages: rPages},
		TerminalPage: model.PageMeta{Page: tPageNo, PageSize: tSize, Total: terminalTotal, TotalPages: tPages},
		Stats:        s.runBoardStats(time.Now()),
	}
}

func (s *Service) runBoardStats(now time.Time) model.RunBoardStats {
	st := model.RunBoardStats{HourlyCompleted: make([]int, 7), HourlyLabels: make([]string, 7)}
	locNow := now.Local()
	endHour := locNow.Truncate(time.Hour)
	start := endHour.Add(-6 * time.Hour)
	for i := range 7 {
		st.HourlyLabels[i] = start.Add(time.Duration(i) * time.Hour).Format("15:00")
	}
	st.HourlyLabels[6] = "现在"
	cutoff24 := now.Add(-24 * time.Hour).UTC().Format(time.RFC3339)
	_ = s.DB.QueryRow(`SELECT count(*) FROM agent_runs WHERE status='succeeded' AND ended_at >= ?`, cutoff24).Scan(&st.Completed24h)
	_ = s.DB.QueryRow(`SELECT count(*) FROM agent_runs WHERE status='failed' AND ended_at >= ?`, cutoff24).Scan(&st.Failed24h)
	startUTC := start.UTC()
	rows, err := s.DB.Query(`SELECT ended_at FROM agent_runs WHERE status IN ('succeeded','failed','cancelled') AND ended_at >= ?`, startUTC.Format(time.RFC3339))
	if err == nil {
		for rows.Next() {
			var raw string
			if rows.Scan(&raw) != nil {
				continue
			}
			t, perr := time.Parse(time.RFC3339, raw)
			if perr != nil {
				continue
			}
			idx := int(t.Sub(startUTC) / time.Hour)
			if idx >= 0 && idx < len(st.HourlyCompleted) {
				st.HourlyCompleted[idx]++
			}
		}
		rows.Close()
	}
	waitRows, werr := s.DB.Query(`SELECT queued_at, started_at FROM agent_runs WHERE started_at >= ? AND queued_at <> '' AND started_at <> ''`, cutoff24)
	if werr == nil {
		var total float64
		var n int
		for waitRows.Next() {
			var qa, sa string
			if waitRows.Scan(&qa, &sa) != nil {
				continue
			}
			qt, qerr := time.Parse(time.RFC3339, qa)
			stt, serr := time.Parse(time.RFC3339, sa)
			if qerr != nil || serr != nil || stt.Before(qt) {
				continue
			}
			total += stt.Sub(qt).Seconds()
			n++
		}
		waitRows.Close()
		if n > 0 {
			st.AvgQueueWaitSeconds = math.Round(total/float64(n)*10) / 10
		}
	}
	return st
}

func (s *Service) RunDetail(id string) (model.Run, error) {
	r, err := s.loadRun(id, nil, 0)
	if err != nil {
		return r, err
	}
	rows, qerr := s.DB.Query(`SELECT seq,step_type,label,state,detail,duration_ms FROM run_steps WHERE run_id=? ORDER BY seq`, id)
	if qerr == nil {
		var realSteps []model.RunStep
		for rows.Next() {
			var st model.RunStep
			if rows.Scan(&st.Seq, &st.Type, &st.Label, &st.State, &st.Detail, &st.DurationMs) == nil {
				realSteps = append(realSteps, st)
			}
		}
		rows.Close()
		if len(realSteps) > 0 {
			r.Steps = realSteps
			return r, nil
		}
	}
	if r.LogsExpired || s.runLogExpiredByAge(r, time.Now().UTC()) {
		r.LogsExpired = true
		r.Steps = []model.RunStep{}
		return r, nil
	}
	ms := milestones(r.Kind, r.Mode)
	steps := make([]model.RunStep, 0, len(ms))
	for i, label := range ms {
		state := "pending"
		if r.Status == model.RunSucceeded || i < r.StepIndex {
			state = "done"
		} else if r.Status == model.RunRunning && i == r.StepIndex {
			state = "active"
		}
		steps = append(steps, model.RunStep{Seq: i + 1, Type: "step", Label: label, State: state})
	}
	r.Steps = steps
	return r, nil
}

func (s *Service) runSummaryForComment(runID string, qinfo map[string]queueInfo) *model.RunSummaryLite {
	return s.runSummariesBatch([]string{runID}, qinfo)[runID]
}

func (s *Service) runSummariesBatch(runIDs []string, qinfo map[string]queueInfo) map[string]*model.RunSummaryLite {
	out := map[string]*model.RunSummaryLite{}
	if len(runIDs) == 0 {
		return out
	}
	args := make([]any, len(runIDs))
	for i, id := range runIDs {
		args[i] = id
	}
	rows, err := s.DB.Query(`SELECT id,kind,status,phase,step_count,max_steps_snapshot,latest_step,error FROM agent_runs WHERE id IN (`+sqlPlaceholders(len(runIDs))+`)`, args...)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id, kind, status, phase, latest, errMsg string
		var stepCount, stepTotal int
		if rows.Scan(&id, &kind, &status, &phase, &stepCount, &stepTotal, &latest, &errMsg) != nil {
			continue
		}
		lite := &model.RunSummaryLite{
			ID: id, Kind: kind, Status: status, Phase: phase,
			StepIndex: stepCount, StepTotal: stepTotal, LatestStep: latest, Error: errMsg,
		}
		if status == model.RunQueued {
			if qinfo == nil {
				qinfo = s.queueSnapshot()
			}
			if qi, ok := qinfo[id]; ok {
				lite.WaitReason = qi.WaitReason
				lite.QueuePosition = qi.Position
			}
		}
		out[id] = lite
	}
	return out
}
