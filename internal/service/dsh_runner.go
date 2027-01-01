package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

const (
	dshMaxEventBytes = 2 << 20
	dshMaxStderr     = 64 << 10
	dshMaxKeptTools  = 64
	dshEnvWhitelist  = "PATH,HOME,TMPDIR,TEMP,TMP,LANG,LC_ALL,LC_CTYPE,TERM,NO_COLOR,SSL_CERT_FILE,SSL_CERT_DIR,GO_WANT_DSH_HELPER,DSH_HELPER_MODE"
)

type dshRunRequest struct {
	Bin            string
	PatchPath      string
	Workspace      string
	DSHHome        string
	SessionID      string
	Prompt         string
	PermissionMode string
	APIKeyEnv      string
	APIKey         string
	Timeout        time.Duration
}

type dshRunResult struct {
	SessionID     string
	FinalText     string
	FinalReason   string
	ToolCalls     []string
	ToolCallCount int
	Duration      time.Duration
}

type dshStreamEvent struct {
	Type      string `json:"type"`
	SessionID string `json:"sessionId"`
	Text      string `json:"text"`
	Tool      string `json:"tool"`
	Message   string `json:"message"`
	Reason    *struct {
		Kind string `json:"kind"`
	} `json:"reason"`
}

type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.buf.Len() < b.max {
		remain := b.max - b.buf.Len()
		if len(p) > remain {
			p = p[:remain]
		}
		b.buf.Write(p)
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string { return b.buf.String() }

func withEnv(overrides map[string]string) []string {
	allowed := map[string]bool{}
	for _, k := range strings.Split(dshEnvWhitelist, ",") {
		allowed[strings.ToLower(strings.TrimSpace(k))] = true
	}
	keys := map[string]bool{}
	for k := range overrides {
		keys[strings.ToLower(k)] = true
	}
	env := make([]string, 0, len(overrides)+16)
	for _, kv := range os.Environ() {
		key := kv
		if i := strings.IndexByte(kv, '='); i >= 0 {
			key = kv[:i]
		}
		lk := strings.ToLower(key)
		if keys[lk] || !allowed[lk] {
			continue
		}
		// Never pass proxy credentials or service secrets to the agent process.
		if strings.Contains(strings.ToLower(key), "TOKEN") || strings.Contains(strings.ToLower(key), "SECRET") || strings.Contains(strings.ToLower(key), "KEY") {
			continue
		}
		env = append(env, kv)
	}
	for k, v := range overrides {
		env = append(env, k+"="+v)
	}
	return env
}

// runDSH executes one DeepSeek Harness headless run and parses its NDJSON event
// stream. It requires dsh >= 0.4 (--json / --permission-mode / --session-id).
func runDSH(ctx context.Context, req dshRunRequest) (dshRunResult, error) {
	started := time.Now()
	args := []string{
		"--profile", "headless",
		"--patch", req.PatchPath,
		"--json",
		"--permission-mode", req.PermissionMode,
		"--approval-policy", "never",
	}
	if req.SessionID != "" {
		args = append(args, "--session-id", req.SessionID)
	}
	args = append(args, "-")

	cmd := exec.CommandContext(ctx, req.Bin, args...)
	cmd.Dir = req.Workspace
	cmd.Env = withEnv(map[string]string{
		"DSH_HOME":               req.DSHHome,
		req.APIKeyEnv:            req.APIKey,
		"DSH_TELEMETRY_DISABLED": "1",
		"NO_COLOR":               "1",
	})
	cmd.Stdin = strings.NewReader(req.Prompt)
	cmd.WaitDelay = 2 * time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return dshRunResult{}, fmt.Errorf("准备 dsh stdout 失败: %w", err)
	}
	stderr := &limitedBuffer{max: dshMaxStderr}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return dshRunResult{}, fmt.Errorf("启动 DeepSeek Harness 失败: %w", err)
	}

	res := dshRunResult{}
	gotFinal := false
	streamErr := ""
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), dshMaxEventBytes)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var ev dshStreamEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return res, fmt.Errorf("dsh 输出了非 JSON 事件流(需要 dsh >= 0.4): %.120s", line)
		}
		switch ev.Type {
		case "session":
			if ev.SessionID != "" {
				res.SessionID = ev.SessionID
			}
		case "tool_call":
			if ev.Tool != "" {
				res.ToolCallCount++
				if len(res.ToolCalls) < dshMaxKeptTools {
					res.ToolCalls = append(res.ToolCalls, ev.Tool)
				}
			}
		case "error":
			streamErr = ev.Message
		case "final":
			gotFinal = true
			res.FinalText = ev.Text
			if ev.Reason != nil {
				res.FinalReason = ev.Reason.Kind
			}
		}
	}
	scanErr := scanner.Err()
	waitErr := cmd.Wait()
	res.Duration = time.Since(started)

	if ctx.Err() == context.DeadlineExceeded {
		return res, fmt.Errorf("需求拆解 agent 执行超时(%s)", req.Timeout)
	}
	if ctx.Err() != nil {
		return res, fmt.Errorf("需求拆解已取消")
	}
	if scanErr != nil {
		return res, fmt.Errorf("读取 dsh 事件流失败: %w", scanErr)
	}
	if waitErr != nil {
		detail := strings.TrimSpace(stderr.String())
		if streamErr != "" {
			detail = streamErr
		}
		if len(detail) > 500 {
			detail = detail[len(detail)-500:]
		}
		if detail == "" {
			detail = waitErr.Error()
		}
		if strings.Contains(strings.ToLower(detail), "unknown option") {
			detail += "（需要 dsh >= 0.4）"
		}
		return res, fmt.Errorf("dsh 运行失败: %s", detail)
	}
	if streamErr != "" {
		return res, fmt.Errorf("dsh 运行失败: %s", streamErr)
	}
	if !gotFinal {
		return res, fmt.Errorf("dsh 未返回 final 事件")
	}
	if res.FinalReason != "completed" {
		return res, fmt.Errorf("dsh 任务未完成(reason=%q)", res.FinalReason)
	}
	if strings.TrimSpace(res.FinalText) == "" {
		return res, fmt.Errorf("dsh 未返回最终结果")
	}
	return res, nil
}
