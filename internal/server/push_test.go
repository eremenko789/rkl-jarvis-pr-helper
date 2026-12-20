package server

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/example/gitea-jenkins-webhook/internal/config"
	"github.com/example/gitea-jenkins-webhook/internal/history"
	"github.com/example/gitea-jenkins-webhook/internal/processor"
)

func pushServerConfig(secret string) *config.Config {
	cfg := &config.Config{
		Storage: config.StorageConfig{DSN: "postgres://test"},
		Server:  config.ServerConfig{ListenAddr: ":0", WorkerPoolSize: 1, QueueSize: 10, WebhookSecret: secret},
		Jenkins: config.JenkinsConfig{BaseURL: "https://j", PollInterval: time.Millisecond, Timeout: time.Second},
		Gitea:   config.GiteaConfig{BaseURL: "https://g", Token: "t"},
		Repositories: []config.RepositoryRule{
			{Name: "org/r"},
		},
	}
	return cfg
}

func TestHandleWebhook_PushAcceptedAndDeliveryContext(t *testing.T) {
	cfg := pushServerConfig("")
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	h := &fakeHistory{}
	proc := processor.New(cfg, quickJenkins{}, &nopGitea{}, nil, processor.WithHistory(h))
	proc.Start()
	defer proc.Stop()
	srv := New(cfg, proc, nil, WithHistory(h))
	body := `{"ref":"refs/heads/rc","before":"aaa","after":"bbb","repository":{"id":1,"name":"r","full_name":"org/r","html_url":"http://g/org/r"},"sender":{"id":2,"login":"alice","full_name":"Alice"},"ignored":"field"}`
	req := httptest.NewRequest(http.MethodPost, "/webhook", strings.NewReader(body))
	req.Header.Set("X-Gitea-Event", "push")
	req.Header.Set("X-Gitea-Delivery", "delivery-header")
	rec := httptest.NewRecorder()
	srv.handleWebhook(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	// Wait for processing record to verify the push event reached the processor queue.
	deadline := time.Now().Add(2 * time.Second)
	for {
		h.mu.Lock()
		deliveries := append([]history.Delivery(nil), h.deliveries...)
		processing := append([]string(nil), h.processing...)
		h.mu.Unlock()
		if len(deliveries) == 1 && len(processing) == 1 {
			d := deliveries[0]
			if d.EventHeader != "push" || d.Repository != "org/r" || d.Organization != "org" || d.Action != "push" || d.PRNumber != 0 || d.Sender != "alice" || d.HTTPStatus != http.StatusAccepted || d.Outcome != history.OutcomeAccepted {
				t.Fatalf("delivery context = %+v", d)
			}
			if !strings.Contains(d.RequestBody, `"after":"bbb"`) {
				t.Fatalf("request body = %q", d.RequestBody)
			}
			if d.RequestHeaders["X-Gitea-Event"] != "push" {
				t.Fatalf("headers = %+v", d.RequestHeaders)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("delivery/processing not recorded: deliveries=%d processing=%v", len(deliveries), processing)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestHandleWebhook_PushInvalidJSON(t *testing.T) {
	cfg := pushServerConfig("")
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	h := &fakeHistory{}
	proc := processor.New(cfg, quickJenkins{}, &nopGitea{}, nil, processor.WithHistory(h))
	proc.Start()
	defer proc.Stop()
	srv := New(cfg, proc, nil, WithHistory(h))
	req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader([]byte(`{"ref":`)))
	req.Header.Set("X-Gitea-Event", "push")
	rec := httptest.NewRecorder()
	srv.handleWebhook(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid payload") {
		t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.deliveries) != 1 || h.deliveries[0].RejectReason != history.RejectReasonInvalidPayload {
		t.Fatalf("deliveries = %+v", h.deliveries)
	}
}

func TestHandleWebhook_PushSignatureVerified(t *testing.T) {
	cfg := pushServerConfig("secret")
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	proc := processor.New(cfg, quickJenkins{}, &nopGitea{}, nil)
	proc.Start()
	defer proc.Stop()
	srv := New(cfg, proc, nil)
	body := []byte(`{"ref":"refs/heads/rc","after":"bbb","repository":{"full_name":"org/r"}}`)
	req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(body))
	req.Header.Set("X-Gitea-Event", "push")
	req.Header.Set("X-Gitea-Signature", computeSignature(body, "secret"))
	rec := httptest.NewRecorder()
	srv.handleWebhook(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
	}
	req2 := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(body))
	req2.Header.Set("X-Gitea-Event", "push")
	req2.Header.Set("X-Gitea-Signature", "bad")
	rec2 := httptest.NewRecorder()
	srv.handleWebhook(rec2, req2)
	if rec2.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 got %d", rec2.Code)
	}
}
