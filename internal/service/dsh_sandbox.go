package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"mini-workflow/internal/sandbox"
)

const (
	dshSandboxWorkDir    = "/workspace"
	dshSandboxConfigDir  = "/workspace/.wb-dsh"
	dshSandboxPromptFile = dshSandboxConfigDir + "/prompt.txt"
	dshSandboxHome       = "/tmp/dsh-home"
)

// runDSHInSandbox executes one DSH headless run inside the run's sandbox
// container. Prompt text is written into the workspace and fed through stdin by
// a tiny shell wrapper, because Docker's buffered exec API does not expose a
// reliable stdin stream for this path.
func (s *Service) runDSHInSandbox(ctx context.Context, lease *sandbox.Lease, req dshRunRequest) (dshRunResult, error) {
	if lease == nil {
		return dshRunResult{}, errors.New("无效的沙箱租约")
	}
	bin := strings.TrimSpace(req.Bin)
	if bin == "" {
		bin = "/usr/local/bin/dsh"
	}
	configDir := strings.TrimRight(strings.TrimSpace(req.ConfigDir), "/")
	if configDir == "" {
		configDir = dshSandboxConfigDir
	}
	hostConfigDir := strings.TrimSpace(req.HostConfigDir)
	if hostConfigDir == "" {
		if configDir != dshSandboxConfigDir {
			return dshRunResult{}, fmt.Errorf("DSH 配置目录缺少宿主映射: %s", configDir)
		}
		hostConfigDir = filepath.Join(lease.Workspace, ".wb-dsh")
	}
	patchPath := strings.TrimSpace(req.PatchPath)
	if patchPath == "" {
		patchPath = configDir + "/dsh-patch.yml"
	}
	promptContainerPath := configDir + "/prompt.txt"
	dshHome := strings.TrimSpace(req.DSHHome)
	if dshHome == "" {
		dshHome = dshSandboxHome
	}
	promptHost := filepath.Join(hostConfigDir, "prompt.txt")
	if err := os.MkdirAll(filepath.Dir(promptHost), 0o755); err != nil {
		return dshRunResult{}, fmt.Errorf("写入 DSH prompt 失败: %w", err)
	}
	if err := os.WriteFile(promptHost, []byte(req.Prompt), 0o600); err != nil {
		return dshRunResult{}, fmt.Errorf("写入 DSH prompt 失败: %w", err)
	}
	args := []string{
		"--profile", "headless",
		"--patch", patchPath,
		"--json",
		"--permission-mode", req.PermissionMode,
		"--approval-policy", "never",
	}
	if req.SessionID != "" {
		args = append(args, "--session-id", req.SessionID)
	}
	args = append(args, "-")

	// Redirect stdin from the host-written prompt file without interpolating
	// any user-controlled text into the shell command.
	cmd := []string{
		"sh", "-c", `p="$1"; shift; exec "$@" < "$p"`,
		"sh", promptContainerPath, bin,
	}
	cmd = append(cmd, args...)
	env := map[string]string{
		req.APIKeyEnv:            req.APIKey,
		"DSH_HOME":               dshHome,
		"DSH_TELEMETRY_DISABLED": "1",
		"NO_COLOR":               "1",
	}
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = s.Config.DSHTimeout
	}
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	started := time.Now()
	state := newDSHStreamState()
	stderr := &limitedBuffer{max: dshMaxStderr}
	res, err := s.Sandbox.StreamExec(ctx, lease, sandbox.ExecRequest{
		Command:   cmd,
		WorkDir:   dshSandboxWorkDir,
		Timeout:   timeout,
		Env:       env,
		MaxOutput: 1 << 20,
	}, sandbox.ExecStreamHandlers{
		OnStdoutLine: func(line []byte) error {
			return state.consumeLine(line)
		},
		OnStderrLine: func(line []byte) error {
			_, _ = stderr.Write(append(append([]byte(nil), line...), '\n'))
			return nil
		},
	})
	state.res.Duration = time.Since(started)
	if state.res.SessionID == "" && res.Duration > 0 && req.SessionID != "" {
		state.res.SessionID = req.SessionID
	}
	if err != nil {
		if errors.Is(err, sandbox.ErrTimeout) || errors.Is(err, context.DeadlineExceeded) {
			return state.res, fmt.Errorf("DSH 执行超时（%s）", timeout)
		}
		if errors.Is(err, sandbox.ErrAborted) || errors.Is(err, context.Canceled) || ctx.Err() != nil {
			return state.res, errRunCancelled
		}
		return state.res, err
	}
	if ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return state.res, fmt.Errorf("DSH 执行超时（%s）", timeout)
		}
		return state.res, errRunCancelled
	}
	if res.ExitCode != 0 {
		detail := strings.TrimSpace(stderr.String())
		if state.streamErr != "" {
			detail = state.streamErr
		}
		if len(detail) > 500 {
			detail = detail[len(detail)-500:]
		}
		if detail == "" {
			detail = fmt.Sprintf("exit code %d", res.ExitCode)
		}
		if strings.Contains(strings.ToLower(detail), "unknown option") {
			detail += "（需要 dsh >= 0.4）"
		}
		return state.res, fmt.Errorf("dsh 运行失败: %s", detail)
	}
	if err := state.validate(); err != nil {
		return state.res, err
	}
	return state.res, nil
}
