package history

import (
	"strings"
	"testing"

	"github.com/example/gitea-jenkins-webhook/internal/config"
)

func TestCollectSecretsAndSanitizeDelivery(t *testing.T) {
	cfg := &config.Config{}
	cfg.Server.WebhookSecret = "webhook-secret-value"
	cfg.Gitea.Token = "gitea-token-value"
	cfg.Jenkins.APIToken = "jenkins-token-value"
	cfg.Metrics.AuthToken = "metrics-token-value"
	cfg.Storage.DSN = "postgres://dbuser:supersecret@localhost:5432/db"
	secrets := CollectSecrets(cfg, "admin-password-value")
	for _, s := range []string{"webhook-secret-value", "gitea-token-value", "jenkins-token-value", "metrics-token-value", cfg.Storage.DSN, "supersecret", "admin-password-value"} {
		found := false
		for _, got := range secrets {
			if got == s {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("secret %q not collected: %v", s, secrets)
		}
	}
	if len(CollectSecrets(nil, "")) != 0 {
		t.Fatal("empty config should not produce secrets")
	}

	d := Delivery{
		RequestHeaders: map[string]string{
			"Authorization":     "Bearer abc",
			"Cookie":            "webhook_admin_session=sessiontoken",
			"set-cookie":        "sid=1",
			"X-Gitea-Signature": "deadbeef",
			"X-Custom":          "contains gitea-token-value",
		},
		RequestBody: `{"title":"ok","secret":"webhook-secret-value","dsn":"postgres://dbuser:supersecret@localhost:5432/db","other":"admin-password-value","nested":"jenkins-token-value"}`,
	}
	SanitizeDelivery(&d, secrets)
	for _, key := range []string{"Authorization", "Cookie", "set-cookie", "X-Gitea-Signature"} {
		if d.RequestHeaders[key] != Redacted {
			t.Fatalf("header %s = %q, want %q", key, d.RequestHeaders[key], Redacted)
		}
	}
	if strings.Contains(d.RequestHeaders["X-Custom"], "gitea-token-value") || !strings.Contains(d.RequestHeaders["X-Custom"], Redacted) {
		t.Fatalf("secret in custom header not masked: %q", d.RequestHeaders["X-Custom"])
	}
	for _, secret := range []string{"webhook-secret-value", "supersecret", "admin-password-value", "jenkins-token-value", "gitea-token-value", "sessiontoken"} {
		if strings.Contains(d.RequestBody, secret) {
			t.Fatalf("body contains secret %q: %q", secret, d.RequestBody)
		}
	}
	if !strings.Contains(d.RequestBody, `"title":"ok"`) {
		t.Fatalf("non-secret body content lost: %q", d.RequestBody)
	}

	d2 := Delivery{RequestHeaders: map[string]string{"X-Custom": "value"}, RequestBody: "plain"}
	SanitizeDelivery(&d2, nil)
	if d2.RequestHeaders["X-Custom"] != "value" || d2.RequestBody != "plain" {
		t.Fatalf("empty secrets must not corrupt data: %+v", d2)
	}
	d2.RequestHeaders = map[string]string{"authorization": "secret"}
	SanitizeDelivery(&d2, nil)
	if d2.RequestHeaders["authorization"] != Redacted {
		t.Fatalf("sensitive header must be masked regardless of case: %+v", d2.RequestHeaders)
	}

	ch := CheckResult{Description: "token gitea-token-value", Error: "dsn supersecret"}
	SanitizeCheckResult(&ch, secrets)
	if strings.Contains(ch.Description, "gitea-token-value") || strings.Contains(ch.Error, "supersecret") {
		t.Fatalf("check result not masked: %+v", ch)
	}
	tr := TriggerResult{JobName: "job", JobURL: "url", CommentBody: "webhook-secret-value", Error: "admin-password-value"}
	SanitizeTriggerResult(&tr, secrets)
	if strings.Contains(tr.CommentBody, "webhook-secret-value") || strings.Contains(tr.Error, "admin-password-value") {
		t.Fatalf("trigger result not masked: %+v", tr)
	}
}
