package service

import (
	"strings"
	"testing"

	"mini-workflow/internal/model"
)

func TestDSHEgressSettingsBuildsAllowlistAndModes(t *testing.T) {
	svc := &Service{serviceCore: &serviceCore{Config: Config{
		DSHEgressMode:    "proxy",
		DSHEgressNetwork: "wb-test-egress",
		DSHEgressAllow:   []string{"api.extra.example:8443"},
	}}}
	settings, err := svc.dshEgressSettingsForURL("https://api.deepseek.com/v1")
	if err != nil {
		t.Fatalf("proxy settings: %v", err)
	}
	joined := strings.Join(settings.EgressAllow, ",")
	if !strings.Contains(joined, "api.deepseek.com:443") || !strings.Contains(joined, "api.extra.example:8443") {
		t.Fatalf("allowlist = %v", settings.EgressAllow)
	}
	if settings.EgressNetwork != "wb-test-egress" || settings.NetworkMode != "" || settings.AllowPrivate {
		t.Fatalf("unexpected settings: %+v", settings)
	}
	svc.Config.DSHEgressMode = "bridge"
	svc.Config.DSHNetwork = "bridge"
	settings, err = svc.dshEgressSettingsForURL("https://api.deepseek.com/v1")
	if err != nil || settings.NetworkMode != "bridge" || len(settings.EgressAllow) != 0 {
		t.Fatalf("bridge settings: %+v err=%v", settings, err)
	}
	svc.Config.DSHEgressMode = "proxy"
	svc.Config.DSHEgressAllow = nil
	if _, err := svc.dshEgressSettingsForURL(""); err == nil {
		t.Fatal("proxy mode without provider URL or allowlist should fail")
	}
}

func TestBuildDSHContinuePRPromptPinsPRAndInstruction(t *testing.T) {
	prompt := buildDSHContinuePRPrompt(model.Repository{FullName: "org/repo"}, prBase{
		Number: 7, Title: "Add order lookup", BodyMD: "PR body", HeadRef: "feature/order",
	}, "abc123", "补充空输入测试并运行 go test")
	for _, want := range []string{"PR #7", "Add order lookup", "feature/order", "abc123", "补充空输入测试", "不要新建 PR", "fast-forward"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing %q:\n%s", want, prompt)
		}
	}
	if !isContinuePRInstruction("@开发助手 continue_pr 补充测试") || isContinuePRInstruction("@开发助手 实现功能") {
		t.Fatal("continue_pr detection mismatch")
	}
}
