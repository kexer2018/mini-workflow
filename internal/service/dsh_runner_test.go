package service

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if os.Getenv("GO_WANT_DSH_HELPER") == "1" {
		os.Exit(runDSHHelper())
	}
	os.Exit(m.Run())
}

func runDSHHelper() int {
	_, _ = io.ReadAll(os.Stdin)
	mode := os.Getenv("DSH_HELPER_MODE")
	args := strings.Join(os.Args[1:], " ")
	switch mode {
	case "check":
		for _, want := range []string{"--profile headless", "--patch ", "--json", "--permission-mode wb-readonly", "--approval-policy never", " -"} {
			if !strings.Contains(args, want) {
				fmt.Fprintln(os.Stderr, "missing arg:", want, "got:", args)
				return 2
			}
		}
		if os.Getenv("DSH_HOME") == "" || os.Getenv("WB_DSH_PROVIDER_KEY") != "test-key" {
			fmt.Fprintln(os.Stderr, "env not propagated")
			return 2
		}
		fmt.Println(`{"type":"session","sessionId":"session-test-1","cwd":"."}`)
		fmt.Println(`{"type":"tool_call","callId":"1","tool":"read","input":{}}`)
		fmt.Println(`{"type":"tool_call","callId":"2","tool":"read","input":{}}`)
		fmt.Println(`{"type":"final","sessionId":"session-test-1","reason":{"kind":"completed"},"text":"{\"tasks\":[]}"}`)
		return 0
	case "aborted":
		fmt.Println(`{"type":"session","sessionId":"session-test-1"}`)
		fmt.Println(`{"type":"final","sessionId":"session-test-1","reason":{"kind":"aborted"},"text":"stopped"}`)
		return 0
	case "error-event":
		fmt.Println(`{"type":"error","message":"boom"}`)
		return 1
	case "bad-line":
		fmt.Println("not json")
		return 0
	case "timeout":
		time.Sleep(2 * time.Second)
		return 0
	case "repair":
		if !strings.Contains(args, "--session-id session-test-1") {
			fmt.Fprintln(os.Stderr, "missing session id")
			return 2
		}
		fmt.Println(`{"type":"session","sessionId":"session-test-1"}`)
		fmt.Println(`{"type":"final","sessionId":"session-test-1","reason":{"kind":"completed"},"text":"repaired"}`)
		return 0
	default:
		fmt.Fprintln(os.Stderr, "unknown helper mode", mode)
		return 2
	}
}

func TestRunDSHParsesHeadlessEvents(t *testing.T) {
	t.Setenv("GO_WANT_DSH_HELPER", "1")
	t.Setenv("DSH_HELPER_MODE", "check")
	res, err := runDSH(context.Background(), dshRunRequest{
		Bin:            os.Args[0],
		PatchPath:      "patch.yml",
		Workspace:      t.TempDir(),
		DSHHome:        t.TempDir(),
		Prompt:         "analyze",
		PermissionMode: "wb-readonly",
		APIKeyEnv:      dshProviderKeyEnv,
		APIKey:         "test-key",
		Timeout:        time.Second,
	})
	if err != nil {
		t.Fatalf("runDSH returned error: %v", err)
	}
	if res.SessionID != "session-test-1" || res.FinalReason != "completed" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if res.FinalText != `{"tasks":[]}` || len(res.ToolCalls) != 2 {
		t.Fatalf("unexpected final/tool calls: %+v", res)
	}
}

func TestRunDSHRejectsIncompleteOrInvalidStreams(t *testing.T) {
	t.Setenv("GO_WANT_DSH_HELPER", "1")
	base := dshRunRequest{
		Bin: os.Args[0], PatchPath: "p", Workspace: t.TempDir(), DSHHome: t.TempDir(),
		Prompt: "x", PermissionMode: "wb-readonly", APIKeyEnv: dshProviderKeyEnv, APIKey: "test-key", Timeout: time.Second,
	}
	cases := []struct {
		mode string
		want string
	}{
		{"aborted", "未完成"},
		{"error-event", "boom"},
		{"bad-line", "非 JSON"},
	}
	for _, tc := range cases {
		t.Setenv("DSH_HELPER_MODE", tc.mode)
		if _, err := runDSH(context.Background(), base); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("mode %s: want error containing %q, got %v", tc.mode, tc.want, err)
		}
	}
}

func TestRunDSHRespectsTimeout(t *testing.T) {
	t.Setenv("GO_WANT_DSH_HELPER", "1")
	t.Setenv("DSH_HELPER_MODE", "timeout")
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	_, err := runDSH(ctx, dshRunRequest{
		Bin: os.Args[0], PatchPath: "p", Workspace: t.TempDir(), DSHHome: t.TempDir(),
		Prompt: "x", PermissionMode: "wb-readonly", APIKeyEnv: dshProviderKeyEnv, APIKey: "test-key", Timeout: 150 * time.Millisecond,
	})
	if err == nil || !strings.Contains(err.Error(), "超时") {
		t.Fatalf("want timeout error, got %v", err)
	}
}
