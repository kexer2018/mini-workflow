package service

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"mini-workflow/internal/model"
	"mini-workflow/internal/sandbox"
)

var errRunCancelled = errors.New("run cancelled")

// ---------- sandbox slots & reconciler ----------

func (s *Service) upsertSandboxSlot(runID string) {
	now := time.Now().UTC()
	exp := now.Add(2 * time.Minute).Format(time.RFC3339)
	_, _ = s.DB.Exec(`INSERT INTO sandbox_slot(id,host_id,worker_id,run_id,lease_expires_at,created_at) VALUES(?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET lease_expires_at=excluded.lease_expires_at, worker_id=excluded.worker_id`,
		"slot-"+runID, s.Config.HostID, s.Config.WorkerID, runID, exp, now.Format(time.RFC3339))
}

func (s *Service) releaseSandboxSlot(runID string) {
	_, _ = s.DB.Exec(`DELETE FROM sandbox_slot WHERE run_id=? OR id=?`, runID, "slot-"+runID)
}

func (s *Service) renewSandboxSlotsIfDue() {
	s.hbMu.Lock()
	due := time.Since(s.lastSlotAt) > 10*time.Second
	if due {
		s.lastSlotAt = time.Now().UTC()
	}
	s.hbMu.Unlock()
	if !due {
		return
	}
	exp := time.Now().UTC().Add(2 * time.Minute).Format(time.RFC3339)
	_, _ = s.DB.Exec(`UPDATE sandbox_slot SET lease_expires_at=? WHERE run_id IN (SELECT id FROM agent_runs WHERE status='running')`, exp)
	_, _ = s.DB.Exec(`DELETE FROM sandbox_slot WHERE run_id NOT IN (SELECT id FROM agent_runs WHERE status='running')`)
}

func (s *Service) reconcileSandboxState() {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	_, _ = s.DB.Exec(`DELETE FROM sandbox_slot WHERE run_id NOT IN (SELECT id FROM agent_runs WHERE status='running')`)
	rows, err := s.DB.Query(`SELECT id FROM agent_runs WHERE status='running'`)
	active := map[string]bool{}
	if err == nil {
		for rows.Next() {
			var id string
			if rows.Scan(&id) == nil {
				active[id] = true
			}
		}
		rows.Close()
	}
	if err := s.Sandbox.Reconcile(ctx, active); err != nil {
		slog.Warn("sandbox reconcile failed", "mode", s.Sandbox.Mode(), "error", err)
	}
	info := s.Sandbox.Info(ctx)
	slog.Info("sandbox runtime initialized", "mode", info.Mode, "image", info.Image, "ready", info.SandboxReady, "fallback", info.FallbackReason)
}

// ---------- run step tracking ----------

func (s *Service) saveRunStep(runID string, seq int, stepType, label, state, detail string, dur time.Duration) {
	id := fmt.Sprintf("step-%s-%d", runID, seq)
	ms := dur.Milliseconds()
	_, _ = s.DB.Exec(`INSERT INTO run_steps(id,run_id,seq,step_type,label,state,detail,duration_ms,created_at)
		VALUES(?,?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET step_type=excluded.step_type,label=excluded.label,state=excluded.state,detail=excluded.detail,duration_ms=excluded.duration_ms`,
		id, runID, seq, stepType, label, state, detail, ms, nowRFC())
}

func (s *Service) updateSandboxProgress(run model.Run, ms []string, seq int, phase, label string, state string, detail string, dur time.Duration) {
	s.updateRunProgress(run.ID, phase, seq, label)
	if run.PlaceholderCommentID != "" {
		p := s.streamPayload(run.Kind, run.Mode, ms, "running", phase, seq, label)
		s.updateCommentStream(run.PlaceholderCommentID, "running", p)
		s.Hub.Publish("comment.updated", map[string]any{"comment_id": run.PlaceholderCommentID, "run_id": run.ID, "state": "running"})
	}
	s.Hub.Publish("run.updated", map[string]any{
		"run_id": run.ID, "status": model.RunRunning, "phase": phase, "step_index": seq, "step_total": len(ms),
		"latest_step": label, "kind": run.Kind, "mode": run.Mode, "task_id": run.TaskID,
		"requirement_id": run.RequirementID, "pull_request_id": run.PullRequestID, "comment_id": run.PlaceholderCommentID,
	})
}

func stepPhase(seq, total int) string {
	if seq <= 1 {
		return "prepare"
	}
	if seq >= total {
		return "publish"
	}
	return "execute"
}

func (s *Service) stepStart(run model.Run, ms []string, seq int) time.Time {
	label := ms[seq-1]
	phase := stepPhase(seq, len(ms))
	s.saveRunStep(run.ID, seq, "step", label, "active", "", 0)
	s.updateSandboxProgress(run, ms, seq-1, phase, label, "running", "", 0)
	return time.Now()
}

func (s *Service) stepDone(run model.Run, ms []string, seq int, started time.Time, detail string) {
	label := ms[seq-1]
	phase := stepPhase(seq, len(ms))
	dur := time.Since(started)
	s.saveRunStep(run.ID, seq, "step", label, "done", detail, dur)
	s.updateSandboxProgress(run, ms, seq, phase, label, "running", detail, dur)
}

func (s *Service) stepFailed(run model.Run, ms []string, seq int, started time.Time, detail string) {
	if seq < 1 || seq > len(ms) {
		return
	}
	label := ms[seq-1]
	dur := time.Since(started)
	s.saveRunStep(run.ID, seq, "step", label, "failed", detail, dur)
}

// ---------- workspace helpers ----------

type cloneAuth struct {
	username string
	token    string
	baseURL  string
}

func (s *Service) cloneAuthForRepo(requester string, repo model.Repository, c *giteaClient) cloneAuth {
	requester = strings.TrimSpace(requester)
	if requester == "" {
		return cloneAuth{}
	}
	a := cloneAuth{username: requester, baseURL: s.giteaTransportURL(c.baseURL), token: c.token}
	var dbBase, dbToken string
	if err := s.DB.QueryRow(`SELECT gitea_url,gitea_token FROM users WHERE lower(username)=lower(?)`, requester).Scan(&dbBase, &dbToken); err == nil {
		if strings.TrimSpace(dbBase) != "" {
			a.baseURL = s.giteaTransportURL(dbBase)
		}
		if strings.TrimSpace(dbToken) != "" {
			a.token = dbToken
		}
	}
	if strings.TrimSpace(a.baseURL) == "" {
		a.baseURL = s.giteaTransportURL(repo.GiteaURL)
	}
	return a
}

// cleanCloneURL rebases Gitea's clone_url (generated from ROOT_URL, which may
// be a browser-only address) onto the server-reachable Gitea base URL.
func cleanCloneURL(a cloneAuth, repo model.Repository) string {
	base := strings.TrimRight(strings.TrimSpace(a.baseURL), "/")
	if raw := strings.TrimSpace(repo.CloneURL); strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		ru, rerr := url.Parse(raw)
		bu, berr := url.Parse(base)
		if berr != nil || bu.Host == "" || rerr != nil || ru.Host == "" {
			return raw
		}
		if strings.EqualFold(ru.Scheme, bu.Scheme) && strings.EqualFold(ru.Host, bu.Host) {
			return raw
		}
		clonePath := ru.EscapedPath()
		if clonePath == "" || clonePath == "/" {
			clonePath = "/" + repo.FullName + ".git"
		}
		return base + clonePath
	}
	if base == "" {
		return ""
	}
	return base + "/" + repo.FullName + ".git"
}

func runHostGit(ctx context.Context, dir string, extraEnv []string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=/bin/false")
	cmd.Env = append(cmd.Env, extraEnv...)
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", fmt.Errorf("git %s failed: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(truncateRunes(string(out), 600)))
	}
	return strings.TrimSpace(string(out)), nil
}

func gitAuthEnv(auth cloneAuth) []string {
	if strings.TrimSpace(auth.username) == "" || strings.TrimSpace(auth.token) == "" {
		return nil
	}
	header := "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(auth.username+":"+auth.token))
	return []string{
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=http.extraHeader",
		"GIT_CONFIG_VALUE_0=" + header,
	}
}

// runWorkspaceGit runs git against a workspace whose .git directory may live
// outside the agent-writable workspace.
func runWorkspaceGit(ctx context.Context, workspace, gitDir string, extraEnv []string, args ...string) (string, error) {
	if strings.TrimSpace(gitDir) == "" {
		return runHostGit(ctx, workspace, extraEnv, args...)
	}
	env := append([]string{"GIT_DIR=" + gitDir, "GIT_WORK_TREE=" + workspace}, extraEnv...)
	return runHostGit(ctx, workspace, env, args...)
}

func (s *Service) cloneRepoToWorkspace(ctx context.Context, lease *sandbox.Lease, requester string, repo model.Repository, c *giteaClient, branch string) (string, error) {
	auth := s.cloneAuthForRepo(requester, repo, c)
	cloneURL := cleanCloneURL(auth, repo)
	if cloneURL == "" || strings.TrimRight(auth.baseURL, "/") == "" {
		return "", fmt.Errorf("仓库 %s 缺少 Gitea 地址/克隆地址", repo.FullName)
	}
	extra := gitAuthEnv(auth)
	if s.Config.SandboxGitInsecureTLS {
		extra = append(extra, "GIT_SSL_NO_VERIFY=1")
	}
	cloneCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	args := []string{"clone", "--depth", "1"}
	if strings.TrimSpace(branch) != "" {
		args = append(args, "--branch", branch)
	}
	args = append(args, cloneURL, ".")
	if _, err := runHostGit(cloneCtx, lease.Workspace, extra, args...); err != nil {
		return "", err
	}
	// Persist only the clean URL in .git/config; the credential header is never written.
	_, _ = runHostGit(cloneCtx, lease.Workspace, nil, "remote", "set-url", "origin", cloneURL)
	_, _ = runHostGit(cloneCtx, lease.Workspace, nil, "config", "user.name", "Mini Workflow Agent")
	_, _ = runHostGit(cloneCtx, lease.Workspace, nil, "config", "user.email", "agent@mini-workflow.local")
	head, err := runHostGit(cloneCtx, lease.Workspace, nil, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	return head, nil
}

func collectWorkspaceContext(workspace, query string, maxFiles, maxBytes int) (string, string, error) {
	terms := requirementTerms(query)
	type candidate struct {
		path  string
		score int
	}
	var allPaths []string
	var cands []candidate
	err := filepath.WalkDir(workspace, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if p != workspace && (name == ".git" || name == "node_modules" || name == "vendor" || name == "dist" || name == "build" || name == "target" || name == ".next") {
				return filepath.SkipDir
			}
			return nil
		}
		rel, rerr := filepath.Rel(workspace, p)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if !isIndexablePath(rel) {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil || info.Size() > 512<<10 {
			return nil
		}
		allPaths = append(allPaths, rel)
		pri := indexFilePriority(rel)
		if pri > 5 {
			return nil
		}
		score := (5 - pri) * 10
		lp := strings.ToLower(rel)
		for _, t := range terms {
			if strings.Contains(lp, t) {
				score += 5
			}
		}
		cands = append(cands, candidate{path: rel, score: score})
		return nil
	})
	if err != nil {
		return "", "", err
	}
	sort.Strings(allPaths)
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].score == cands[j].score {
			return cands[i].path < cands[j].path
		}
		return cands[i].score > cands[j].score
	})
	if len(allPaths) > 300 {
		allPaths = allPaths[:300]
	}
	var fb strings.Builder
	total := 0
	used := 0
	for _, cand := range cands {
		if used >= maxFiles || total >= maxBytes {
			break
		}
		raw, rerr := os.ReadFile(filepath.Join(workspace, filepath.FromSlash(cand.path)))
		if rerr != nil || len(raw) == 0 || !utf8.Valid(raw) || strings.ContainsRune(string(raw), 0) {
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
	return strings.Join(allPaths, "\n"), fb.String(), nil
}

func safeWorkspacePath(workspace, rel string) (string, error) {
	clean := filepath.Clean(filepath.FromSlash(strings.TrimSpace(rel)))
	if clean == "." || filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("非法文件路径: %q", rel)
	}
	segments := strings.Split(clean, string(filepath.Separator))
	for i, seg := range segments {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("非法文件路径: %q", rel)
		}
		if strings.EqualFold(seg, ".git") {
			return "", fmt.Errorf("禁止修改 .git 路径: %q", rel)
		}
		cur := filepath.Join(workspace, filepath.Join(segments[:i+1]...))
		if info, err := os.Lstat(cur); err == nil && info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("禁止经过符号链接路径: %q", rel)
		}
	}
	target := filepath.Join(workspace, clean)
	check, err := filepath.Rel(workspace, target)
	if err != nil || check == ".." || strings.HasPrefix(check, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("非法文件路径: %q", rel)
	}
	return target, nil
}

func validateWorkspacePaths(workspace string, repo model.Repository, res llmCodeResult) ([]string, map[string]string, []string, error) {
	if len(res.Changes) > 100 {
		return nil, nil, nil, fmt.Errorf("模型返回的变更文件过多(%d)", len(res.Changes))
	}
	hits := []string{}
	seenHit := map[string]bool{}
	var changeTargets []string
	changeMap := map[string]string{}
	var deletes []string
	addHit := func(p string) {
		if matchProtected(repo.ProtectedPaths, p) && !seenHit[p] {
			seenHit[p] = true
			hits = append(hits, p)
		}
	}
	for _, ch := range res.Changes {
		p, err := cleanRepoRelativePath(ch.Path)
		if err != nil {
			return nil, nil, nil, err
		}
		if len(ch.Content) > 512<<10 {
			return nil, nil, nil, fmt.Errorf("文件 %s 超过 512KB 上限", p)
		}
		target, err := safeWorkspacePath(workspace, p)
		if err != nil {
			return nil, nil, nil, err
		}
		addHit(filepath.ToSlash(p))
		changeTargets = append(changeTargets, target)
		changeMap[p] = ch.Content
	}
	for _, d := range res.Deletes {
		p, err := cleanRepoRelativePath(d)
		if err != nil {
			return nil, nil, nil, err
		}
		if _, err := safeWorkspacePath(workspace, p); err != nil {
			return nil, nil, nil, err
		}
		addHit(filepath.ToSlash(p))
		deletes = append(deletes, p)
	}
	if len(hits) > 0 {
		sort.Strings(hits)
		return nil, nil, nil, errf(http.StatusUnprocessableEntity, "PROTECTED_PATH_BLOCKED", "受保护路径禁止由 AI 修改: "+strings.Join(hits, ", "), map[string]any{"paths": hits})
	}
	return changeTargets, changeMap, deletes, nil
}

func applyWorkspaceChanges(workspace string, repo model.Repository, res llmCodeResult) (int, error) {
	_, contentByPath, deletes, err := validateWorkspacePaths(workspace, repo, res)
	if err != nil {
		return 0, err
	}
	applied := 0
	paths := make([]string, 0, len(contentByPath))
	for p := range contentByPath {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		target, terr := safeWorkspacePath(workspace, p)
		if terr != nil {
			return applied, terr
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return applied, err
		}
		if err := os.WriteFile(target, []byte(contentByPath[p]), 0o644); err != nil {
			return applied, err
		}
		applied++
	}
	for _, p := range deletes {
		target, err := safeWorkspacePath(workspace, p)
		if err != nil {
			return applied, err
		}
		if info, err := os.Lstat(target); err == nil {
			if info.IsDir() {
				return applied, fmt.Errorf("不能删除目录: %s", p)
			}
			if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
				return applied, err
			}
			applied++
		}
	}
	return applied, nil
}

func (s *Service) collectWorkspacePatch(ctx context.Context, workspace, baseSHA string, repo model.Repository) (string, []string, error) {
	return s.collectWorkspacePatchWithGit(ctx, workspace, "", baseSHA, repo)
}

func (s *Service) collectWorkspacePatchWithGit(ctx context.Context, workspace, gitDir, baseSHA string, repo model.Repository) (string, []string, error) {
	gitCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if _, err := runWorkspaceGit(gitCtx, workspace, gitDir, nil, "add", "-A"); err != nil {
		return "", nil, err
	}
	patch, err := runWorkspaceGit(gitCtx, workspace, gitDir, nil, "diff", "--cached", "--binary", "--no-renames", baseSHA)
	if err != nil {
		return "", nil, err
	}
	if strings.TrimSpace(patch) == "" {
		return "", nil, fmt.Errorf("模型未产生任何文件变更")
	}
	if len(patch) > 8<<20 {
		return "", nil, fmt.Errorf("patch 超过 8MB 限制(%d bytes)", len(patch))
	}
	names, err := runWorkspaceGit(gitCtx, workspace, gitDir, nil, "diff", "--cached", "--name-only", "--no-renames", baseSHA)
	if err != nil {
		return "", nil, err
	}
	var files []string
	hits := []string{}
	for _, line := range strings.Split(names, "\n") {
		p := strings.TrimSpace(line)
		if p == "" {
			continue
		}
		files = append(files, p)
		if matchProtected(repo.ProtectedPaths, p) {
			hits = append(hits, p)
		}
	}
	if len(files) == 0 {
		return "", nil, fmt.Errorf("模型未产生任何文件变更")
	}
	if len(hits) > 0 {
		sort.Strings(hits)
		return "", nil, errf(http.StatusUnprocessableEntity, "PROTECTED_PATH_BLOCKED", "受保护路径禁止由 AI 修改: "+strings.Join(hits, ", "), map[string]any{"paths": hits})
	}
	sort.Strings(files)
	return patch, files, nil
}

// validateWorkspaceChanges stages workspace changes, rejects protected paths,
// and returns the changed files. It is used before sandbox tests so a forbidden
// edit fails fast without running untrusted commands.
func validateWorkspaceChanges(ctx context.Context, workspace, gitDir, baseSHA string, repo model.Repository) ([]string, error) {
	gitCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if _, err := runWorkspaceGit(gitCtx, workspace, gitDir, nil, "add", "-A"); err != nil {
		return nil, err
	}
	names, err := runWorkspaceGit(gitCtx, workspace, gitDir, nil, "diff", "--cached", "--name-only", "--no-renames", baseSHA)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, line := range strings.Split(names, "\n") {
		p := strings.TrimSpace(line)
		if p != "" {
			files = append(files, p)
		}
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("模型未产生任何文件变更")
	}
	hits := []string{}
	for _, p := range files {
		if matchProtected(repo.ProtectedPaths, p) {
			hits = append(hits, p)
		}
	}
	if len(hits) > 0 {
		sort.Strings(hits)
		return nil, errf(http.StatusUnprocessableEntity, "PROTECTED_PATH_BLOCKED", "受保护路径禁止由 AI 修改: "+strings.Join(hits, ", "), map[string]any{"paths": hits})
	}
	sort.Strings(files)
	return files, nil
}

func (s *Service) commitAndPushWorktree(ctx context.Context, workspace, gitDir, requester string, repo model.Repository, c *giteaClient, branch, message string) (string, error) {
	auth := s.cloneAuthForRepo(requester, repo, c)
	cloneURL := cleanCloneURL(auth, repo)
	if cloneURL == "" || strings.TrimRight(auth.baseURL, "/") == "" {
		return "", fmt.Errorf("仓库 %s 缺少 Gitea 地址/克隆地址", repo.FullName)
	}
	gitCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if _, err := runWorkspaceGit(gitCtx, workspace, gitDir, nil, "add", "-A"); err != nil {
		return "", err
	}
	if _, err := runWorkspaceGit(gitCtx, workspace, gitDir, nil, "commit", "-m", message); err != nil {
		return "", err
	}
	commitSHA, err := runWorkspaceGit(gitCtx, workspace, gitDir, nil, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	extra := gitAuthEnv(auth)
	if s.Config.SandboxGitInsecureTLS {
		extra = append(extra, "GIT_SSL_NO_VERIFY=1")
	}
	if _, err := runWorkspaceGit(gitCtx, workspace, gitDir, extra, "push", cloneURL, "HEAD:refs/heads/"+branch); err != nil {
		lower := strings.ToLower(err.Error())
		if strings.Contains(lower, "non-fast-forward") || strings.Contains(lower, "fetch first") || strings.Contains(lower, "rejected") {
			return "", errf(http.StatusConflict, "PR_HEAD_CHANGED", "远端分支已更新，无法 fast-forward 推送；请刷新后重试")
		}
		return "", errf(http.StatusBadGateway, "GIT_PUSH_FAILED", "推送分支到 Gitea 失败: "+truncateRunes(err.Error(), 500))
	}
	return strings.TrimSpace(commitSHA), nil
}

func buildResultFromWorkspace(workspace string, base llmCodeResult, files []string) (llmCodeResult, error) {
	out := base
	out.Changes = nil
	out.Deletes = nil
	for _, p := range files {
		target := filepath.Join(workspace, filepath.FromSlash(p))
		info, err := os.Lstat(target)
		if os.IsNotExist(err) {
			out.Deletes = append(out.Deletes, p)
			continue
		}
		if err != nil {
			return out, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return out, fmt.Errorf("patch 含符号链接: %s", p)
		}
		raw, err := os.ReadFile(target)
		if err != nil {
			return out, err
		}
		if len(raw) > 512<<10 {
			return out, fmt.Errorf("文件 %s 超过 512KB 上限", p)
		}
		if !utf8.Valid(raw) || strings.ContainsRune(string(raw), 0) {
			return out, fmt.Errorf("文件 %s 不是 UTF-8 文本,无法通过内容 API 推送", p)
		}
		out.Changes = append(out.Changes, llmFileChange{Path: p, Content: string(raw)})
	}
	if len(out.Changes) == 0 && len(out.Deletes) == 0 {
		return out, fmt.Errorf("没有可推送的文件变更")
	}
	return out, nil
}

func (s *Service) detectWorkspaceTest(workspace string) (command, skipped string) {
	if s != nil && s.serviceCore != nil {
		if c := strings.TrimSpace(s.Config.SandboxTestCmd); c != "" {
			return c, ""
		}
	}
	if _, err := os.Stat(filepath.Join(workspace, "go.mod")); err == nil {
		return "go test ./...", ""
	}
	if raw, err := os.ReadFile(filepath.Join(workspace, "package.json")); err == nil {
		var pkg struct {
			Scripts map[string]string `json:"scripts"`
		}
		if json.Unmarshal(raw, &pkg) == nil && strings.TrimSpace(pkg.Scripts["test"]) != "" {
			if _, err := os.Stat(filepath.Join(workspace, "node_modules")); err != nil {
				if _, err := os.Stat(filepath.Join(workspace, "package-lock.json")); err == nil {
					return "npm ci --no-audit --no-fund && npm test", ""
				}
				return "npm install --no-audit --no-fund && npm test", ""
			}
			return "npm test", ""
		}
	}
	return "", "未检测到 go.mod 或 package.json test 脚本,已跳过测试"
}

func (s *Service) runWorkspaceTests(ctx context.Context, lease *sandbox.Lease, plan testTimeoutPlan) (cmd, skipped string, res sandbox.ExecResult, err error) {
	cmd, skipped = s.detectWorkspaceTest(lease.Workspace)
	if cmd == "" {
		return "", skipped, res, nil
	}
	timeoutSec := plan.Seconds
	if timeoutSec <= 0 {
		timeoutSec = s.clampTestTimeout(0)
	}
	req := sandbox.ExecRequest{
		Command: []string{"sh", "-c", cmd},
		Env:     map[string]string{"CI": "true"},
	}
	isDocker := lease.Mode == "docker"
	if isDocker {
		// Kill only the test process inside the container, leaving the sandbox
		// and workspace intact; DockerRuntime.Exec itself aborts the container
		// when its own deadline fires.
		req.Command = []string{"timeout", "--kill-after=5s", fmt.Sprintf("%ds", timeoutSec), "sh", "-c", cmd}
		req.Timeout = time.Duration(timeoutSec+20) * time.Second
	} else {
		req.Timeout = time.Duration(timeoutSec) * time.Second
	}
	started := time.Now()
	res, err = s.Sandbox.Exec(ctx, lease, req)
	elapsed := time.Since(started)
	if errors.Is(err, sandbox.ErrAborted) || ctx.Err() != nil {
		return cmd, "", res, errRunCancelled
	}
	timedOut := errors.Is(err, sandbox.ErrTimeout)
	if !timedOut && err == nil && isDocker && (res.ExitCode == 124 || res.ExitCode == 137) {
		timedOut = true
	}
	if timedOut {
		msg := s.testTimeoutMessage(cmd, timeoutSec, elapsed, res)
		return cmd, "", res, errf(http.StatusGatewayTimeout, "SANDBOX_TEST_TIMEOUT", msg, map[string]any{
			"command": cmd, "timeout_sec": timeoutSec, "elapsed_ms": elapsed.Milliseconds(),
			"stdout": truncateRunes(strings.TrimSpace(res.Stdout), 2000), "stderr": truncateRunes(strings.TrimSpace(res.Stderr), 2000),
		})
	}
	if err != nil {
		return cmd, "", res, errf(http.StatusBadGateway, "SANDBOX_EXEC_FAILED", "沙箱执行失败: "+err.Error())
	}
	return cmd, "", res, nil
}

func (s *Service) testTimeoutMessage(cmd string, timeoutSec int, elapsed time.Duration, res sandbox.ExecResult) string {
	msg := fmt.Sprintf("沙箱测试超时: %s (timeout=%ds, elapsed=%.1fs)", cmd, timeoutSec, elapsed.Seconds())
	output := strings.TrimSpace(strings.Join([]string{strings.TrimSpace(res.Stdout), strings.TrimSpace(res.Stderr)}, "\n"))
	if output == "" {
		return msg
	}
	runes := []rune(output)
	if len(runes) > 1200 {
		output = string(runes[len(runes)-1200:])
	}
	return msg + "\n最近输出:\n" + output
}

func parseLLMCodeResult(reply string) (llmCodeResult, error) {
	var res llmCodeResult
	if err := json.Unmarshal([]byte(extractJSON(reply)), &res); err != nil {
		return res, errf(http.StatusBadGateway, "LLM_BAD_JSON", "LLM 返回的代码变更不是合法 JSON: "+err.Error())
	}
	if len(res.Changes) == 0 && len(res.Deletes) == 0 {
		return res, fmt.Errorf("模型未返回任何文件变更")
	}
	return res, nil
}

func (s *Service) runSandboxContext(runID string) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		ticker := time.NewTicker(350 * time.Millisecond)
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

func (s *Service) acquireSandboxLease(ctx context.Context, run model.Run, repo model.Repository) (*sandbox.Lease, error) {
	labels := map[string]string{
		"wb.managed": "true", "wb.run_id": run.ID, "wb.host_id": s.Config.HostID,
		"wb.worker_id": s.Config.WorkerID, "wb.repository_id": repo.ID,
	}
	lease, err := s.Sandbox.Acquire(ctx, sandbox.AcquireRequest{
		RunID: run.ID, Image: s.Config.SandboxImage, CPUCores: s.Config.CPUQuota,
		MemoryMB:    int64(s.Config.MemPerSandboxGB) * 1024,
		NetworkMode: s.Config.SandboxNetwork, Labels: labels,
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil, errRunCancelled
		}
		return nil, errf(http.StatusBadGateway, "SANDBOX_ACQUIRE_FAILED", "创建沙箱失败("+s.Sandbox.Mode()+"): "+err.Error())
	}
	s.auditAs(run.Requester, "sandbox.acquire", "run", run.ID, map[string]any{"mode": lease.Mode, "container": lease.ContainerName, "image": lease.Image, "workspace": filepath.Base(lease.Workspace)})
	return lease, nil
}

func (s *Service) releaseSandboxLease(run model.Run, lease *sandbox.Lease) {
	if lease == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := s.Sandbox.Release(ctx, lease); err != nil {
		slog.Warn("sandbox release failed", "run_id", run.ID, "error", err)
	}
}

func (s *Service) prepareSandboxRepo(ctx context.Context, run model.Run, repo model.Repository, c *giteaClient, branch string, ms []string) (*sandbox.Lease, string, time.Time, error) {
	seq := 1
	started := s.stepStart(run, ms, seq)
	lease, err := s.acquireSandboxLease(ctx, run, repo)
	if err != nil {
		s.stepFailed(run, ms, seq, started, err.Error())
		return nil, "", started, err
	}
	baseSHA, err := s.cloneRepoToWorkspace(ctx, lease, run.Requester, repo, c, branch)
	if err != nil {
		s.stepFailed(run, ms, seq, started, err.Error())
		_ = s.Sandbox.Release(context.Background(), lease)
		if ctx.Err() != nil {
			return nil, "", started, errRunCancelled
		}
		return nil, "", started, errf(http.StatusBadGateway, "SANDBOX_CLONE_FAILED", "克隆仓库到沙箱工作区失败: "+err.Error())
	}
	s.stepDone(run, ms, seq, started, fmt.Sprintf("mode=%s image=%s repo=%s branch=%s base=%s", lease.Mode, lease.Image, repo.FullName, branch, shortSHA(baseSHA)))
	return lease, baseSHA, started, nil
}

// sandboxGenerateApplyTest runs the LLM generation / workspace apply / sandbox
// test / repair / patch collection steps. Step numbers are 1-based.
func (s *Service) sandboxGenerateApplyTest(ctx context.Context, run model.Run, repo model.Repository, lease *sandbox.Lease, baseSHA string, ms []string, system, user string, llm *llmClient, stepGen, stepApply, stepTest, stepPatch int) (llmCodeResult, string, []string, string, error) {
	// --- generate initial changes ---
	started := s.stepStart(run, ms, stepGen)
	if ctx.Err() != nil {
		s.stepFailed(run, ms, stepGen, started, "已取消")
		return llmCodeResult{}, "", nil, "", errRunCancelled
	}
	reply, err := llm.completeCtx(ctx, system, user)
	if err != nil {
		if ctx.Err() != nil {
			s.stepFailed(run, ms, stepGen, started, "已取消")
			return llmCodeResult{}, "", nil, "", errRunCancelled
		}
		s.stepFailed(run, ms, stepGen, started, err.Error())
		return llmCodeResult{}, "", nil, "", err
	}
	res, err := parseLLMCodeResult(reply)
	if err != nil {
		s.stepFailed(run, ms, stepGen, started, err.Error())
		return llmCodeResult{}, "", nil, "", err
	}
	if strings.TrimSpace(res.Summary) == "" {
		res.Summary = "代码变更"
	}
	summary := res.Summary
	prBody := res.PRBody
	s.stepDone(run, ms, stepGen, started, fmt.Sprintf("模型返回 %d 个文件变更、%d 个删除;summary=%s", len(res.Changes), len(res.Deletes), truncateRunes(summary, 160)))

	// --- apply changes in workspace ---
	applyStart := s.stepStart(run, ms, stepApply)
	if ctx.Err() != nil {
		s.stepFailed(run, ms, stepApply, applyStart, "已取消")
		return llmCodeResult{}, "", nil, "", errRunCancelled
	}
	applied, err := applyWorkspaceChanges(lease.Workspace, repo, res)
	if err != nil {
		s.stepFailed(run, ms, stepApply, applyStart, err.Error())
		return llmCodeResult{}, "", nil, "", err
	}
	applyDetail := fmt.Sprintf("已写入/删除 %d 个路径;受保护路径校验通过", applied)
	s.stepDone(run, ms, stepApply, applyStart, applyDetail)

	// --- test + optional LLM repair loop ---
	maxRepair := s.Config.SandboxMaxRepair
	if maxRepair < 0 {
		maxRepair = 0
	}
	testStarted := s.stepStart(run, ms, stepTest)
	testTotalStart := time.Now()
	_ = testStarted
	var testSummary string
	var patch string
	var files []string
	for attempt := 0; ; attempt++ {
		if ctx.Err() != nil {
			s.stepFailed(run, ms, stepTest, testTotalStart, "已取消")
			return llmCodeResult{}, "", nil, "", errRunCancelled
		}
		testPlan := s.testTimeoutForRun(run)
		cmd, skipped, execRes, err := s.runWorkspaceTests(ctx, lease, testPlan)
		if cmd != "" {
			s.mergeRunMeta(run.ID, map[string]any{"test_command": cmd, "test_timeout_sec": testPlan.Seconds, "test_timeout_source": testPlan.Source})
		}
		if err != nil {
			s.stepFailed(run, ms, stepTest, testTotalStart, err.Error())
			return llmCodeResult{}, "", nil, "", err
		}
		if skipped != "" {
			testSummary = skipped
			s.stepDone(run, ms, stepTest, testTotalStart, skipped)
			break
		}
		output := strings.TrimSpace(execRes.Stdout + "\n" + execRes.Stderr)
		if execRes.ExitCode == 0 {
			testSummary = fmt.Sprintf("%s (exit 0, %s)", cmd, execRes.Duration.Round(time.Millisecond))
			detail := fmt.Sprintf("命令: %s\nexit=0 duration=%s", cmd, execRes.Duration.Round(time.Millisecond))
			if output != "" {
				detail += "\n" + truncateRunes(output, 1400)
			}
			s.stepDone(run, ms, stepTest, testTotalStart, detail)
			break
		}
		failDetail := fmt.Sprintf("命令: %s\nexit=%d duration=%s\n%s", cmd, execRes.ExitCode, execRes.Duration.Round(time.Millisecond), truncateRunes(output, 1600))
		if attempt < maxRepair {
			s.saveRunStep(run.ID, stepTest, "test", ms[stepTest-1], "active", fmt.Sprintf("测试失败(exit %d),请求模型修复(%d/%d)", execRes.ExitCode, attempt+1, maxRepair), time.Since(testTotalStart))
			slog.Info("sandbox test failed, asking model to repair", "run_id", run.ID, "attempt", attempt+1, "exit", execRes.ExitCode)
			repairUser := user + fmt.Sprintf("\n\n上一次变更已在沙箱中运行测试但失败:\n命令: %s\n退出码: %d\n输出:\n%s\n\n请修复测试失败。只返回 JSON 对象,包含需要修改文件的完整最新内容与需要删除的文件;格式与之前相同。",
				cmd, execRes.ExitCode, truncateRunes(output, 6000))
			if ctx.Err() != nil {
				s.stepFailed(run, ms, stepTest, testTotalStart, "已取消")
				return llmCodeResult{}, "", nil, "", errRunCancelled
			}
			reply2, lerr := llm.completeCtx(ctx, system, repairUser)
			if lerr != nil {
				if ctx.Err() != nil {
					s.stepFailed(run, ms, stepTest, testTotalStart, "已取消")
					return llmCodeResult{}, "", nil, "", errRunCancelled
				}
				s.stepFailed(run, ms, stepTest, testTotalStart, lerr.Error())
				return llmCodeResult{}, "", nil, "", lerr
			}
			res2, perr := parseLLMCodeResult(reply2)
			if perr != nil {
				s.stepFailed(run, ms, stepTest, testTotalStart, perr.Error())
				return llmCodeResult{}, "", nil, "", perr
			}
			if strings.TrimSpace(res2.Summary) != "" {
				summary = res2.Summary
			}
			if strings.TrimSpace(res2.PRBody) != "" {
				prBody = res2.PRBody
			}
			applied2, aerr := applyWorkspaceChanges(lease.Workspace, repo, res2)
			if aerr != nil {
				s.stepFailed(run, ms, stepTest, testTotalStart, aerr.Error())
				return llmCodeResult{}, "", nil, "", aerr
			}
			s.saveRunStep(run.ID, stepApply, "step", ms[stepApply-1], "done",
				fmt.Sprintf("第 %d 次修复已应用 %d 个路径;受保护路径校验通过", attempt+1, applied2), time.Since(applyStart))
			res = res2
			continue
		}
		s.stepFailed(run, ms, stepTest, testTotalStart, failDetail)
		return llmCodeResult{}, "", nil, "", errf(http.StatusUnprocessableEntity, "SANDBOX_TESTS_FAILED",
			fmt.Sprintf("沙箱测试失败(%s, exit %d): %s", cmd, execRes.ExitCode, truncateRunes(output, 600)),
			map[string]any{"command": cmd, "exit_code": execRes.ExitCode, "output": truncateRunes(output, 4000)})
	}

	// --- collect patch & final change set from workspace ---
	patchStart := s.stepStart(run, ms, stepPatch)
	if ctx.Err() != nil {
		s.stepFailed(run, ms, stepPatch, patchStart, "已取消")
		return llmCodeResult{}, "", nil, "", errRunCancelled
	}
	patch, files, err = s.collectWorkspacePatch(ctx, lease.Workspace, baseSHA, repo)
	if err != nil {
		s.stepFailed(run, ms, stepPatch, patchStart, err.Error())
		return llmCodeResult{}, "", nil, "", err
	}
	finalRes, err := buildResultFromWorkspace(lease.Workspace, res, files)
	if err != nil {
		s.stepFailed(run, ms, stepPatch, patchStart, err.Error())
		return llmCodeResult{}, "", nil, "", err
	}
	finalRes.Summary = summary
	finalRes.PRBody = prBody
	finalRes.Tests = testSummary
	sum := sha256.Sum256([]byte(patch))
	patchSHA := hex.EncodeToString(sum[:])
	s.stepDone(run, ms, stepPatch, patchStart, fmt.Sprintf("patch %d bytes · sha256 %s · %d files: %s", len(patch), shortSHA(patchSHA), len(files), strings.Join(files, ", ")))
	return finalRes, patch, files, testSummary, nil
}

// ---------- implement (normal) ----------

func (s *Service) completeImplementSandboxed(run model.Run) error {
	if run.Mode == model.RunModeContinuePR {
		if s.devAgentMode() != "dsh" {
			return errf(http.StatusConflict, "CONTINUE_PR_UNSUPPORTED", "旧 LLM 结构化 JSON 回退路径不支持 continue_pr，请使用 WB_DEV_AGENT=dsh 或普通 implement")
		}
		if s.Sandbox == nil || s.Sandbox.Mode() != "docker" {
			return errf(http.StatusServiceUnavailable, "DSH_SANDBOX_REQUIRED", "continue_pr 的 DSH 模式需要 Docker 沙箱")
		}
		return s.completeContinuePRDSH(run)
	}
	if s.devAgentMode() == "dsh" {
		if s.Sandbox == nil || s.Sandbox.Mode() != "docker" {
			return errf(http.StatusServiceUnavailable, "DSH_SANDBOX_REQUIRED", "开发助手 DSH 模式需要 Docker 沙箱；请启用 Docker 并构建带 DSH 的沙箱镜像，或设置 WB_DEV_AGENT=llm 回退到旧结构化 JSON 路径")
		}
		return s.completeImplementDSH(run)
	}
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
	ms := milestones(run.Kind, run.Mode)
	ctx, cancel := s.runSandboxContext(run.ID)
	defer cancel()

	lease, baseSHA, _, err := s.prepareSandboxRepo(ctx, run, repo, c, baseBranch, ms)
	if err != nil {
		return err
	}
	defer s.releaseSandboxLease(run, lease)

	// step 2: context from workspace
	step2 := s.stepStart(run, ms, 2)
	treeText, filesText, err := collectWorkspaceContext(lease.Workspace, task.Title+" "+task.Summary, 20, 80<<10)
	if err != nil {
		s.stepFailed(run, ms, 2, step2, err.Error())
		return err
	}
	user := fmt.Sprintf("仓库: %s\n基准分支: %s\n\n需求: %s\n%s\n\n任务: %s\n任务说明: %s\n任务正文:\n%s\n\n仓库文件树:\n%s\n\n相关文件内容:\n%s",
		repo.FullName, baseBranch, reqTitle, truncateRunes(reqBody, 4000), task.Title, task.Summary, task.BodyMD, treeText, filesText)
	system := s.assistantSystemPrompt(asst, "implement") + llmCodeSchemaHint()
	s.stepDone(run, ms, 2, step2, fmt.Sprintf("读取 %d 行文件树;从沙箱工作区加载相关文件 %d 字节", len(strings.Split(treeText, "\n")), len(filesText)))

	res, patch, files, testSummary, err := s.sandboxGenerateApplyTest(ctx, run, repo, lease, baseSHA, ms, system, user, llm, 3, 4, 5, 6)
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return errRunCancelled
	}

	// step 7: push branch + create PR
	step7 := s.stepStart(run, ms, 7)
	branch := fmt.Sprintf("req-%s/task-%s-%s", shortReq(task.RequirementID), shortID(task.ID), randHex(8))
	if err := c.createBranch(owner, name, branch, baseBranch); err != nil {
		s.stepFailed(run, ms, 7, step7, err.Error())
		return giteaToAPIError(err)
	}
	applied, err := applyGiteaChanges(c, owner, name, branch, "feat: "+task.Title, res)
	if err != nil {
		s.stepFailed(run, ms, 7, step7, err.Error())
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
		s.stepFailed(run, ms, 7, step7, err.Error())
		return giteaToAPIError(err)
	}
	prID := prIDFor(repo.ID, gp.Number)
	s.upsertGiteaPR(repo, gp, task.ID, "agent")
	_, gp, filesAfter, serr := s.syncPullFull(c, repo, gp.Number)
	if serr != nil {
		s.stepFailed(run, ms, 7, step7, serr.Error())
		return serr
	}
	base, _ := s.loadPRBase(prID)
	s.stepDone(run, ms, 7, step7, fmt.Sprintf("branch=%s PR #%d head=%s; Gitea 应用 %d 个路径;沙箱 patch %d bytes (%d 文件)", branch, gp.Number, shortSHA(gp.Head.SHA), applied, len(patch), len(files)))
	payload := map[string]any{
		"version": 1, "type": "dev_result", "is_fix": false,
		"summary": res.Summary, "pr_id": prID, "pr_number": gp.Number, "repo_name": repo.Name,
		"branch": branch, "files_count": len(filesAfter), "tests": testSummary, "issue_number": issueNo,
		"protected_hits": base.ProtectedHits, "sandbox_mode": lease.Mode, "sandbox_image": lease.Image,
	}
	if run.PlaceholderCommentID != "" {
		s.finishComment(run.PlaceholderCommentID, payload)
		s.Hub.Publish("comment.updated", map[string]any{"comment_id": run.PlaceholderCommentID, "run_id": run.ID, "state": "done", "requirement_id": run.RequirementID, "pull_request_id": prID})
	}
	s.addSystemComment("pull_request", prID, fmt.Sprintf("开发助手已在 %s 沙箱中完成实现并创建 PR #%d(%s -> %s),变更 %d 个文件;测试:%s。", lease.Mode, gp.Number, branch, baseBranch, applied, testSummary))
	s.addNotification("run_finished", fmt.Sprintf("开发助手完成实现:%s -> PR #%d", task.Title, gp.Number), "/pulls/"+prID)
	s.Hub.Publish("pull.updated", map[string]any{"pull_request_id": prID, "repository_id": repo.ID, "task_id": task.ID, "state": model.PRStateOpen, "head_sha": gp.Head.SHA})
	s.Hub.Publish("task.updated", map[string]any{"task_id": task.ID, "requirement_id": task.RequirementID, "action": "pr_created"})
	s.Hub.Publish("requirement.updated", map[string]any{"requirement_id": task.RequirementID})
	s.auditAs(run.Requester, "pull_request.create", "pull_request", prID, map[string]any{
		"source": "agent", "run_id": run.ID, "gitea_pr": gp.Number, "sandbox_mode": lease.Mode,
		"tests": testSummary, "patch_sha256": shortSHA(fmt.Sprintf("%x", sha256.Sum256([]byte(patch)))),
	})
	s.runEmitSucceeded(run, map[string]any{"pull_request_id": prID, "sandbox_mode": lease.Mode})
	return nil
}

// ---------- fix findings ----------

func (s *Service) completeFixFindingsSandboxed(run model.Run) error {
	if s.devAgentMode() == "dsh" {
		if s.Sandbox == nil || s.Sandbox.Mode() != "docker" {
			return errf(http.StatusServiceUnavailable, "DSH_SANDBOX_REQUIRED", "开发助手 DSH 模式需要 Docker 沙箱；请启用 Docker 并构建带 DSH 的沙箱镜像，或设置 WB_DEV_AGENT=llm 回退到旧结构化 JSON 路径")
		}
		return s.completeFixFindingsDSH(run)
	}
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
	ms := milestones(run.Kind, run.Mode)
	ctx, cancel := s.runSandboxContext(run.ID)
	defer cancel()

	lease, baseSHA, _, err := s.prepareSandboxRepo(ctx, run, repo, c, base.HeadRef, ms)
	if err != nil {
		return err
	}
	defer s.releaseSandboxLease(run, lease)

	// step 2: findings + files from workspace
	step2 := s.stepStart(run, ms, 2)
	var findingsText strings.Builder
	for _, f := range selected {
		findingsText.WriteString(fmt.Sprintf("- [%s] %s:%d-%d %s\n  建议: %s\n", f.severity, f.file, f.lineStart, f.lineEnd, f.body, f.suggestion))
	}
	var filesText strings.Builder
	for fp := range fileSet {
		target, perr := safeWorkspacePath(lease.Workspace, fp)
		if perr != nil {
			continue
		}
		raw, rerr := os.ReadFile(target)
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
	s.stepDone(run, ms, 2, step2, fmt.Sprintf("读取 %d 项待修复 finding、%d 个相关文件;沙箱 base=%s", len(selected), len(fileSet), shortSHA(baseSHA)))

	res, patch, files, testSummary, err := s.sandboxGenerateApplyTest(ctx, run, repo, lease, baseSHA, ms, system, user, llm, 3, 4, 5, 6)
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return errRunCancelled
	}

	// step 7: push to current PR branch + update findings
	step7 := s.stepStart(run, ms, 7)
	applied, err := applyGiteaChanges(c, owner, name, base.HeadRef, "fix: apply accepted review suggestions", res)
	if err != nil {
		s.stepFailed(run, ms, 7, step7, err.Error())
		return err
	}
	gp, err := c.getPull(owner, name, base.Number)
	if err != nil {
		s.stepFailed(run, ms, 7, step7, err.Error())
		return giteaToAPIError(err)
	}
	newHead := gp.Head.SHA
	now := nowRFC()
	for _, f := range selected {
		_, _ = s.DB.Exec(`UPDATE findings SET status=?, fixed_commit_sha=?, accepted_by=?, accepted_at=?, resolved_by=?, resolved_at=?, updated_at=? WHERE id=?`,
			model.FindingAccepted, newHead, run.Requester, now, run.Requester, now, now, f.id)
		s.Hub.Publish("finding.updated", map[string]any{"finding_id": f.id, "pr_id": run.PullRequestID, "status": model.FindingAccepted})
	}
	_, gp, filesAfter, serr := s.syncPullFull(c, repo, base.Number)
	if serr != nil {
		s.stepFailed(run, ms, 7, step7, serr.Error())
		return serr
	}
	loaded, _ := s.loadPRBase(run.PullRequestID)
	s.stepDone(run, ms, 7, step7, fmt.Sprintf("branch=%s new_head=%s; Gitea 应用 %d 个路径;沙箱 patch %d bytes (%d 文件);findings accepted=%d", base.HeadRef, shortSHA(newHead), applied, len(patch), len(files), len(selected)))
	payload := map[string]any{
		"version": 1, "type": "dev_result", "is_fix": true,
		"summary": fmt.Sprintf("已在 %s 沙箱按 %d 项审查建议验证并在 Gitea 追加提交 %s(未新建 PR)。", lease.Mode, len(selected), shortSHA(newHead)),
		"pr_id":   run.PullRequestID, "pr_number": gp.Number, "repo_name": repo.Name, "branch": base.HeadRef,
		"files_count": len(filesAfter), "tests": testSummary, "fixed_findings": len(selected), "applied": applied,
		"issue_number": nil, "protected_hits": loaded.ProtectedHits, "sandbox_mode": lease.Mode, "sandbox_image": lease.Image,
	}
	if run.PlaceholderCommentID != "" {
		s.finishComment(run.PlaceholderCommentID, payload)
		s.Hub.Publish("comment.updated", map[string]any{"comment_id": run.PlaceholderCommentID, "run_id": run.ID, "state": "done", "pull_request_id": run.PullRequestID})
	}
	s.addNotification("run_finished", fmt.Sprintf("开发助手已修复 %d 项审查建议:%s #%d", len(selected), repo.Name, base.Number), "/pulls/"+run.PullRequestID)
	s.Hub.Publish("pull.updated", map[string]any{"pull_request_id": run.PullRequestID, "head_sha": newHead})
	s.Hub.Publish("finding.updated", map[string]any{"pr_id": run.PullRequestID})
	s.auditAs(run.Requester, "fix_findings.complete", "pull_request", run.PullRequestID, map[string]any{
		"run_id": run.ID, "head_sha": newHead, "findings": len(selected), "sandbox_mode": lease.Mode, "tests": testSummary,
	})
	s.runEmitSucceeded(run, nil)
	return nil
}
