package service

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"mini-workflow/internal/model"
	"mini-workflow/internal/sandbox"
)

const dshDevRules = `你正在无凭证隔离沙箱容器内直接修改仓库代码。工作目录是 /workspace（仓库根目录，不含 .git）；你可以使用 read/grep/glob/edit/apply_patch 和 bash 工具。
要求：
- 先阅读相关源码和测试，再修改；只修改实现任务/审查修复所必需的文件，保持改动聚焦。
- 所有修改必须留在 /workspace 内；禁止访问或修改 /workspace 之外的路径。
- 可以使用 bash 运行测试、构建、lint；禁止 git commit、git push、修改远程仓库或修改后端服务。
- 不要访问网络或调用 web 工具。
- 完成后用简洁纯文本总结修改内容、运行过的验证命令和结果；不要输出 Markdown 代码围栏。`

func (s *Service) devAgentMode() string {
	mode := strings.ToLower(strings.TrimSpace(s.Config.DevAgentMode))
	if mode == "" {
		return "dsh"
	}
	return mode
}

func (s *Service) dshHostGateway() string {
	v := strings.TrimSpace(s.Config.DSHHostGateway)
	if v == "" {
		return "host.docker.internal"
	}
	return v
}

// dshContainerBaseURL rewrites a provider URL that points at the host loopback
// so it is reachable from inside the Docker sandbox. External provider URLs are
// left unchanged.
func (s *Service) dshContainerBaseURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if s.Sandbox == nil || s.Sandbox.Mode() != "docker" {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}
	host := strings.ToLower(u.Hostname())
	if host != "localhost" && host != "127.0.0.1" && host != "::1" {
		return raw
	}
	port := u.Port()
	if port == "" {
		if strings.EqualFold(u.Scheme, "https") {
			port = "443"
		} else {
			port = "80"
		}
	}
	u.Host = s.dshHostGateway() + ":" + port
	return u.String()
}

func (s *Service) acquireDevSandboxLease(ctx context.Context, run model.Run, repo model.Repository, containerBaseURL string) (*sandbox.Lease, error) {
	labels := map[string]string{
		"wb.managed": "true", "wb.run_id": run.ID, "wb.host_id": s.Config.HostID,
		"wb.worker_id": s.Config.WorkerID, "wb.repository_id": repo.ID, "wb.agent": "dsh-dev",
	}
	egress, eerr := s.dshEgressSettingsForURL(containerBaseURL)
	if eerr != nil {
		return nil, eerr
	}
	lease, err := s.Sandbox.Acquire(ctx, sandbox.AcquireRequest{
		RunID:              run.ID,
		Image:              s.Config.SandboxImage,
		CPUCores:           s.Config.CPUQuota,
		MemoryMB:           int64(s.Config.MemPerSandboxGB) * 1024,
		NetworkMode:        egress.NetworkMode,
		ExecTmpfs:          true,
		TmpfsMB:            s.Config.DSHDevTmpfsMB,
		EgressAllow:        egress.EgressAllow,
		EgressAllowPrivate: egress.AllowPrivate,
		EgressNetwork:      egress.EgressNetwork,
		Labels:             labels,
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil, errRunCancelled
		}
		return nil, errf(http.StatusBadGateway, "SANDBOX_ACQUIRE_FAILED", "创建 DSH 沙箱失败("+s.Sandbox.Mode()+"): "+err.Error())
	}
	network := egress.NetworkMode
	if len(egress.EgressAllow) > 0 {
		network = "proxy:" + egress.EgressNetwork
	}
	s.auditAs(run.Requester, "sandbox.acquire", "run", run.ID, map[string]any{
		"mode": lease.Mode, "container": lease.ContainerName, "image": lease.Image,
		"workspace": filepath.Base(lease.Workspace), "agent": "dsh-dev", "network": network,
		"egress_allow": egress.EgressAllow,
	})
	return lease, nil
}

// prepareDSHRepo clones the repository into the sandbox workspace, then moves
// .git outside that workspace so the writable agent cannot tamper with Git
// metadata or hooks. Host-side Git operations use GIT_DIR/GIT_WORK_TREE.
func (s *Service) prepareDSHRepo(ctx context.Context, run model.Run, repo model.Repository, c *giteaClient, branch string, ms []string, containerBaseURL string) (*sandbox.Lease, string, string, error) {
	seq := 1
	started := s.stepStart(run, ms, seq)
	lease, err := s.acquireDevSandboxLease(ctx, run, repo, containerBaseURL)
	if err != nil {
		s.stepFailed(run, ms, seq, started, err.Error())
		return nil, "", "", err
	}
	baseSHA, err := s.cloneRepoToWorkspace(ctx, lease, run.Requester, repo, c, branch)
	if err != nil {
		s.stepFailed(run, ms, seq, started, err.Error())
		_ = s.Sandbox.Release(context.Background(), lease)
		if ctx.Err() != nil {
			return nil, "", "", errRunCancelled
		}
		return nil, "", "", errf(http.StatusBadGateway, "SANDBOX_CLONE_FAILED", "克隆仓库到 DSH 沙箱工作区失败: "+err.Error())
	}
	srcGit := filepath.Join(lease.Workspace, ".git")
	gitDir := filepath.Join(filepath.Dir(lease.Workspace), "."+filepath.Base(lease.Workspace)+".git")
	_ = os.RemoveAll(gitDir)
	if err := os.Rename(srcGit, gitDir); err != nil {
		s.stepFailed(run, ms, seq, started, err.Error())
		_ = s.Sandbox.Release(context.Background(), lease)
		return nil, "", "", fmt.Errorf("隔离工作区 Git 元数据失败: %w", err)
	}
	s.stepDone(run, ms, seq, started, fmt.Sprintf("mode=%s image=%s repo=%s branch=%s base=%s; 仓库 .git 已移出 Agent 可写工作区", lease.Mode, lease.Image, repo.FullName, branch, shortSHA(baseSHA)))
	return lease, gitDir, baseSHA, nil
}

func (s *Service) releaseDSHRepo(run model.Run, lease *sandbox.Lease, gitDir string) {
	if gitDir != "" {
		_ = os.RemoveAll(gitDir)
	}
	s.releaseSandboxLease(run, lease)
}

func writeDSHDevConfig(workspace, patch string) error {
	dir := filepath.Join(workspace, ".wb-dsh")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "dsh-patch.yml"), []byte(patch), 0o600)
}

func cleanupDSHWorkspace(workspace string) {
	_ = os.RemoveAll(filepath.Join(workspace, ".wb-dsh"))
	// The agent must not create .git in its workspace; remove any stray
	// metadata before host-side patch collection.
	_ = os.RemoveAll(filepath.Join(workspace, ".git"))
}

func (s *Service) recordDSHToolSteps(run model.Run, res dshRunResult, seqBase int) {
	for i, ev := range res.ToolEvents {
		state := ev.Status
		switch state {
		case "completed", "succeeded", "success":
			state = "done"
		case "error", "errored":
			state = "failed"
		}
		if state == "" {
			state = "done"
		}
		if ev.Error != "" {
			state = "failed"
		}
		label := "DSH 工具: " + ev.Tool
		if ev.Tool == "" {
			label = "DSH 工具结果"
		}
		detail := strings.TrimSpace(ev.Input)
		if ev.Result != "" {
			if detail != "" {
				detail += "\n"
			}
			detail += ev.Result
		}
		if ev.Error != "" {
			if detail != "" {
				detail += "\n"
			}
			detail += "error: " + ev.Error
		}
		s.saveRunStep(run.ID, seqBase+i, "tool", label, state, truncateRunes(detail, 1800), 0)
	}
	_, _ = s.trimRunLogBudget(run.ID)
}

func buildDSHImplementPrompt(repo model.Repository, branch, baseSHA, reqTitle, reqBody string, task model.Task) string {
	var b strings.Builder
	fmt.Fprintf(&b, "仓库: %s\n基准分支: %s\n基准提交: %s\n工作目录: /workspace（仓库根目录，不含 .git）\n\n", repo.FullName, branch, baseSHA)
	fmt.Fprintf(&b, "需求标题: %s\n需求正文:\n%s\n\n", reqTitle, truncateRunes(reqBody, 6000))
	fmt.Fprintf(&b, "任务: %s\n任务摘要: %s\n", task.Title, task.Summary)
	if strings.TrimSpace(task.BodyMD) != "" {
		fmt.Fprintf(&b, "任务正文:\n%s\n", truncateRunes(task.BodyMD, 12000))
	}
	b.WriteString("\n请直接在当前 /workspace 完成实现：先阅读相关源码和测试，修改代码，运行仓库中的测试/构建命令。不要 git commit/push，所有修改会由宿主在运行结束后统一校验并发布。最后用纯文本总结修改内容、测试命令和结果。")
	return b.String()
}

func buildDSHFixFindingsPrompt(repo model.Repository, prNumber int, branch, baseSHA string, findings []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "仓库: %s\nPR #%d 当前分支: %s\n基准提交: %s\n工作目录: /workspace（仓库根目录，不含 .git）\n\n", repo.FullName, prNumber, branch, baseSHA)
	b.WriteString("需要修复的审查意见：\n")
	for _, f := range findings {
		b.WriteString("- " + f + "\n")
	}
	b.WriteString("\n请直接在当前 /workspace 修复上述审查意见，运行相关测试/构建验证，并把改动保留在工作区。不要 git commit/push，不要新建 PR，所有修改由宿主统一校验后追加到当前 PR 分支。最后用纯文本总结修复内容、测试命令和结果。")
	return b.String()
}

type dshDevOutcome struct {
	Summary     string
	Patch       string
	Files       []string
	TestSummary string
	Result      dshRunResult
}

// executeDSHDev runs steps 2-6 for a DSH development run: config/prompt, DSH
// agent, protected-path validation, sandbox verification/repair, and patch
// collection. Step 1 is prepared by prepareDSHRepo; publishing is step 7.
func (s *Service) executeDSHDev(ctx context.Context, run model.Run, repo model.Repository, lease *sandbox.Lease, gitDir, baseSHA string, ms []string, patchYAML, prompt, apiKey string, testPlan testTimeoutPlan) (dshDevOutcome, error) {
	var out dshDevOutcome
	step2 := s.stepStart(run, ms, 2)
	if err := writeDSHDevConfig(lease.Workspace, patchYAML); err != nil {
		s.stepFailed(run, ms, 2, step2, err.Error())
		return out, err
	}
	timeout := s.Config.DSHTimeout
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	runAgent := func(ask, sessionID string) (dshRunResult, error) {
		return s.runDSHInSandbox(ctx, lease, dshRunRequest{
			Bin:            s.Config.DSHDevBin,
			PatchPath:      dshSandboxConfigDir + "/dsh-patch.yml",
			DSHHome:        dshSandboxHome,
			SessionID:      sessionID,
			Prompt:         ask,
			PermissionMode: "wb-dev",
			APIKeyEnv:      dshProviderKeyEnv,
			APIKey:         apiKey,
			Timeout:        timeout,
		})
	}
	s.stepDone(run, ms, 2, step2, fmt.Sprintf("已准备 DSH wb-dev 配置与任务 prompt；模型=%s provider=%s", s.dshHostGateway(), repo.FullName))

	// step 3: run DSH agent inside the sandbox.
	step3 := s.stepStart(run, ms, 3)
	res, err := runAgent(prompt, "")
	if err != nil {
		s.stepFailed(run, ms, 3, step3, err.Error())
		return out, err
	}
	s.recordDSHToolSteps(run, res, 100)
	s.stepDone(run, ms, 3, step3, fmt.Sprintf("DSH session=%s tools=%d tokens=%d", shortSHA(res.SessionID), res.ToolCallCount, res.Usage.TotalTokens))
	cleanupDSHWorkspace(lease.Workspace)

	// step 4: verify the agent stayed inside protected paths.
	step4 := s.stepStart(run, ms, 4)
	files, err := validateWorkspaceChanges(ctx, lease.Workspace, gitDir, baseSHA, repo)
	if err != nil {
		s.stepFailed(run, ms, 4, step4, err.Error())
		return out, err
	}
	s.stepDone(run, ms, 4, step4, fmt.Sprintf("DSH 在沙箱修改 %d 个路径;受保护路径校验通过: %s", len(files), strings.Join(files, ", ")))

	// step 5: host-side verification; on failure ask DSH to continue in the
	// same session/workspace up to SandboxMaxRepair times.
	maxRepair := s.Config.SandboxMaxRepair
	if maxRepair < 0 {
		maxRepair = 0
	}
	s.stepStart(run, ms, 5)
	testStarted := time.Now()
	var testSummary string
	for attempt := 0; ; attempt++ {
		if ctx.Err() != nil {
			s.stepFailed(run, ms, 5, testStarted, "已取消")
			return out, errRunCancelled
		}
		cmd, skipped, execRes, err := s.runWorkspaceTests(ctx, lease, testPlan)
		if cmd != "" {
			s.mergeRunMeta(run.ID, map[string]any{"test_command": cmd, "test_timeout_sec": testPlan.Seconds, "test_timeout_source": testPlan.Source})
		}
		if err != nil {
			s.stepFailed(run, ms, 5, testStarted, err.Error())
			return out, err
		}
		if skipped != "" {
			testSummary = skipped
			s.stepDone(run, ms, 5, testStarted, skipped)
			break
		}
		output := strings.TrimSpace(execRes.Stdout + "\n" + execRes.Stderr)
		if execRes.ExitCode == 0 {
			testSummary = fmt.Sprintf("%s (exit 0, %s)", cmd, execRes.Duration.Round(time.Millisecond))
			detail := fmt.Sprintf("命令: %s\nexit=0 timeout=%ds duration=%s", cmd, testPlan.Seconds, execRes.Duration.Round(time.Millisecond))
			if output != "" {
				detail += "\n" + truncateRunes(output, 1400)
			}
			s.stepDone(run, ms, 5, testStarted, detail)
			break
		}
		failDetail := fmt.Sprintf("命令: %s\nexit=%d timeout=%ds duration=%s\n%s", cmd, execRes.ExitCode, testPlan.Seconds, execRes.Duration.Round(time.Millisecond), truncateRunes(output, 1600))
		if attempt < maxRepair {
			s.saveRunStep(run.ID, 5, "test", ms[4], "active", fmt.Sprintf("测试失败(exit %d),请求 DSH 修复(%d/%d)", execRes.ExitCode, attempt+1, maxRepair), time.Since(testStarted))
			repairPrompt := prompt + fmt.Sprintf("\n\n上一次沙箱测试失败:\n命令: %s\n退出码: %d\n输出:\n%s\n\n请继续在当前 /workspace 修复失败(不要 git commit/push)，然后重新运行测试并总结。",
				cmd, execRes.ExitCode, truncateRunes(output, 6000))
			if err := writeDSHDevConfig(lease.Workspace, patchYAML); err != nil {
				s.stepFailed(run, ms, 5, testStarted, err.Error())
				return out, err
			}
			res2, rerr := runAgent(repairPrompt, res.SessionID)
			if rerr != nil {
				s.stepFailed(run, ms, 5, testStarted, rerr.Error())
				return out, rerr
			}
			s.recordDSHToolSteps(run, res2, 100+(attempt+1)*100)
			cleanupDSHWorkspace(lease.Workspace)
			files, err = validateWorkspaceChanges(ctx, lease.Workspace, gitDir, baseSHA, repo)
			if err != nil {
				s.stepFailed(run, ms, 5, testStarted, err.Error())
				return out, err
			}
			res = res2
			continue
		}
		s.stepFailed(run, ms, 5, testStarted, failDetail)
		return out, errf(http.StatusUnprocessableEntity, "SANDBOX_TESTS_FAILED",
			fmt.Sprintf("沙箱测试失败(%s, exit %d): %s", cmd, execRes.ExitCode, truncateRunes(output, 600)),
			map[string]any{"command": cmd, "exit_code": execRes.ExitCode, "output": truncateRunes(output, 4000)})
	}

	// step 6: collect patch and re-check protected paths.
	step6 := s.stepStart(run, ms, 6)
	cleanupDSHWorkspace(lease.Workspace)
	patch, files, err := s.collectWorkspacePatchWithGit(ctx, lease.Workspace, gitDir, baseSHA, repo)
	if err != nil {
		s.stepFailed(run, ms, 6, step6, err.Error())
		return out, err
	}
	summary := strings.TrimSpace(res.FinalText)
	if summary == "" {
		summary = "代码变更"
	}
	summary = truncateRunes(summary, 4000)
	sum := sha256.Sum256([]byte(patch))
	patchSHA := fmt.Sprintf("%x", sum[:])
	s.stepDone(run, ms, 6, step6, fmt.Sprintf("patch %d bytes · sha256 %s · %d files: %s", len(patch), shortSHA(patchSHA), len(files), strings.Join(files, ", ")))
	return dshDevOutcome{
		Summary: summary, Patch: patch, Files: files, TestSummary: testSummary, Result: res,
	}, nil
}

func (s *Service) completeImplementDSH(run model.Run) error {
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

	containerBaseURL := s.dshContainerBaseURL(llm.baseURL)
	lease, gitDir, baseSHA, err := s.prepareDSHRepo(ctx, run, repo, c, baseBranch, ms, containerBaseURL)
	if err != nil {
		return err
	}
	defer s.releaseDSHRepo(run, lease, gitDir)

	systemPrompt := s.assistantSystemPrompt(asst, "implement") + "\n\n" + dshDevRules
	patchYAML := buildDSHDevPatch(llm.kind, containerBaseURL, llm.model, systemPrompt)
	prompt := buildDSHImplementPrompt(repo, baseBranch, baseSHA, reqTitle, reqBody, task)
	testPlan := s.testTimeoutForRun(run)
	out, err := s.executeDSHDev(ctx, run, repo, lease, gitDir, baseSHA, ms, patchYAML, prompt, llm.apiKey, testPlan)
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return errRunCancelled
	}

	step7 := s.stepStart(run, ms, 7)
	branch := fmt.Sprintf("req-%s/task-%s-%s", shortReq(task.RequirementID), shortID(task.ID), randHex(8))
	commitSHA, err := s.commitAndPushWorktree(ctx, lease.Workspace, gitDir, run.Requester, repo, c, branch, "feat: "+task.Title)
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
	prBody := out.Summary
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
	s.stepDone(run, ms, 7, step7, fmt.Sprintf("branch=%s commit=%s PR #%d head=%s; DSH 修改 %d 个文件; sandbox patch %d bytes", branch, shortSHA(commitSHA), gp.Number, shortSHA(gp.Head.SHA), len(out.Files), len(out.Patch)))
	payload := map[string]any{
		"version": 1, "type": "dev_result", "is_fix": false,
		"summary": out.Summary, "pr_id": prID, "pr_number": gp.Number, "repo_name": repo.Name,
		"branch": branch, "commit_sha": commitSHA, "base_sha": baseSHA,
		"files_count": len(filesAfter), "tests": out.TestSummary, "issue_number": issueNo,
		"protected_hits": base.ProtectedHits, "sandbox_mode": lease.Mode, "sandbox_image": lease.Image,
		"engine": "dsh", "session_id": out.Result.SessionID, "tool_call_count": out.Result.ToolCallCount,
		"tokens": out.Result.Usage,
	}
	if run.PlaceholderCommentID != "" {
		s.finishComment(run.PlaceholderCommentID, payload)
		s.Hub.Publish("comment.updated", map[string]any{"comment_id": run.PlaceholderCommentID, "run_id": run.ID, "state": "done", "requirement_id": run.RequirementID, "pull_request_id": prID})
	}
	s.addSystemComment("pull_request", prID, fmt.Sprintf("开发助手已在 %s 沙箱中通过 DSH 完成实现并创建 PR #%d（%s -> %s），提交 %s，变更 %d 个文件；测试：%s。", lease.Mode, gp.Number, branch, baseBranch, shortSHA(commitSHA), len(out.Files), out.TestSummary))
	s.addNotification("run_finished", fmt.Sprintf("开发助手完成实现：%s -> PR #%d", task.Title, gp.Number), "/pulls/"+prID)
	s.Hub.Publish("pull.updated", map[string]any{"pull_request_id": prID, "repository_id": repo.ID, "task_id": task.ID, "state": model.PRStateOpen, "head_sha": gp.Head.SHA})
	s.Hub.Publish("task.updated", map[string]any{"task_id": task.ID, "requirement_id": task.RequirementID, "action": "pr_created"})
	s.Hub.Publish("requirement.updated", map[string]any{"requirement_id": task.RequirementID})
	s.mergeRunMeta(run.ID, map[string]any{"dev": map[string]any{
		"engine": "dsh", "session_id": out.Result.SessionID, "tool_call_count": out.Result.ToolCallCount,
		"tokens": out.Result.Usage, "commit_sha": commitSHA, "base_sha": baseSHA, "files": len(out.Files),
	}})
	s.auditAs(run.Requester, "pull_request.create", "pull_request", prID, map[string]any{
		"source": "agent", "run_id": run.ID, "gitea_pr": gp.Number, "sandbox_mode": lease.Mode,
		"tests": out.TestSummary, "commit_sha": commitSHA, "engine": "dsh",
		"patch_sha256": shortSHA(fmt.Sprintf("%x", sha256.Sum256([]byte(out.Patch)))),
	})
	s.runEmitSucceeded(run, map[string]any{"pull_request_id": prID, "sandbox_mode": lease.Mode, "engine": "dsh"})
	return nil
}

func (s *Service) completeFixFindingsDSH(run model.Run) error {
	base, err := s.loadPRBase(run.PullRequestID)
	if err != nil {
		return err
	}
	if base.State != model.PRStateOpen {
		return fmt.Errorf("PR 已关闭，无法追加修复提交")
	}
	repo, err := s.getRepo(base.RepositoryID)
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
	rows, err := s.DB.Query(`SELECT id,severity,file_path,line_start,line_end,body_md,suggestion FROM findings WHERE fix_run_id=? AND status=? ORDER BY rowid`, run.ID, model.FindingFixing)
	if err != nil {
		return err
	}
	type fixF struct {
		id, severity, file, body, suggestion string
		lineStart, lineEnd                   int
	}
	var selected []fixF
	var findingLines []string
	for rows.Next() {
		var f fixF
		if rows.Scan(&f.id, &f.severity, &f.file, &f.lineStart, &f.lineEnd, &f.body, &f.suggestion) == nil {
			selected = append(selected, f)
			findingLines = append(findingLines, fmt.Sprintf("[%s] %s:%d-%d %s 建议: %s", f.severity, f.file, f.lineStart, f.lineEnd, f.body, f.suggestion))
		}
	}
	rows.Close()
	if len(selected) == 0 {
		return fmt.Errorf("没有处于 fixing 状态的审查意见")
	}
	owner, name, err := splitRepoFullName(repo.FullName)
	if err != nil {
		return err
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
	if strings.TrimSpace(base.HeadSHA) != "" && baseSHA != base.HeadSHA {
		return errf(http.StatusConflict, "PR_HEAD_CHANGED", "PR 分支已更新，请刷新后重新发起修复")
	}

	systemPrompt := s.assistantSystemPrompt(asst, "implement") + "\n\n" + dshDevRules
	patchYAML := buildDSHDevPatch(llm.kind, containerBaseURL, llm.model, systemPrompt)
	prompt := buildDSHFixFindingsPrompt(repo, base.Number, base.HeadRef, baseSHA, findingLines)
	testPlan := s.testTimeoutForRun(run)
	out, err := s.executeDSHDev(ctx, run, repo, lease, gitDir, baseSHA, ms, patchYAML, prompt, llm.apiKey, testPlan)
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return errRunCancelled
	}

	step7 := s.stepStart(run, ms, 7)
	commitSHA, err := s.commitAndPushWorktree(ctx, lease.Workspace, gitDir, run.Requester, repo, c, base.HeadRef, "fix: apply accepted review suggestions")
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
	s.stepDone(run, ms, 7, step7, fmt.Sprintf("branch=%s commit=%s new_head=%s; DSH 修改 %d 个文件; findings accepted=%d", base.HeadRef, shortSHA(commitSHA), shortSHA(newHead), len(out.Files), len(selected)))
	payload := map[string]any{
		"version": 1, "type": "dev_result", "is_fix": true,
		"summary": fmt.Sprintf("已在 %s 沙箱通过 DSH 按 %d 项审查建议验证并追加提交 %s（未新建 PR）。", lease.Mode, len(selected), shortSHA(newHead)),
		"pr_id":   run.PullRequestID, "pr_number": gp.Number, "repo_name": repo.Name, "branch": base.HeadRef,
		"commit_sha": commitSHA, "base_sha": baseSHA,
		"files_count": len(filesAfter), "tests": out.TestSummary, "fixed_findings": len(selected), "applied": len(out.Files),
		"issue_number": nil, "protected_hits": loaded.ProtectedHits, "sandbox_mode": lease.Mode, "sandbox_image": lease.Image,
		"engine": "dsh", "session_id": out.Result.SessionID, "tool_call_count": out.Result.ToolCallCount,
		"tokens": out.Result.Usage,
	}
	if run.PlaceholderCommentID != "" {
		s.finishComment(run.PlaceholderCommentID, payload)
		s.Hub.Publish("comment.updated", map[string]any{"comment_id": run.PlaceholderCommentID, "run_id": run.ID, "state": "done", "pull_request_id": run.PullRequestID})
	}
	s.addNotification("run_finished", fmt.Sprintf("开发助手已通过 DSH 修复 %d 项审查建议：%s #%d", len(selected), repo.Name, base.Number), "/pulls/"+run.PullRequestID)
	s.Hub.Publish("pull.updated", map[string]any{"pull_request_id": run.PullRequestID, "head_sha": newHead})
	s.Hub.Publish("finding.updated", map[string]any{"pr_id": run.PullRequestID})
	s.mergeRunMeta(run.ID, map[string]any{"dev": map[string]any{
		"engine": "dsh", "session_id": out.Result.SessionID, "tool_call_count": out.Result.ToolCallCount,
		"tokens": out.Result.Usage, "commit_sha": commitSHA, "base_sha": baseSHA, "files": len(out.Files),
	}})
	s.auditAs(run.Requester, "fix_findings.complete", "pull_request", run.PullRequestID, map[string]any{
		"run_id": run.ID, "head_sha": newHead, "commit_sha": commitSHA, "findings": len(selected),
		"sandbox_mode": lease.Mode, "engine": "dsh", "tests": out.TestSummary,
	})
	s.runEmitSucceeded(run, nil)
	return nil
}
