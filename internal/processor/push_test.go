package processor_test

import (
	"context"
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

type recordingAutomerge struct {
	mu     sync.Mutex
	events []webhook.PushEvent
	blocks chan struct{}
}

func (r *recordingAutomerge) HandlePush(ctx context.Context, evt webhook.PushEvent) {
	if r.blocks != nil {
		<-r.blocks
	}
	r.mu.Lock()
	r.events = append(r.events, evt)
	r.mu.Unlock()
}
func (r *recordingAutomerge) snapshot() []webhook.PushEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]webhook.PushEvent(nil), r.events...)
}

func pushTestConfig(t *testing.T, enabled bool, rules []config.AutomergeRule) *config.Config {
	t.Helper()
	en := enabled
	cfg := &config.Config{
		Server:  config.ServerConfig{WorkerPoolSize: 1, QueueSize: 10},
		Jenkins: config.JenkinsConfig{BaseURL: "http://j", PollInterval: time.Millisecond, Timeout: time.Second},
		Gitea:   config.GiteaConfig{BaseURL: "http://g", Token: "tok", MirrorDir: "/tmp/mirrors"},
		Storage: config.StorageConfig{DSN: "postgres://test"},
		Repositories: []config.RepositoryRule{
			{Name: "org/repo", Enabled: &en, Automerge: rules},
			{Name: "org/disabled", Enabled: boolPtr(false), Automerge: rules},
			{Name: "org/norules"},
		},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	return cfg
}

func pushRule(enabled bool) []config.AutomergeRule {
	return []config.AutomergeRule{{
		Name:                "rc-to-dev",
		Enabled:             boolPtr(enabled),
		SourceBranches:      []string{"^rc$"},
		DestinationBranches: []string{"^dev$"},
	}}
}

func pushEvt(repo, ref, after, deliveryID string) webhook.PushEvent {
	return webhook.PushEvent{
		Ref: ref, After: after,
		Repository: webhook.Repository{FullName: repo},
		Sender:     webhook.Sender{Login: "u"},
		DeliveryID: deliveryID,
	}
}

func TestProcessor_PushRoutesToAutomergeWithoutChecksOrTriggers(t *testing.T) {
	cfg := pushTestConfig(t, true, pushRule(true))
	hist := newRecordingHistory()
	auto := &recordingAutomerge{}
	// unexpectedJenkins/Gitea would fail test if checks/triggers/statuses invoked.
	proc := processor.New(cfg, unexpectedJenkins{}, panicGitea{}, nil,
		processor.WithHistory(hist), processor.WithAutomerge(auto))
	proc.Start()
	defer proc.Stop()

	evt := pushEvt("org/repo", "refs/heads/rc", "abcdef", "delivery-1")
	if err := proc.Enqueue(webhook.NewPushEvent(evt)); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	rec := hist.next(t)
	if rec.deliveryID != "delivery-1" || rec.status != "processed" || rec.ignoredReason != "" || len(rec.checks) != 0 || len(rec.triggers) != 0 {
		t.Fatalf("processing record = %+v", rec)
	}
	events := auto.snapshot()
	if len(events) != 1 || events[0].Ref != "refs/heads/rc" || events[0].After != "abcdef" || events[0].DeliveryID != "delivery-1" {
		t.Fatalf("automerge events = %+v", events)
	}
}

type panicGitea struct{}

func (panicGitea) PostComment(context.Context, string, int64, string) error {
	panic("unexpected comment")
}
func (panicGitea) ListPullRequestFiles(context.Context, string, int64) ([]gitea.PullRequestFile, error) {
	panic("unexpected files")
}
func (panicGitea) ListPullRequestCommits(context.Context, string, int64) ([]gitea.PullRequestCommit, error) {
	panic("unexpected commits")
}
func (panicGitea) ListOpenPullRequests(context.Context, string) ([]gitea.PullRequestSummary, error) {
	panic("unexpected open PRs")
}
func (panicGitea) CreateCommitStatus(context.Context, string, string, gitea.CommitStatus) error {
	panic("unexpected status")
}

func TestProcessor_PushIgnoredReasonsAndNonBranchRefs(t *testing.T) {
	cfg := pushTestConfig(t, true, pushRule(true))
	cases := []struct {
		name       string
		evt        webhook.PushEvent
		deliveryID string
		wantStatus string
		wantReason string
		wantAuto   int
	}{
		{"empty repo", pushEvt("", "refs/heads/rc", "abc", "d1"), "d1", "ignored", "empty_repository", 0},
		{"unconfigured", pushEvt("org/unknown", "refs/heads/rc", "abc", "d2"), "d2", "ignored", "unconfigured_repository", 0},
		{"disabled", pushEvt("org/disabled", "refs/heads/rc", "abc", "d3"), "d3", "ignored", "disabled_repository", 0},
		{"tag", pushEvt("org/repo", "refs/tags/v1", "abc", "d4"), "d4", "processed", "", 0},
		{"delete", pushEvt("org/repo", "refs/heads/rc", "0000000000000000000000000000000000000000", "d5"), "d5", "processed", "", 0},
		{"tag unconfigured repo", pushEvt("org/unknown", "refs/tags/v1", "abc", "d8"), "d8", "ignored", "unconfigured_repository", 0},
		{"no matching rule", pushEvt("org/repo", "refs/heads/other", "abc", "d6"), "d6", "processed", "", 0},
		{"repo without rules", pushEvt("org/norules", "refs/heads/rc", "abc", "d7"), "d7", "processed", "", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hist := newRecordingHistory()
			auto := &recordingAutomerge{}
			proc := processor.New(cfg, unexpectedJenkins{}, panicGitea{}, nil,
				processor.WithHistory(hist), processor.WithAutomerge(auto))
			proc.Start()
			defer proc.Stop()
			if err := proc.Enqueue(webhook.NewPushEvent(tc.evt)); err != nil {
				t.Fatalf("Enqueue: %v", err)
			}
			rec := hist.next(t)
			if rec.deliveryID != tc.deliveryID || rec.status != tc.wantStatus || rec.ignoredReason != tc.wantReason {
				t.Fatalf("record = %+v", rec)
			}
			if len(rec.checks) != 0 || len(rec.triggers) != 0 {
				t.Fatalf("push must not run checks/triggers: %+v", rec)
			}
			if got := len(auto.snapshot()); got != tc.wantAuto {
				t.Fatalf("automerge calls = %d, want %d", got, tc.wantAuto)
			}
		})
	}
}

func TestProcessor_PushDisabledRuleSkippedAndErrorDoesNotStop(t *testing.T) {
	cfg := pushTestConfig(t, true, pushRule(false))
	hist := newRecordingHistory()
	auto := &recordingAutomerge{}
	proc := processor.New(cfg, unexpectedJenkins{}, panicGitea{}, nil,
		processor.WithHistory(hist), processor.WithAutomerge(auto))
	proc.Start()
	defer proc.Stop()
	if err := proc.Enqueue(webhook.NewPushEvent(pushEvt("org/repo", "refs/heads/rc", "abc", "d1"))); err != nil {
		t.Fatal(err)
	}
	rec := hist.next(t)
	if rec.status != "processed" || len(auto.snapshot()) != 0 {
		t.Fatalf("disabled rule should skip automerge: rec=%+v auto=%d", rec, len(auto.snapshot()))
	}

	// error in automerge handler does not stop subsequent events (handler interface has no error; ensure next event processes).
	cfg2 := pushTestConfig(t, true, pushRule(true))
	hist2 := newRecordingHistory()
	auto2 := &recordingAutomerge{}
	proc2 := processor.New(cfg2, unexpectedJenkins{}, panicGitea{}, nil,
		processor.WithHistory(hist2), processor.WithAutomerge(auto2))
	proc2.Start()
	defer proc2.Stop()
	first := pushEvt("org/repo", "refs/heads/rc", "abc", "d1")
	first.Ref = "broken" // ignore? use valid first, then second
	first.Ref = "refs/heads/rc"
	if err := proc2.Enqueue(webhook.NewPushEvent(first)); err != nil {
		t.Fatal(err)
	}
	_ = hist2.next(t)
	if err := proc2.Enqueue(webhook.NewPushEvent(pushEvt("org/repo", "refs/heads/rc", "def", "d2"))); err != nil {
		t.Fatal(err)
	}
	_ = hist2.next(t)
	if len(auto2.snapshot()) != 2 {
		t.Fatalf("subsequent push not processed: %d", len(auto2.snapshot()))
	}
}

func TestProcessor_PullRequestStillProcessed(t *testing.T) {
	// Covered extensively by existing tests; here verify Enqueue accepts envelope pull_request.
	cfg := pushTestConfig(t, true, pushRule(true))
	hist := newRecordingHistory()
	auto := &recordingAutomerge{}
	proc := processor.New(cfg, unexpectedJenkins{}, panicGitea{}, nil,
		processor.WithHistory(hist), processor.WithAutomerge(auto))
	proc.Start()
	defer proc.Stop()
	prEvt := webhook.PullRequestEvent{
		Action:     "closed",
		Number:     1,
		Repository: webhook.Repository{FullName: "org/repo"},
		DeliveryID: "d-pr",
	}
	if err := proc.Enqueue(webhook.NewPullRequestEvent(prEvt)); err != nil {
		t.Fatal(err)
	}
	rec := hist.next(t)
	if rec.deliveryID != "d-pr" || rec.status != "processed" || len(auto.snapshot()) != 0 {
		t.Fatalf("PR record = %+v auto=%d", rec, len(auto.snapshot()))
	}
}

type blockingAutomerge struct {
	started chan struct{}
	done    chan struct{}
}

func (b *blockingAutomerge) HandlePush(ctx context.Context, _ webhook.PushEvent) {
	close(b.started)
	<-ctx.Done()
	close(b.done)
}

func TestProcessor_StopCancelsInFlightPushHandler(t *testing.T) {
	cfg := pushTestConfig(t, true, pushRule(true))
	handler := &blockingAutomerge{started: make(chan struct{}), done: make(chan struct{})}
	proc := processor.New(cfg, unexpectedJenkins{}, panicGitea{}, nil, processor.WithAutomerge(handler))
	proc.Start()
	if err := proc.Enqueue(webhook.NewPushEvent(pushEvt("org/repo", "refs/heads/rc", "abc", "d1"))); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	select {
	case <-handler.started:
	case <-time.After(time.Second):
		t.Fatal("push handler did not start")
	}
	stopped := make(chan struct{})
	go func() {
		proc.Stop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("Stop blocked on in-flight push handler")
	}
	select {
	case <-handler.done:
	default:
		t.Fatal("push handler context was not canceled")
	}
}

type drainJenkins struct {
	entered     chan struct{}
	unblock     chan struct{}
	enteredOnce sync.Once
}

func (d *drainJenkins) WaitForJob(ctx context.Context, _ *regexp.Regexp, _ string, _, _, _ time.Duration) (*jenkins.Job, error) {
	d.enteredOnce.Do(func() { close(d.entered) })
	select {
	case <-d.unblock:
		return &jenkins.Job{Name: "job-7", URL: "https://jenkins/job-7"}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestProcessor_StopDrainsQueuedPullRequestEventsWithoutCancelingContext(t *testing.T) {
	cfg := historyTestConfig(t, config.RepositoryRule{
		Name: "org/repo",
		Triggers: []config.TriggerRule{
			triggerRuleForTest("trigger-one", nil),
		},
	})
	jc := &drainJenkins{entered: make(chan struct{}), unblock: make(chan struct{})}
	gc := &historyTestGitea{}
	h := newRecordingHistory()
	proc := processor.New(cfg, jc, gc, nil, processor.WithHistory(h))
	proc.Start()

	if err := proc.Enqueue(webhook.NewPullRequestEvent(testEvent("delivery-in-flight"))); err != nil {
		t.Fatalf("enqueue in-flight: %v", err)
	}
	select {
	case <-jc.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight event did not start")
	}
	if err := proc.Enqueue(webhook.NewPullRequestEvent(testEvent("delivery-queued"))); err != nil {
		t.Fatalf("enqueue queued: %v", err)
	}
	stopped := make(chan struct{})
	go func() {
		proc.Stop()
		close(stopped)
	}()
	select {
	case <-stopped:
		t.Fatal("Stop returned while in-flight event was still running")
	case <-time.After(100 * time.Millisecond):
	}
	close(jc.unblock)
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("Stop did not drain queue")
	}
	records := map[string]processingRecord{}
	for i := 0; i < 2; i++ {
		rec := h.next(t)
		records[rec.deliveryID] = rec
	}
	for _, id := range []string{"delivery-in-flight", "delivery-queued"} {
		rec := records[id]
		if rec.status != "processed" || len(rec.triggers) != 1 || rec.triggers[0].Outcome != "success" {
			t.Fatalf("%s was not drained successfully: %+v", id, rec)
		}
	}
	if len(gc.comments) != 2 {
		t.Fatalf("expected comments for both drained events, got %d", len(gc.comments))
	}
}
