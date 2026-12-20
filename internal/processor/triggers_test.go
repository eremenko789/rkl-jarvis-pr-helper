package processor_test

import (
	"context"
	"errors"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/example/gitea-jenkins-webhook/internal/config"
	"github.com/example/gitea-jenkins-webhook/internal/gitea"
	"github.com/example/gitea-jenkins-webhook/internal/jenkins"
	"github.com/example/gitea-jenkins-webhook/internal/processor"
	"github.com/example/gitea-jenkins-webhook/pkg/webhook"
)

type jenkinsCall struct {
	pattern      string
	jobRoot      string
	timeout      time.Duration
	interval     time.Duration
	initialDelay time.Duration
}

type jenkinsResult struct {
	job *jenkins.Job
	err error
}

type recordingJenkins struct {
	mu      sync.Mutex
	calls   []jenkinsCall
	results []jenkinsResult
}

func (r *recordingJenkins) WaitForJob(_ context.Context, pattern *regexp.Regexp, jobRoot string, timeout, interval, initialDelay time.Duration) (*jenkins.Job, error) {
	r.mu.Lock()
	idx := len(r.calls)
	r.calls = append(r.calls, jenkinsCall{
		pattern:      pattern.String(),
		jobRoot:      jobRoot,
		timeout:      timeout,
		interval:     interval,
		initialDelay: initialDelay,
	})
	var res jenkinsResult
	if idx < len(r.results) {
		res = r.results[idx]
	} else {
		res.err = context.DeadlineExceeded
	}
	r.mu.Unlock()
	return res.job, res.err
}

func (r *recordingJenkins) Calls() []jenkinsCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]jenkinsCall(nil), r.calls...)
}

func createTrigger(name string, events, branches []string, spec *config.JenkinsJobLinkTrigger) config.TriggerRule {
	return config.TriggerRule{
		Name:           name,
		Type:           config.TriggerTypeJenkinsJobLink,
		Events:         events,
		TargetBranches: branches,
		JenkinsJobLink: spec,
	}
}

func triggerProcessorConfig(t *testing.T, triggers []config.TriggerRule, checks ...config.CheckRule) *config.Config {
	t.Helper()
	cfg := &config.Config{
		Storage: config.StorageConfig{DSN: "postgres://test"},
		Server:  config.ServerConfig{WorkerPoolSize: 1, QueueSize: 10},
		Jenkins: config.JenkinsConfig{
			BaseURL:      "https://jenkins.example.com",
			PollInterval: time.Millisecond,
			Timeout:      time.Second,
		},
		Gitea: config.GiteaConfig{BaseURL: "https://gitea.example.com", Token: "token"},
		Repositories: []config.RepositoryRule{{
			Name:     "org/repo",
			Triggers: triggers,
			Checks:   checks,
		}},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	return cfg
}

func triggerEvent(action, base string) webhook.PullRequestEvent {
	return webhook.PullRequestEvent{
		Action: action,
		PullRequest: webhook.PullRequest{
			Number: 42,
			Title:  "trigger test",
			Base:   webhook.PRBranch{Ref: base, SHA: "headsha"},
			Head:   webhook.PRBranch{Ref: "feature", SHA: "headsha"},
		},
		Repository: webhook.Repository{FullName: "org/repo"},
		Sender:     webhook.Sender{Login: "alice"},
	}
}

func TestProcessor_TriggersRunForConfiguredEvents(t *testing.T) {
	for _, action := range []string{"opened", "synchronized", "reopened", "closed", "edited"} {
		t.Run(action, func(t *testing.T) {
			cfg := triggerProcessorConfig(t, []config.TriggerRule{
				createTrigger("jenkins-job", []string{action}, []string{".*"}, &config.JenkinsJobLinkTrigger{
					JobPattern:             `^job-{{ .Number }}$`,
					SuccessCommentTemplate: "success {{ .Number }} {{ .JobName }}",
				}),
			})
			jc := &recordingJenkins{results: []jenkinsResult{{job: &jenkins.Job{Name: "job-42", URL: "https://j/job-42"}}}}
			gc := &recordingGitea{}
			gc.wg.Add(1)
			proc := processor.New(cfg, jc, gc, nil)
			proc.Start()
			defer proc.Stop()

			if err := proc.Enqueue(webhook.NewPullRequestEvent(triggerEvent(action, "main"))); err != nil {
				t.Fatalf("enqueue: %v", err)
			}
			waitWithTimeout(t, &gc.wg, 2*time.Second)

			calls := jc.Calls()
			if len(calls) != 1 || calls[0].pattern != "^job-42$" {
				t.Fatalf("jenkins calls = %+v", calls)
			}
			gc.mu.Lock()
			defer gc.mu.Unlock()
			if len(gc.comments) != 1 || gc.comments[0] != "success 42 job-42" {
				t.Fatalf("comments = %+v", gc.comments)
			}
		})
	}
}

func TestProcessor_TriggerSkippedWhenEventOrBranchDoesNotMatch(t *testing.T) {
	cfg := triggerProcessorConfig(t, []config.TriggerRule{
		createTrigger("jenkins-job", []string{"opened"}, []string{"^main$"}, &config.JenkinsJobLinkTrigger{
			JobPattern: `^job-{{ .Number }}$`,
		}),
	})
	jc := &recordingJenkins{results: []jenkinsResult{{job: &jenkins.Job{Name: "job-42", URL: "https://j/job-42"}}}}
	gc := &recordingGitea{}
	proc := processor.New(cfg, jc, gc, nil)
	proc.Start()
	defer proc.Stop()

	for _, evt := range []webhook.PullRequestEvent{
		triggerEvent("synchronized", "main"),
		triggerEvent("opened", "develop"),
	} {
		if err := proc.Enqueue(webhook.NewPullRequestEvent(evt)); err != nil {
			t.Fatalf("enqueue: %v", err)
		}
	}
	time.Sleep(200 * time.Millisecond)

	if calls := jc.Calls(); len(calls) != 0 {
		t.Fatalf("expected no Jenkins calls, got %+v", calls)
	}
	gc.mu.Lock()
	defer gc.mu.Unlock()
	if len(gc.comments) != 0 {
		t.Fatalf("expected no comments, got %+v", gc.comments)
	}
}

func TestProcessor_MultipleTriggersRunInOrder(t *testing.T) {
	cfg := triggerProcessorConfig(t, []config.TriggerRule{
		createTrigger("first", []string{"opened"}, []string{".*"}, &config.JenkinsJobLinkTrigger{
			JobPattern:             "first-{{ .Number }}",
			SuccessCommentTemplate: "first {{ .JobName }}",
		}),
		createTrigger("second", []string{"opened"}, []string{".*"}, &config.JenkinsJobLinkTrigger{
			JobPattern:             "second-{{ .Number }}",
			SuccessCommentTemplate: "second {{ .JobName }}",
		}),
		createTrigger("third", []string{"opened"}, []string{".*"}, &config.JenkinsJobLinkTrigger{
			JobPattern:             "third-{{ .Number }}",
			SuccessCommentTemplate: "third {{ .JobName }}",
		}),
	})
	jc := &recordingJenkins{results: []jenkinsResult{
		{job: &jenkins.Job{Name: "job-1", URL: "https://j/1"}},
		{job: &jenkins.Job{Name: "job-2", URL: "https://j/2"}},
		{job: &jenkins.Job{Name: "job-3", URL: "https://j/3"}},
	}}
	gc := &recordingGitea{}
	gc.wg.Add(3)
	proc := processor.New(cfg, jc, gc, nil)
	proc.Start()
	defer proc.Stop()

	if err := proc.Enqueue(webhook.NewPullRequestEvent(triggerEvent("opened", "main"))); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	waitWithTimeout(t, &gc.wg, 2*time.Second)

	calls := jc.Calls()
	if len(calls) != 3 || calls[0].pattern != "first-42" || calls[1].pattern != "second-42" || calls[2].pattern != "third-42" {
		t.Fatalf("jenkins call order = %+v", calls)
	}
	gc.mu.Lock()
	defer gc.mu.Unlock()
	want := []string{"first job-1", "second job-2", "third job-3"}
	if len(gc.comments) != len(want) {
		t.Fatalf("comments = %+v", gc.comments)
	}
	for i, expected := range want {
		if gc.comments[i] != expected {
			t.Fatalf("comment[%d] = %q, want %q", i, gc.comments[i], expected)
		}
	}
}

func TestProcessor_ChecksFailureDoesNotBlockTriggers(t *testing.T) {
	cfg := triggerProcessorConfig(t,
		[]config.TriggerRule{
			createTrigger("jenkins-job", []string{"opened"}, []string{".*"}, &config.JenkinsJobLinkTrigger{
				JobPattern:             `^job-{{ .Number }}$`,
				SuccessCommentTemplate: "jenkins {{ .JobName }}",
			}),
		},
		fileRule("forbidden", "checks/forbidden", []string{"^main$"}, []string{"go.sum"}),
	)
	jc := &recordingJenkins{results: []jenkinsResult{{job: &jenkins.Job{Name: "job-42", URL: "https://j/job-42"}}}}
	gc := &recordingGitea{listErr: errors.New("gitea files down")}
	gc.wg.Add(2) // статус проверки error + комментарий триггера
	proc := processor.New(cfg, jc, gc, nil)
	proc.Start()
	defer proc.Stop()

	if err := proc.Enqueue(webhook.NewPullRequestEvent(triggerEvent("opened", "main"))); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	waitWithTimeout(t, &gc.wg, 2*time.Second)

	gc.mu.Lock()
	defer gc.mu.Unlock()
	if len(gc.statuses) != 1 || gc.statuses[0].status.State != "error" {
		t.Fatalf("statuses = %+v", gc.statuses)
	}
	if len(gc.comments) != 1 || gc.comments[0] != "jenkins job-42" {
		t.Fatalf("comments = %+v", gc.comments)
	}
}

func TestProcessor_ClosedActionRunsTriggersWithoutChecks(t *testing.T) {
	cfg := triggerProcessorConfig(t,
		[]config.TriggerRule{
			createTrigger("jenkins-job", []string{"closed"}, []string{".*"}, &config.JenkinsJobLinkTrigger{
				JobPattern:             `^job-{{ .Number }}$`,
				SuccessCommentTemplate: "closed {{ .JobName }}",
			}),
		},
		fileRule("forbidden", "checks/forbidden", []string{"^main$"}, []string{"go.sum"}),
	)
	jc := &recordingJenkins{results: []jenkinsResult{{job: &jenkins.Job{Name: "job-42", URL: "https://j/job-42"}}}}
	gc := &recordingGitea{files: []gitea.PullRequestFile{{Filename: "go.sum"}}}
	gc.wg.Add(1)
	proc := processor.New(cfg, jc, gc, nil)
	proc.Start()
	defer proc.Stop()

	if err := proc.Enqueue(webhook.NewPullRequestEvent(triggerEvent("closed", "main"))); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	waitWithTimeout(t, &gc.wg, 2*time.Second)

	gc.mu.Lock()
	defer gc.mu.Unlock()
	if gc.listCalls != 0 || len(gc.statuses) != 0 {
		t.Fatalf("checks must not run for closed: listCalls=%d statuses=%+v", gc.listCalls, gc.statuses)
	}
	if len(gc.comments) != 1 || gc.comments[0] != "closed job-42" {
		t.Fatalf("comments = %+v", gc.comments)
	}
}

func TestProcessor_NoApplicableTriggersNoJenkinsCallsOrComments(t *testing.T) {
	cfg := triggerProcessorConfig(t, nil)
	jc := &recordingJenkins{}
	gc := &recordingGitea{}
	proc := processor.New(cfg, jc, gc, nil)
	proc.Start()
	defer proc.Stop()

	if err := proc.Enqueue(webhook.NewPullRequestEvent(triggerEvent("opened", "main"))); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	time.Sleep(200 * time.Millisecond)

	if calls := jc.Calls(); len(calls) != 0 {
		t.Fatalf("expected no Jenkins calls, got %+v", calls)
	}
	gc.mu.Lock()
	defer gc.mu.Unlock()
	if len(gc.comments) != 0 || len(gc.statuses) != 0 {
		t.Fatalf("expected no comments or statuses, comments=%+v statuses=%+v", gc.comments, gc.statuses)
	}
}

func TestProcessor_TemplateDataIsolatedBetweenTriggers(t *testing.T) {
	cfg := triggerProcessorConfig(t, []config.TriggerRule{
		createTrigger("success-trigger", []string{"opened"}, []string{".*"}, &config.JenkinsJobLinkTrigger{
			JobPattern:             "success-{{ .Number }}",
			SuccessCommentTemplate: "success {{ .JobName }} {{ .JobURL }}",
		}),
		createTrigger("failure-trigger", []string{"opened"}, []string{".*"}, &config.JenkinsJobLinkTrigger{
			JobPattern:             "failure-{{ .Number }}",
			FailureCommentTemplate: "failure {{ if .JobName }}leak={{ .JobName }}{{ else }}isolated{{ end }}",
		}),
		createTrigger("second-success", []string{"opened"}, []string{".*"}, &config.JenkinsJobLinkTrigger{
			JobPattern:             "other-{{ .Number }}",
			SuccessCommentTemplate: "other {{ if .JobName }}job={{ .JobName }}{{ else }}missing{{ end }}",
		}),
	})
	jc := &recordingJenkins{results: []jenkinsResult{
		{job: &jenkins.Job{Name: "job-1", URL: "https://j/1"}},
		{err: context.DeadlineExceeded},
		{job: &jenkins.Job{Name: "job-3", URL: "https://j/3"}},
	}}
	gc := &recordingGitea{}
	gc.wg.Add(3)
	proc := processor.New(cfg, jc, gc, nil)
	proc.Start()
	defer proc.Stop()

	if err := proc.Enqueue(webhook.NewPullRequestEvent(triggerEvent("opened", "main"))); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	waitWithTimeout(t, &gc.wg, 2*time.Second)

	gc.mu.Lock()
	defer gc.mu.Unlock()
	want := []string{"success job-1 https://j/1", "failure isolated", "other job=job-3"}
	if len(gc.comments) != len(want) {
		t.Fatalf("comments = %+v", gc.comments)
	}
	for i, expected := range want {
		if gc.comments[i] != expected {
			t.Fatalf("comment[%d] = %q, want %q", i, gc.comments[i], expected)
		}
	}
}

func TestProcessor_WaitForJobReceivesEffectiveInitialDelay(t *testing.T) {
	zero := time.Duration(0)
	three := 3 * time.Second
	cfg := triggerProcessorConfig(t, []config.TriggerRule{
		createTrigger("default-delay", []string{"opened"}, []string{".*"}, &config.JenkinsJobLinkTrigger{
			JobPattern:             "default-{{ .Number }}",
			SuccessCommentTemplate: "default",
		}),
		createTrigger("zero-delay", []string{"opened"}, []string{".*"}, &config.JenkinsJobLinkTrigger{
			JobPattern:             "zero-{{ .Number }}",
			InitialDelay:           &zero,
			SuccessCommentTemplate: "zero",
		}),
		createTrigger("explicit-delay", []string{"opened"}, []string{".*"}, &config.JenkinsJobLinkTrigger{
			JobPattern:             "explicit-{{ .Number }}",
			InitialDelay:           &three,
			SuccessCommentTemplate: "explicit",
		}),
	})
	jc := &recordingJenkins{results: []jenkinsResult{
		{job: &jenkins.Job{Name: "job-1", URL: "https://j/1"}},
		{job: &jenkins.Job{Name: "job-2", URL: "https://j/2"}},
		{job: &jenkins.Job{Name: "job-3", URL: "https://j/3"}},
	}}
	gc := &recordingGitea{}
	gc.wg.Add(3)
	proc := processor.New(cfg, jc, gc, nil)
	proc.Start()
	defer proc.Stop()

	if err := proc.Enqueue(webhook.NewPullRequestEvent(triggerEvent("opened", "main"))); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	waitWithTimeout(t, &gc.wg, 2*time.Second)

	calls := jc.Calls()
	if len(calls) != 3 {
		t.Fatalf("jenkins calls = %+v", calls)
	}
	wantDelays := []time.Duration{config.DefaultInitialDelay, 0, three}
	for i, want := range wantDelays {
		if calls[i].initialDelay != want {
			t.Fatalf("call[%d] initialDelay = %s, want %s", i, calls[i].initialDelay, want)
		}
	}
	if calls[0].timeout != time.Second || calls[0].interval != time.Millisecond {
		t.Fatalf("call[0] timeout/interval = %s/%s", calls[0].timeout, calls[0].interval)
	}
}

func TestProcessor_TriggerTemplateAndRegexErrorsDoNotBlockOthers(t *testing.T) {
	cfg := triggerProcessorConfig(t, []config.TriggerRule{
		createTrigger("bad-pattern-regex", []string{"opened"}, []string{".*"}, &config.JenkinsJobLinkTrigger{
			JobPattern:             "[",
			SuccessCommentTemplate: "regex",
		}),
		createTrigger("bad-pattern-template", []string{"opened"}, []string{".*"}, &config.JenkinsJobLinkTrigger{
			JobPattern:             "{{ .Number.Missing }}",
			SuccessCommentTemplate: "template",
		}),
		createTrigger("bad-comment-template", []string{"opened"}, []string{".*"}, &config.JenkinsJobLinkTrigger{
			JobPattern:             "bad-comment-{{ .Number }}",
			SuccessCommentTemplate: "{{ .Number ",
		}),
		createTrigger("good-trigger", []string{"opened"}, []string{".*"}, &config.JenkinsJobLinkTrigger{
			JobPattern:             "good-{{ .Number }}",
			SuccessCommentTemplate: "good {{ .JobName }}",
		}),
	})
	jc := &recordingJenkins{results: []jenkinsResult{
		{job: &jenkins.Job{Name: "job-bad-comment", URL: "https://j/bad"}},
		{job: &jenkins.Job{Name: "job-good", URL: "https://j/good"}},
	}}
	gc := &recordingGitea{}
	gc.wg.Add(1)
	proc := processor.New(cfg, jc, gc, nil)
	proc.Start()
	defer proc.Stop()

	if err := proc.Enqueue(webhook.NewPullRequestEvent(triggerEvent("opened", "main"))); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	waitWithTimeout(t, &gc.wg, 2*time.Second)
	time.Sleep(100 * time.Millisecond)

	calls := jc.Calls()
	if len(calls) != 2 || calls[0].pattern != "bad-comment-42" || calls[1].pattern != "good-42" {
		t.Fatalf("jenkins calls = %+v", calls)
	}
	gc.mu.Lock()
	defer gc.mu.Unlock()
	if len(gc.comments) != 1 || gc.comments[0] != "good job-good" {
		t.Fatalf("comments = %+v", gc.comments)
	}
}

func TestProcessor_TriggerCommentErrorDoesNotBlockOthers(t *testing.T) {
	cfg := triggerProcessorConfig(t, []config.TriggerRule{
		createTrigger("first", []string{"opened"}, []string{".*"}, &config.JenkinsJobLinkTrigger{
			JobPattern:             "first-{{ .Number }}",
			SuccessCommentTemplate: "first comment",
		}),
		createTrigger("second", []string{"opened"}, []string{".*"}, &config.JenkinsJobLinkTrigger{
			JobPattern:             "second-{{ .Number }}",
			SuccessCommentTemplate: "second comment",
		}),
	})
	jc := &recordingJenkins{results: []jenkinsResult{
		{job: &jenkins.Job{Name: "job-1", URL: "https://j/1"}},
		{job: &jenkins.Job{Name: "job-2", URL: "https://j/2"}},
	}}
	base := &recordingGitea{}
	base.wg.Add(2)
	gc := &failFirstCommentGitea{recordingGitea: base}
	proc := processor.New(cfg, jc, gc, nil)
	proc.Start()
	defer proc.Stop()

	if err := proc.Enqueue(webhook.NewPullRequestEvent(triggerEvent("opened", "main"))); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	waitWithTimeout(t, &base.wg, 2*time.Second)

	gc.mu.Lock()
	defer gc.mu.Unlock()
	if len(gc.attempts) != 2 || gc.attempts[0] != "first comment" || gc.attempts[1] != "second comment" {
		t.Fatalf("comment attempts = %+v", gc.attempts)
	}
	if len(base.comments) != 1 || base.comments[0] != "second comment" {
		t.Fatalf("posted comments = %+v", base.comments)
	}
}

type failFirstCommentGitea struct {
	*recordingGitea
	attempts []string
}

func (g *failFirstCommentGitea) PostComment(ctx context.Context, repoFullName string, issueIndex int64, body string) error {
	g.mu.Lock()
	g.attempts = append(g.attempts, body)
	first := len(g.attempts) == 1
	g.mu.Unlock()
	if first {
		g.wg.Done()
		return errors.New("gitea comment failed")
	}
	return g.recordingGitea.PostComment(ctx, repoFullName, issueIndex, body)
}

func TestProcessor_JenkinsAPIErrorPostsFailureComment(t *testing.T) {
	cfg := triggerProcessorConfig(t, []config.TriggerRule{
		createTrigger("jenkins-job", []string{"opened"}, []string{".*"}, &config.JenkinsJobLinkTrigger{
			JobPattern:             `^job-{{ .Number }}$`,
			FailureCommentTemplate: "api failure {{ .Number }}",
		}),
	})
	jc := &recordingJenkins{results: []jenkinsResult{{err: errors.New("jenkins api status: 500 Internal Server Error")}}}
	gc := &recordingGitea{}
	gc.wg.Add(1)
	proc := processor.New(cfg, jc, gc, nil)
	proc.Start()
	defer proc.Stop()

	if err := proc.Enqueue(webhook.NewPullRequestEvent(triggerEvent("opened", "main"))); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	waitWithTimeout(t, &gc.wg, 2*time.Second)

	gc.mu.Lock()
	defer gc.mu.Unlock()
	if len(gc.comments) != 1 || gc.comments[0] != "api failure 42" {
		t.Fatalf("comments = %+v", gc.comments)
	}
}
