package processor_test

import (
	"bytes"
	"context"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/example/gitea-jenkins-webhook/internal/config"
	"github.com/example/gitea-jenkins-webhook/internal/gitea"
	"github.com/example/gitea-jenkins-webhook/internal/jenkins"
	"github.com/example/gitea-jenkins-webhook/internal/processor"
	"github.com/example/gitea-jenkins-webhook/pkg/webhook"
)

// capturingJenkins запоминает регулярное выражение, полученное из job_pattern,
// чтобы проверить, что в шаблон передаётся эффективный номер pull request.
type capturingJenkins struct {
	mu      sync.Mutex
	job     *jenkins.Job
	err     error
	pattern string
}

func (c *capturingJenkins) WaitForJob(_ context.Context, pattern *regexp.Regexp, _ string, _, _, _ time.Duration) (*jenkins.Job, error) {
	c.mu.Lock()
	c.pattern = pattern.String()
	c.mu.Unlock()
	return c.job, c.err
}

func (c *capturingJenkins) Pattern() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pattern
}

func newCapturingLogger() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return logger, &buf
}

func warningLines(logs string) []string {
	var warnings []string
	for _, line := range strings.Split(logs, "\n") {
		if strings.Contains(line, "level=WARN") {
			warnings = append(warnings, line)
		}
	}
	return warnings
}

func TestProcessor_PullRequestNumberFallbackForCheckRequestsAndFailureComment(t *testing.T) {
	cfg := blacklistConfig(t, nil,
		fileRule("forbidden", "checks/forbidden", []string{"^main$"}, []string{"go.sum"}),
		conventionalRule("commits", "checks/commits", []string{"^main$"}, nil, nil),
	)
	gc := &recordingGitea{
		files:   []gitea.PullRequestFile{{Filename: "main.go", Status: "modified"}},
		commits: []gitea.PullRequestCommit{prCommit("abcdef1", "bad subject")},
	}
	gc.wg.Add(3) // два статуса + комментарий о неуспехе conventional_commits
	logger, logs := newCapturingLogger()
	proc := processor.New(cfg, unexpectedJenkins{t: t}, gc, logger)
	proc.Start()

	evt := prEvent("synchronized", "main", "headsha")
	evt.PullRequest.Number = 0
	evt.Number = 77
	if err := proc.Enqueue(webhook.NewPullRequestEvent(evt)); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	waitWithTimeout(t, &gc.wg, 2*time.Second)
	proc.Stop()

	gc.mu.Lock()
	defer gc.mu.Unlock()
	if len(gc.fileIndices) != 1 || gc.fileIndices[0] != 77 {
		t.Fatalf("fileIndices = %v, want [77]", gc.fileIndices)
	}
	if len(gc.commitIndices) != 1 || gc.commitIndices[0] != 77 {
		t.Fatalf("commitIndices = %v, want [77]", gc.commitIndices)
	}
	if len(gc.commentIndices) != 1 || gc.commentIndices[0] != 77 {
		t.Fatalf("commentIndices = %v, want [77]", gc.commentIndices)
	}
	if len(gc.comments) != 1 || !strings.Contains(gc.comments[0], "- abcdef1: bad subject") {
		t.Fatalf("comments = %+v, want conventional failure comment", gc.comments)
	}
	if warnings := warningLines(logs.String()); len(warnings) != 0 {
		t.Fatalf("fallback must not log warnings, got %v", warnings)
	}
}

func TestProcessor_PullRequestNumberFallbackForJenkinsSuccessComment(t *testing.T) {
	cfg := blacklistConfig(t, []config.RepositoryRule{jenkinsRepo("org/repo", &config.JenkinsJobLinkTrigger{
		JobPattern:             `^job-{{ .Number }}$`,
		SuccessCommentTemplate: "success for {{ .Number }} {{ .JobName }}",
	})})
	jc := &capturingJenkins{job: &jenkins.Job{Name: "job-77", URL: "https://j/job-77"}}
	gc := &recordingGitea{}
	gc.wg.Add(1)
	logger, logs := newCapturingLogger()
	proc := processor.New(cfg, jc, gc, logger)
	proc.Start()

	evt := webhook.PullRequestEvent{
		Action:      "opened",
		Number:      77,
		PullRequest: webhook.PullRequest{Number: 0, Title: "test"},
		Repository:  webhook.Repository{FullName: "org/repo"},
	}
	if err := proc.Enqueue(webhook.NewPullRequestEvent(evt)); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	waitWithTimeout(t, &gc.wg, 2*time.Second)
	proc.Stop()

	if got := jc.Pattern(); got != "^job-77$" {
		t.Fatalf("job pattern = %q, want ^job-77$", got)
	}
	gc.mu.Lock()
	defer gc.mu.Unlock()
	if len(gc.comments) != 1 || gc.comments[0] != "success for 77 job-77" {
		t.Fatalf("comments = %+v, want success for 77 job-77", gc.comments)
	}
	if len(gc.commentIndices) != 1 || gc.commentIndices[0] != 77 {
		t.Fatalf("commentIndices = %v, want [77]", gc.commentIndices)
	}
	if warnings := warningLines(logs.String()); len(warnings) != 0 {
		t.Fatalf("fallback must not log warnings, got %v", warnings)
	}
}

func TestProcessor_PullRequestNumberFallbackForJenkinsFailureComment(t *testing.T) {
	cfg := blacklistConfig(t, []config.RepositoryRule{jenkinsRepo("org/repo", &config.JenkinsJobLinkTrigger{
		JobPattern:             `^job-{{ .Number }}$`,
		FailureCommentTemplate: "failure for {{ .Number }}",
	})})
	jc := &capturingJenkins{err: context.DeadlineExceeded}
	gc := &recordingGitea{}
	gc.wg.Add(1)
	proc := processor.New(cfg, jc, gc, nil)
	proc.Start()

	evt := webhook.PullRequestEvent{
		Action:      "opened",
		Number:      77,
		PullRequest: webhook.PullRequest{Number: 0, Title: "test"},
		Repository:  webhook.Repository{FullName: "org/repo"},
	}
	if err := proc.Enqueue(webhook.NewPullRequestEvent(evt)); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	waitWithTimeout(t, &gc.wg, 2*time.Second)
	proc.Stop()

	if got := jc.Pattern(); got != "^job-77$" {
		t.Fatalf("job pattern = %q, want ^job-77$", got)
	}
	gc.mu.Lock()
	defer gc.mu.Unlock()
	if len(gc.comments) != 1 || gc.comments[0] != "failure for 77" {
		t.Fatalf("comments = %+v, want failure for 77", gc.comments)
	}
	if len(gc.commentIndices) != 1 || gc.commentIndices[0] != 77 {
		t.Fatalf("commentIndices = %v, want [77]", gc.commentIndices)
	}
}

func TestProcessor_PullRequestNumberPrefersPullRequestNumberOnMismatch(t *testing.T) {
	cfg := blacklistConfig(t, []config.RepositoryRule{jenkinsRepo("org/repo", &config.JenkinsJobLinkTrigger{
		JobPattern:             `^job-{{ .Number }}$`,
		SuccessCommentTemplate: "number={{ .Number }} job={{ .JobName }}",
	})},
		fileRule("forbidden", "checks/forbidden", []string{"^main$"}, []string{"go.sum"}),
		conventionalRule("commits", "checks/commits", []string{"^main$"}, nil, nil),
	)
	jc := &capturingJenkins{job: &jenkins.Job{Name: "job-42", URL: "https://j/job-42"}}
	gc := &recordingGitea{
		files:   []gitea.PullRequestFile{{Filename: "main.go", Status: "modified"}},
		commits: []gitea.PullRequestCommit{prCommit("abcdef1", "bad subject")},
	}
	gc.wg.Add(4) // два статуса + комментарий conventional_commits + комментарий Jenkins
	logger, logs := newCapturingLogger()
	proc := processor.New(cfg, jc, gc, logger)
	proc.Start()

	evt := prEvent("opened", "main", "headsha")
	evt.PullRequest.Number = 42
	evt.Number = 99
	if err := proc.Enqueue(webhook.NewPullRequestEvent(evt)); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	waitWithTimeout(t, &gc.wg, 2*time.Second)
	proc.Stop()

	if got := jc.Pattern(); got != "^job-42$" {
		t.Fatalf("job pattern = %q, want ^job-42$", got)
	}
	gc.mu.Lock()
	defer gc.mu.Unlock()
	if len(gc.fileIndices) != 1 || gc.fileIndices[0] != 42 {
		t.Fatalf("fileIndices = %v, want [42]", gc.fileIndices)
	}
	if len(gc.commitIndices) != 1 || gc.commitIndices[0] != 42 {
		t.Fatalf("commitIndices = %v, want [42]", gc.commitIndices)
	}
	if len(gc.commentIndices) != 2 {
		t.Fatalf("commentIndices = %v, want two comments with index 42", gc.commentIndices)
	}
	for _, index := range gc.commentIndices {
		if index != 42 {
			t.Fatalf("commentIndices = %v, want all 42", gc.commentIndices)
		}
	}
	if len(gc.comments) != 2 {
		t.Fatalf("comments = %+v, want conventional failure and Jenkins comments", gc.comments)
	}
	var hasJenkins, hasConventional bool
	for _, comment := range gc.comments {
		if comment == "number=42 job=job-42" {
			hasJenkins = true
		}
		if strings.Contains(comment, "- abcdef1: bad subject") {
			hasConventional = true
		}
	}
	if !hasJenkins || !hasConventional {
		t.Fatalf("comments = %+v, want Jenkins and conventional failure comments", gc.comments)
	}

	warnings := warningLines(logs.String())
	if len(warnings) != 1 {
		t.Fatalf("warnings = %v, want exactly one mismatch warning", warnings)
	}
	warning := warnings[0]
	for _, part := range []string{"pull_request_number=42", "number=99", "repo=org/repo"} {
		if !strings.Contains(warning, part) {
			t.Fatalf("warning %q does not contain %q", warning, part)
		}
	}
}
