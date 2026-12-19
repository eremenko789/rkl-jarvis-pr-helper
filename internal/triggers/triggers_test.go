package triggers

import (
	"testing"

	"github.com/example/gitea-jenkins-webhook/internal/config"
)

func validateTriggers(t *testing.T, rules ...config.TriggerRule) []config.TriggerRule {
	t.Helper()
	cfg := &config.Config{
		Storage: config.StorageConfig{DSN: "postgres://test"},
		Jenkins: config.JenkinsConfig{BaseURL: "https://jenkins.example.com"},
		Gitea:   config.GiteaConfig{BaseURL: "https://gitea.example.com", Token: "token"},
		Repositories: []config.RepositoryRule{{
			Name:     "org/repo",
			Triggers: rules,
		}},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	return cfg.Repositories[0].Triggers
}

func triggerRule(name string, events, branches []string) config.TriggerRule {
	return config.TriggerRule{
		Name:           name,
		Type:           config.TriggerTypeJenkinsJobLink,
		Events:         events,
		TargetBranches: branches,
		JenkinsJobLink: &config.JenkinsJobLinkTrigger{JobPattern: "^job-{{ .Number }}$"},
	}
}

func TestApplicable_MatchesEventsAndBranches(t *testing.T) {
	rules := validateTriggers(t,
		triggerRule("opened-main", []string{"opened"}, []string{"^main$"}),
		triggerRule("reopened-multi", []string{"reopened", "synchronized"}, []string{"^release/.*", "^main$"}),
		triggerRule("closed-dev", []string{"closed"}, []string{"^dev$"}),
	)

	tests := []struct {
		name   string
		action string
		branch string
		want   []string
	}{
		{
			name:   "single match by action and branch",
			action: "opened",
			branch: "main",
			want:   []string{"opened-main"},
		},
		{
			name:   "second target branch in list matches",
			action: "reopened",
			branch: "main",
			want:   []string{"reopened-multi"},
		},
		{
			name:   "regex prefix matches release branch",
			action: "synchronized",
			branch: "release/1.2",
			want:   []string{"reopened-multi"},
		},
		{
			name:   "action not in events",
			action: "opened",
			branch: "dev",
			want:   []string{},
		},
		{
			name:   "branch not matching target_branches",
			action: "opened",
			branch: "develop",
			want:   []string{},
		},
		{
			name:   "unknown action",
			action: "edited",
			branch: "main",
			want:   []string{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Applicable(rules, tt.action, tt.branch)
			if len(got) != len(tt.want) {
				t.Fatalf("applicable = %+v, want %v", names(got), tt.want)
			}
			for i, name := range tt.want {
				if got[i].Name != name {
					t.Fatalf("applicable[%d] = %q, want %q", i, got[i].Name, name)
				}
			}
		})
	}
}

func TestApplicable_PreservesDeclarationOrder(t *testing.T) {
	rules := validateTriggers(t,
		triggerRule("first", []string{"opened"}, []string{".*"}),
		triggerRule("second", []string{"opened"}, []string{".*"}),
		triggerRule("third", []string{"opened"}, []string{".*"}),
	)
	got := Applicable(rules, "opened", "main")
	if len(got) != 3 || got[0].Name != "first" || got[1].Name != "second" || got[2].Name != "third" {
		t.Fatalf("applicable order = %v", names(got))
	}
}

func TestApplicable_EmptyList(t *testing.T) {
	if got := Applicable(nil, "opened", "main"); len(got) != 0 {
		t.Fatalf("expected no applicable triggers, got %v", names(got))
	}
}

func TestTriggerRule_MatchingMethods(t *testing.T) {
	rules := validateTriggers(t, triggerRule("rule", []string{"opened", "closed"}, []string{"^main$", "^release/.*"}))
	rule := rules[0]
	if !rule.MatchesAction("opened") || !rule.MatchesAction("closed") || rule.MatchesAction("reopened") {
		t.Fatalf("unexpected action matching")
	}
	if !rule.MatchesTargetBranch("main") || !rule.MatchesTargetBranch("release/2.0") || rule.MatchesTargetBranch("dev") {
		t.Fatalf("unexpected branch matching")
	}
}

func names(rules []config.TriggerRule) []string {
	out := make([]string, len(rules))
	for i, rule := range rules {
		out[i] = rule.Name
	}
	return out
}
