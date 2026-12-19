package checks

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/example/gitea-jenkins-webhook/internal/config"
)

func openPRsRule(t *testing.T, patterns []string) config.CheckRule {
	t.Helper()
	return openPRsRuleWithSkip(t, patterns, nil, "")
}

func openPRsRuleWithSkip(t *testing.T, patterns, skipPatterns []string, skipDescription string) config.CheckRule {
	t.Helper()
	cfg := &config.Config{
		Storage: config.StorageConfig{DSN: "postgres://test"},
		Jenkins: config.JenkinsConfig{BaseURL: "https://j.example.com"},
		Gitea:   config.GiteaConfig{BaseURL: "https://g.example.com", Token: "t"},
		Repositories: []config.RepositoryRule{{
			Name: "org/repo",
			Checks: []config.CheckRule{{
				Name:               "open-prs",
				Type:               config.CheckTypeOpenPRs,
				TargetBranches:     []string{".*"},
				SuccessDescription: "no matching open prs",
				FailureDescription: "matching open prs",
				OpenPRs: &config.OpenPRsCheck{
					TitlePatterns:     patterns,
					SkipTitlePatterns: skipPatterns,
					SkipDescription:   skipDescription,
				},
			}},
		}},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	return cfg.Repositories[0].Checks[0]
}

func TestEvaluateOpenPRs_Success(t *testing.T) {
	rule := openPRsRule(t, []string{`^WIP: Automerge failure to dev$`})
	for _, tt := range []struct {
		name string
		prs  []OpenPR
	}{
		{name: "empty list", prs: nil},
		{
			name: "no matching titles",
			prs: []OpenPR{
				{Number: 1, Title: "feat: add feature"},
				{Number: 2, Title: "WIP: something else"},
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			outcome, err := EvaluateOpenPRs(rule, "E2E baseline PR", tt.prs)
			if err != nil {
				t.Fatalf("evaluate: %v", err)
			}
			if outcome.State != StateSuccess {
				t.Fatalf("state = %s, want success", outcome.State)
			}
			if outcome.Description != rule.SuccessDescription {
				t.Fatalf("description = %q, want %q", outcome.Description, rule.SuccessDescription)
			}
		})
	}
}

func TestEvaluateOpenPRs_Failure(t *testing.T) {
	rule := openPRsRule(t, []string{`^WIP: `, `^DNM:`})
	outcome, err := EvaluateOpenPRs(rule, "E2E baseline PR", []OpenPR{
		{Number: 4, Title: "feat: regular pull request"},
		{Number: 7, Title: "WIP: Automerge failure to dev"},
		{Number: 9, Title: "DNM: do not merge"},
	})
	if err != nil {
		t.Fatalf("evaluate: %v", err)
	}
	if outcome.State != StateFailure {
		t.Fatalf("state = %s, want failure", outcome.State)
	}
	want := "matching open prs: #7: WIP: Automerge failure to dev, #9: DNM: do not merge"
	if outcome.Description != want {
		t.Fatalf("description = %q, want %q", outcome.Description, want)
	}
	if len(outcome.Details) != 0 {
		t.Fatalf("open_prs outcome must not require comment details, got %+v", outcome.Details)
	}
}

func TestEvaluateOpenPRs_FormatsWithoutNumber(t *testing.T) {
	rule := openPRsRule(t, []string{`^WIP`})
	outcome, err := EvaluateOpenPRs(rule, "E2E baseline PR", []OpenPR{{Title: "WIP: no number"}})
	if err != nil {
		t.Fatalf("evaluate: %v", err)
	}
	if outcome.State != StateFailure {
		t.Fatalf("state = %s", outcome.State)
	}
	if outcome.Description != "matching open prs: WIP: no number" {
		t.Fatalf("description = %q", outcome.Description)
	}
}

func TestEvaluateOpenPRs_TruncatesDescription(t *testing.T) {
	rule := openPRsRule(t, []string{`^WIP`})
	var prs []OpenPR
	for i := 0; i < 20; i++ {
		prs = append(prs, OpenPR{
			Number: int64(i + 1),
			Title:  "WIP: " + strings.Repeat("я", 30),
		})
	}
	outcome, err := EvaluateOpenPRs(rule, "E2E baseline PR", prs)
	if err != nil {
		t.Fatalf("evaluate: %v", err)
	}
	if outcome.State != StateFailure {
		t.Fatalf("state = %s", outcome.State)
	}
	if len(outcome.Description) > maxStatusDescriptionLen {
		t.Fatalf("description length = %d, want <= %d", len(outcome.Description), maxStatusDescriptionLen)
	}
	if !utf8.ValidString(outcome.Description) || !strings.HasSuffix(outcome.Description, "…") {
		t.Fatalf("description = %q", outcome.Description)
	}
}

func TestEvaluateOpenPRs_MissingSettings(t *testing.T) {
	_, err := EvaluateOpenPRs(config.CheckRule{Name: "prs", Type: config.CheckTypeOpenPRs}, "PR", nil)
	if err == nil || !strings.Contains(err.Error(), "open_prs settings are missing") {
		t.Fatalf("expected missing settings error, got %v", err)
	}
}

func TestEvaluateOpenPRs_WrongRuleType(t *testing.T) {
	_, err := EvaluateOpenPRs(config.CheckRule{Name: "prs", Type: config.CheckTypeFileBlacklist}, "PR", nil)
	if err == nil || !strings.Contains(err.Error(), "unsupported check type") {
		t.Fatalf("expected wrong type error, got %v", err)
	}
}

func TestEvaluate_OpenPRsRequiresData(t *testing.T) {
	_, err := Evaluate(config.CheckRule{Name: "prs", Type: config.CheckTypeOpenPRs}, nil)
	if err == nil || !strings.Contains(err.Error(), "open pull requests are required") {
		t.Fatalf("expected required open pull requests error, got %v", err)
	}
}

func TestEvaluateOpenPRs_UnvalidatedRuleCompilesPatterns(t *testing.T) {
	rule := config.CheckRule{
		Name:               "prs",
		Type:               config.CheckTypeOpenPRs,
		SuccessDescription: "ok",
		FailureDescription: "bad",
		OpenPRs:            &config.OpenPRsCheck{TitlePatterns: []string{`^WIP: `}},
	}
	outcome, err := EvaluateOpenPRs(rule, "feat: current", []OpenPR{{Number: 1, Title: "WIP: blocked"}})
	if err != nil {
		t.Fatalf("evaluate: %v", err)
	}
	if outcome.State != StateFailure || outcome.Description != "bad: #1: WIP: blocked" {
		t.Fatalf("outcome = %+v", outcome)
	}

	skipRule := config.CheckRule{
		Name:               "prs",
		Type:               config.CheckTypeOpenPRs,
		SuccessDescription: "ok",
		FailureDescription: "bad",
		OpenPRs: &config.OpenPRsCheck{
			TitlePatterns:     []string{`^WIP: `},
			SkipTitlePatterns: []string{`^\[FIX_AUTOMERGE\] `},
		},
	}
	outcome, err = EvaluateOpenPRs(skipRule, "[FIX_AUTOMERGE] fix", []OpenPR{{Number: 2, Title: "WIP: blocked"}})
	if err != nil {
		t.Fatalf("evaluate unvalidated skip: %v", err)
	}
	if outcome.State != StateSuccess || outcome.Description != config.DefaultOpenPRsSkipDescription {
		t.Fatalf("unvalidated skip outcome = %+v", outcome)
	}
}

func TestEvaluateOpenPRs_SkippedByTitle(t *testing.T) {
	rule := openPRsRuleWithSkip(t, []string{`^WIP: Automerge failure to dev$`},
		[]string{`^\[FIX_AUTOMERGE\] .*$`}, "")
	outcome, err := EvaluateOpenPRs(rule, "[FIX_AUTOMERGE] fix automerge", []OpenPR{
		{Number: 7, Title: "WIP: Automerge failure to dev"},
	})
	if err != nil {
		t.Fatalf("evaluate: %v", err)
	}
	if outcome.State != StateSuccess {
		t.Fatalf("state = %s, want success", outcome.State)
	}
	if outcome.Description != config.DefaultOpenPRsSkipDescription {
		t.Fatalf("description = %q, want %q", outcome.Description, config.DefaultOpenPRsSkipDescription)
	}
	if !strings.Contains(outcome.Description, "ПР пропущен") {
		t.Fatalf("skip description must say PR is skipped: %q", outcome.Description)
	}
}

func TestEvaluateOpenPRs_CustomSkipDescription(t *testing.T) {
	rule := openPRsRuleWithSkip(t, []string{`^WIP: `},
		[]string{`^\[FIX_AUTOMERGE\] `}, "ПР пропущен: исправление automerge")
	outcome, err := EvaluateOpenPRs(rule, "[FIX_AUTOMERGE] fix", nil)
	if err != nil {
		t.Fatalf("evaluate: %v", err)
	}
	if outcome.State != StateSuccess || outcome.Description != "ПР пропущен: исправление automerge" {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestEvaluateOpenPRs_SkipDescriptionTruncated(t *testing.T) {
	rule := openPRsRuleWithSkip(t, []string{`^WIP: `},
		[]string{`^\[FIX_AUTOMERGE\] `}, strings.Repeat("я", 300))
	outcome, err := EvaluateOpenPRs(rule, "[FIX_AUTOMERGE] fix", nil)
	if err != nil {
		t.Fatalf("evaluate: %v", err)
	}
	if outcome.State != StateSuccess {
		t.Fatalf("state = %s", outcome.State)
	}
	if len(outcome.Description) > maxStatusDescriptionLen {
		t.Fatalf("description length = %d, want <= %d", len(outcome.Description), maxStatusDescriptionLen)
	}
	if !utf8.ValidString(outcome.Description) || !strings.HasSuffix(outcome.Description, "…") {
		t.Fatalf("description = %q", outcome.Description)
	}
}

func TestOpenPRsSkipped(t *testing.T) {
	rule := openPRsRuleWithSkip(t, []string{`^WIP: `}, []string{`^\[FIX_AUTOMERGE\] `}, "")
	if !OpenPRsSkipped(rule, "[FIX_AUTOMERGE] fix") {
		t.Fatal("expected PR to be skipped")
	}
	if OpenPRsSkipped(rule, "feat: normal") {
		t.Fatal("unexpected skip for normal title")
	}
	if OpenPRsSkipped(config.CheckRule{Type: config.CheckTypeFileBlacklist}, "[FIX_AUTOMERGE] fix") {
		t.Fatal("non-open_prs rule must not skip")
	}
	if OpenPRsSkipped(config.CheckRule{Type: config.CheckTypeOpenPRs}, "[FIX_AUTOMERGE] fix") {
		t.Fatal("rule without settings must not skip")
	}
}
