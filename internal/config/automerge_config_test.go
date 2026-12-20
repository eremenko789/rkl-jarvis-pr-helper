package config

import (
	"strings"
	"testing"
	"time"
)

const automergeBaseConfig = `
server:
  listen_addr: ":8080"
jenkins:
  base_url: "http://jenkins.local"
gitea:
  base_url: "https://gitea.local/api/v1"
  token: "secret-token"
  mirror_dir: "/tmp/mirrors"
storage:
  dsn: "postgres://u:p@localhost/db"
repositories:
  - name: "owner/repo"
    automerge:
      - name: "rc-to-dev"
        source_branches: ["^rc$"]
        destination_branches: ["^dev$"]
`

func TestAutomergeParseDefaults(t *testing.T) {
	cfg, err := Parse([]byte(automergeBaseConfig))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if !cfg.HasAutomergeRules() {
		t.Fatal("expected HasAutomergeRules true")
	}
	rule := cfg.Repositories[0].Automerge[0]
	if !rule.IsEnabled() || !rule.IsForceMerge() {
		t.Fatal("enabled and force_merge must default to true")
	}
	if rule.EffectiveMergeTimeout() != 5*time.Second {
		t.Fatalf("timeout = %v", rule.EffectiveMergeTimeout())
	}
	if rule.EffectiveMergePollInterval() != 2*time.Second {
		t.Fatalf("poll interval = %v", rule.EffectiveMergePollInterval())
	}
	if rule.MergeTitleTemplate != "Automerge {{ .SourceBranch }} -> {{ .DestinationBranch }}" {
		t.Fatalf("merge title = %q", rule.MergeTitleTemplate)
	}
	if rule.MergeBodyTemplate != "" {
		t.Fatalf("merge body = %q", rule.MergeBodyTemplate)
	}
	if rule.ConflictBranchTemplate != "automerge/{{ .SourceBranch }}-to-{{ .DestinationBranch }}" {
		t.Fatalf("conflict branch = %q", rule.ConflictBranchTemplate)
	}
	if rule.ConflictTitleTemplate != "WIP: Automerge conflict {{ .SourceBranch }} -> {{ .DestinationBranch }}" {
		t.Fatalf("conflict title = %q", rule.ConflictTitleTemplate)
	}
	data := AutomergeTemplateData{
		SourceBranch: "feature/x", DestinationBranch: "dev", ConflictBranch: "automerge/feature/x-to-dev",
		RuleName: "rc-to-dev", Repo: "owner/repo",
	}
	title, err := rule.RenderMergeTitle(data)
	if err != nil || title != "Automerge feature/x -> dev" {
		t.Fatalf("render merge title = %q, %v", title, err)
	}
	body, err := rule.RenderConflictBody(data)
	if err != nil {
		t.Fatalf("render conflict body: %v", err)
	}
	for _, needle := range []string{"feature/x", "dev", "automerge/feature/x-to-dev", "git checkout", "git merge origin/feature/x", "git push", "WIP"} {
		if !strings.Contains(body, needle) {
			t.Fatalf("default conflict body missing %q:\n%s", needle, body)
		}
	}
}

func TestAutomergeValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"empty name", `automerge: [{name: "", source_branches: ["a"], destination_branches: ["b"]}]`, "missing name"},
		{"duplicate name", "automerge:\n      - name: \"x\"\n        source_branches: [\"a\"]\n        destination_branches: [\"b\"]\n      - name: \"x\"\n        source_branches: [\"a\"]\n        destination_branches: [\"b\"]", "duplicate automerge rule"},
		{"missing sources", `automerge: [{name: "x", destination_branches: ["b"]}]`, "source_branches"},
		{"empty source", `automerge: [{name: "x", source_branches: [""], destination_branches: ["b"]}]`, "source_branches[0]"},
		{"dup destination", `automerge: [{name: "x", source_branches: ["a"], destination_branches: ["b", "b"]}]`, "duplicate destination_branches"},
		{"bad regex", `automerge: [{name: "x", source_branches: ["["], destination_branches: ["b"]}]`, "source_branches[0]"},
		{"bad template", `automerge: [{name: "x", source_branches: ["a"], destination_branches: ["b"], merge_title_template: "{{"}]`, "merge_title_template"},
		{"zero timeout", `automerge: [{name: "x", source_branches: ["a"], destination_branches: ["b"], merge_timeout: 0s}]`, "merge_timeout"},
		{"negative poll", `automerge: [{name: "x", source_branches: ["a"], destination_branches: ["b"], merge_poll_interval: -1ms}]`, "merge_poll_interval"},
		{"negative label", `automerge: [{name: "x", source_branches: ["a"], destination_branches: ["b"], conflict_label_ids: [-1]}]`, "conflict_label_ids"},
		{"duplicate label", `automerge: [{name: "x", source_branches: ["a"], destination_branches: ["b"], conflict_label_ids: [1, 1]}]`, "duplicate conflict_label_ids"},
		{"unknown field", `automerge: [{name: "x", source_branches: ["a"], destination_branches: ["b"], unknown: 1}]`, "unknown"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			yaml := strings.Replace(automergeBaseConfig, `      - name: "rc-to-dev"
        source_branches: ["^rc$"]
        destination_branches: ["^dev$"]`, "      - "+strings.TrimPrefix(tc.body, "automerge: [")+"\n", 1)
			// Build config more simply via replace of whole list.
			if strings.HasPrefix(tc.body, "automerge: [") {
				inner := strings.TrimSuffix(strings.TrimPrefix(tc.body, "automerge: ["), "]")
				yaml = strings.Replace(automergeBaseConfig, `      - name: "rc-to-dev"
        source_branches: ["^rc$"]
        destination_branches: ["^dev$"]`, "      - "+inner, 1)
			} else if strings.HasPrefix(tc.body, "automerge:\n") {
				yaml = strings.Replace(automergeBaseConfig, `    automerge:
      - name: "rc-to-dev"
        source_branches: ["^rc$"]
        destination_branches: ["^dev$"]`, "    "+tc.body, 1)
			}
			_, err := Parse([]byte(yaml))
			if err == nil {
				t.Fatalf("expected error containing %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestAutomergeValidationExplicitValues(t *testing.T) {
	yaml := strings.Replace(automergeBaseConfig, "      - name: \"rc-to-dev\"\n        source_branches: [\"^rc$\"]\n        destination_branches: [\"^dev$\"]", `      - name: "custom"
        enabled: false
        source_branches: ["^rc$"]
        destination_branches: ["^dev$"]
        force_merge: false
        merge_timeout: 7s
        merge_poll_interval: 20ms
        merge_title_template: "M {{ .SourceBranch }} {{ .DestinationBranch }} {{ .RuleName }} {{ .Repo }}"
        conflict_branch_template: "c/{{ .ConflictBranch }}"
        conflict_body_template: "{{ .ConflictBranch }} {{ .SourceBranch }}"
        conflict_label_ids: [0, 12]`, 1)
	cfg, err := Parse([]byte(yaml))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	rule := cfg.Repositories[0].Automerge[0]
	if rule.IsEnabled() || rule.IsForceMerge() {
		t.Fatal("explicit false must be respected")
	}
	if rule.EffectiveMergeTimeout() != 7*time.Second || rule.EffectiveMergePollInterval() != 20*time.Millisecond {
		t.Fatal("explicit durations not respected")
	}
	if strings.Contains(rule.ConflictBranchTemplate, "RuleName") {
		// no-op just ensure templates compile
	}
	if len(rule.ConflictLabelIDs) != 2 {
		t.Fatalf("labels = %v", rule.ConflictLabelIDs)
	}
}

func TestAutomergeMirrorDirRequirement(t *testing.T) {
	noMirror := strings.Replace(automergeBaseConfig, "  mirror_dir: \"/tmp/mirrors\"\n", "", 1)
	if _, err := Parse([]byte(noMirror)); err == nil || !strings.Contains(err.Error(), "gitea.mirror_dir") {
		t.Fatalf("expected gitea.mirror_dir error, got %v", err)
	}
	// Disabled rules still require mirror_dir.
	disabled := strings.Replace(noMirror, "      - name: \"rc-to-dev\"", "      - name: \"rc-to-dev\"\n        enabled: false", 1)
	if _, err := Parse([]byte(disabled)); err == nil || !strings.Contains(err.Error(), "gitea.mirror_dir") {
		t.Fatalf("expected gitea.mirror_dir error for disabled rule, got %v", err)
	}
	// No automerge rules: no mirror_dir needed.
	noRules := strings.Replace(automergeBaseConfig, "  mirror_dir: \"/tmp/mirrors\"\n", "", 1)
	noRules = strings.Replace(noRules, `    automerge:
      - name: "rc-to-dev"
        source_branches: ["^rc$"]
        destination_branches: ["^dev$"]
`, "", 1)
	cfg, err := Parse([]byte(noRules))
	if err != nil {
		t.Fatalf("Parse without rules: %v", err)
	}
	if cfg.HasAutomergeRules() {
		t.Fatal("expected no automerge rules")
	}
	// Empty automerge list is allowed.
	emptyList := strings.Replace(automergeBaseConfig, "  mirror_dir: \"/tmp/mirrors\"\n", "", 1)
	emptyList = strings.Replace(emptyList, `    automerge:
      - name: "rc-to-dev"
        source_branches: ["^rc$"]
        destination_branches: ["^dev$"]
`, "    automerge: []\n", 1)
	if _, err := Parse([]byte(emptyList)); err != nil {
		t.Fatalf("Parse with empty list: %v", err)
	}
}

func TestRepositoriesWithEnabledAutomergeRespectsRepositoryEnabled(t *testing.T) {
	yaml := automergeBaseConfig + `  - name: "owner/disabled"
    enabled: false
    automerge:
      - name: "rc-to-dev"
        source_branches: ["^rc$"]
        destination_branches: ["^dev$"]
  - name: "owner/disabled-rule"
    automerge:
      - name: "rc-to-dev"
        enabled: false
        source_branches: ["^rc$"]
        destination_branches: ["^dev$"]
`
	cfg, err := Parse([]byte(yaml))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	repos := cfg.RepositoriesWithEnabledAutomerge()
	if len(repos) != 1 || repos[0] != "owner/repo" {
		t.Fatalf("RepositoriesWithEnabledAutomerge = %v, want [owner/repo]", repos)
	}
}

func TestGiteaGitSupportConfig(t *testing.T) {
	cfg, err := Parse([]byte(automergeBaseConfig))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got := cfg.Gitea.EffectiveGitBinary(); got != "git" {
		t.Fatalf("default git binary = %q, want git", got)
	}
	if got := cfg.Gitea.EffectiveGitCommandTimeout(); got != 2*time.Minute {
		t.Fatalf("default git timeout = %v, want 2m", got)
	}
	yaml := strings.Replace(automergeBaseConfig, `  mirror_dir: "/tmp/mirrors"`, `  mirror_dir: "/tmp/mirrors"
  git_binary: "/opt/git/bin/git"
  git_command_timeout: 15s`, 1)
	cfg, err = Parse([]byte(yaml))
	if err != nil {
		t.Fatalf("Parse custom git settings: %v", err)
	}
	if got := cfg.Gitea.EffectiveGitBinary(); got != "/opt/git/bin/git" {
		t.Fatalf("custom git binary = %q", got)
	}
	if got := cfg.Gitea.EffectiveGitCommandTimeout(); got != 15*time.Second {
		t.Fatalf("custom git timeout = %v", got)
	}
	for _, invalid := range []string{"0s", "-1s"} {
		bad := strings.Replace(automergeBaseConfig, `  mirror_dir: "/tmp/mirrors"`, `  mirror_dir: "/tmp/mirrors"
  git_command_timeout: `+invalid, 1)
		if _, err := Parse([]byte(bad)); err == nil || !strings.Contains(err.Error(), "gitea.git_command_timeout") {
			t.Fatalf("expected git_command_timeout error for %s, got %v", invalid, err)
		}
	}
}
