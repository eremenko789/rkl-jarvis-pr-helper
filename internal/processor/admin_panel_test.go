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
	"github.com/example/gitea-jenkins-webhook/internal/history"
	"github.com/example/gitea-jenkins-webhook/internal/jenkins"
	"github.com/example/gitea-jenkins-webhook/internal/processor"
	"github.com/example/gitea-jenkins-webhook/pkg/webhook"
)

type processingRecord struct {
	deliveryID    string
	status        string
	ignoredReason string
	duration      time.Duration
	checks        []history.CheckResult
	triggers      []history.TriggerResult
}

type recordingHistory struct {
	ch chan processingRecord
}

func newRecordingHistory() *recordingHistory {
	return &recordingHistory{ch: make(chan processingRecord, 16)}
}

func (r *recordingHistory) SubmitProcessing(deliveryID, processingStatus, ignoredReason string, duration time.Duration, _ time.Time, checks []history.CheckResult, triggers []history.TriggerResult) bool {
	r.ch <- processingRecord{deliveryID: deliveryID, status: processingStatus, ignoredReason: ignoredReason, duration: duration, checks: checks, triggers: triggers}
	return true
}

func (r *recordingHistory) next(t *testing.T) processingRecord {
	t.Helper()
	select {
	case rec := <-r.ch:
		return rec
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for history record")
		return processingRecord{}
	}
}

func historyTestConfig(t *testing.T, repos ...config.RepositoryRule) *config.Config {
	t.Helper()
	cfg := &config.Config{
		Server:       config.ServerConfig{WorkerPoolSize: 1, QueueSize: 10},
		Jenkins:      config.JenkinsConfig{BaseURL: "https://j", PollInterval: time.Millisecond, Timeout: time.Second},
		Gitea:        config.GiteaConfig{BaseURL: "https://g", Token: "token"},
		Storage:      config.StorageConfig{DSN: "postgres://test"},
		Repositories: repos,
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	return cfg
}

func boolPtr(v bool) *bool { return &v }

type historyTestGitea struct {
	mu       sync.Mutex
	files    []gitea.PullRequestFile
	filesErr error
	comments []string
	statuses []gitea.CommitStatus
	commits  []gitea.PullRequestCommit
	openPRs  []gitea.PullRequestSummary
}

func (g *historyTestGitea) PostComment(_ context.Context, _ string, _ int64, body string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.comments = append(g.comments, body)
	return nil
}

func (g *historyTestGitea) ListPullRequestFiles(context.Context, string, int64) ([]gitea.PullRequestFile, error) {
	if g.filesErr != nil {
		return nil, g.filesErr
	}
	return g.files, nil
}

func (g *historyTestGitea) ListPullRequestCommits(context.Context, string, int64) ([]gitea.PullRequestCommit, error) {
	return g.commits, nil
}

func (g *historyTestGitea) ListOpenPullRequests(context.Context, string) ([]gitea.PullRequestSummary, error) {
	return g.openPRs, nil
}

func (g *historyTestGitea) CreateCommitStatus(_ context.Context, _ string, _ string, status gitea.CommitStatus) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.statuses = append(g.statuses, status)
	return nil
}

func checkRuleForTest(name, typ string, enabled *bool) config.CheckRule {
	return config.CheckRule{
		Name:           name,
		Type:           typ,
		Enabled:        enabled,
		TargetBranches: []string{".*"},
		FileBlacklist:  &config.FileBlacklistCheck{Patterns: []string{"go.sum"}},
	}
}

func triggerRuleForTest(name string, enabled *bool) config.TriggerRule {
	return config.TriggerRule{
		Name:           name,
		Type:           config.TriggerTypeJenkinsJobLink,
		Enabled:        enabled,
		Events:         []string{"opened"},
		TargetBranches: []string{".*"},
		JenkinsJobLink: &config.JenkinsJobLinkTrigger{JobPattern: "^job-{{ .Number }}$"},
	}
}

func testEvent(deliveryID string) webhook.PullRequestEvent {
	return webhook.PullRequestEvent{
		DeliveryID: deliveryID,
		Action:     "opened",
		Number:     7,
		PullRequest: webhook.PullRequest{
			Number: 7,
			Title:  "feat: test",
			Base:   webhook.PRBranch{Ref: "main"},
			Head:   webhook.PRBranch{Ref: "feature", SHA: "head-sha"},
		},
		Repository: webhook.Repository{FullName: "org/repo"},
		Sender:     webhook.Sender{Login: "user"},
	}
}

func TestProcessor_DisabledRepositoryIsIgnored(t *testing.T) {
	cfg := historyTestConfig(t, config.RepositoryRule{
		Name:     "org/repo",
		Enabled:  boolPtr(false),
		Checks:   []config.CheckRule{checkRuleForTest("check-one", config.CheckTypeFileBlacklist, nil)},
		Triggers: []config.TriggerRule{triggerRuleForTest("trigger-one", nil)},
	})
	gc := &historyTestGitea{}
	jc := &countingJenkins{}
	h := newRecordingHistory()
	proc := processor.New(cfg, jc, gc, nil, processor.WithHistory(h))
	proc.Start()
	if err := proc.Enqueue(webhook.NewPullRequestEvent(testEvent("delivery-disabled"))); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	proc.Stop()

	rec := h.next(t)
	if rec.deliveryID != "delivery-disabled" || rec.status != history.ProcessingIgnored || rec.ignoredReason != history.IgnoredReasonDisabledRepository {
		t.Fatalf("unexpected history record: %+v", rec)
	}
	if len(rec.checks) != 0 || len(rec.triggers) != 0 {
		t.Fatalf("disabled repository must not record rule results: %+v", rec)
	}
	if jc.calls.Load() != 0 || len(gc.comments) != 0 || len(gc.statuses) != 0 {
		t.Fatalf("disabled repository must not call external services")
	}
}

func TestProcessor_DisabledCheckAndTriggerAreSkipped(t *testing.T) {
	cfg := historyTestConfig(t, config.RepositoryRule{
		Name: "org/repo",
		Checks: []config.CheckRule{
			checkRuleForTest("check-disabled", config.CheckTypeFileBlacklist, boolPtr(false)),
		},
		Triggers: []config.TriggerRule{
			triggerRuleForTest("trigger-disabled", boolPtr(false)),
		},
	})
	gc := &historyTestGitea{}
	jc := &countingJenkins{}
	h := newRecordingHistory()
	proc := processor.New(cfg, jc, gc, nil, processor.WithHistory(h))
	proc.Start()
	if err := proc.Enqueue(webhook.NewPullRequestEvent(testEvent("delivery-disabled-rules"))); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	proc.Stop()

	rec := h.next(t)
	if rec.status != history.ProcessingProcessed || len(rec.checks) != 0 || len(rec.triggers) != 0 {
		t.Fatalf("disabled rules must not produce results: %+v", rec)
	}
	if jc.calls.Load() != 0 || len(gc.statuses) != 0 || len(gc.comments) != 0 {
		t.Fatalf("disabled rules must not call external services")
	}
}

func TestProcessor_RecordsCheckAndTriggerResults(t *testing.T) {
	cfg := historyTestConfig(t, config.RepositoryRule{
		Name:     "org/repo",
		Checks:   []config.CheckRule{checkRuleForTest("check-one", config.CheckTypeFileBlacklist, nil)},
		Triggers: []config.TriggerRule{triggerRuleForTest("trigger-one", nil)},
	})
	gc := &historyTestGitea{files: []gitea.PullRequestFile{{Filename: "README.md"}}}
	jc := stubJenkins{job: &jenkins.Job{Name: "job-7", URL: "https://jenkins/job-7"}}
	h := newRecordingHistory()
	proc := processor.New(cfg, jc, gc, nil, processor.WithHistory(h))
	proc.Start()
	if err := proc.Enqueue(webhook.NewPullRequestEvent(testEvent("delivery-success"))); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	proc.Stop()

	rec := h.next(t)
	if rec.status != history.ProcessingProcessed || len(rec.checks) != 1 || len(rec.triggers) != 1 {
		t.Fatalf("unexpected record: %+v", rec)
	}
	ch := rec.checks[0]
	if ch.Name != "check-one" || ch.Type != config.CheckTypeFileBlacklist || ch.Outcome != history.ResultSuccess || ch.Context != "checks/check-one" {
		t.Fatalf("unexpected check result: %+v", ch)
	}
	tr := rec.triggers[0]
	if tr.Name != "trigger-one" || tr.Type != config.TriggerTypeJenkinsJobLink || tr.Outcome != history.ResultSuccess ||
		tr.JobName != "job-7" || tr.JobURL != "https://jenkins/job-7" || tr.CommentBody == "" {
		t.Fatalf("unexpected trigger result: %+v", tr)
	}
}

func TestProcessor_RecordsFailureAndErrorResults(t *testing.T) {
	cfg := historyTestConfig(t, config.RepositoryRule{
		Name:     "org/repo",
		Checks:   []config.CheckRule{checkRuleForTest("check-one", config.CheckTypeFileBlacklist, nil)},
		Triggers: []config.TriggerRule{triggerRuleForTest("trigger-one", nil)},
	})
	gc := &historyTestGitea{filesErr: errors.New("gitea files failed")}
	jc := stubJenkins{err: context.DeadlineExceeded}
	h := newRecordingHistory()
	proc := processor.New(cfg, jc, gc, nil, processor.WithHistory(h))
	proc.Start()
	if err := proc.Enqueue(webhook.NewPullRequestEvent(testEvent("delivery-failure"))); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	proc.Stop()

	rec := h.next(t)
	if len(rec.checks) != 1 || len(rec.triggers) != 1 {
		t.Fatalf("unexpected record: %+v", rec)
	}
	if rec.checks[0].Outcome != history.ResultError || rec.checks[0].Error == "" || rec.checks[0].Description == "" {
		t.Fatalf("expected error check result with error text: %+v", rec.checks[0])
	}
	if rec.triggers[0].Outcome != history.ResultFailure || rec.triggers[0].CommentBody == "" {
		t.Fatalf("expected failure trigger result with failure comment: %+v", rec.triggers[0])
	}
}

func TestProcessor_RecordsJenkinsRequestErrorAsErrorResult(t *testing.T) {
	cfg := historyTestConfig(t, config.RepositoryRule{
		Name:     "org/repo",
		Triggers: []config.TriggerRule{triggerRuleForTest("trigger-one", nil)},
	})
	gc := &historyTestGitea{}
	jc := stubJenkins{err: errors.New("jenkins http 500: auth failed")}
	h := newRecordingHistory()
	proc := processor.New(cfg, jc, gc, nil, processor.WithHistory(h))
	proc.Start()
	if err := proc.Enqueue(webhook.NewPullRequestEvent(testEvent("delivery-jenkins-error"))); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	proc.Stop()

	rec := h.next(t)
	if len(rec.triggers) != 1 {
		t.Fatalf("expected trigger result, got %+v", rec)
	}
	tr := rec.triggers[0]
	if tr.Outcome != history.ResultError || tr.Error != "jenkins http 500: auth failed" {
		t.Fatalf("jenkins request error must be recorded as error with text: %+v", tr)
	}
}

func TestProcessor_HistoryFailureDoesNotAffectProcessing(t *testing.T) {
	cfg := historyTestConfig(t, config.RepositoryRule{
		Name:     "org/repo",
		Checks:   []config.CheckRule{checkRuleForTest("check-one", config.CheckTypeFileBlacklist, nil)},
		Triggers: []config.TriggerRule{triggerRuleForTest("trigger-one", nil)},
	})
	gc := &historyTestGitea{filesErr: errors.New("gitea files failed")}
	jc := stubJenkins{err: context.DeadlineExceeded}
	failing := failingHistory{}
	proc := processor.New(cfg, jc, gc, nil, processor.WithHistory(failing))
	proc.Start()
	if err := proc.Enqueue(webhook.NewPullRequestEvent(testEvent("delivery-history-error"))); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	proc.Stop()
	if len(gc.statuses) != 1 || gc.statuses[0].State != "error" {
		t.Fatalf("commit status must still be published: %+v", gc.statuses)
	}
	if len(gc.comments) != 1 {
		t.Fatalf("failure comment must still be published: %+v", gc.comments)
	}
}

type failingHistory struct{}

func (failingHistory) SubmitProcessing(string, string, string, time.Duration, time.Time, []history.CheckResult, []history.TriggerResult) bool {
	return false
}

func TestProcessor_HotReloadSnapshotPerEvent(t *testing.T) {
	cfg1 := historyTestConfig(t, config.RepositoryRule{
		Name:     "org/repo",
		Triggers: []config.TriggerRule{triggerRuleForTest("trigger-one", nil)},
	})
	gc := &historyTestGitea{}
	jc := &blockingStubJenkins{unblock: make(chan struct{}), entered: make(chan struct{})}
	h := newRecordingHistory()
	proc := processor.New(cfg1, jc, gc, nil, processor.WithHistory(h))
	proc.Start()

	if err := proc.Enqueue(webhook.NewPullRequestEvent(testEvent("delivery-in-flight"))); err != nil {
		t.Fatalf("enqueue in-flight: %v", err)
	}
	select {
	case <-jc.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for in-flight trigger")
	}

	cfg2 := historyTestConfig(t, config.RepositoryRule{Name: "org/repo", Enabled: boolPtr(false)})
	proc.SetConfig(cfg2)
	if err := proc.Enqueue(webhook.NewPullRequestEvent(testEvent("delivery-after-reload"))); err != nil {
		t.Fatalf("enqueue after reload: %v", err)
	}
	close(jc.unblock)
	proc.Stop()

	records := map[string]processingRecord{}
	for i := 0; i < 2; i++ {
		rec := h.next(t)
		records[rec.deliveryID] = rec
	}
	inFlight := records["delivery-in-flight"]
	if inFlight.status != history.ProcessingProcessed || len(inFlight.triggers) != 1 {
		t.Fatalf("in-flight event must finish with old snapshot: %+v", inFlight)
	}
	after := records["delivery-after-reload"]
	if after.status != history.ProcessingIgnored || after.ignoredReason != history.IgnoredReasonDisabledRepository {
		t.Fatalf("next event must use new snapshot: %+v", after)
	}
}

func TestProcessor_SetConfigNilIsNoop(t *testing.T) {
	cfg := historyTestConfig(t, config.RepositoryRule{Name: "org/repo"})
	proc := processor.New(cfg, stubJenkins{}, &historyTestGitea{}, nil)
	proc.SetConfig(nil)
	if proc.CurrentConfig() != cfg {
		t.Fatal("SetConfig(nil) must not replace snapshot")
	}
}

var _ = regexp.MustCompile
