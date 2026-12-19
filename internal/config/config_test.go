package config_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/example/gitea-jenkins-webhook/internal/config"
	"github.com/example/gitea-jenkins-webhook/internal/conventional"
)

func validTrigger(name, pattern string) config.TriggerRule {
	return config.TriggerRule{
		Name:           name,
		Type:           config.TriggerTypeJenkinsJobLink,
		Events:         []string{"opened"},
		TargetBranches: []string{".*"},
		JenkinsJobLink: &config.JenkinsJobLinkTrigger{JobPattern: pattern},
	}
}

func triggerConfig(triggers ...config.TriggerRule) *config.Config {
	return &config.Config{
		Storage: config.StorageConfig{DSN: "postgres://test"},
		Jenkins: config.JenkinsConfig{BaseURL: "https://j.example.com"},
		Gitea:   config.GiteaConfig{BaseURL: "https://g.example.com", Token: "t"},
		Repositories: []config.RepositoryRule{{
			Name:     "org/repo",
			Triggers: triggers,
		}},
	}
}

func TestLoad(t *testing.T) {
	cfgContent := `
server:
  listen_addr: ":9000"
storage:
  dsn: "postgres://test"
jenkins:
  base_url: "https://jenkins.example.com"
  username: "john"
  api_token: "token"
gitea:
  base_url: "https://gitea.example.com"
  token: "secret"
repositories:
  - name: "org/repo"
    triggers:
      - name: jenkins-job
        type: jenkins_job_link
        events:
          - opened
        target_branches:
          - ".*"
        jenkins_job_link:
          job_pattern: "^build-{{ .Number }}$"
          poll_interval: 1s
          timeout: 5s
`
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(cfgContent), 0o600); err != nil {
		t.Fatalf("failed to write config: %v", err)
	}

	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	if cfg.Server.ListenAddr != ":9000" {
		t.Fatalf("unexpected listen addr: %s", cfg.Server.ListenAddr)
	}
	if cfg.Server.WorkerPoolSize != 4 {
		t.Fatalf("default worker pool should be 4, got %d", cfg.Server.WorkerPoolSize)
	}
	if len(cfg.Repositories[0].Triggers) != 1 {
		t.Fatalf("expected 1 trigger, got %+v", cfg.Repositories[0].Triggers)
	}
	tr := cfg.Repositories[0].Triggers[0]
	if tr.Type != config.TriggerTypeJenkinsJobLink {
		t.Fatalf("unexpected trigger type: %s", tr.Type)
	}
	if !tr.MatchesAction("opened") || tr.MatchesAction("closed") {
		t.Fatalf("unexpected trigger events match")
	}
	if !tr.MatchesTargetBranch("main") {
		t.Fatalf("expected trigger target branch to match")
	}
	if tr.JenkinsJobLink.PollInterval != time.Second {
		t.Fatalf("expected poll interval of 1s, got %s", tr.JenkinsJobLink.PollInterval)
	}
	if tr.JenkinsJobLink.EffectiveInitialDelay() != config.DefaultInitialDelay {
		t.Fatalf("expected default initial delay %s, got %s", config.DefaultInitialDelay, tr.JenkinsJobLink.EffectiveInitialDelay())
	}
	if _, ok := cfg.GetRepositoryRule("org/repo"); !ok {
		t.Fatalf("expected repository rule to be registered")
	}
}

func TestLoad_FileNotExist(t *testing.T) {
	_, err := config.Load(filepath.Join(t.TempDir(), "nonexistent.yaml"))
	if err == nil {
		t.Fatal("expected error for missing file")
	}
	if err.Error() == "" {
		t.Fatal("expected non-empty error")
	}
}

func TestLoad_InvalidYAML(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := []byte("server:\n  listen_addr: [")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatalf("failed to write config: %v", err)
	}
	_, err := config.Load(path)
	if err == nil {
		t.Fatal("expected error for invalid YAML")
	}
}

func TestLoad_EmptyFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	// Valid YAML but missing required fields (jenkins.base_url, gitea.base_url, gitea.token)
	if err := os.WriteFile(path, []byte("server: {}\njenkins: {}\ngitea: {}\nrepositories: []"), 0o600); err != nil {
		t.Fatalf("failed to write config: %v", err)
	}
	_, err := config.Load(path)
	if err == nil {
		t.Fatal("expected validation error")
	}
}

func TestValidate_Valid(t *testing.T) {
	cfg := &config.Config{
		Storage: config.StorageConfig{DSN: "postgres://test"},
		Server:  config.ServerConfig{ListenAddr: ":9000"},
		Jenkins: config.JenkinsConfig{BaseURL: "https://j.example.com"},
		Gitea:   config.GiteaConfig{BaseURL: "https://g.example.com", Token: "t"},
		Repositories: []config.RepositoryRule{
			{Name: "org/repo", Triggers: []config.TriggerRule{validTrigger("jenkins", "^job-{{ .Number }}$")}},
		},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected no error: %v", err)
	}
	if cfg.Server.ListenAddr != ":9000" {
		t.Fatalf("listen_addr changed: %s", cfg.Server.ListenAddr)
	}
	if cfg.Server.WorkerPoolSize != 4 {
		t.Fatalf("expected default worker pool 4, got %d", cfg.Server.WorkerPoolSize)
	}
	if cfg.Server.QueueSize != 100 {
		t.Fatalf("expected default queue size 100, got %d", cfg.Server.QueueSize)
	}
}

func TestValidate_Defaults(t *testing.T) {
	cfg := &config.Config{
		Storage: config.StorageConfig{DSN: "postgres://test"},
		Server:  config.ServerConfig{}, // empty listen_addr, zero pool/queue
		Jenkins: config.JenkinsConfig{BaseURL: "https://j.example.com", PollInterval: 0, Timeout: 0},
		Gitea:   config.GiteaConfig{BaseURL: "https://g.example.com", Token: "t"},
		Repositories: []config.RepositoryRule{
			{Name: "org/repo"},
		},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected no error: %v", err)
	}
	if cfg.Server.ListenAddr != ":8080" {
		t.Fatalf("expected default listen_addr :8080, got %s", cfg.Server.ListenAddr)
	}
	if cfg.Server.WorkerPoolSize != 4 || cfg.Server.QueueSize != 100 {
		t.Fatalf("expected defaults 4 and 100, got %d %d", cfg.Server.WorkerPoolSize, cfg.Server.QueueSize)
	}
	if cfg.Jenkins.PollInterval != 15*time.Second || cfg.Jenkins.Timeout != 5*time.Minute {
		t.Fatalf("expected jenkins defaults 15s and 5m")
	}
}

func TestValidate_MissingJenkinsURL(t *testing.T) {
	cfg := &config.Config{
		Storage: config.StorageConfig{DSN: "postgres://test"},
		Jenkins: config.JenkinsConfig{BaseURL: ""},
		Gitea:   config.GiteaConfig{BaseURL: "https://g.example.com", Token: "t"},
	}
	err := cfg.Validate()
	if err == nil {
		t.Fatal("expected error for missing jenkins.base_url")
	}
	if err.Error() == "" {
		t.Fatal("expected non-empty error")
	}
}

func TestValidate_MissingGiteaURL(t *testing.T) {
	cfg := &config.Config{
		Storage: config.StorageConfig{DSN: "postgres://test"},
		Jenkins: config.JenkinsConfig{BaseURL: "https://j.example.com"},
		Gitea:   config.GiteaConfig{BaseURL: "", Token: "t"},
	}
	err := cfg.Validate()
	if err == nil {
		t.Fatal("expected error for missing gitea.base_url")
	}
}

func TestValidate_MissingGiteaToken(t *testing.T) {
	cfg := &config.Config{
		Storage: config.StorageConfig{DSN: "postgres://test"},
		Jenkins: config.JenkinsConfig{BaseURL: "https://j.example.com"},
		Gitea:   config.GiteaConfig{BaseURL: "https://g.example.com", Token: ""},
	}
	err := cfg.Validate()
	if err == nil {
		t.Fatal("expected error for missing gitea.token")
	}
}

func TestValidate_RepoMissingName(t *testing.T) {
	cfg := &config.Config{
		Storage: config.StorageConfig{DSN: "postgres://test"},
		Jenkins: config.JenkinsConfig{BaseURL: "https://j.example.com"},
		Gitea:   config.GiteaConfig{BaseURL: "https://g.example.com", Token: "t"},
		Repositories: []config.RepositoryRule{
			{Name: ""},
		},
	}
	err := cfg.Validate()
	if err == nil {
		t.Fatal("expected error for repo missing name")
	}
}

func TestValidate_DuplicateRepositoryName(t *testing.T) {
	cfg := &config.Config{
		Storage: config.StorageConfig{DSN: "postgres://test"},
		Jenkins: config.JenkinsConfig{BaseURL: "https://j.example.com"},
		Gitea:   config.GiteaConfig{BaseURL: "https://g.example.com", Token: "t"},
		Repositories: []config.RepositoryRule{
			{Name: "org/repo"},
			{Name: "org/repo"},
		},
	}
	err := cfg.Validate()
	if err == nil {
		t.Fatal("expected error for duplicate repository name")
	}
	if !strings.Contains(err.Error(), `duplicate repository name "org/repo"`) {
		t.Fatalf("error should mention duplicate repository name, got %v", err)
	}
}

func TestValidate_DuplicateRepositoryNameNonAdjacent(t *testing.T) {
	cfg := &config.Config{
		Storage: config.StorageConfig{DSN: "postgres://test"},
		Jenkins: config.JenkinsConfig{BaseURL: "https://j.example.com"},
		Gitea:   config.GiteaConfig{BaseURL: "https://g.example.com", Token: "t"},
		Repositories: []config.RepositoryRule{
			{Name: "org/repo"},
			{Name: "org/other"},
			{Name: "org/repo"},
		},
	}
	err := cfg.Validate()
	if err == nil {
		t.Fatal("expected error for non-adjacent duplicate repository name")
	}
	if !strings.Contains(err.Error(), `duplicate repository name "org/repo"`) {
		t.Fatalf("error should mention duplicate repository name, got %v", err)
	}
}

func TestValidate_UniqueRepositoryNames(t *testing.T) {
	cfg := &config.Config{
		Storage: config.StorageConfig{DSN: "postgres://test"},
		Jenkins: config.JenkinsConfig{BaseURL: "https://j.example.com"},
		Gitea:   config.GiteaConfig{BaseURL: "https://g.example.com", Token: "t"},
		Repositories: []config.RepositoryRule{
			{Name: "org/repo-one"},
			{Name: "org/repo-two"},
		},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("unique repository names must be valid: %v", err)
	}
}

func TestLoad_DuplicateRepositoryName(t *testing.T) {
	cfgContent := `
storage:
  dsn: "postgres://test"
jenkins:
  base_url: "https://jenkins.example.com"
gitea:
  base_url: "https://gitea.example.com"
  token: "secret"
repositories:
  - name: "org/repo"
  - name: "org/repo"
`
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(cfgContent), 0o600); err != nil {
		t.Fatalf("failed to write config: %v", err)
	}
	cfg, err := config.Load(path)
	if err == nil {
		t.Fatal("expected error for duplicate repository name")
	}
	if cfg != nil {
		t.Fatalf("expected nil config on duplicate repository name, got %+v", cfg)
	}
	if !strings.Contains(err.Error(), `duplicate repository name "org/repo"`) {
		t.Fatalf("error should mention duplicate repository name, got %v", err)
	}
}

func TestLoad_UniqueRepositoryNames(t *testing.T) {
	cfgContent := `
storage:
  dsn: "postgres://test"
jenkins:
  base_url: "https://jenkins.example.com"
gitea:
  base_url: "https://gitea.example.com"
  token: "secret"
repositories:
  - name: "org/repo-one"
  - name: "org/repo-two"
`
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(cfgContent), 0o600); err != nil {
		t.Fatalf("failed to write config: %v", err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if len(cfg.Repositories) != 2 {
		t.Fatalf("expected 2 repositories, got %d", len(cfg.Repositories))
	}
	if _, ok := cfg.GetRepositoryRule("org/repo-one"); !ok {
		t.Fatal("expected repo-one rule to be registered")
	}
	if _, ok := cfg.GetRepositoryRule("org/repo-two"); !ok {
		t.Fatal("expected repo-two rule to be registered")
	}
}

func TestValidate_InvalidJobPatternTemplate(t *testing.T) {
	cfg := triggerConfig(validTrigger("jenkins-job", `^build-{{ .Number `))
	err := cfg.Validate()
	if err == nil {
		t.Fatal("expected error for invalid job_pattern template")
	}
	if !strings.Contains(err.Error(), "org/repo") || !strings.Contains(err.Error(), "jenkins-job") {
		t.Fatalf("error should mention repository and trigger name, got %v", err)
	}
}

func TestLoad_InvalidJobPatternTemplate(t *testing.T) {
	cfgContent := `
server:
  listen_addr: ":0"
  worker_pool_size: 1
  queue_size: 10
storage:
  dsn: "postgres://test"
jenkins:
  base_url: "https://jenkins.example.com"
gitea:
  base_url: "https://gitea.example.com"
  token: "secret"
repositories:
  - name: "org/repo"
    triggers:
      - name: jenkins-job
        type: jenkins_job_link
        events:
          - opened
        target_branches:
          - ".*"
        jenkins_job_link:
          job_pattern: "^build-{{ .Number "
`
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(cfgContent), 0o600); err != nil {
		t.Fatalf("failed to write config: %v", err)
	}
	cfg, err := config.Load(path)
	if err == nil {
		t.Fatal("expected error for invalid job_pattern template")
	}
	if cfg != nil {
		t.Fatalf("expected nil config on invalid job_pattern template, got %+v", cfg)
	}
	if !strings.Contains(err.Error(), "org/repo") {
		t.Fatalf("error should mention repository name, got %v", err)
	}
}

func TestValidate_ValidJobPatternTemplateWithDeferredRegexError(t *testing.T) {
	cfg := triggerConfig(validTrigger("jenkins-job", `^{{ .Number }}[`))
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid template must pass validation even if rendered regex is invalid: %v", err)
	}
}

func TestLoad_InvalidCommentTemplateIsAllowed(t *testing.T) {
	cfgContent := `
storage:
  dsn: "postgres://test"
jenkins:
  base_url: "https://jenkins.example.com"
gitea:
  base_url: "https://gitea.example.com"
  token: "secret"
repositories:
  - name: "org/repo"
    triggers:
      - name: jenkins-job
        type: jenkins_job_link
        events:
          - opened
        target_branches:
          - ".*"
        jenkins_job_link:
          job_pattern: "^build-{{ .Number }}$"
          success_comment_template: "{{ .Number "
          failure_comment_template: "{{ .Number "
`
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(cfgContent), 0o600); err != nil {
		t.Fatalf("failed to write config: %v", err)
	}
	if _, err := config.Load(path); err != nil {
		t.Fatalf("comment template syntax must be deferred: %v", err)
	}
}

func TestValidate_TriggerMissingJobPattern(t *testing.T) {
	cfg := triggerConfig(validTrigger("jenkins-job", ""))
	err := cfg.Validate()
	if err == nil {
		t.Fatal("expected error for trigger missing job_pattern")
	}
	if !strings.Contains(err.Error(), "job_pattern") {
		t.Fatalf("expected job_pattern error, got %v", err)
	}
}

func TestValidate_TriggerInheritsIntervals(t *testing.T) {
	cfg := &config.Config{
		Storage: config.StorageConfig{DSN: "postgres://test"},
		Jenkins: config.JenkinsConfig{
			BaseURL:      "https://j.example.com",
			PollInterval: 20 * time.Second,
			Timeout:      3 * time.Minute,
		},
		Gitea: config.GiteaConfig{BaseURL: "https://g.example.com", Token: "t"},
		Repositories: []config.RepositoryRule{
			{Name: "org/repo", Triggers: []config.TriggerRule{validTrigger("jenkins-job", "^x$")}},
		},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected no error: %v", err)
	}
	spec := cfg.Repositories[0].Triggers[0].JenkinsJobLink
	if spec.PollInterval != 20*time.Second || spec.Timeout != 3*time.Minute {
		t.Fatalf("trigger should inherit jenkins intervals, got %s / %s", spec.PollInterval, spec.Timeout)
	}
}

func TestValidate_DefaultTemplates(t *testing.T) {
	cfg := triggerConfig(validTrigger("jenkins-job", "^x$"))
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected no error: %v", err)
	}
	spec := cfg.Repositories[0].Triggers[0].JenkinsJobLink
	if spec.SuccessCommentTemplate != "✅ Jenkins job {{ .JobName }} detected: {{ .JobURL }}" {
		t.Fatalf("unexpected success template: %q", spec.SuccessCommentTemplate)
	}
	if spec.FailureCommentTemplate != "⚠️ Jenkins job not detected for PR {{ .Number }} within timeout ({{ .Timeout }})." {
		t.Fatalf("unexpected failure template: %q", spec.FailureCommentTemplate)
	}
}

func TestGetRepositoryRule_Found(t *testing.T) {
	cfg := &config.Config{
		Storage: config.StorageConfig{DSN: "postgres://test"},
		Repositories: []config.RepositoryRule{
			{Name: "org/repo"},
		},
	}
	cfg.RepoIndex = map[string]config.RepoID{
		"org/repo": {Rule: config.RepositoryRule{Name: "org/repo"}},
	}
	rule, ok := cfg.GetRepositoryRule("org/repo")
	if !ok {
		t.Fatal("expected rule to be found")
	}
	if rule.Name != "org/repo" {
		t.Fatalf("unexpected rule: %+v", rule)
	}
}

func TestGetRepositoryRule_NotFound(t *testing.T) {
	cfg := &config.Config{
		Storage:   config.StorageConfig{DSN: "postgres://test"},
		RepoIndex: map[string]config.RepoID{"org/repo": {}},
	}
	_, ok := cfg.GetRepositoryRule("other/repo")
	if ok {
		t.Fatal("expected rule not to be found")
	}
}

func TestGetRepositoryRule_NilIndex(t *testing.T) {
	cfg := &config.Config{
		Storage: config.StorageConfig{DSN: "postgres://test"},
		Repositories: []config.RepositoryRule{
			{Name: "org/repo"},
		},
		RepoIndex: nil,
	}
	rule, ok := cfg.GetRepositoryRule("org/repo")
	if !ok {
		t.Fatal("expected buildIndex to run and rule to be found")
	}
	if rule.Name != "org/repo" {
		t.Fatalf("unexpected rule name: %s", rule.Name)
	}
}

func TestNewHTTPClient_InsecureSkipVerify(t *testing.T) {
	client := config.NewHTTPClient(true, 5*time.Second)
	if client == nil {
		t.Fatal("expected non-nil client")
	}
	if client.Transport == nil {
		t.Fatal("expected transport to be set")
	}
	// TLS config is inside RoundTripper; we only check client was created
	if client.Timeout != 5*time.Second {
		t.Fatalf("expected timeout 5s, got %v", client.Timeout)
	}
}

func TestNewHTTPClient_Timeout(t *testing.T) {
	client := config.NewHTTPClient(false, 30*time.Second)
	if client.Timeout != 30*time.Second {
		t.Fatalf("expected timeout 30s, got %v", client.Timeout)
	}
}

func TestNewHTTPClient_ZeroTimeout(t *testing.T) {
	client := config.NewHTTPClient(false, 0)
	if client.Timeout != 10*time.Second {
		t.Fatalf("expected default timeout 10s for zero, got %v", client.Timeout)
	}
	clientNeg := config.NewHTTPClient(false, -1)
	if clientNeg.Timeout != 10*time.Second {
		t.Fatalf("expected default timeout 10s for negative, got %v", clientNeg.Timeout)
	}
}

func TestLoad_ExampleConfig(t *testing.T) {
	cfg, err := config.Load(filepath.Join("..", "..", "config.example.yaml"))
	if err != nil {
		t.Fatalf("example config: %v", err)
	}
	var checks []config.CheckRule
	for _, repo := range cfg.Repositories {
		if repo.Name == "org/repo-one" {
			checks = repo.Checks
		}
		if repo.Name == "org/repo-two" && len(repo.Checks) != 0 {
			t.Fatalf("repo-two checks should be absent, got %+v", repo.Checks)
		}
	}
	if len(checks) != 3 {
		t.Fatalf("example checks = %+v", checks)
	}
	var repoOneTriggers, repoTwoTriggers []config.TriggerRule
	for _, repo := range cfg.Repositories {
		switch repo.Name {
		case "org/repo-one":
			repoOneTriggers = repo.Triggers
		case "org/repo-two":
			repoTwoTriggers = repo.Triggers
		}
	}
	if len(repoOneTriggers) != 1 {
		t.Fatalf("example repo-one triggers = %+v", repoOneTriggers)
	}
	tr := repoOneTriggers[0]
	if tr.Type != config.TriggerTypeJenkinsJobLink || !tr.MatchesAction("opened") || !tr.MatchesTargetBranch("main") {
		t.Fatalf("example repo-one trigger = %+v", tr)
	}
	if tr.JenkinsJobLink == nil {
		t.Fatal("example repo-one trigger jenkins_job_link settings missing")
	}
	if tr.JenkinsJobLink.InitialDelay == nil || tr.JenkinsJobLink.EffectiveInitialDelay() != 10*time.Second {
		t.Fatalf("example repo-one initial_delay = %+v", tr.JenkinsJobLink.InitialDelay)
	}
	if len(repoTwoTriggers) != 1 || repoTwoTriggers[0].JenkinsJobLink == nil ||
		repoTwoTriggers[0].JenkinsJobLink.JobPattern != "^deploy-repo-two-{{ .Number }}$" {
		t.Fatalf("example repo-two triggers = %+v", repoTwoTriggers)
	}
	byType := map[string]config.CheckRule{}
	for _, ch := range checks {
		byType[ch.Type] = ch
	}
	fileCh, ok := byType[config.CheckTypeFileBlacklist]
	if !ok || !fileCh.MatchesTargetBranch("main") {
		t.Fatalf("example file_blacklist check = %+v", fileCh)
	}
	convCh, ok := byType[config.CheckTypeConventionalCommits]
	if !ok {
		t.Fatalf("example conventional check missing: %+v", checks)
	}
	if !convCh.MatchesTargetBranch("main") || !convCh.MatchesTargetBranch("release/1.0") {
		t.Fatal("example conventional check should match all branches")
	}
	if len(convCh.ConventionalCommits.AllowedTypes) != len(conventional.DefaultAllowedTypes) {
		t.Fatalf("example allowed types = %+v", convCh.ConventionalCommits.AllowedTypes)
	}
	if !convCh.ConventionalCommits.SkipMerge() {
		t.Fatal("example conventional check should skip merge commits by default")
	}
	openCh, ok := byType[config.CheckTypeOpenPRs]
	if !ok {
		t.Fatalf("example open_prs check missing: %+v", checks)
	}
	if !openCh.MatchesTargetBranch("main") || !openCh.MatchesTargetBranch("dev") || openCh.MatchesTargetBranch("feature") {
		t.Fatal("example open_prs check should match only main and dev")
	}
	if openCh.OpenPRs == nil || len(openCh.OpenPRs.TitlePatterns) != 1 {
		t.Fatalf("example open_prs settings = %+v", openCh.OpenPRs)
	}
	if !openCh.OpenPRs.MatchesTitle("WIP: Automerge failure to dev") {
		t.Fatal("example open_prs pattern must match WIP automerge title")
	}
	if openCh.OpenPRs.MatchesTitle("feat: add feature") {
		t.Fatal("example open_prs pattern must not match regular title")
	}
	if !openCh.OpenPRs.MatchesSkipTitle("[FIX_AUTOMERGE] fix automerge") {
		t.Fatal("example open_prs skip pattern must match [FIX_AUTOMERGE] title")
	}
	if openCh.OpenPRs.SkipDescription == "" {
		t.Fatal("example open_prs skip description must not be empty")
	}
}

func TestLoad_Checks(t *testing.T) {
	cfgContent := `
storage:
  dsn: "postgres://test"
jenkins:
  base_url: "https://jenkins.example.com"
gitea:
  base_url: "https://gitea.example.com"
  token: "secret"
repositories:
  - name: "org/repo"
    checks:
      - name: forbidden-files
        type: file_blacklist
        target_branches:
          - "^main$"
          - "^release/.*"
        file_blacklist:
          patterns:
            - "go.sum"
            - "vendor/**"
`
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(cfgContent), 0o600); err != nil {
		t.Fatalf("failed to write config: %v", err)
	}

	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(cfg.Repositories) != 1 || len(cfg.Repositories[0].Checks) != 1 {
		t.Fatalf("checks = %+v", cfg.Repositories)
	}
	ch := cfg.Repositories[0].Checks[0]
	if ch.Type != config.CheckTypeFileBlacklist {
		t.Fatalf("type = %s", ch.Type)
	}
	if ch.Context != "checks/forbidden-files" {
		t.Fatalf("context = %s", ch.Context)
	}
	if ch.SuccessDescription == "" || ch.FailureDescription == "" {
		t.Fatal("expected default descriptions")
	}
	if !ch.MatchesTargetBranch("main") || !ch.MatchesTargetBranch("release/1.0") {
		t.Fatal("expected branch patterns to match")
	}
	if ch.MatchesTargetBranch("develop") {
		t.Fatal("develop should not match")
	}
}

func TestValidate_ChecksMissingName(t *testing.T) {
	cfg := checkConfig(config.CheckRule{
		Type:           config.CheckTypeFileBlacklist,
		TargetBranches: []string{"^main$"},
		FileBlacklist:  &config.FileBlacklistCheck{Patterns: []string{"go.sum"}},
	})
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected error for missing name")
	}
}

func TestValidate_ChecksDuplicateName(t *testing.T) {
	rule := config.CheckRule{
		Name:           "same",
		Type:           config.CheckTypeFileBlacklist,
		TargetBranches: []string{"^main$"},
		FileBlacklist:  &config.FileBlacklistCheck{Patterns: []string{"go.sum"}},
	}
	cfg := checkConfig(rule, rule)
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected error for duplicate name")
	}
}

func TestValidate_ChecksUnknownType(t *testing.T) {
	cfg := checkConfig(config.CheckRule{
		Name:           "other",
		Type:           "title_prefix",
		TargetBranches: []string{"^main$"},
	})
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected error for unknown type")
	}
}

func TestValidate_ChecksMissingTargetBranches(t *testing.T) {
	cfg := checkConfig(config.CheckRule{
		Name:          "forbidden",
		Type:          config.CheckTypeFileBlacklist,
		FileBlacklist: &config.FileBlacklistCheck{Patterns: []string{"go.sum"}},
	})
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected error for missing target_branches")
	}
}

func TestValidate_ChecksInvalidTargetBranch(t *testing.T) {
	cfg := checkConfig(config.CheckRule{
		Name:           "forbidden",
		Type:           config.CheckTypeFileBlacklist,
		TargetBranches: []string{"["},
		FileBlacklist:  &config.FileBlacklistCheck{Patterns: []string{"go.sum"}},
	})
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected error for invalid regex")
	}
}

func TestValidate_ChecksDuplicateContext(t *testing.T) {
	cfg := checkConfig(
		config.CheckRule{
			Name:           "one",
			Type:           config.CheckTypeFileBlacklist,
			Context:        "checks/files",
			TargetBranches: []string{"^main$"},
			FileBlacklist:  &config.FileBlacklistCheck{Patterns: []string{"go.sum"}},
		},
		config.CheckRule{
			Name:           "two",
			Type:           config.CheckTypeFileBlacklist,
			Context:        "checks/files",
			TargetBranches: []string{"^main$"},
			FileBlacklist:  &config.FileBlacklistCheck{Patterns: []string{"a.txt"}},
		},
	)
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected error for duplicate context")
	}
}

func TestValidate_ChecksFileBlacklistMissing(t *testing.T) {
	cfg := checkConfig(config.CheckRule{
		Name:           "forbidden",
		Type:           config.CheckTypeFileBlacklist,
		TargetBranches: []string{"^main$"},
	})
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected error for missing file_blacklist")
	}
}

func TestValidate_ChecksFileBlacklistEmptyPatterns(t *testing.T) {
	cfg := checkConfig(config.CheckRule{
		Name:           "forbidden",
		Type:           config.CheckTypeFileBlacklist,
		TargetBranches: []string{"^main$"},
		FileBlacklist:  &config.FileBlacklistCheck{},
	})
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected error for empty patterns")
	}
}

func TestValidate_ChecksFileBlacklistInvalidPattern(t *testing.T) {
	cfg := checkConfig(config.CheckRule{
		Name:           "forbidden",
		Type:           config.CheckTypeFileBlacklist,
		TargetBranches: []string{"^main$"},
		FileBlacklist:  &config.FileBlacklistCheck{Patterns: []string{"/abs/path"}},
	})
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected error for absolute pattern")
	}
}

func TestValidate_ChecksForeignSpec(t *testing.T) {
	cfg := checkConfig(config.CheckRule{
		Name:           "other",
		Type:           "not-a-type",
		TargetBranches: []string{"^main$"},
		FileBlacklist:  &config.FileBlacklistCheck{Patterns: []string{"go.sum"}},
	})
	err := cfg.Validate()
	if err == nil {
		t.Fatal("expected error for foreign spec")
	}
	if err.Error() == "" || !strings.Contains(err.Error(), "do not belong") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestCheckRule_MatchesTargetBranchWithoutValidate(t *testing.T) {
	rule := config.CheckRule{TargetBranches: []string{"^main$"}}
	if rule.MatchesTargetBranch("main") {
		t.Fatal("uncompiled rule must not match")
	}
}

func TestValidate_RepositoryWithoutChecks(t *testing.T) {
	cfg := &config.Config{
		Storage: config.StorageConfig{DSN: "postgres://test"},
		Jenkins: config.JenkinsConfig{BaseURL: "https://j.example.com"},
		Gitea:   config.GiteaConfig{BaseURL: "https://g.example.com", Token: "t"},
		Repositories: []config.RepositoryRule{
			{Name: "org/repo"},
		},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("checks may be absent: %v", err)
	}
	if cfg.Repositories[0].Checks != nil {
		t.Fatalf("expected nil checks, got %+v", cfg.Repositories[0].Checks)
	}
}

func TestValidate_ChecksSameNameDifferentRepos(t *testing.T) {
	rule := config.CheckRule{
		Name:           "forbidden",
		Type:           config.CheckTypeFileBlacklist,
		Context:        "checks/files",
		TargetBranches: []string{"^main$"},
		FileBlacklist:  &config.FileBlacklistCheck{Patterns: []string{"go.sum"}},
	}
	cfg := &config.Config{
		Storage: config.StorageConfig{DSN: "postgres://test"},
		Jenkins: config.JenkinsConfig{BaseURL: "https://j.example.com"},
		Gitea:   config.GiteaConfig{BaseURL: "https://g.example.com", Token: "t"},
		Repositories: []config.RepositoryRule{
			{Name: "org/a", Checks: []config.CheckRule{rule}},
			{Name: "org/b", Checks: []config.CheckRule{rule}},
		},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("same check in different repositories is allowed: %v", err)
	}
}

func checkConfig(rules ...config.CheckRule) *config.Config {
	return &config.Config{
		Storage: config.StorageConfig{DSN: "postgres://test"},
		Jenkins: config.JenkinsConfig{BaseURL: "https://j.example.com"},
		Gitea:   config.GiteaConfig{BaseURL: "https://g.example.com", Token: "t"},
		Repositories: []config.RepositoryRule{{
			Name:   "org/repo",
			Checks: rules,
		}},
	}
}

func TestNewHTTPClient_TransportNotNil(t *testing.T) {
	client := config.NewHTTPClient(false, time.Second)
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	// Ensure Transport is set so Do() would not use default
	if client.Transport == nil {
		t.Fatal("expected Transport to be set")
	}
	_ = req
}

func TestLoad_ConventionalCommitsCheck(t *testing.T) {
	cfgContent := `
storage:
  dsn: "postgres://test"
jenkins:
  base_url: "https://jenkins.example.com"
gitea:
  base_url: "https://gitea.example.com"
  token: "secret"
repositories:
  - name: "org/repo"
    checks:
      - name: commit-format
        type: conventional_commits
        target_branches:
          - ".*"
        success_description: "ok commits"
        failure_description: "bad commits"
        conventional_commits:
          allowed_types:
            - " Feature "
            - "DEPS"
            - "feature"
          skip_merge_commits: false
`
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(cfgContent), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	ch := cfg.Repositories[0].Checks[0]
	if ch.Type != config.CheckTypeConventionalCommits {
		t.Fatalf("type = %q", ch.Type)
	}
	if ch.Context != "checks/commit-format" {
		t.Fatalf("context = %q", ch.Context)
	}
	if ch.SuccessDescription != "ok commits" || ch.FailureDescription != "bad commits" {
		t.Fatalf("descriptions = %q / %q", ch.SuccessDescription, ch.FailureDescription)
	}
	if ch.ConventionalCommits == nil {
		t.Fatal("conventional settings missing")
	}
	if got := strings.Join(ch.ConventionalCommits.AllowedTypes, ","); got != "feature,deps" {
		t.Fatalf("allowed types = %q", got)
	}
	if ch.ConventionalCommits.SkipMerge() {
		t.Fatal("skip_merge_commits=false must be respected")
	}
	if ch.SkipMerge() {
		t.Fatal("rule SkipMerge must delegate to settings")
	}
}

func TestLoad_ConventionalCommitsDefaults(t *testing.T) {
	cfgContent := `
storage:
  dsn: "postgres://test"
jenkins:
  base_url: "https://jenkins.example.com"
gitea:
  base_url: "https://gitea.example.com"
  token: "secret"
repositories:
  - name: "org/repo"
    checks:
      - name: commit-format
        type: conventional_commits
        target_branches:
          - ".*"
        conventional_commits: {}
`
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(cfgContent), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	ch := cfg.Repositories[0].Checks[0]
	if len(ch.ConventionalCommits.AllowedTypes) != len(conventional.DefaultAllowedTypes) {
		t.Fatalf("allowed types = %+v", ch.ConventionalCommits.AllowedTypes)
	}
	for i, typ := range conventional.DefaultAllowedTypes {
		if ch.ConventionalCommits.AllowedTypes[i] != typ {
			t.Fatalf("default allowed_types[%d] = %q, want %q", i, ch.ConventionalCommits.AllowedTypes[i], typ)
		}
	}
	if !ch.ConventionalCommits.SkipMerge() {
		t.Fatal("skip merge must default to true")
	}
	if ch.SuccessDescription == "" || ch.FailureDescription == "" {
		t.Fatal("expected non-empty default descriptions")
	}
}

func TestValidate_ConventionalCommitsMissingSpec(t *testing.T) {
	cfg := checkConfig(config.CheckRule{
		Name:           "commit-format",
		Type:           config.CheckTypeConventionalCommits,
		TargetBranches: []string{".*"},
	})
	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "conventional_commits settings are required") {
		t.Fatalf("expected missing settings error, got %v", err)
	}
}

func TestValidate_ConventionalCommitsEmptyAllowedType(t *testing.T) {
	cfg := checkConfig(config.CheckRule{
		Name:           "commit-format",
		Type:           config.CheckTypeConventionalCommits,
		TargetBranches: []string{".*"},
		ConventionalCommits: &config.ConventionalCommitsCheck{
			AllowedTypes: []string{"feat", "  "},
		},
	})
	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "allowed_types[1]") {
		t.Fatalf("expected empty allowed type error, got %v", err)
	}
}

func TestValidate_ConventionalCommitsForeignSpecs(t *testing.T) {
	fileRule := config.CheckRule{
		Name:           "files",
		Type:           config.CheckTypeFileBlacklist,
		TargetBranches: []string{".*"},
		FileBlacklist:  &config.FileBlacklistCheck{Patterns: []string{"go.sum"}},
		ConventionalCommits: &config.ConventionalCommitsCheck{
			AllowedTypes: []string{"feat"},
		},
	}
	err := checkConfig(fileRule).Validate()
	if err == nil || !strings.Contains(err.Error(), "conventional_commits settings do not belong") {
		t.Fatalf("expected foreign conventional settings error, got %v", err)
	}

	convRule := config.CheckRule{
		Name:           "commits",
		Type:           config.CheckTypeConventionalCommits,
		TargetBranches: []string{".*"},
		FileBlacklist:  &config.FileBlacklistCheck{Patterns: []string{"go.sum"}},
		ConventionalCommits: &config.ConventionalCommitsCheck{
			AllowedTypes: []string{"feat"},
		},
	}
	err = checkConfig(convRule).Validate()
	if err == nil || !strings.Contains(err.Error(), "file_blacklist settings do not belong") {
		t.Fatalf("expected foreign file_blacklist settings error, got %v", err)
	}
}

func TestLoad_OpenPRsCheck(t *testing.T) {
	cfgContent := `
storage:
  dsn: "postgres://test"
jenkins:
  base_url: "https://jenkins.example.com"
gitea:
  base_url: "https://gitea.example.com"
  token: "secret"
repositories:
  - name: "org/repo"
    checks:
      - name: no-wip-pr
        type: open_prs
        target_branches:
          - "^main$"
        open_prs:
          title_patterns:
            - "^WIP: "
            - "Automerge failure to dev"
`
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(cfgContent), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	ch := cfg.Repositories[0].Checks[0]
	if ch.Type != config.CheckTypeOpenPRs {
		t.Fatalf("type = %q", ch.Type)
	}
	if ch.Context != "checks/no-wip-pr" {
		t.Fatalf("context = %q", ch.Context)
	}
	if ch.SuccessDescription == "" || ch.FailureDescription == "" {
		t.Fatal("expected default descriptions to be set")
	}
	if ch.OpenPRs == nil || len(ch.OpenPRs.TitlePatterns) != 2 {
		t.Fatalf("open_prs = %+v", ch.OpenPRs)
	}
	if !ch.OpenPRs.MatchesTitle("WIP: something") {
		t.Fatal("expected first pattern to match")
	}
	if !ch.OpenPRs.MatchesTitle("chore: Automerge failure to dev") {
		t.Fatal("expected second pattern to match")
	}
	if ch.OpenPRs.MatchesTitle("feat: regular") {
		t.Fatal("unexpected match")
	}
	if ch.OpenPRs.SkipDescription != config.DefaultOpenPRsSkipDescription {
		t.Fatalf("skip description = %q, want default %q", ch.OpenPRs.SkipDescription, config.DefaultOpenPRsSkipDescription)
	}
}

func TestLoad_OpenPRsSkipPatterns(t *testing.T) {
	cfgContent := `
storage:
  dsn: "postgres://test"
jenkins:
  base_url: "https://jenkins.example.com"
gitea:
  base_url: "https://gitea.example.com"
  token: "secret"
repositories:
  - name: "org/repo"
    checks:
      - name: open-prs
        type: open_prs
        target_branches:
          - "^main$"
        open_prs:
          title_patterns:
            - "^WIP: Automerge failure to dev$"
          skip_title_patterns:
            - "^\\[FIX_AUTOMERGE\\] .*$"
          skip_description: "ПР пропущен: исправление automerge"
`
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(cfgContent), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	ch := cfg.Repositories[0].Checks[0]
	if ch.OpenPRs == nil || len(ch.OpenPRs.SkipTitlePatterns) != 1 {
		t.Fatalf("open_prs = %+v", ch.OpenPRs)
	}
	if !ch.OpenPRs.MatchesSkipTitle("[FIX_AUTOMERGE] fix automerge") {
		t.Fatal("expected skip pattern to match [FIX_AUTOMERGE] title")
	}
	if ch.OpenPRs.MatchesSkipTitle("feat: regular") {
		t.Fatal("unexpected skip match")
	}
	if ch.OpenPRs.SkipDescription != "ПР пропущен: исправление automerge" {
		t.Fatalf("skip description = %q", ch.OpenPRs.SkipDescription)
	}
}

func TestValidate_OpenPRsMissingSpec(t *testing.T) {
	cfg := checkConfig(config.CheckRule{
		Name:           "open-prs",
		Type:           config.CheckTypeOpenPRs,
		TargetBranches: []string{".*"},
	})
	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "open_prs settings are required") {
		t.Fatalf("expected missing settings error, got %v", err)
	}
}

func TestValidate_OpenPRsEmptyPatterns(t *testing.T) {
	cfg := checkConfig(config.CheckRule{
		Name:           "open-prs",
		Type:           config.CheckTypeOpenPRs,
		TargetBranches: []string{".*"},
		OpenPRs:        &config.OpenPRsCheck{},
	})
	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "title_patterns must not be empty") {
		t.Fatalf("expected empty patterns error, got %v", err)
	}
}

func TestValidate_OpenPRsEmptyPatternElement(t *testing.T) {
	cfg := checkConfig(config.CheckRule{
		Name:           "open-prs",
		Type:           config.CheckTypeOpenPRs,
		TargetBranches: []string{".*"},
		OpenPRs:        &config.OpenPRsCheck{TitlePatterns: []string{"^WIP", "  "}},
	})
	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "title_patterns[1]") {
		t.Fatalf("expected empty pattern element error, got %v", err)
	}
}

func TestValidate_OpenPRsInvalidRegex(t *testing.T) {
	cfg := checkConfig(config.CheckRule{
		Name:           "open-prs",
		Type:           config.CheckTypeOpenPRs,
		TargetBranches: []string{".*"},
		OpenPRs:        &config.OpenPRsCheck{TitlePatterns: []string{"["}},
	})
	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "title_patterns[0]") {
		t.Fatalf("expected invalid regex error, got %v", err)
	}
}

func TestValidate_OpenPRsSkipEmptyPatternElement(t *testing.T) {
	cfg := checkConfig(config.CheckRule{
		Name:           "open-prs",
		Type:           config.CheckTypeOpenPRs,
		TargetBranches: []string{".*"},
		OpenPRs: &config.OpenPRsCheck{
			TitlePatterns:     []string{"^WIP"},
			SkipTitlePatterns: []string{"^\\[FIX_AUTOMERGE\\]", "  "},
		},
	})
	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "skip_title_patterns[1]") {
		t.Fatalf("expected empty skip pattern error, got %v", err)
	}
}

func TestValidate_OpenPRsSkipInvalidRegex(t *testing.T) {
	cfg := checkConfig(config.CheckRule{
		Name:           "open-prs",
		Type:           config.CheckTypeOpenPRs,
		TargetBranches: []string{".*"},
		OpenPRs: &config.OpenPRsCheck{
			TitlePatterns:     []string{"^WIP"},
			SkipTitlePatterns: []string{"["},
		},
	})
	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "skip_title_patterns[0]") {
		t.Fatalf("expected invalid skip regex error, got %v", err)
	}
}

func TestValidate_OpenPRsForeignSpecs(t *testing.T) {
	fileRule := config.CheckRule{
		Name:           "files",
		Type:           config.CheckTypeFileBlacklist,
		TargetBranches: []string{".*"},
		FileBlacklist:  &config.FileBlacklistCheck{Patterns: []string{"go.sum"}},
		OpenPRs:        &config.OpenPRsCheck{TitlePatterns: []string{"^WIP"}},
	}
	err := checkConfig(fileRule).Validate()
	if err == nil || !strings.Contains(err.Error(), "open_prs settings do not belong") {
		t.Fatalf("expected foreign open_prs settings error, got %v", err)
	}

	convRule := config.CheckRule{
		Name:           "commits",
		Type:           config.CheckTypeConventionalCommits,
		TargetBranches: []string{".*"},
		ConventionalCommits: &config.ConventionalCommitsCheck{
			AllowedTypes: []string{"feat"},
		},
		OpenPRs: &config.OpenPRsCheck{TitlePatterns: []string{"^WIP"}},
	}
	err = checkConfig(convRule).Validate()
	if err == nil || !strings.Contains(err.Error(), "open_prs settings do not belong") {
		t.Fatalf("expected foreign open_prs settings on conventional rule, got %v", err)
	}
}

func TestOpenPRsCheck_MatchesTitleHelpers(t *testing.T) {
	var nilCheck *config.OpenPRsCheck
	if nilCheck.MatchesTitle("WIP: x") {
		t.Fatal("nil check must not match")
	}
	var nilSkip *config.OpenPRsCheck
	if nilSkip.MatchesSkipTitle("PR") {
		t.Fatal("nil check must not skip")
	}

	raw := &config.OpenPRsCheck{TitlePatterns: []string{"[invalid", "^WIP: "}}
	if !raw.MatchesTitle("WIP: x") {
		t.Fatal("unvalidated check must compile valid patterns on the fly")
	}
	if raw.MatchesTitle("feat: x") {
		t.Fatal("unexpected match for unvalidated check")
	}

	validated := &config.OpenPRsCheck{TitlePatterns: []string{"^WIP: "}}
	cfg := checkConfig(config.CheckRule{
		Name:           "open-prs",
		Type:           config.CheckTypeOpenPRs,
		TargetBranches: []string{".*"},
		OpenPRs:        validated,
	})
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if !validated.MatchesTitle("WIP: x") {
		t.Fatal("validated check must match")
	}
	if validated.MatchesTitle("feat: x") {
		t.Fatal("validated check must not match unrelated title")
	}

	rawSkip := &config.OpenPRsCheck{SkipTitlePatterns: []string{"[invalid", "^\\[FIX_AUTOMERGE\\]"}}
	if !rawSkip.MatchesSkipTitle("[FIX_AUTOMERGE] fix") {
		t.Fatal("unvalidated check must compile valid skip patterns on the fly")
	}
	if rawSkip.MatchesSkipTitle("feat: x") {
		t.Fatal("unexpected skip match for unvalidated check")
	}
	validatedSkip := &config.OpenPRsCheck{
		TitlePatterns:     []string{"^WIP"},
		SkipTitlePatterns: []string{"^\\[FIX_AUTOMERGE\\]"},
	}
	cfgSkip := checkConfig(config.CheckRule{
		Name:           "open-prs",
		Type:           config.CheckTypeOpenPRs,
		TargetBranches: []string{".*"},
		OpenPRs:        validatedSkip,
	})
	if err := cfgSkip.Validate(); err != nil {
		t.Fatalf("validate skip: %v", err)
	}
	if !validatedSkip.MatchesSkipTitle("[FIX_AUTOMERGE] fix") {
		t.Fatal("validated check must skip matching title")
	}
	if validatedSkip.MatchesSkipTitle("feat: x") {
		t.Fatal("validated check must not skip unrelated title")
	}
}

func TestConventionalCommitsCheck_Helpers(t *testing.T) {
	var nilCheck *config.ConventionalCommitsCheck
	if !nilCheck.SkipMerge() {
		t.Fatal("nil check must skip merge by default")
	}
	if set := nilCheck.AllowedTypeSet(); len(set) != len(conventional.DefaultAllowedTypes) {
		t.Fatalf("nil check allowed set = %v", set)
	}

	empty := &config.ConventionalCommitsCheck{}
	if !empty.SkipMerge() {
		t.Fatal("unset skip_merge_commits must default to true")
	}
	if set := empty.AllowedTypeSet(); len(set) != len(conventional.DefaultAllowedTypes) {
		t.Fatalf("empty check allowed set = %v", set)
	}

	no := false
	custom := &config.ConventionalCommitsCheck{
		AllowedTypes:     []string{"Feat", " custom "},
		SkipMergeCommits: &no,
	}
	if custom.SkipMerge() {
		t.Fatal("explicit false must disable skipping")
	}
	set := custom.AllowedTypeSet()
	if _, ok := set["feat"]; !ok {
		t.Fatalf("allowed set missing feat: %v", set)
	}
	if _, ok := set["custom"]; !ok {
		t.Fatalf("allowed set missing custom: %v", set)
	}
	if len(set) != 2 {
		t.Fatalf("allowed set = %v", set)
	}

	yes := true
	custom.SkipMergeCommits = &yes
	if !custom.SkipMerge() {
		t.Fatal("explicit true must enable skipping")
	}

	fileRule := config.CheckRule{Type: config.CheckTypeFileBlacklist}
	if !fileRule.SkipMerge() {
		t.Fatal("non-conventional rule SkipMerge fallback must be true")
	}
	if set := fileRule.AllowedTypeSet(); len(set) != len(conventional.DefaultAllowedTypes) {
		t.Fatalf("non-conventional rule allowed set = %v", set)
	}
	custom.SkipMergeCommits = &no
	convRule := config.CheckRule{ConventionalCommits: custom}
	if convRule.SkipMerge() {
		t.Fatal("rule must delegate SkipMerge")
	}
	if set := convRule.AllowedTypeSet(); len(set) != 2 {
		t.Fatalf("rule allowed set = %v", set)
	}
}

func TestLoad_Triggers(t *testing.T) {
	cfgContent := `
storage:
  dsn: "postgres://test"
jenkins:
  base_url: "https://jenkins.example.com"
  poll_interval: 7s
  timeout: 2m
gitea:
  base_url: "https://gitea.example.com"
  token: "secret"
repositories:
  - name: "org/repo"
    triggers:
      - name: jenkins-job
        type: jenkins_job_link
        events:
          - opened
          - reopened
        target_branches:
          - "^main$"
          - "^release/.*"
        jenkins_job_link:
          job_root: "folder/sub"
          job_pattern: "^PR-{{ .Number }}-build$"
          initial_delay: 3s
          poll_interval: 1s
          timeout: 5s
          success_comment_template: "ok {{ .JobName }}"
          failure_comment_template: "fail {{ .Number }}"
`
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(cfgContent), 0o600); err != nil {
		t.Fatalf("failed to write config: %v", err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(cfg.Repositories) != 1 || len(cfg.Repositories[0].Triggers) != 1 {
		t.Fatalf("triggers = %+v", cfg.Repositories)
	}
	tr := cfg.Repositories[0].Triggers[0]
	if tr.Name != "jenkins-job" || tr.Type != config.TriggerTypeJenkinsJobLink {
		t.Fatalf("trigger = %+v", tr)
	}
	if !tr.MatchesAction("opened") || !tr.MatchesAction("reopened") || tr.MatchesAction("closed") {
		t.Fatalf("events match unexpected: %+v", tr.Events)
	}
	if !tr.MatchesTargetBranch("main") || !tr.MatchesTargetBranch("release/1.0") || tr.MatchesTargetBranch("dev") {
		t.Fatalf("target branch match unexpected")
	}
	spec := tr.JenkinsJobLink
	if spec == nil {
		t.Fatal("jenkins_job_link settings missing")
	}
	if spec.JobRoot != "folder/sub" || spec.JobPattern != "^PR-{{ .Number }}-build$" {
		t.Fatalf("spec = %+v", spec)
	}
	if spec.InitialDelay == nil || spec.EffectiveInitialDelay() != 3*time.Second {
		t.Fatalf("initial delay = %v", spec.InitialDelay)
	}
	if spec.PollInterval != time.Second || spec.Timeout != 5*time.Second {
		t.Fatalf("intervals = %s / %s", spec.PollInterval, spec.Timeout)
	}
	if spec.SuccessCommentTemplate != "ok {{ .JobName }}" || spec.FailureCommentTemplate != "fail {{ .Number }}" {
		t.Fatalf("templates = %q / %q", spec.SuccessCommentTemplate, spec.FailureCommentTemplate)
	}
}

func TestValidate_TriggerFields(t *testing.T) {
	base := func() config.TriggerRule { return validTrigger("jenkins-job", "^x$") }

	t.Run("missing name", func(t *testing.T) {
		tr := base()
		tr.Name = ""
		if err := triggerConfig(tr).Validate(); err == nil {
			t.Fatal("expected error for missing name")
		}
	})

	t.Run("duplicate name in repository", func(t *testing.T) {
		err := triggerConfig(base(), base()).Validate()
		if err == nil || !strings.Contains(err.Error(), "duplicate trigger name") {
			t.Fatalf("expected duplicate trigger name error, got %v", err)
		}
	})

	t.Run("same name in different repositories", func(t *testing.T) {
		cfg := &config.Config{
			Storage: config.StorageConfig{DSN: "postgres://test"},
			Jenkins: config.JenkinsConfig{BaseURL: "https://j.example.com"},
			Gitea:   config.GiteaConfig{BaseURL: "https://g.example.com", Token: "t"},
			Repositories: []config.RepositoryRule{
				{Name: "org/a", Triggers: []config.TriggerRule{base()}},
				{Name: "org/b", Triggers: []config.TriggerRule{base()}},
			},
		}
		if err := cfg.Validate(); err != nil {
			t.Fatalf("same trigger name in different repositories must be allowed: %v", err)
		}
	})

	t.Run("missing type", func(t *testing.T) {
		tr := base()
		tr.Type = ""
		if err := triggerConfig(tr).Validate(); err == nil {
			t.Fatal("expected error for missing type")
		}
	})

	t.Run("unknown type", func(t *testing.T) {
		tr := base()
		tr.Type = "unknown_type"
		tr.JenkinsJobLink = nil
		err := triggerConfig(tr).Validate()
		if err == nil || !strings.Contains(err.Error(), "unknown type") {
			t.Fatalf("expected unknown type error, got %v", err)
		}
	})

	t.Run("foreign settings", func(t *testing.T) {
		tr := base()
		tr.Type = "unknown_type"
		err := triggerConfig(tr).Validate()
		if err == nil || !strings.Contains(err.Error(), "do not belong") {
			t.Fatalf("expected foreign settings error, got %v", err)
		}
	})

	t.Run("empty events", func(t *testing.T) {
		tr := base()
		tr.Events = nil
		if err := triggerConfig(tr).Validate(); err == nil {
			t.Fatal("expected error for empty events")
		}
	})

	t.Run("empty event element", func(t *testing.T) {
		tr := base()
		tr.Events = []string{""}
		if err := triggerConfig(tr).Validate(); err == nil {
			t.Fatal("expected error for empty event element")
		}
	})

	t.Run("unknown event", func(t *testing.T) {
		tr := base()
		tr.Events = []string{"merge_request"}
		err := triggerConfig(tr).Validate()
		if err == nil || !strings.Contains(err.Error(), "merge_request") {
			t.Fatalf("expected unknown event error, got %v", err)
		}
	})

	t.Run("duplicate events", func(t *testing.T) {
		tr := base()
		tr.Events = []string{"opened", "opened"}
		err := triggerConfig(tr).Validate()
		if err == nil || !strings.Contains(err.Error(), "duplicate event") {
			t.Fatalf("expected duplicate event error, got %v", err)
		}
	})

	t.Run("empty target_branches", func(t *testing.T) {
		tr := base()
		tr.TargetBranches = nil
		if err := triggerConfig(tr).Validate(); err == nil {
			t.Fatal("expected error for empty target_branches")
		}
	})

	t.Run("invalid target branch regex", func(t *testing.T) {
		tr := base()
		tr.TargetBranches = []string{"["}
		if err := triggerConfig(tr).Validate(); err == nil {
			t.Fatal("expected error for invalid target branch regex")
		}
	})

	t.Run("missing jenkins_job_link settings", func(t *testing.T) {
		tr := base()
		tr.JenkinsJobLink = nil
		err := triggerConfig(tr).Validate()
		if err == nil || !strings.Contains(err.Error(), "jenkins_job_link settings are required") {
			t.Fatalf("expected required settings error, got %v", err)
		}
	})
}

func TestValidate_TriggerAllowedEvents(t *testing.T) {
	events := []string{
		"opened", "reopened", "synchronized", "closed", "edited",
		"labeled", "unlabeled", "assigned", "unassigned",
		"review_requested", "review_request_removed",
		"milestoned", "demilestoned", "approved", "rejected", "updated",
	}
	for _, ev := range events {
		t.Run(ev, func(t *testing.T) {
			tr := validTrigger("jenkins-job", "^x$")
			tr.Events = []string{ev}
			if err := triggerConfig(tr).Validate(); err != nil {
				t.Fatalf("event %q must be allowed: %v", ev, err)
			}
		})
	}
}

func TestValidate_TriggerInitialDelay(t *testing.T) {
	t.Run("default", func(t *testing.T) {
		cfg := triggerConfig(validTrigger("jenkins-job", "^x$"))
		if err := cfg.Validate(); err != nil {
			t.Fatalf("validate: %v", err)
		}
		spec := cfg.Repositories[0].Triggers[0].JenkinsJobLink
		if spec.InitialDelay != nil {
			t.Fatalf("missing initial_delay must stay nil, got %v", *spec.InitialDelay)
		}
		if spec.EffectiveInitialDelay() != config.DefaultInitialDelay || config.DefaultInitialDelay != 10*time.Second {
			t.Fatalf("default initial delay = %s", spec.EffectiveInitialDelay())
		}
	})

	t.Run("explicit positive", func(t *testing.T) {
		delay := 2 * time.Second
		tr := validTrigger("jenkins-job", "^x$")
		tr.JenkinsJobLink.InitialDelay = &delay
		cfg := triggerConfig(tr)
		if err := cfg.Validate(); err != nil {
			t.Fatalf("validate: %v", err)
		}
		if got := cfg.Repositories[0].Triggers[0].JenkinsJobLink.EffectiveInitialDelay(); got != 2*time.Second {
			t.Fatalf("initial delay = %s", got)
		}
	})

	t.Run("explicit zero disables delay", func(t *testing.T) {
		zero := time.Duration(0)
		tr := validTrigger("jenkins-job", "^x$")
		tr.JenkinsJobLink.InitialDelay = &zero
		cfg := triggerConfig(tr)
		if err := cfg.Validate(); err != nil {
			t.Fatalf("validate: %v", err)
		}
		if got := cfg.Repositories[0].Triggers[0].JenkinsJobLink.EffectiveInitialDelay(); got != 0 {
			t.Fatalf("initial delay = %s, want 0", got)
		}
	})

	t.Run("negative rejected", func(t *testing.T) {
		negative := -time.Second
		tr := validTrigger("jenkins-job", "^x$")
		tr.JenkinsJobLink.InitialDelay = &negative
		err := triggerConfig(tr).Validate()
		if err == nil || !strings.Contains(err.Error(), "initial_delay") {
			t.Fatalf("expected initial_delay error, got %v", err)
		}
	})
}

func TestValidate_TriggerOptionalJobRoot(t *testing.T) {
	tr := validTrigger("jenkins-job", "^x$")
	tr.JenkinsJobLink.JobRoot = ""
	if err := triggerConfig(tr).Validate(); err != nil {
		t.Fatalf("empty job_root must be allowed: %v", err)
	}
}

func TestLoad_LegacyJenkinsFieldsRejected(t *testing.T) {
	legacyFields := []struct {
		field string
		line  string
	}{
		{"job_root", `    job_root: "folder"`},
		{"job_pattern", `    job_pattern: "^x$"`},
		{"poll_interval", `    poll_interval: 1s`},
		{"timeout", `    timeout: 5s`},
		{"success_comment_template", `    success_comment_template: "ok"`},
		{"failure_comment_template", `    failure_comment_template: "fail"`},
	}
	for _, tt := range legacyFields {
		t.Run(tt.field, func(t *testing.T) {
			cfgContent := `
storage:
  dsn: "postgres://test"
jenkins:
  base_url: "https://jenkins.example.com"
gitea:
  base_url: "https://gitea.example.com"
  token: "secret"
repositories:
  - name: "org/repo"
` + tt.line + "\n"
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(cfgContent), 0o600); err != nil {
				t.Fatalf("failed to write config: %v", err)
			}
			cfg, err := config.Load(path)
			if err == nil {
				t.Fatalf("expected error for legacy field %s", tt.field)
			}
			if cfg != nil {
				t.Fatalf("expected nil config on legacy field %s, got %+v", tt.field, cfg)
			}
			msg := err.Error()
			if !strings.Contains(msg, tt.field) || !strings.Contains(msg, "not found") {
				t.Fatalf("expected strict unknown field error mentioning %q, got: %v", tt.field, msg)
			}
		})
	}
}

func TestLoad_UnknownFieldsRejected(t *testing.T) {
	cfgContent := `
storage:
  dsn: "postgres://test"
jenkins:
  base_url: "https://jenkins.example.com"
  unexpected_key: "value"
gitea:
  base_url: "https://gitea.example.com"
  token: "secret"
unknown_section:
  foo: bar
repositories:
  - name: "org/repo"
    unexpected_repository_key: "value"
`
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(cfgContent), 0o600); err != nil {
		t.Fatalf("failed to write config: %v", err)
	}
	cfg, err := config.Load(path)
	if err == nil {
		t.Fatal("expected error for unknown configuration fields")
	}
	if cfg != nil {
		t.Fatalf("expected nil config on unknown fields, got %+v", cfg)
	}
}

func TestLoad_MetricsAuthToken(t *testing.T) {
	baseConfig := `
storage:
  dsn: "postgres://test"
jenkins:
  base_url: "https://jenkins.example.com"
gitea:
  base_url: "https://gitea.example.com"
  token: "secret"
repositories: []
`
	tests := []struct {
		name      string
		extra     string
		wantToken string
		wantErr   bool
		errPart   string
	}{
		{
			name:      "missing section disables auth",
			extra:     "",
			wantToken: "",
		},
		{
			name:      "empty auth_token disables auth",
			extra:     "metrics:\n  auth_token: \"\"\n",
			wantToken: "",
		},
		{
			name:    "auth_token with surrounding whitespace rejected",
			extra:   "metrics:\n  auth_token: \"  keep-me  \"\n",
			wantErr: true,
			errPart: "must not contain leading or trailing whitespace",
		},
		{
			name:      "non-empty auth_token without whitespace",
			extra:     "metrics:\n  auth_token: \"secret-token_123\"\n",
			wantToken: "secret-token_123",
		},
		{
			name:    "unknown field in metrics rejected",
			extra:   "metrics:\n  auth_token: \"tok\"\n  unknown_field: true\n",
			wantErr: true,
			errPart: "unknown_field",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(baseConfig+tt.extra), 0o600); err != nil {
				t.Fatalf("failed to write config: %v", err)
			}
			cfg, err := config.Load(path)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error, got config %+v", cfg)
				}
				if tt.errPart != "" && !strings.Contains(err.Error(), tt.errPart) {
					t.Fatalf("expected error containing %q, got %v", tt.errPart, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("expected no error, got %v", err)
			}
			if cfg.Metrics.AuthToken != tt.wantToken {
				t.Fatalf("Metrics.AuthToken = %q, want %q", cfg.Metrics.AuthToken, tt.wantToken)
			}
		})
	}
}

func TestValidate_MetricsAuthTokenWhitespace(t *testing.T) {
	for _, token := range []string{" leading", "trailing ", " both "} {
		cfg := &config.Config{
			Storage: config.StorageConfig{DSN: "postgres://test"},
			Jenkins: config.JenkinsConfig{BaseURL: "https://j.example.com"},
			Gitea:   config.GiteaConfig{BaseURL: "https://g.example.com", Token: "t"},
			Metrics: config.MetricsConfig{AuthToken: token},
		}
		err := cfg.Validate()
		if err == nil || !strings.Contains(err.Error(), "must not contain leading or trailing whitespace") {
			t.Fatalf("token %q: expected whitespace error, got %v", token, err)
		}
	}
}
