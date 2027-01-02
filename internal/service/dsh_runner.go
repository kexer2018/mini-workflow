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
	dshMaxToolInput  = 1000
	dshMaxToolResult = 2000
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
	// Optional read-only config mount (used by containerized decompose).
	ConfigDir     string
	HostConfigDir string
}

type dshUsage struct {
	InputTokens  int `json:"inputTokens"`
	OutputTokens int `json:"outputTokens"`
	TotalTokens  int `json:"totalTokens"`
}

func (u *dshUsage) add(other *dshUsage) {
	if other == nil {
		return
	}
	u.InputTokens += other.InputTokens
	u.OutputTokens += other.OutputTokens
	u.TotalTokens += other.TotalTokens
}

type dshToolEvent struct {
	CallID string `json:"call_id,omitempty"`
	Tool   string `json:"tool"`
	Input  string `json:"input,omitempty"`
	Status string `json:"status,omitempty"`
	Result string `json:"result,omitempty"`
	Error  string `json:"error,omitempty"`
}

type dshRunResult struct {
	SessionID     string
	FinalText     string
	FinalReason   string
	ToolCalls     []string
	ToolCallCount int
	ToolEvents    []dshToolEvent
	Usage         dshUsage
	Duration      time.Duration
}

type dshStreamEvent struct {
	Type      string          `json:"type"`
	SessionID string          `json:"sessionId"`
	Text      string          `json:"text"`
	Tool      string          `json:"tool"`
	Message   string          `json:"message"`
	CallID    string          `json:"callId"`
	Phase     string          `json:"phase"`
	Status    string          `json:"status"`
	Result    string          `json:"result"`
	Input     json.RawMessage `json:"input"`
	Usage     *dshUsage       `json:"usage"`
	Error     *struct {
		Name    string `json:"name"`
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	Reason *struct {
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

type dshStreamState struct {
	res       dshRunResult
	streamErr string
	gotFinal  bool
	toolIndex map[string]int
}

func newDSHStreamState() *dshStreamState {
	return &dshStreamState{res: dshRunResult{ToolCalls: []string{}, ToolEvents: []dshToolEvent{}}, toolIndex: map[string]int{}}
}

func (st *dshStreamState) consumeLine(line []byte) error {
	line = bytes.TrimSpace(line)
	if len(line) == 0 {
		return nil
	}
	var ev dshStreamEvent
	if err := json.Unmarshal(line, &ev); err != nil {
		return fmt.Errorf("dsh 输出了非 JSON 事件流（需要 dsh >= 0.4）: %.120s", string(line))
	}
	switch ev.Type {
	case "session":
		if ev.SessionID != "" {
			st.res.SessionID = ev.SessionID
		}
	case "status":
		if ev.Usage != nil {
			st.res.Usage.add(ev.Usage)
		}
	case "tool_call":
		if ev.Tool != "" {
			st.res.ToolCallCount++
			if len(st.res.ToolCalls) < dshMaxKeptTools {
				st.res.ToolCalls = append(st.res.ToolCalls, ev.Tool)
			}
			if len(st.res.ToolEvents) < dshMaxKeptTools {
				evt := dshToolEvent{
					CallID: ev.CallID,
					Tool:   ev.Tool,
					Input:  truncateRunes(string(ev.Input), dshMaxToolInput),
				}
				st.res.ToolEvents = append(st.res.ToolEvents, evt)
				if ev.CallID != "" {
					st.toolIndex[ev.CallID] = len(st.res.ToolEvents) - 1
				}
			}
		}
	case "tool_result":
		errText := ""
		if ev.Error != nil {
			errText = strings.TrimSpace(strings.Join([]string{ev.Error.Name, ev.Error.Code, ev.Error.Message}, " "))
		}
		resultText := truncateRunes(ev.Result, dshMaxToolResult)
		idx, ok := st.toolIndex[ev.CallID]
		if ok && idx >= 0 && idx < len(st.res.ToolEvents) {
			st.res.ToolEvents[idx].Status = ev.Status
			st.res.ToolEvents[idx].Result = resultText
			st.res.ToolEvents[idx].Error = errText
		} else if len(st.res.ToolEvents) < dshMaxKeptTools {
			st.res.ToolEvents = append(st.res.ToolEvents, dshToolEvent{
				CallID: ev.CallID, Status: ev.Status, Result: resultText, Error: errText,
			})
		}
	case "error":
		st.streamErr = ev.Message
	case "final":
		st.gotFinal = true
		st.res.FinalText = ev.Text
		if ev.Reason != nil {
			st.res.FinalReason = ev.Reason.Kind
		}
	}
	return nil
}

func (st *dshStreamState) validate() error {
	if st.streamErr != "" {
		return fmt.Errorf("dsh 运行失败: %s", st.streamErr)
	}
	if !st.gotFinal {
		return fmt.Errorf("dsh 未返回 final 事件")
	}
	if st.res.FinalReason != "completed" {
		return fmt.Errorf("dsh 任务未完成(reason=%q)", st.res.FinalReason)
	}
	if strings.TrimSpace(st.res.FinalText) == "" {
		return fmt.Errorf("dsh 未返回最终结果")
	}
	return nil
}

// runDSH executes one DeepSeek Harness headless run on the host and parses its
// NDJSON event stream. It requires dsh >= 0.4 (--json / --permission-mode /
// --session-id). Development runs use runDSHInSandbox instead.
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

	state := newDSHStreamState()
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), dshMaxEventBytes)
	for scanner.Scan() {
		if err := state.consumeLine(scanner.Bytes()); err != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return state.res, err
		}
	}
	scanErr := scanner.Err()
	waitErr := cmd.Wait()
	state.res.Duration = time.Since(started)

	if ctx.Err() == context.DeadlineExceeded {
		return state.res, fmt.Errorf("需求拆解 agent 执行超时（%s）", req.Timeout)
	}
	if ctx.Err() != nil {
		return state.res, fmt.Errorf("需求拆解已取消")
	}
	if scanErr != nil {
		return state.res, fmt.Errorf("读取 dsh 事件流失败: %w", scanErr)
	}
	if waitErr != nil {
		detail := strings.TrimSpace(stderr.String())
		if state.streamErr != "" {
			detail = state.streamErr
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
		return state.res, fmt.Errorf("dsh 运行失败: %s", detail)
	}
	if err := state.validate(); err != nil {
		return state.res, err
	}
	return state.res, nil
}
