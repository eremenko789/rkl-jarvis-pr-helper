package server

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/example/gitea-jenkins-webhook/internal/config"
	"github.com/example/gitea-jenkins-webhook/internal/history"
	"github.com/example/gitea-jenkins-webhook/internal/processor"
	"github.com/example/gitea-jenkins-webhook/pkg/webhook"
)

type outcomeUpdate struct {
	id           string
	httpStatus   int
	outcome      string
	rejectReason string
}

type fakeHistory struct {
	mu          sync.Mutex
	deliveries  []history.Delivery
	updates     []outcomeUpdate
	processing  []string
	sequence    []string
	rejectFirst bool
	submitOK    bool
}

func (f *fakeHistory) SubmitDelivery(d history.Delivery) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deliveries = append(f.deliveries, d)
	f.sequence = append(f.sequence, "delivery:"+d.Outcome+":"+d.RejectReason)
	if f.rejectFirst {
		f.rejectFirst = false
		return false
	}
	return true
}

func (f *fakeHistory) SubmitOutcomeUpdate(id string, httpStatus int, outcome, rejectReason string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.updates = append(f.updates, outcomeUpdate{id: id, httpStatus: httpStatus, outcome: outcome, rejectReason: rejectReason})
	return true
}

func (f *fakeHistory) SubmitProcessing(deliveryID, processingStatus, ignoredReason string, _ time.Duration, _ time.Time, _ []history.CheckResult, _ []history.TriggerResult) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.processing = append(f.processing, deliveryID+":"+processingStatus+":"+ignoredReason)
	f.sequence = append(f.sequence, "processing:"+processingStatus+":"+ignoredReason)
	return true
}

func serverHistoryConfig(secret string) *config.Config {
	cfg := &config.Config{
		Server:  config.ServerConfig{ListenAddr: ":0", WorkerPoolSize: 1, QueueSize: 10, WebhookSecret: secret},
		Jenkins: config.JenkinsConfig{BaseURL: "https://j"},
		Gitea:   config.GiteaConfig{BaseURL: "https://g", Token: "t"},
		Storage: config.StorageConfig{DSN: "postgres://test"},
	}
	return cfg
}

func TestHandleWebhook_RecordsAcceptedAndProcessingOrder(t *testing.T) {
	cfg := serverHistoryConfig("")
	cfg.Repositories = []config.RepositoryRule{{Name: "org/r", Enabled: boolPtr(false)}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	h := &fakeHistory{}
	proc := processor.New(cfg, quickJenkins{}, &nopGitea{}, nil, processor.WithHistory(h))
	proc.Start()
	srv := New(cfg, proc, nil, WithHistory(h))

	req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(minimalPRPayload()))
	req.Header.Set("X-Gitea-Event", "pull_request")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Gitea-Signature", "sig-value")
	rec := httptest.NewRecorder()
	srv.handleWebhook(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d", rec.Code)
	}
	proc.Stop()

	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.deliveries) != 1 {
		t.Fatalf("expected one delivery, got %+v", h.deliveries)
	}
	d := h.deliveries[0]
	if d.Outcome != history.OutcomeAccepted || d.HTTPStatus != http.StatusAccepted || d.RejectReason != "" {
		t.Fatalf("unexpected delivery outcome: %+v", d)
	}
	if d.ID == "" || d.ReceivedAt.IsZero() {
		t.Fatalf("delivery must have id and received time: %+v", d)
	}
	if d.Repository != "org/r" || d.Organization != "org" || d.Action != "opened" || d.PRNumber != 1 || d.Sender != "u" {
		t.Fatalf("unexpected delivery context: %+v", d)
	}
	if d.EventHeader != "pull_request" || d.RequestBody != string(minimalPRPayload()) {
		t.Fatalf("unexpected request data: %+v", d)
	}
	if d.RequestHeaders["Content-Type"] != "application/json" || d.RequestHeaders["X-Gitea-Signature"] != "sig-value" {
		t.Fatalf("unexpected headers: %+v", d.RequestHeaders)
	}
	if len(h.updates) != 0 {
		t.Fatalf("unexpected outcome updates: %+v", h.updates)
	}
	if len(h.processing) != 1 || !strings.HasPrefix(h.processing[0], d.ID+":ignored:disabled_repository") {
		t.Fatalf("processing must use delivery id and disabled reason: %+v", h.processing)
	}
	if len(h.sequence) < 2 || !strings.HasPrefix(h.sequence[0], "delivery:accepted") || !strings.HasPrefix(h.sequence[1], "processing:ignored") {
		t.Fatalf("delivery must be submitted before processing results: %+v", h.sequence)
	}
}

func boolPtr(v bool) *bool { return &v }

func TestHandleWebhook_RecordsRejections(t *testing.T) {
	cases := []struct {
		name       string
		secret     string
		event      string
		body       string
		bodyErr    bool
		signature  string
		wantStatus int
		wantReason string
		checkBody  bool
	}{
		{name: "unsupported", event: "issues", body: "ignored-body", wantStatus: 400, wantReason: history.RejectReasonUnsupportedEvent, checkBody: false},
		{name: "invalid_body", event: "pull_request", bodyErr: true, wantStatus: 400, wantReason: history.RejectReasonInvalidBody},
		{name: "invalid_signature", secret: "s", event: "pull_request", body: "{}", signature: "bad", wantStatus: 401, wantReason: history.RejectReasonInvalidSignature, checkBody: true},
		{name: "invalid_payload", event: "pull_request", body: "not-json", wantStatus: 400, wantReason: history.RejectReasonInvalidPayload, checkBody: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := serverHistoryConfig(tc.secret)
			if err := cfg.Validate(); err != nil {
				t.Fatalf("validate: %v", err)
			}
			h := &fakeHistory{}
			proc := processor.New(cfg, quickJenkins{}, &nopGitea{}, nil)
			srv := New(cfg, proc, nil, WithHistory(h))
			var reader io.Reader = strings.NewReader(tc.body)
			if tc.bodyErr {
				reader = nil
			}
			req := httptest.NewRequest(http.MethodPost, "/webhook", reader)
			if tc.bodyErr {
				req.Body = io.NopCloser(errReader{errors.New("read failed")})
			}
			req.Header.Set("X-Gitea-Event", tc.event)
			if tc.signature != "" {
				req.Header.Set("X-Gitea-Signature", tc.signature)
			}
			rec := httptest.NewRecorder()
			srv.handleWebhook(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d body=%s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			h.mu.Lock()
			defer h.mu.Unlock()
			if len(h.deliveries) != 1 {
				t.Fatalf("expected one delivery, got %+v", h.deliveries)
			}
			d := h.deliveries[0]
			if d.Outcome != history.OutcomeRejected || d.HTTPStatus != tc.wantStatus || d.RejectReason != tc.wantReason {
				t.Fatalf("unexpected delivery: %+v", d)
			}
			if tc.checkBody && d.RequestBody != tc.body {
				t.Fatalf("request body = %q, want %q", d.RequestBody, tc.body)
			}
			if tc.name == "unsupported" && d.RequestBody != "" {
				t.Fatalf("unsupported event body must not be read/stored: %q", d.RequestBody)
			}
		})
	}
}

func TestHandleWebhook_UnsupportedEventDoesNotReadBody(t *testing.T) {
	cfg := serverHistoryConfig("")
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	h := &fakeHistory{}
	proc := processor.New(cfg, quickJenkins{}, &nopGitea{}, nil)
	srv := New(cfg, proc, nil, WithHistory(h))
	tr := &trackingReader{}
	req := httptest.NewRequest(http.MethodPost, "/webhook", nil)
	req.Body = io.NopCloser(tr)
	req.Header.Set("X-Gitea-Event", "issues")
	rec := httptest.NewRecorder()
	srv.handleWebhook(rec, req)
	if tr.read {
		t.Fatal("unsupported event must not read request body")
	}
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestHandleWebhook_QueueUnavailableCorrectsOutcome(t *testing.T) {
	cfg := serverHistoryConfig("")
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	h := &fakeHistory{}
	// Processor not started: Enqueue fails.
	proc := processor.New(cfg, quickJenkins{}, &nopGitea{}, nil)
	srv := New(cfg, proc, nil, WithHistory(h))
	req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(minimalPRPayload()))
	req.Header.Set("X-Gitea-Event", "pull_request")
	rec := httptest.NewRecorder()
	srv.handleWebhook(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d", rec.Code)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.deliveries) != 1 || h.deliveries[0].Outcome != history.OutcomeAccepted {
		t.Fatalf("expected initial accepted delivery submission: %+v", h.deliveries)
	}
	if len(h.updates) != 1 || h.updates[0].httpStatus != http.StatusServiceUnavailable ||
		h.updates[0].outcome != history.OutcomeRejected || h.updates[0].rejectReason != history.RejectReasonQueueUnavailable ||
		h.updates[0].id != h.deliveries[0].ID {
		t.Fatalf("expected rejected outcome update, got %+v", h.updates)
	}
}

func TestHandleWebhook_HistoryFailureDoesNotChangeResponses(t *testing.T) {
	cfg := serverHistoryConfig("")
	cfg.Repositories = []config.RepositoryRule{{Name: "org/r", Enabled: boolPtr(false)}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	h := &fakeHistory{rejectFirst: true}
	proc := processor.New(cfg, quickJenkins{}, &nopGitea{}, nil)
	proc.Start()
	defer proc.Stop()
	srv := New(cfg, proc, nil, WithHistory(h))
	req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(minimalPRPayload()))
	req.Header.Set("X-Gitea-Event", "pull_request")
	rec := httptest.NewRecorder()
	srv.handleWebhook(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 despite history drop, got %d", rec.Code)
	}
}

var _ = webhook.PullRequestEvent{}
