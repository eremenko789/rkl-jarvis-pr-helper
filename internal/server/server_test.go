package server

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/example/gitea-jenkins-webhook/internal/config"
	"github.com/example/gitea-jenkins-webhook/internal/gitea"
	"github.com/example/gitea-jenkins-webhook/internal/jenkins"
	"github.com/example/gitea-jenkins-webhook/internal/metrics"
	"github.com/example/gitea-jenkins-webhook/internal/processor"
)

// errReader возвращает ошибку при Read (для покрытия ветки ошибки чтения body).
type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) {
	return 0, e.err
}

// trackingReader запоминает факт чтения тела запроса.
type trackingReader struct{ read bool }

func (r *trackingReader) Read([]byte) (int, error) {
	r.read = true
	return 0, io.EOF
}

func TestHandleHealth_OK(t *testing.T) {
	cfg := &config.Config{
		Storage: config.StorageConfig{DSN: "postgres://test"},
		Server:  config.ServerConfig{ListenAddr: ":0"},
		Jenkins: config.JenkinsConfig{BaseURL: "https://j"},
		Gitea:   config.GiteaConfig{BaseURL: "https://g", Token: "t"},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	proc := processor.New(cfg, blockingJenkins{}, &nopGitea{}, nil)
	srv := New(cfg, proc, nil)
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	rec := httptest.NewRecorder()
	srv.handleHealth(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if body := rec.Body.String(); body != "ok" {
		t.Fatalf("expected body 'ok', got %q", body)
	}
}

func TestComputeSignature_Deterministic(t *testing.T) {
	payload := []byte("test")
	secret := "secret"
	a := computeSignature(payload, secret)
	b := computeSignature(payload, secret)
	if a != b {
		t.Fatalf("signature not deterministic: %q != %q", a, b)
	}
	if len(a) == 0 {
		t.Fatal("expected non-empty hex signature")
	}
}

func TestComputeSignature_EmptyPayload(t *testing.T) {
	sig := computeSignature([]byte{}, "secret")
	if len(sig) == 0 {
		t.Fatal("expected non-empty signature for empty payload")
	}
}

func TestVerifySignature_Valid(t *testing.T) {
	payload := []byte("body")
	secret := "secret"
	sig := computeSignature(payload, secret)
	if err := verifySignature(payload, sig, secret); err != nil {
		t.Fatalf("expected no error: %v", err)
	}
}

func TestVerifySignature_WithPrefix(t *testing.T) {
	payload := []byte("body")
	secret := "secret"
	sig := computeSignature(payload, secret)
	if err := verifySignature(payload, "sha256="+sig, secret); err != nil {
		t.Fatalf("expected no error with sha256= prefix: %v", err)
	}
}

func TestVerifySignature_Mismatch(t *testing.T) {
	payload := []byte("body")
	secret := "secret"
	if err := verifySignature(payload, "deadbeef", secret); err == nil {
		t.Fatal("expected error for wrong signature")
	}
}

func TestVerifySignature_Empty(t *testing.T) {
	if err := verifySignature([]byte("x"), "", "secret"); err == nil {
		t.Fatal("expected error for empty signature")
	}
}

func TestNormalizeSignature(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"sha256=abc", "abc"},
		{"  sha256=def  ", "def"},
		{"xyz", "xyz"},
		{"  xyz  ", "xyz"},
	}
	for _, tt := range tests {
		got := normalizeSignature(tt.in)
		if got != tt.want {
			t.Errorf("normalizeSignature(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

type blockingJenkins struct{}

func (blockingJenkins) WaitForJob(ctx context.Context, _ *regexp.Regexp, _ string, _, _, _ time.Duration) (*jenkins.Job, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// quickJenkins returns immediately so the worker can finish (used when processor is started).
type quickJenkins struct{}

func (quickJenkins) WaitForJob(context.Context, *regexp.Regexp, string, time.Duration, time.Duration, time.Duration) (*jenkins.Job, error) {
	return nil, context.DeadlineExceeded
}

type nopGitea struct{}

func (nopGitea) PostComment(ctx context.Context, _ string, _ int64, _ string) error {
	return nil
}

func (nopGitea) ListPullRequestFiles(context.Context, string, int64) ([]gitea.PullRequestFile, error) {
	return nil, nil
}

func (nopGitea) ListPullRequestCommits(context.Context, string, int64) ([]gitea.PullRequestCommit, error) {
	return nil, nil
}

func (nopGitea) ListOpenPullRequests(context.Context, string) ([]gitea.PullRequestSummary, error) {
	return nil, nil
}

func (nopGitea) CreateCommitStatus(context.Context, string, string, gitea.CommitStatus) error {
	return nil
}

func minimalPRPayload() []byte {
	return []byte(`{"action":"opened","number":1,"pull_request":{"number":1,"title":"t","body":"","url":""},"repository":{"id":1,"name":"r","full_name":"org/r","html_url":""},"sender":{"id":1,"login":"u","full_name":""}}`)
}

func TestHandleWebhook_AcceptedNoSecret(t *testing.T) {
	cfg := &config.Config{
		Storage: config.StorageConfig{DSN: "postgres://test"},
		Server:  config.ServerConfig{ListenAddr: ":0", WorkerPoolSize: 1, QueueSize: 10},
		Repositories: []config.RepositoryRule{
			{Name: "org/r"},
		},
	}
	cfg.Jenkins.BaseURL = "https://j"
	cfg.Gitea.BaseURL = "https://g"
	cfg.Gitea.Token = "t"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	proc := processor.New(cfg, quickJenkins{}, &nopGitea{}, nil)
	proc.Start()
	defer proc.Stop()
	srv := New(cfg, proc, nil)

	req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(minimalPRPayload()))
	req.Header.Set("X-Gitea-Event", "pull_request")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.handleWebhook(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d body %s", rec.Code, rec.Body.String())
	}
}

func TestHandleWebhook_AcceptedWithValidSignature(t *testing.T) {
	secret := "webhook-secret"
	cfg := &config.Config{
		Storage: config.StorageConfig{DSN: "postgres://test"},
		Server:  config.ServerConfig{ListenAddr: ":0", WorkerPoolSize: 1, QueueSize: 10, WebhookSecret: secret},
		Repositories: []config.RepositoryRule{
			{Name: "org/r"},
		},
	}
	cfg.Jenkins.BaseURL = "https://j"
	cfg.Gitea.BaseURL = "https://g"
	cfg.Gitea.Token = "t"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	proc := processor.New(cfg, quickJenkins{}, &nopGitea{}, nil)
	proc.Start()
	defer proc.Stop()
	srv := New(cfg, proc, nil)

	body := minimalPRPayload()
	sig := computeSignature(body, secret)
	req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(body))
	req.Header.Set("X-Gitea-Event", "pull_request")
	req.Header.Set("X-Gitea-Signature", "sha256="+sig)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.handleWebhook(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d body %s", rec.Code, rec.Body.String())
	}
}

func TestHandleWebhook_InvalidSignature(t *testing.T) {
	cfg := &config.Config{
		Storage: config.StorageConfig{DSN: "postgres://test"},
		Server:  config.ServerConfig{ListenAddr: ":0", WebhookSecret: "secret"},
	}
	cfg.Jenkins.BaseURL = "https://j"
	cfg.Gitea.BaseURL = "https://g"
	cfg.Gitea.Token = "t"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	proc := processor.New(cfg, blockingJenkins{}, &nopGitea{}, nil)
	srv := New(cfg, proc, nil)

	req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(minimalPRPayload()))
	req.Header.Set("X-Gitea-Event", "pull_request")
	req.Header.Set("X-Gitea-Signature", "wronghex")
	rec := httptest.NewRecorder()
	srv.handleWebhook(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
}

func TestHandleWebhook_MissingSignature(t *testing.T) {
	cfg := &config.Config{
		Storage: config.StorageConfig{DSN: "postgres://test"},
		Server:  config.ServerConfig{ListenAddr: ":0", WebhookSecret: "secret"},
	}
	cfg.Jenkins.BaseURL = "https://j"
	cfg.Gitea.BaseURL = "https://g"
	cfg.Gitea.Token = "t"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	proc := processor.New(cfg, blockingJenkins{}, &nopGitea{}, nil)
	srv := New(cfg, proc, nil)

	req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(minimalPRPayload()))
	req.Header.Set("X-Gitea-Event", "pull_request")
	rec := httptest.NewRecorder()
	srv.handleWebhook(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
}

func TestHandleWebhook_UnsupportedEvent(t *testing.T) {
	cfg := &config.Config{
		Storage: config.StorageConfig{DSN: "postgres://test"}, Server: config.ServerConfig{ListenAddr: ":0", WebhookSecret: "secret"}}
	cfg.Jenkins.BaseURL = "https://j"
	cfg.Gitea.BaseURL = "https://g"
	cfg.Gitea.Token = "t"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	proc := processor.New(cfg, blockingJenkins{}, &nopGitea{}, nil)
	srv := New(cfg, proc, nil)

	body := &trackingReader{}
	req := httptest.NewRequest(http.MethodPost, "/webhook", body)
	req.Header.Set("X-Gitea-Event", "issues")
	rec := httptest.NewRecorder()
	srv.handleWebhook(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unsupported event, got %d", rec.Code)
	}
	if got := rec.Body.String(); got != "unsupported event\n" {
		t.Fatalf("expected body %q, got %q", "unsupported event\n", got)
	}
	if body.read {
		t.Fatal("request body must not be read for unsupported event")
	}
}

func TestHandleWebhook_ReadBodyError(t *testing.T) {
	cfg := &config.Config{
		Storage: config.StorageConfig{DSN: "postgres://test"}, Server: config.ServerConfig{ListenAddr: ":0"}}
	cfg.Jenkins.BaseURL = "https://j"
	cfg.Gitea.BaseURL = "https://g"
	cfg.Gitea.Token = "t"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	proc := processor.New(cfg, blockingJenkins{}, &nopGitea{}, nil)
	srv := New(cfg, proc, nil)

	req := httptest.NewRequest(http.MethodPost, "/webhook", errReader{err: errors.New("read fail")})
	req.Header.Set("X-Gitea-Event", "pull_request")
	req.Body = io.NopCloser(errReader{err: errors.New("read fail")})
	rec := httptest.NewRecorder()
	srv.handleWebhook(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when body read fails, got %d", rec.Code)
	}
}

func TestHandleWebhook_InvalidJSON(t *testing.T) {
	cfg := &config.Config{
		Storage: config.StorageConfig{DSN: "postgres://test"}, Server: config.ServerConfig{ListenAddr: ":0"}}
	cfg.Jenkins.BaseURL = "https://j"
	cfg.Gitea.BaseURL = "https://g"
	cfg.Gitea.Token = "t"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	proc := processor.New(cfg, blockingJenkins{}, &nopGitea{}, nil)
	srv := New(cfg, proc, nil)

	req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader([]byte("not json")))
	req.Header.Set("X-Gitea-Event", "pull_request")
	rec := httptest.NewRecorder()
	srv.handleWebhook(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", rec.Code)
	}
}

func TestRun_ListenAndServeError(t *testing.T) {
	ln, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	cfg := &config.Config{
		Storage: config.StorageConfig{DSN: "postgres://test"},
		Server:  config.ServerConfig{ListenAddr: ":" + strconv.Itoa(port)},
		Jenkins: config.JenkinsConfig{BaseURL: "https://j"},
		Gitea:   config.GiteaConfig{BaseURL: "https://g", Token: "t"},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	proc := processor.New(cfg, blockingJenkins{}, &nopGitea{}, nil)
	srv := New(cfg, proc, nil)

	runErr := make(chan error, 1)
	go func() {
		runErr <- srv.Run(context.Background())
	}()

	select {
	case err := <-runErr:
		if err == nil {
			t.Fatal("expected Run to return error when ListenAndServe fails")
		}
		if !strings.Contains(err.Error(), "address already in use") && !strings.Contains(err.Error(), "bind") {
			t.Logf("Run returned error (expected): %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return within 5s")
	}
}

func TestHandleWebhook_EnqueueFails(t *testing.T) {
	cfg := &config.Config{
		Storage: config.StorageConfig{DSN: "postgres://test"},
		Server:  config.ServerConfig{ListenAddr: ":0", WorkerPoolSize: 1, QueueSize: 10},
		Repositories: []config.RepositoryRule{
			{Name: "org/r"},
		},
	}
	cfg.Jenkins.BaseURL = "https://j"
	cfg.Gitea.BaseURL = "https://g"
	cfg.Gitea.Token = "t"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	proc := processor.New(cfg, blockingJenkins{}, &nopGitea{}, nil)
	// Do not start processor — Enqueue will return "processor not started" and we get 503
	srv := New(cfg, proc, nil)

	req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(minimalPRPayload()))
	req.Header.Set("X-Gitea-Event", "pull_request")
	rec := httptest.NewRecorder()
	srv.handleWebhook(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when Enqueue fails, got %d", rec.Code)
	}
}

func newMetricsTestConfig(token, secret string) *config.Config {
	cfg := &config.Config{
		Storage: config.StorageConfig{DSN: "postgres://test"},
		Server: config.ServerConfig{
			ListenAddr:     ":0",
			WorkerPoolSize: 1,
			QueueSize:      10,
			WebhookSecret:  secret,
		},
		Jenkins: config.JenkinsConfig{BaseURL: "https://j"},
		Gitea:   config.GiteaConfig{BaseURL: "https://g", Token: "t"},
		Metrics: config.MetricsConfig{AuthToken: token},
		Repositories: []config.RepositoryRule{
			{Name: "org/r"},
		},
	}
	if err := cfg.Validate(); err != nil {
		panic(err)
	}
	return cfg
}

func parseServerMetrics(t *testing.T, body string) map[string]float64 {
	t.Helper()
	samples := make(map[string]float64)
	for _, line := range strings.Split(body, "\n") {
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

func scrapeServerMetrics(t *testing.T, srv *Server, authHeader string) (*httptest.ResponseRecorder, string, map[string]float64) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	if authHeader != "" {
		req.Header.Set("Authorization", authHeader)
	}
	rec := httptest.NewRecorder()
	srv.server.Handler.ServeHTTP(rec, req)
	body := rec.Body.String()
	return rec, body, parseServerMetrics(t, body)
}

func TestServer_MetricsRouteAndHTTPMetrics(t *testing.T) {
	cfg := newMetricsTestConfig("", "")
	proc := processor.New(cfg, blockingJenkins{}, &nopGitea{}, nil)
	srv := New(cfg, proc, nil)

	// GET /metrics
	rec := httptest.NewRecorder()
	srv.server.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /metrics: expected 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/openmetrics-text; version=1.0.0; charset=utf-8" {
		t.Fatalf("unexpected Content-Type: %q", got)
	}
	if !strings.HasSuffix(rec.Body.String(), "# EOF\n") {
		t.Fatalf("metrics body must end with # EOF\\n")
	}

	// POST /metrics -> 405
	rec = httptest.NewRecorder()
	srv.server.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/metrics", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /metrics: expected 405, got %d", rec.Code)
	}

	// Unknown path -> 404
	rec = httptest.NewRecorder()
	srv.server.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/unknown", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET /unknown: expected 404, got %d", rec.Code)
	}

	// GET /health учитывается в HTTP-метриках.
	rec = httptest.NewRecorder()
	srv.server.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /health: expected 200, got %d", rec.Code)
	}

	_, _, samples := scrapeServerMetrics(t, srv, "")
	healthKey := `webhook_service_http_requests_total{method="GET",route="/health",status="200"}`
	if got := samples[healthKey]; got != 1 {
		t.Fatalf("%s = %v, want 1", healthKey, got)
	}
	histKey := `webhook_service_http_request_duration_seconds_count{method="GET",route="/health"}`
	if got := samples[histKey]; got != 1 {
		t.Fatalf("%s = %v, want 1", histKey, got)
	}
	otherKey := `webhook_service_http_requests_total{method="GET",route="other",status="404"}`
	if got := samples[otherKey]; got != 1 {
		t.Fatalf("%s = %v, want 1", otherKey, got)
	}
}

func TestServer_MetricsAuthorization(t *testing.T) {
	t.Run("auth disabled returns 200 without header", func(t *testing.T) {
		cfg := newMetricsTestConfig("", "")
		proc := processor.New(cfg, blockingJenkins{}, &nopGitea{}, nil)
		srv := New(cfg, proc, nil)
		rec, body, _ := scrapeServerMetrics(t, srv, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
		if !strings.HasSuffix(body, "# EOF\n") {
			t.Fatalf("expected OpenMetrics exposition")
		}
	})

	t.Run("valid token and other scheme case", func(t *testing.T) {
		const token = "secret-token"
		cfg := newMetricsTestConfig(token, "")
		proc := processor.New(cfg, blockingJenkins{}, &nopGitea{}, nil)
		srv := New(cfg, proc, nil)
		for _, header := range []string{"Bearer " + token, "bearer " + token, "BEARER " + token} {
			rec, body, _ := scrapeServerMetrics(t, srv, header)
			if rec.Code != http.StatusOK {
				t.Fatalf("Authorization %q: expected 200, got %d", header, rec.Code)
			}
			if !strings.HasSuffix(body, "# EOF\n") {
				t.Fatalf("Authorization %q: expected exposition", header)
			}
		}
	})

	t.Run("invalid tokens return 401 without secrets in body or log", func(t *testing.T) {
		const token = "secret-token"
		var logBuf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
		cfg := newMetricsTestConfig(token, "")
		proc := processor.New(cfg, blockingJenkins{}, &nopGitea{}, nil)
		srv := New(cfg, proc, logger)

		invalidHeaders := []string{
			"",
			"Basic " + token,
			"Bearer",
			"Bearer ",
			"Bearer wrong-token",
			"Bearer " + token + " extra",
			"Bearer  " + token,
			"Bearer secret-token-but-wrong",
		}
		for _, header := range invalidHeaders {
			req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
			if header != "" {
				req.Header.Set("Authorization", header)
			}
			rec := httptest.NewRecorder()
			srv.server.Handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("Authorization %q: expected 401, got %d body=%s", header, rec.Code, rec.Body.String())
			}
			if got := rec.Header().Get("WWW-Authenticate"); !strings.Contains(got, "Bearer") {
				t.Fatalf("Authorization %q: WWW-Authenticate = %q, want Bearer", header, got)
			}
			body := rec.Body.String()
			if strings.Contains(body, "webhook_service_") || strings.Contains(body, "# HELP") || strings.Contains(body, "# EOF") {
				t.Fatalf("Authorization %q: 401 body contains metrics: %q", header, body)
			}
			if strings.Contains(body, token) {
				t.Fatalf("Authorization %q: 401 body contains token", header)
			}
		}
		if strings.Contains(logBuf.String(), token) {
			t.Fatalf("token leaked into log: %s", logBuf.String())
		}
	})

	t.Run("401 is counted in HTTP metrics", func(t *testing.T) {
		const token = "secret-token"
		cfg := newMetricsTestConfig(token, "")
		proc := processor.New(cfg, blockingJenkins{}, &nopGitea{}, nil)
		srv := New(cfg, proc, nil)
		rec := httptest.NewRecorder()
		srv.server.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401, got %d", rec.Code)
		}
		_, _, samples := scrapeServerMetrics(t, srv, "Bearer "+token)
		key := `webhook_service_http_requests_total{method="GET",route="/metrics",status="401"}`
		if got := samples[key]; got != 1 {
			t.Fatalf("%s = %v, want 1", key, got)
		}
	})

	t.Run("health and webhook do not require token", func(t *testing.T) {
		const token = "secret-token"
		cfg := newMetricsTestConfig(token, "")
		proc := processor.New(cfg, quickJenkins{}, &nopGitea{}, nil)
		proc.Start()
		defer proc.Stop()
		srv := New(cfg, proc, nil)

		rec := httptest.NewRecorder()
		srv.server.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
		if rec.Code != http.StatusOK || rec.Body.String() != "ok" {
			t.Fatalf("GET /health: expected 200 ok, got %d %q", rec.Code, rec.Body.String())
		}

		req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(minimalPRPayload()))
		req.Header.Set("X-Gitea-Event", "pull_request")
		rec = httptest.NewRecorder()
		srv.server.Handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("POST /webhook: expected 202, got %d body=%s", rec.Code, rec.Body.String())
		}
	})
}

func TestServer_WebhookAcceptanceCounters(t *testing.T) {
	reasons := []string{
		"unsupported_event",
		"invalid_body",
		"invalid_signature",
		"invalid_payload",
		"queue_unavailable",
	}

	checkCounters := func(t *testing.T, srv *Server, wantAccepted float64, wantReason string) {
		t.Helper()
		_, _, samples := scrapeServerMetrics(t, srv, "")
		acceptedKey := `webhook_service_webhook_requests_accepted_total`
		if got := samples[acceptedKey]; got != wantAccepted {
			t.Fatalf("%s = %v, want %v", acceptedKey, got, wantAccepted)
		}
		for _, reason := range reasons {
			key := `webhook_service_webhook_requests_rejected_total{reason="` + reason + `"}`
			want := 0.0
			if reason == wantReason {
				want = 1
			}
			if got := samples[key]; got != want {
				t.Fatalf("%s = %v, want %v", key, got, want)
			}
		}
	}

	t.Run("accepted", func(t *testing.T) {
		cfg := newMetricsTestConfig("", "")
		proc := processor.New(cfg, quickJenkins{}, &nopGitea{}, nil)
		proc.Start()
		defer proc.Stop()
		srv := New(cfg, proc, nil)
		req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(minimalPRPayload()))
		req.Header.Set("X-Gitea-Event", "pull_request")
		rec := httptest.NewRecorder()
		srv.server.Handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("expected 202, got %d body=%s", rec.Code, rec.Body.String())
		}
		checkCounters(t, srv, 1, "")
	})

	t.Run("unsupported_event", func(t *testing.T) {
		cfg := newMetricsTestConfig("", "")
		proc := processor.New(cfg, blockingJenkins{}, &nopGitea{}, nil)
		srv := New(cfg, proc, nil)
		req := httptest.NewRequest(http.MethodPost, "/webhook", nil)
		req.Header.Set("X-Gitea-Event", "issues")
		rec := httptest.NewRecorder()
		srv.server.Handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d", rec.Code)
		}
		checkCounters(t, srv, 0, "unsupported_event")
	})

	t.Run("invalid_body", func(t *testing.T) {
		cfg := newMetricsTestConfig("", "")
		proc := processor.New(cfg, blockingJenkins{}, &nopGitea{}, nil)
		srv := New(cfg, proc, nil)
		req := httptest.NewRequest(http.MethodPost, "/webhook", nil)
		req.Header.Set("X-Gitea-Event", "pull_request")
		req.Body = io.NopCloser(errReader{err: errors.New("read fail")})
		rec := httptest.NewRecorder()
		srv.server.Handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d", rec.Code)
		}
		checkCounters(t, srv, 0, "invalid_body")
	})

	t.Run("invalid_signature", func(t *testing.T) {
		cfg := newMetricsTestConfig("", "webhook-secret")
		proc := processor.New(cfg, blockingJenkins{}, &nopGitea{}, nil)
		srv := New(cfg, proc, nil)
		req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(minimalPRPayload()))
		req.Header.Set("X-Gitea-Event", "pull_request")
		req.Header.Set("X-Gitea-Signature", "wronghex")
		rec := httptest.NewRecorder()
		srv.server.Handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401, got %d", rec.Code)
		}
		checkCounters(t, srv, 0, "invalid_signature")
	})

	t.Run("invalid_payload", func(t *testing.T) {
		cfg := newMetricsTestConfig("", "")
		proc := processor.New(cfg, blockingJenkins{}, &nopGitea{}, nil)
		srv := New(cfg, proc, nil)
		req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader([]byte("not json")))
		req.Header.Set("X-Gitea-Event", "pull_request")
		rec := httptest.NewRecorder()
		srv.server.Handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d", rec.Code)
		}
		checkCounters(t, srv, 0, "invalid_payload")
	})

	t.Run("queue_unavailable", func(t *testing.T) {
		cfg := newMetricsTestConfig("", "")
		proc := processor.New(cfg, blockingJenkins{}, &nopGitea{}, nil)
		// Процессор не запущен: Enqueue возвращает ошибку, ответ 503.
		srv := New(cfg, proc, nil)
		req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(minimalPRPayload()))
		req.Header.Set("X-Gitea-Event", "pull_request")
		rec := httptest.NewRecorder()
		srv.server.Handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503, got %d", rec.Code)
		}
		checkCounters(t, srv, 0, "queue_unavailable")
	})
}

func TestServer_WithMetricsUsesSharedInstance(t *testing.T) {
	cfg := newMetricsTestConfig("", "")
	proc := processor.New(cfg, blockingJenkins{}, &nopGitea{}, nil)
	m := metrics.New(nil)
	srv := New(cfg, proc, nil, WithMetrics(m))
	if srv.metrics != m {
		t.Fatal("server must use metrics instance passed via WithMetrics")
	}

	rec := httptest.NewRecorder()
	srv.server.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /health: expected 200, got %d", rec.Code)
	}

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec = httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, req)
	samples := parseServerMetrics(t, rec.Body.String())
	key := `webhook_service_http_requests_total{method="GET",route="/health",status="200"}`
	if got := samples[key]; got != 1 {
		t.Fatalf("%s = %v, want 1 in shared metrics", key, got)
	}
}
