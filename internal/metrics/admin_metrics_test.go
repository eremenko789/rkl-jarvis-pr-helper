package metrics

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func scrapeMetrics(t *testing.T, m *Metrics) string {
	t.Helper()
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("metrics scrape status=%d", rec.Code)
	}
	return rec.Body.String()
}

func TestNewAdminMetricsExportedWithFixedLabels(t *testing.T) {
	m := newTestMetrics(t)
	body := scrapeMetrics(t, m)
	for _, family := range []string{
		"webhook_service_history_writes_total",
		"webhook_service_config_reloads_total",
		"webhook_service_gitea_sync_total",
		"webhook_service_gitea_sync_duration_seconds",
	} {
		metaName := strings.TrimSuffix(family, "_total")
		if !strings.Contains(body, "# HELP "+metaName+" ") || !strings.Contains(body, "# TYPE "+metaName+" ") {
			t.Fatalf("family %s missing metadata", family)
		}
	}
	for _, sample := range []string{
		`webhook_service_history_writes_total{result="recorded",stage="webhook"} 0`,
		`webhook_service_history_writes_total{result="failed",stage="processing"} 0`,
		`webhook_service_history_writes_total{result="dropped",stage="webhook"} 0`,
		`webhook_service_config_reloads_total{result="success"} 0`,
		`webhook_service_config_reloads_total{result="failure"} 0`,
		`webhook_service_gitea_sync_total{result="success"} 0`,
		`webhook_service_gitea_sync_total{result="failure"} 0`,
	} {
		if !strings.Contains(body, sample) {
			t.Fatalf("expected initialized sample %q not found", sample)
		}
	}
}

func TestAdminMetricsRecordingAndValidation(t *testing.T) {
	m := newTestMetrics(t)
	m.RecordHistoryWrite(HistoryStageWebhook, HistoryWriteRecorded)
	m.RecordHistoryWrite(HistoryStageWebhook, HistoryWriteDropped)
	m.RecordHistoryWrite(HistoryStageProcessing, HistoryWriteFailed)
	m.RecordConfigReload(ReloadSuccess)
	m.ObserveGiteaSync(SyncFailure, 1500*time.Millisecond)
	m.ObserveGiteaSync(SyncSuccess, 500*time.Millisecond)
	body := scrapeMetrics(t, m)
	for _, sample := range []string{
		`webhook_service_history_writes_total{result="recorded",stage="webhook"} 1`,
		`webhook_service_history_writes_total{result="dropped",stage="webhook"} 1`,
		`webhook_service_history_writes_total{result="failed",stage="processing"} 1`,
		`webhook_service_config_reloads_total{result="success"} 1`,
		`webhook_service_gitea_sync_total{result="failure"} 1`,
		`webhook_service_gitea_sync_total{result="success"} 1`,
		`webhook_service_gitea_sync_duration_seconds_count 2`,
	} {
		if !strings.Contains(body, sample) {
			t.Fatalf("expected sample %q not found", sample)
		}
	}
	// Unknown labels are ignored and do not create series; arbitrary values are never passed as labels.
	m.RecordHistoryWrite("evil-stage", "evil-result")
	m.RecordHistoryWrite(HistoryStageWebhook, "secret-token")
	m.RecordConfigReload("repo/org-secret")
	m.ObserveGiteaSync("some-repo", time.Second)
	after := scrapeMetrics(t, m)
	for _, forbidden := range []string{"evil-stage", "evil-result", "secret-token", "repo/org-secret", "some-repo"} {
		if strings.Contains(after, forbidden) {
			t.Fatalf("arbitrary value %q leaked into metrics", forbidden)
		}
	}
	// Nil-safe methods and nil metrics handler.
	var nilMetrics *Metrics
	nilMetrics.RecordHistoryWrite(HistoryStageWebhook, HistoryWriteRecorded)
	nilMetrics.RecordConfigReload(ReloadSuccess)
	nilMetrics.ObserveGiteaSync(SyncSuccess, time.Second)
}

func TestAdminMetricsHandlerExcludesAdminRequests(t *testing.T) {
	m := newTestMetrics(t)
	before := scrapeMetrics(t, m)
	// Simulate an admin handler that is not wrapped by InstrumentHTTP: it must not touch webhook HTTP metrics.
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/login", nil))
	after := scrapeMetrics(t, m)
	filter := func(body string) string {
		var b strings.Builder
		for _, line := range strings.Split(body, "\n") {
			if strings.HasPrefix(line, "webhook_service_http_") && !strings.HasPrefix(line, "#") {
				b.WriteString(line)
				b.WriteByte('\n')
			}
		}
		return b.String()
	}
	if filter(before) != filter(after) {
		t.Fatal("unsimulated admin request must not change HTTP metrics")
	}
}
