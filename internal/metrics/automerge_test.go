package metrics

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func gatherText(t *testing.T, m *Metrics) string {
	t.Helper()
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	body, _ := io.ReadAll(rec.Body)
	return string(body)
}

func TestAutomergeAndMirrorMetrics(t *testing.T) {
	m := New(nil)
	results := []string{AutomergeResultMerged, AutomergeResultUpToDate, AutomergeResultConflictPRCreated, AutomergeResultConflictPRReused, AutomergeResultError}
	text := gatherText(t, m)
	for _, r := range results {
		if !strings.Contains(text, `webhook_service_automerge_runs_total{result="`+r+`"}`) {
			t.Fatalf("missing runs series for %s:\n%s", r, text)
		}
		if !strings.Contains(text, `webhook_service_automerge_run_duration_seconds_count{result="`+r+`"} 0`) {
			t.Fatalf("missing histogram for %s:\n%s", r, text)
		}
	}
	if !strings.Contains(text, "webhook_service_mirror_disk_usage_bytes 0") {
		t.Fatalf("expected mirror gauge zero:\n%s", text)
	}

	m.ObserveAutomergeRun(AutomergeResultMerged, 2*time.Second)
	m.ObserveAutomergeRun(AutomergeResultError, time.Second)
	m.ObserveAutomergeRun("unknown", time.Second)
	m.SetMirrorDiskUsage(12345)
	m.SetMirrorDiskUsage(-5)
	text = gatherText(t, m)
	if !strings.Contains(text, `webhook_service_automerge_runs_total{result="merged"} 1`) ||
		!strings.Contains(text, `webhook_service_automerge_runs_total{result="error"} 1`) {
		t.Fatalf("counters not incremented:\n%s", text)
	}
	if !strings.Contains(text, "webhook_service_mirror_disk_usage_bytes 0") {
		t.Fatalf("negative disk usage must be clamped to zero:\n%s", text)
	}
	m.SetMirrorDiskUsage(54321)
	text = gatherText(t, m)
	if !strings.Contains(text, "webhook_service_mirror_disk_usage_bytes 54321") {
		t.Fatalf("disk usage not updated:\n%s", text)
	}
	// Labels fixed: no repo/branch/error values accepted because methods only take result.
	if strings.Contains(text, "org/repo") || strings.Contains(text, "secret-token") {
		t.Fatalf("variable data leaked into exposition")
	}

	// Nil-safe.
	var nilMetrics *Metrics
	nilMetrics.ObserveAutomergeRun(AutomergeResultMerged, time.Second)
	nilMetrics.SetMirrorDiskUsage(10)
}

func TestAutomergeMetricsNilSafeAndDashboardLabels(t *testing.T) {
	m := New(nil)
	m.SetMirrorDiskUsage(77)
	text := gatherText(t, m)
	if !strings.Contains(text, `webhook_service_automerge_run_duration_seconds_count{result="merged"} 0`) {
		t.Fatalf("expected zero histogram series:\n%s", text)
	}
	if !strings.Contains(text, "webhook_service_mirror_disk_usage_bytes 77") {
		t.Fatalf("gauge missing:\n%s", text)
	}
}
