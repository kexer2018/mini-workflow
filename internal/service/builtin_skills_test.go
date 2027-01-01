package service

import (
	"path/filepath"
	"strings"
	"testing"

	"mini-workflow/internal/model"
	"mini-workflow/internal/store"
)

func TestRequirementAssistantIncludesBuiltinDecomposeSkill(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := DefaultConfig()
	cfg.SandboxMode = "process"
	cfg.SandboxWorkspaceRoot = t.TempDir()
	svc := New(st, cfg)

	asst, err := svc.getAssistantForUser("req", "someone-else")
	if err != nil {
		t.Fatalf("load requirement assistant: %v", err)
	}
	var builtin *model.Skill
	for i := range asst.Skills {
		if asst.Skills[i].ID == builtinReqDecomposeSkillID {
			builtin = &asst.Skills[i]
		}
	}
	if builtin == nil {
		t.Fatalf("builtin skill missing from assistant: %+v", asst.Skills)
	}
	if !builtin.Builtin || builtin.AppliesTo != "decompose" || builtin.Version <= 0 {
		t.Fatalf("unexpected builtin skill metadata: %+v", builtin)
	}
	prompt := svc.assistantSystemPrompt(asst, "decompose")
	for _, want := range []string{builtinReqDecomposeSkillName, "任务 = 一次可独立评审合并的 PR", "split_reason", "needs_clarification"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("decompose prompt missing %q:\n%s", want, prompt)
		}
	}
	if strings.Contains(svc.assistantSystemPrompt(asst, "review"), builtinReqDecomposeSkillName) {
		t.Fatal("decompose-only builtin skill leaked into another applies_to")
	}

	skills, err := svc.ListSkills()
	if err != nil {
		t.Fatalf("list skills: %v", err)
	}
	found := false
	for _, sk := range skills {
		if sk.ID == builtinReqDecomposeSkillID && sk.Builtin {
			found = true
		}
	}
	if !found {
		t.Fatalf("builtin skill missing from ListSkills: %+v", skills)
	}
	if _, err := svc.NewSkillVersion(builtinReqDecomposeSkillID, SkillInput{Name: "x", ContentMD: "x"}); err == nil || !strings.Contains(err.Error(), "SKILL_BUILTIN_READONLY") {
		t.Fatalf("builtin skill must be read-only, got %v", err)
	}
}
