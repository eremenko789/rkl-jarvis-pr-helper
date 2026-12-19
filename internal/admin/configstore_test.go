package admin

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/example/gitea-jenkins-webhook/internal/config"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

const testConfigYAML = `# top comment should stay
server:
  listen_addr: ":9090"
  webhook_secret: "keep-secret"
admin:
  listen_addr: ":8081"
jenkins:
  base_url: "https://jenkins.example.com"
  api_token: "jenkins-token"
gitea:
  base_url: "https://gitea.example.com"
  token: "gitea-token"
storage:
  dsn: "postgres://user:pass@localhost:5432/db"
  history_retention: 48h
repositories:
  - name: "org/repo"
    checks:
      - name: "check-one"
        type: file_blacklist
        target_branches: ["main"]
        file_blacklist:
          patterns: ["go.sum"]
    triggers:
      - name: "trigger-one"
        type: jenkins_job_link
        events: ["opened"]
        target_branches: ["main"]
        jenkins_job_link:
          job_pattern: "^job-{{ .Number }}$"
`

func newEditor(t *testing.T) (*ConfigStore, string, *[]*config.Config) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(testConfigYAML), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatalf("chmod config: %v", err)
	}
	var reloaded []*config.Config
	store := NewConfigStore(path, discardLogger(), func(cfg *config.Config) {
		reloaded = append(reloaded, cfg)
	})
	return store, path, &reloaded
}

func boolPtr(v bool) *bool { return &v }

func TestConfigStoreSaveRulesPreservesOtherSections(t *testing.T) {
	store, path, reloaded := newEditor(t)
	rules, hash, err := store.RulesWithHash()
	if err != nil {
		t.Fatalf("RulesWithHash: %v", err)
	}
	if len(rules) != 1 || rules[0].Name != "org/repo" || len(rules[0].Checks) != 1 || len(rules[0].Triggers) != 1 {
		t.Fatalf("unexpected rules: %+v", rules)
	}
	if hash == "" {
		t.Fatal("expected non-empty hash")
	}

	// Toggle enabled, edit check, add repository with rule, delete trigger.
	rules[0].Enabled = boolPtr(false)
	rules[0].Checks[0].Enabled = boolPtr(false)
	rules[0].Checks[0].FileBlacklist.Patterns = []string{"go.sum", "vendor/**"}
	rules[0].Triggers = nil
	rules = append(rules, config.RepositoryRule{
		Name: "org/repo-two",
		Checks: []config.CheckRule{{
			Name:           "conv",
			Type:           config.CheckTypeConventionalCommits,
			TargetBranches: []string{".*"},
			ConventionalCommits: &config.ConventionalCommitsCheck{
				AllowedTypes: []string{"feat"},
			},
		}},
		Triggers: []config.TriggerRule{{
			Name:           "trigger-two",
			Type:           config.TriggerTypeJenkinsJobLink,
			Events:         []string{"opened"},
			TargetBranches: []string{".*"},
			JenkinsJobLink: &config.JenkinsJobLinkTrigger{JobPattern: "^two-{{ .Number }}$"},
		}},
	})

	cfg, err := store.SaveRepositories(hash, rules)
	if err != nil {
		t.Fatalf("SaveRepositories: %v", err)
	}
	if cfg.Repositories[0].IsEnabled() || cfg.Repositories[0].Checks[0].IsEnabled() {
		t.Fatal("disabled flags must be persisted in active config")
	}
	if cfg.Server.WebhookSecret != "keep-secret" || cfg.Jenkins.BaseURL != "https://jenkins.example.com" ||
		cfg.Jenkins.APIToken != "jenkins-token" || cfg.Gitea.Token != "gitea-token" ||
		cfg.Storage.DSN != "postgres://user:pass@localhost:5432/db" || cfg.Storage.EffectiveHistoryRetention() != 48*time.Hour ||
		cfg.Admin.ListenAddr != ":8081" {
		t.Fatalf("global settings changed: %+v", cfg)
	}
	if len(cfg.Repositories) != 2 || cfg.Repositories[1].Name != "org/repo-two" || len(cfg.Repositories[1].Triggers) != 1 {
		t.Fatalf("unexpected saved repositories: %+v", cfg.Repositories)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if !strings.Contains(string(data), "top comment should stay") {
		t.Fatalf("top-level comment lost:\n%s", data)
	}
	if strings.Contains(string(data), "trigger-one") {
		t.Fatalf("deleted trigger still present:\n%s", data)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("file permissions not preserved: info=%v err=%v", info, err)
	}
	if len(*reloaded) != 1 || (*reloaded)[0].Repositories[1].Name != "org/repo-two" {
		t.Fatalf("reload callback not called with new config: %+v", *reloaded)
	}

	// Delete repository rule entirely.
	_, hash2, err := store.RulesWithHash()
	if err != nil {
		t.Fatalf("RulesWithHash second: %v", err)
	}
	cfg, err = store.SaveRepositories(hash2, []config.RepositoryRule{})
	if err != nil {
		t.Fatalf("delete rules: %v", err)
	}
	if len(cfg.Repositories) != 0 || len(*reloaded) != 2 {
		t.Fatalf("repository delete failed: %+v reloaded=%d", cfg.Repositories, len(*reloaded))
	}
}

func TestConfigStoreValidationFailureNoWriteNoBackup(t *testing.T) {
	store, path, reloaded := newEditor(t)
	rules, hash, err := store.RulesWithHash()
	if err != nil {
		t.Fatalf("RulesWithHash: %v", err)
	}
	original, _ := os.ReadFile(path)

	// Duplicate repository name.
	dup := append(append([]config.RepositoryRule(nil), rules...), rules[0])
	if _, err := store.SaveRepositories(hash, dup); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected validation error for duplicate, got %v", err)
	}
	// Invalid disabled check must still be rejected.
	invalidDisabled := append([]config.RepositoryRule(nil), rules...)
	invalidDisabled[0].Checks = []config.CheckRule{{
		Name:          "bad",
		Type:          config.CheckTypeFileBlacklist,
		Enabled:       boolPtr(false),
		FileBlacklist: &config.FileBlacklistCheck{Patterns: []string{}},
	}}
	if _, err := store.SaveRepositories(hash, invalidDisabled); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected validation error for invalid disabled check, got %v", err)
	}

	after, _ := os.ReadFile(path)
	if !bytes.Equal(original, after) {
		t.Fatal("file must not change on validation failure")
	}
	if len(*reloaded) != 0 {
		t.Fatalf("reload must not be called, got %d", len(*reloaded))
	}
	backups, err := store.ListBackups()
	if err != nil {
		t.Fatalf("ListBackups: %v", err)
	}
	if len(backups) != 0 {
		t.Fatalf("no backups should be created on validation failure: %+v", backups)
	}
}

func TestConfigStoreConflictAndExternalEdit(t *testing.T) {
	store, path, reloaded := newEditor(t)
	rules, oldHash, err := store.RulesWithHash()
	if err != nil {
		t.Fatalf("RulesWithHash: %v", err)
	}
	external := []byte(testConfigYAML + "\n# external edit\n")
	if err := os.WriteFile(path, external, 0o640); err != nil {
		t.Fatalf("external edit: %v", err)
	}
	rules[0].Name = "org/changed"
	if _, err := store.SaveRepositories(oldHash, rules); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected conflict, got %v", err)
	}
	data, _ := os.ReadFile(path)
	if !bytes.Equal(data, external) {
		t.Fatal("external edit was overwritten")
	}
	if len(*reloaded) != 0 {
		t.Fatal("reload must not be called on conflict")
	}
	backups, _ := store.ListBackups()
	if len(backups) != 0 {
		t.Fatalf("no backup expected on conflict: %+v", backups)
	}
}

func TestConfigStoreWriteErrorLeavesFileAndActiveRules(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("cannot simulate read-only directory as root")
	}
	store, path, reloaded := newEditor(t)
	rules, hash, err := store.RulesWithHash()
	if err != nil {
		t.Fatalf("RulesWithHash: %v", err)
	}
	original, _ := os.ReadFile(path)
	if err := os.Chmod(filepath.Dir(path), 0o500); err != nil {
		t.Fatalf("chmod dir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Dir(path), 0o700) })
	rules[0].Name = "org/changed"
	if _, err := store.SaveRepositories(hash, rules); err == nil {
		t.Fatal("expected write/backup error in read-only directory")
	}
	data, _ := os.ReadFile(path)
	if !bytes.Equal(original, data) {
		t.Fatal("file must remain unchanged on write error")
	}
	if len(*reloaded) != 0 {
		t.Fatal("active rules must not change on write error")
	}
}

func TestConfigStoreBackupFailureAbortsChange(t *testing.T) {
	store, path, reloaded := newEditor(t)
	rules, hash, err := store.RulesWithHash()
	if err != nil {
		t.Fatalf("RulesWithHash: %v", err)
	}
	original, _ := os.ReadFile(path)
	// Make backups path a regular file so MkdirAll fails.
	if err := os.WriteFile(store.BackupDir(), []byte("not a dir"), 0o600); err != nil {
		t.Fatalf("create blocking file: %v", err)
	}
	rules[0].Name = "org/changed"
	if _, err := store.SaveRepositories(hash, rules); err == nil {
		t.Fatal("expected backup creation error")
	}
	data, _ := os.ReadFile(path)
	if !bytes.Equal(original, data) || len(*reloaded) != 0 {
		t.Fatal("change must be aborted when backup fails")
	}
}

func TestConfigStoreBackupsAndRestore(t *testing.T) {
	store, path, reloaded := newEditor(t)
	rules, hash, err := store.RulesWithHash()
	if err != nil {
		t.Fatalf("RulesWithHash: %v", err)
	}
	rules[0].Name = "org/changed-1"
	if _, err := store.SaveRepositories(hash, rules); err != nil {
		t.Fatalf("save 1: %v", err)
	}
	backups, err := store.ListBackups()
	if err != nil || len(backups) != 1 {
		t.Fatalf("expected 1 backup, got %+v err=%v", backups, err)
	}
	firstBackup := backups[0].Name
	backupData, _ := os.ReadFile(filepath.Join(store.BackupDir(), firstBackup))
	if string(backupData) != testConfigYAML {
		t.Fatal("backup must contain exact previous config")
	}

	_, hash2, err := store.RulesWithHash()
	if err != nil {
		t.Fatalf("RulesWithHash second: %v", err)
	}
	rules[0].Name = "org/changed-2"
	if _, err := store.SaveRepositories(hash2, rules); err != nil {
		t.Fatalf("save 2: %v", err)
	}
	beforeRestore, _ := os.ReadFile(path)
	_, hash3, err := store.RulesWithHash()
	if err != nil {
		t.Fatalf("RulesWithHash third: %v", err)
	}
	restored, err := store.RestoreBackup(hash3, firstBackup)
	if err != nil {
		t.Fatalf("RestoreBackup: %v", err)
	}
	if restored.Repositories[0].Name != "org/repo" {
		t.Fatalf("restored config rules = %+v", restored.Repositories)
	}
	data, _ := os.ReadFile(path)
	if string(data) != testConfigYAML {
		t.Fatalf("restored file differs:\n%s", data)
	}
	backupsAfter, _ := store.ListBackups()
	if len(backupsAfter) != 3 {
		t.Fatalf("expected current config saved as new backup, got %d backups", len(backupsAfter))
	}
	foundCurrentSaved := false
	for _, b := range backupsAfter {
		content, _ := os.ReadFile(filepath.Join(store.BackupDir(), b.Name))
		if bytes.Equal(content, beforeRestore) {
			foundCurrentSaved = true
		}
	}
	if !foundCurrentSaved {
		t.Fatal("current config before restore must be backed up")
	}
	if len(*reloaded) != 3 || (*reloaded)[2].Repositories[0].Name != "org/repo" {
		t.Fatalf("restore reload callback missing: %d", len(*reloaded))
	}

	// Invalid backup rejects without changes.
	invalidName := "config-invalid.yaml"
	if err := os.WriteFile(filepath.Join(store.BackupDir(), invalidName), []byte("storage: {}\n"), 0o600); err != nil {
		t.Fatalf("write invalid backup: %v", err)
	}
	currentBytes, _ := os.ReadFile(path)
	_, currentHash, _ := store.RulesWithHash()
	beforeLen := len(*reloaded)
	if _, err := store.RestoreBackup(currentHash, invalidName); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected validation error for invalid backup, got %v", err)
	}
	afterBytes, _ := os.ReadFile(path)
	if !bytes.Equal(currentBytes, afterBytes) || len(*reloaded) != beforeLen {
		t.Fatal("invalid backup must not change current config or reload")
	}
	if _, err := store.RestoreBackup(currentHash, "../escape.yaml"); err == nil {
		t.Fatal("expected invalid backup name rejection")
	}
	if _, err := store.RestoreBackup(currentHash, "config-missing.yaml"); err == nil {
		t.Fatal("expected missing backup error")
	}
	// Restore conflict.
	if err := os.WriteFile(path, []byte(testConfigYAML+"# external\n"), 0o600); err != nil {
		t.Fatalf("external edit: %v", err)
	}
	if _, err := store.RestoreBackup(currentHash, firstBackup); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected restore conflict, got %v", err)
	}
}

func TestConfigStoreBackupRetentionKeeps20(t *testing.T) {
	store, _, _ := newEditor(t)
	for i := 0; i < 21; i++ {
		rules, hash, err := store.RulesWithHash()
		if err != nil {
			t.Fatalf("RulesWithHash %d: %v", i, err)
		}
		if len(rules) == 0 {
			rules = []config.RepositoryRule{{Name: "org/repo"}}
		}
		rules[0].Name = "org/repo-" + strings.Repeat("x", i+1)
		if _, err := store.SaveRepositories(hash, rules); err != nil {
			t.Fatalf("save %d: %v", i, err)
		}
	}
	backups, err := store.ListBackups()
	if err != nil {
		t.Fatalf("ListBackups: %v", err)
	}
	if len(backups) != maxBackups {
		t.Fatalf("expected %d backups, got %d", maxBackups, len(backups))
	}
}
