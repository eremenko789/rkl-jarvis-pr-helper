package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/example/gitea-jenkins-webhook/internal/config"
)

func minimalYAML(extra string) string {
	return `
jenkins:
  base_url: "https://jenkins.example.com"
gitea:
  base_url: "https://gitea.example.com"
  token: "token"
storage:
  dsn: "postgres://user:pass@localhost:5432/db"
repositories:
  - name: "org/repo"
` + extra
}

func TestAdminConfigSection(t *testing.T) {
	cfg, err := config.Parse([]byte(minimalYAML("")))
	if err != nil {
		t.Fatalf("config without admin should be valid: %v", err)
	}
	if cfg.Admin.ListenAddr != "" {
		t.Fatalf("expected empty admin listen addr, got %q", cfg.Admin.ListenAddr)
	}

	withEmpty, err := config.Parse([]byte("admin:\n  listen_addr: \"\"\n" + minimalYAML("")))
	if err != nil {
		t.Fatalf("empty admin.listen_addr should be valid: %v", err)
	}
	if withEmpty.Admin.ListenAddr != "" {
		t.Fatalf("expected empty admin listen addr, got %q", withEmpty.Admin.ListenAddr)
	}

	withAddr, err := config.Parse([]byte("admin:\n  listen_addr: \":8081\"\n" + minimalYAML("")))
	if err != nil {
		t.Fatalf("admin.listen_addr should be valid: %v", err)
	}
	if withAddr.Admin.ListenAddr != ":8081" {
		t.Fatalf("expected :8081, got %q", withAddr.Admin.ListenAddr)
	}

	if _, err := config.Parse([]byte("admin:\n  listen_addr: \":8081\"\n  unknown: 1\n" + minimalYAML(""))); err == nil {
		t.Fatal("expected error for unknown admin field")
	}
}

func TestStorageConfigSection(t *testing.T) {
	if _, err := config.Parse([]byte(`
jenkins:
  base_url: "https://jenkins.example.com"
gitea:
  base_url: "https://gitea.example.com"
  token: "token"
`)); err == nil {
		t.Fatal("expected error when storage section is missing")
	}

	if _, err := config.Parse([]byte(`
jenkins:
  base_url: "https://jenkins.example.com"
gitea:
  base_url: "https://gitea.example.com"
  token: "token"
storage:
  dsn: ""
`)); err == nil {
		t.Fatal("expected error when storage.dsn is empty")
	}

	cfg, err := config.Parse([]byte(minimalYAML("")))
	if err != nil {
		t.Fatalf("default retention config: %v", err)
	}
	if cfg.Storage.HistoryRetention == nil || *cfg.Storage.HistoryRetention != 30*24*time.Hour {
		t.Fatalf("expected default retention 720h, got %v", cfg.Storage.HistoryRetention)
	}
	if cfg.Storage.EffectiveHistoryRetention() != 720*time.Hour {
		t.Fatalf("expected EffectiveHistoryRetention 720h, got %v", cfg.Storage.EffectiveHistoryRetention())
	}

	custom := strings.Replace(minimalYAML(""), "storage:\n  dsn: \"postgres://user:pass@localhost:5432/db\"", "storage:\n  dsn: \"postgres://user:pass@localhost:5432/db\"\n  history_retention: 48h", 1)
	cfg, err = config.Parse([]byte(custom))
	if err != nil {
		t.Fatalf("custom retention config: %v", err)
	}
	if cfg.Storage.EffectiveHistoryRetention() != 48*time.Hour {
		t.Fatalf("expected 48h retention, got %v", cfg.Storage.EffectiveHistoryRetention())
	}

	for _, value := range []string{"0s", "-1h"} {
		content := strings.Replace(minimalYAML(""), "storage:\n  dsn: \"postgres://user:pass@localhost:5432/db\"", "storage:\n  dsn: \"postgres://user:pass@localhost:5432/db\"\n  history_retention: "+value, 1)
		if _, err := config.Parse([]byte(content)); err == nil {
			t.Fatalf("expected error for history_retention=%s", value)
		}
	}
	invalid := strings.Replace(minimalYAML(""), "storage:\n  dsn: \"postgres://user:pass@localhost:5432/db\"", "storage:\n  dsn: \"postgres://user:pass@localhost:5432/db\"\n  history_retention: nope", 1)
	if _, err := config.Parse([]byte(invalid)); err == nil {
		t.Fatal("expected error for invalid history_retention")
	}
	unknown := strings.Replace(minimalYAML(""), "storage:\n  dsn: \"postgres://user:pass@localhost:5432/db\"", "storage:\n  dsn: \"postgres://user:pass@localhost:5432/db\"\n  unknown: 1", 1)
	if _, err := config.Parse([]byte(unknown)); err == nil {
		t.Fatal("expected error for unknown storage field")
	}
}

func TestGiteaSyncInterval(t *testing.T) {
	cfg, err := config.Parse([]byte(minimalYAML("")))
	if err != nil {
		t.Fatalf("default sync interval: %v", err)
	}
	if cfg.Gitea.SyncInterval == nil || *cfg.Gitea.SyncInterval != 24*time.Hour {
		t.Fatalf("expected 24h default, got %v", cfg.Gitea.SyncInterval)
	}
	if cfg.Gitea.EffectiveSyncInterval() != 24*time.Hour {
		t.Fatalf("expected EffectiveSyncInterval 24h, got %v", cfg.Gitea.EffectiveSyncInterval())
	}

	zero := strings.Replace(minimalYAML(""), "  token: \"token\"", "  token: \"token\"\n  sync_interval: 0s", 1)
	cfg, err = config.Parse([]byte(zero))
	if err != nil {
		t.Fatalf("zero sync interval should be valid: %v", err)
	}
	if cfg.Gitea.SyncInterval == nil || *cfg.Gitea.SyncInterval != 0 {
		t.Fatalf("expected explicit 0s, got %v", cfg.Gitea.SyncInterval)
	}

	neg := strings.Replace(minimalYAML(""), "  token: \"token\"", "  token: \"token\"\n  sync_interval: -1h", 1)
	if _, err := config.Parse([]byte(neg)); err == nil {
		t.Fatal("expected error for negative sync_interval")
	}
}

func TestEnabledFlags(t *testing.T) {
	content := minimalYAML(`    enabled: false
    checks:
      - name: check-one
        type: file_blacklist
        target_branches: ["main"]
        file_blacklist:
          patterns: ["go.sum"]
    triggers:
      - name: trigger-one
        type: jenkins_job_link
        enabled: false
        events: ["opened"]
        target_branches: ["main"]
        jenkins_job_link:
          job_pattern: "^build-{{ .Number }}$"
`)
	cfg, err := config.Parse([]byte(content))
	if err != nil {
		t.Fatalf("enabled config: %v", err)
	}
	repo := cfg.Repositories[0]
	if repo.IsEnabled() {
		t.Fatal("repository should be disabled")
	}
	if !repo.Checks[0].IsEnabled() {
		t.Fatal("check without enabled should be enabled by default")
	}
	if repo.Triggers[0].IsEnabled() {
		t.Fatal("trigger with enabled:false should be disabled")
	}

	defaults, err := config.Parse([]byte(minimalYAML(`    checks:
      - name: check-one
        type: file_blacklist
        target_branches: ["main"]
        file_blacklist:
          patterns: ["go.sum"]
`)))
	if err != nil {
		t.Fatalf("default enabled config: %v", err)
	}
	if !defaults.Repositories[0].IsEnabled() || !defaults.Repositories[0].Checks[0].IsEnabled() {
		t.Fatal("rules without enabled should be enabled")
	}
	var check config.CheckRule
	var trigger config.TriggerRule
	var repoRule config.RepositoryRule
	if !check.IsEnabled() || !trigger.IsEnabled() || !repoRule.IsEnabled() {
		t.Fatal("zero-value rules should be enabled by default")
	}

	nonBool := minimalYAML(`    enabled: "notabool"
`)
	if _, err := config.Parse([]byte(nonBool)); err == nil {
		t.Fatal("expected error for non-boolean enabled")
	}

	disabledInvalid := minimalYAML(`    checks:
      - name: check-one
        type: file_blacklist
        enabled: false
        target_branches: ["main"]
        file_blacklist:
          patterns: []
`)
	if _, err := config.Parse([]byte(disabledInvalid)); err == nil {
		t.Fatal("expected validation error for invalid disabled check")
	}
}

func TestParseMatchesLoad(t *testing.T) {
	content := []byte(minimalYAML(`    triggers:
      - name: trigger-one
        type: jenkins_job_link
        events: ["opened"]
        target_branches: ["main"]
        jenkins_job_link:
          job_pattern: "^build-{{ .Number }}$"
          poll_interval: 1s
          timeout: 5s
`))
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	fromFile, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	fromBytes, err := config.Parse(content)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(fromFile.Repositories) != len(fromBytes.Repositories) ||
		fromFile.Repositories[0].Name != fromBytes.Repositories[0].Name ||
		fromFile.Repositories[0].Triggers[0].JenkinsJobLink.PollInterval != fromBytes.Repositories[0].Triggers[0].JenkinsJobLink.PollInterval {
		t.Fatalf("Load and Parse differ: %+v vs %+v", fromFile, fromBytes)
	}
	if _, err := config.Parse([]byte("jenkins: [")); err == nil {
		t.Fatal("expected parse error for invalid YAML")
	}
}
