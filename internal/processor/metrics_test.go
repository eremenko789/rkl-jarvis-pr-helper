package processor_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/example/gitea-jenkins-webhook/internal/config"
	"github.com/example/gitea-jenkins-webhook/internal/gitea"
	"github.com/example/gitea-jenkins-webhook/internal/jenkins"
	"github.com/example/gitea-jenkins-webhook/internal/metrics"
	"github.com/example/gitea-jenkins-webhook/internal/processor"
	"github.com/example/gitea-jenkins-webhook/pkg/webhook"
)

type countingJenkins struct {
	calls atomic.Int64
}

func (c *countingJenkins) WaitForJob(context.Context, *regexp.Regexp, string, time.Duration, time.Duration, time.Duration) (*jenkins.Job, error) {
	c.calls.Add(1)
	return nil, context.DeadlineExceeded
}

type countingGitea struct {
	calls atomic.Int64
}

func (c *countingGitea) PostComment(context.Context, string, int64, string) error {
	c.calls.Add(1)
	return nil
}

func (c *countingGitea) ListPullRequestFiles(context.Context, string, int64) ([]gitea.PullRequestFile, error) {
	c.calls.Add(1)
	return nil, nil
}

func (c *countingGitea) ListPullRequestCommits(context.Context, string, int64) ([]gitea.PullRequestCommit, error) {
	c.calls.Add(1)
	return nil, nil
}

func (c *countingGitea) ListOpenPullRequests(context.Context, string) ([]gitea.PullRequestSummary, error) {
	c.calls.Add(1)
	return nil, nil
}

func (c *countingGitea) CreateCommitStatus(context.Context, string, string, gitea.CommitStatus) error {
	c.calls.Add(1)
	return nil
}

func scrapeProcessorMetrics(t *testing.T, m *metrics.Metrics) map[string]float64 {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("metrics status = %d body=%s", rec.Code, rec.Body.String())
	}
	samples := make(map[string]float64)
	for _, line := range strings.Split(rec.Body.String(), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			t.Fatalf("invalid exposition line: %q", line)
		}
		value, err := strconv.ParseFloat(fields[len(fields)-1], 64)
		if err != nil {
			t.Fatalf("invalid exposition value in %q: %v", line, err)
		}
		samples[strings.Join(fields[:len(fields)-1], "")] = value
	}
	return samples
}

func waitProcessorMetric(t *testing.T, m *metrics.Metrics, key string, want float64, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last float64
	for {
		samples := scrapeProcessorMetrics(t, m)
		last = samples[key]
		if last == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("metric %s = %v, want %v (timeout)", key, last, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func metricsTestConfig(workerPoolSize, queueSize int, repos ...config.RepositoryRule) *config.Config {
	cfg := &config.Config{
		Storage:      config.StorageConfig{DSN: "postgres://test"},
		Server:       config.ServerConfig{WorkerPoolSize: workerPoolSize, QueueSize: queueSize},
		Jenkins:      config.JenkinsConfig{BaseURL: "https://j", Timeout: time.Second},
		Gitea:        config.GiteaConfig{BaseURL: "https://g", Token: "t"},
		Repositories: repos,
	}
	if err := cfg.Validate(); err != nil {
		panic(err)
	}
	return cfg
}

func TestProcessor_MetricsProcessed(t *testing.T) {
	cfg := metricsTestConfig(1, 10, config.RepositoryRule{Name: "org/repo"})
	m := metrics.New(nil)
	jc := &countingJenkins{}
	gc := &countingGitea{}
	proc := processor.New(cfg, jc, gc, nil, processor.WithMetrics(m))
	proc.Start()
	defer proc.Stop()

	evt := webhook.PullRequestEvent{
		Action:      "opened",
		Repository:  webhook.Repository{FullName: "org/repo"},
		PullRequest: webhook.PullRequest{Number: 1},
	}
	if err := proc.Enqueue(webhook.NewPullRequestEvent(evt)); err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	processedKey := `webhook_service_events_processed_total{result="processed"}`
	waitProcessorMetric(t, m, processedKey, 1, 3*time.Second)

	samples := scrapeProcessorMetrics(t, m)
	if got := samples[`webhook_service_events_processed_total{result="ignored"}`]; got != 0 {
		t.Fatalf("ignored counter = %v, want 0", got)
	}
	if got := samples[`webhook_service_event_processing_duration_seconds_count{result="processed"}`]; got != 1 {
		t.Fatalf("processed duration count = %v, want 1", got)
	}
	if _, ok := samples[`webhook_service_event_processing_duration_seconds_sum{result="processed"}`]; !ok {
		t.Fatal("processed duration sum missing")
	}
	if jc.calls.Load() != 0 || gc.calls.Load() != 0 {
		t.Fatalf("unexpected external calls: jenkins=%d gitea=%d", jc.calls.Load(), gc.calls.Load())
	}
}

func TestProcessor_MetricsIgnoredWithoutExternalCalls(t *testing.T) {
	cfg := metricsTestConfig(1, 10, config.RepositoryRule{Name: "org/repo"})
	m := metrics.New(nil)
	jc := &countingJenkins{}
	gc := &countingGitea{}
	proc := processor.New(cfg, jc, gc, nil, processor.WithMetrics(m))
	proc.Start()
	defer proc.Stop()

	events := []webhook.PullRequestEvent{
		{
			Action:      "opened",
			Repository:  webhook.Repository{FullName: ""},
			PullRequest: webhook.PullRequest{Number: 1},
		},
		{
			Action:      "opened",
			Repository:  webhook.Repository{FullName: "other/repo"},
			PullRequest: webhook.PullRequest{Number: 2},
		},
	}
	for _, evt := range events {
		if err := proc.Enqueue(webhook.NewPullRequestEvent(evt)); err != nil {
			t.Fatalf("enqueue: %v", err)
		}
	}

	ignoredKey := `webhook_service_events_processed_total{result="ignored"}`
	waitProcessorMetric(t, m, ignoredKey, 2, 3*time.Second)

	samples := scrapeProcessorMetrics(t, m)
	if got := samples[`webhook_service_events_processed_total{result="processed"}`]; got != 0 {
		t.Fatalf("processed counter = %v, want 0", got)
	}
	if got := samples[`webhook_service_event_processing_duration_seconds_count{result="ignored"}`]; got != 2 {
		t.Fatalf("ignored duration count = %v, want 2", got)
	}
	if jc.calls.Load() != 0 || gc.calls.Load() != 0 {
		t.Fatalf("unexpected external calls: jenkins=%d gitea=%d", jc.calls.Load(), gc.calls.Load())
	}
}

func TestProcessor_QueueMetrics(t *testing.T) {
	cfg := metricsTestConfig(1, 2, jenkinsRepo("org/repo", jenkinsSpec("^x$")))
	m := metrics.New(nil)
	blockChan := make(chan struct{})
	entered := make(chan struct{})
	jc := &blockingStubJenkins{unblock: blockChan, entered: entered}
	proc := processor.New(cfg, jc, &noopGitea{}, nil, processor.WithMetrics(m))
	m.RegisterQueue(proc.QueueLength, cfg.Server.QueueSize, cfg.Server.WorkerPoolSize)
	proc.Start()
	defer proc.Stop()

	evt := webhook.PullRequestEvent{
		Action:      "opened",
		Repository:  webhook.Repository{FullName: "org/repo"},
		PullRequest: webhook.PullRequest{Number: 1},
	}
	if err := proc.Enqueue(webhook.NewPullRequestEvent(evt)); err != nil {
		t.Fatalf("first enqueue: %v", err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		close(blockChan)
		t.Fatal("worker did not enter WaitForJob in time")
	}
	// Первое событие удерживается воркером, два следующих находятся в очереди.
	if err := proc.Enqueue(webhook.NewPullRequestEvent(evt)); err != nil {
		t.Fatalf("second enqueue: %v", err)
	}
	if err := proc.Enqueue(webhook.NewPullRequestEvent(evt)); err != nil {
		t.Fatalf("third enqueue: %v", err)
	}

	samples := scrapeProcessorMetrics(t, m)
	if got := samples["webhook_service_queue_length"]; got != 2 {
		t.Fatalf("queue_length = %v, want 2", got)
	}
	if got := samples["webhook_service_queue_capacity"]; got != 2 {
		t.Fatalf("queue_capacity = %v, want 2", got)
	}
	if got := samples["webhook_service_workers"]; got != 1 {
		t.Fatalf("workers = %v, want 1", got)
	}

	close(blockChan)
	deadline := time.Now().Add(3 * time.Second)
	for {
		samples = scrapeProcessorMetrics(t, m)
		if samples["webhook_service_queue_length"] == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("queue_length did not return to 0: %v", samples["webhook_service_queue_length"])
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestProcessor_NewWithoutMetricsOptionDoesNotPanic(t *testing.T) {
	cfg := metricsTestConfig(1, 10, config.RepositoryRule{Name: "org/repo"})
	proc := processor.New(cfg, &countingJenkins{}, &countingGitea{}, nil)
	proc.Start()
	if err := proc.Enqueue(webhook.NewPullRequestEvent(webhook.PullRequestEvent{
		Action:      "opened",
		Repository:  webhook.Repository{FullName: "missing/repo"},
		PullRequest: webhook.PullRequest{Number: 1},
	})); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if got := proc.QueueLength(); got < 0 {
		t.Fatalf("unexpected queue length: %d", got)
	}
	proc.Stop()
}
