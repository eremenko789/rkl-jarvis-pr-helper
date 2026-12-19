package metrics

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

const openMetricsContentType = "application/openmetrics-text; version=1.0.0; charset=utf-8"

func testLogger(buf io.Writer) *slog.Logger {
	return slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func newTestMetrics(t *testing.T) *Metrics {
	t.Helper()
	m := New(testLogger(io.Discard))
	m.RegisterQueue(func() int { return 0 }, 10, 4)
	return m
}

type parsedExposition struct {
	help    map[string]string
	typ     map[string]string
	samples map[string]float64
	body    string
}

// parseExposition разбирает текстовую экспозицию OpenMetrics для проверок.
// Ключ сэмпла — имя и блок меток без пробелов (метки в сервисе не содержат пробелов).
func parseExposition(t *testing.T, body string) parsedExposition {
	t.Helper()
	p := parsedExposition{
		help:    make(map[string]string),
		typ:     make(map[string]string),
		samples: make(map[string]float64),
		body:    body,
	}
	for _, line := range strings.Split(body, "\n") {
		if line == "" {
			continue
		}
		switch {
		case strings.HasPrefix(line, "# HELP "):
			rest := strings.TrimPrefix(line, "# HELP ")
			fields := strings.SplitN(rest, " ", 2)
			if len(fields) != 2 || strings.TrimSpace(fields[1]) == "" {
				t.Fatalf("invalid HELP line: %q", line)
			}
			p.help[fields[0]] = fields[1]
		case strings.HasPrefix(line, "# TYPE "):
			rest := strings.TrimPrefix(line, "# TYPE ")
			fields := strings.SplitN(rest, " ", 2)
			if len(fields) != 2 {
				t.Fatalf("invalid TYPE line: %q", line)
			}
			p.typ[fields[0]] = fields[1]
		case strings.HasPrefix(line, "#"):
			// прочие комментарии (UNIT, EOF) не относятся к сэмплам
		default:
			fields := strings.Fields(line)
			if len(fields) < 2 {
				t.Fatalf("invalid sample line: %q", line)
			}
			valueStr := fields[len(fields)-1]
			value, err := strconv.ParseFloat(valueStr, 64)
			if err != nil {
				t.Fatalf("invalid sample value in %q: %v", line, err)
			}
			key := strings.Join(fields[:len(fields)-1], "")
			p.samples[key] = value
		}
	}
	return p
}

func (p parsedExposition) sample(name string, labels ...string) (float64, bool) {
	key := name
	if len(labels) > 0 {
		key += "{" + strings.Join(labels, ",") + "}"
	}
	v, ok := p.samples[key]
	return v, ok
}

func scrape(t *testing.T, handler http.Handler, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func gatherValue(t *testing.T, registry *prometheus.Registry, family string, labels map[string]string) float64 {
	t.Helper()
	families, err := registry.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	for _, f := range families {
		if f.GetName() != family {
			continue
		}
		for _, metric := range f.GetMetric() {
			if matchLabels(metric, labels) {
				switch f.GetType() {
				case dto.MetricType_COUNTER:
					return metric.GetCounter().GetValue()
				case dto.MetricType_GAUGE:
					return metric.GetGauge().GetValue()
				case dto.MetricType_HISTOGRAM:
					return float64(metric.GetHistogram().GetSampleCount())
				}
			}
		}
	}
	return 0
}

func matchLabels(metric *dto.Metric, labels map[string]string) bool {
	for k, want := range labels {
		found := false
		for _, lp := range metric.GetLabel() {
			if lp.GetName() == k {
				if lp.GetValue() != want {
					return false
				}
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func TestHandler_OpenMetricsExposition(t *testing.T) {
	m := newTestMetrics(t)
	handler := m.Handler()

	rec := scrape(t, handler, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != openMetricsContentType {
		t.Fatalf("Content-Type = %q, want %q", got, openMetricsContentType)
	}
	body := rec.Body.String()
	if !strings.HasSuffix(body, "# EOF\n") {
		t.Fatalf("exposition must end with # EOF\\n, tail=%q", body[max(0, len(body)-40):])
	}
	if strings.Contains(body, "\r") {
		t.Fatal("exposition must not contain CR")
	}

	p := parseExposition(t, body)

	expectedTypes := map[string]string{
		"webhook_service_http_requests":                     "counter",
		"webhook_service_http_request_duration_seconds":     "histogram",
		"webhook_service_http_requests_in_flight":           "gauge",
		"webhook_service_webhook_requests_accepted":         "counter",
		"webhook_service_webhook_requests_rejected":         "counter",
		"webhook_service_events_processed":                  "counter",
		"webhook_service_event_processing_duration_seconds": "histogram",
		"webhook_service_queue_length":                      "gauge",
		"webhook_service_queue_capacity":                    "gauge",
		"webhook_service_workers":                           "gauge",
		"go_goroutines":                                     "gauge",
		"go_memstats_alloc_bytes":                           "counter",
	}
	for name, wantType := range expectedTypes {
		if got := p.typ[name]; got != wantType {
			t.Errorf("# TYPE %s = %q, want %q", name, got, wantType)
		}
		if desc := p.help[name]; strings.TrimSpace(desc) == "" {
			t.Errorf("# HELP %s missing or empty", name)
		}
	}
	for name := range p.typ {
		if desc := p.help[name]; strings.TrimSpace(desc) == "" {
			t.Errorf("family %s has TYPE but no non-empty HELP", name)
		}
	}
	for name := range p.help {
		if _, ok := p.typ[name]; !ok {
			t.Errorf("family %s has HELP but no TYPE", name)
		}
	}

	// Счётчики сервиса: серии заканчиваются на _total.
	counterSeries := []string{
		"webhook_service_http_requests_total",
		"webhook_service_webhook_requests_accepted_total",
		"webhook_service_webhook_requests_rejected_total",
		"webhook_service_events_processed_total",
	}
	for _, name := range counterSeries {
		found := false
		for key := range p.samples {
			if strings.HasPrefix(key, name+"{") || key == name {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("counter series with _total not found: %s", name)
		}
	}

	// Гистограммы: _bucket/_count/_sum.
	histogramSeries := []string{
		"webhook_service_http_request_duration_seconds",
		"webhook_service_event_processing_duration_seconds",
	}
	for _, name := range histogramSeries {
		for _, suffix := range []string{"_bucket", "_count", "_sum"} {
			found := false
			for key := range p.samples {
				if strings.HasPrefix(key, name+suffix) {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("histogram series %s%s not found", name, suffix)
			}
		}
	}

	if _, ok := p.sample("go_goroutines"); !ok {
		t.Error("go_goroutines sample missing")
	}
	if _, ok := p.sample("go_memstats_alloc_bytes"); !ok {
		t.Error("go_memstats_alloc_bytes sample missing")
	}
	if runtime.GOOS == "linux" || runtime.GOOS == "windows" {
		found := false
		for key := range p.samples {
			if strings.HasPrefix(key, "process_") {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("process_* metrics missing on %s", runtime.GOOS)
		}
	}
}

func TestHandler_IgnoresAcceptHeader(t *testing.T) {
	m := newTestMetrics(t)
	handler := m.Handler()
	for _, accept := range []string{"", "text/plain", "application/json", "application/openmetrics-text; version=0.0.1"} {
		headers := map[string]string{}
		if accept != "" {
			headers["Accept"] = accept
		}
		rec := scrape(t, handler, headers)
		if rec.Code != http.StatusOK {
			t.Fatalf("Accept %q: status %d", accept, rec.Code)
		}
		if got := rec.Header().Get("Content-Type"); got != openMetricsContentType {
			t.Fatalf("Accept %q: Content-Type %q, want %q", accept, got, openMetricsContentType)
		}
		if !strings.HasSuffix(rec.Body.String(), "# EOF\n") {
			t.Fatalf("Accept %q: body does not end with # EOF", accept)
		}
	}
}

func TestHandler_CollectAndEncodeErrorsReturn500WithoutPartialExposition(t *testing.T) {
	t.Run("gather error", func(t *testing.T) {
		var logBuf bytes.Buffer
		h := newExpositionHandler(prometheus.GathererFunc(func() ([]*dto.MetricFamily, error) {
			return nil, errors.New("gather boom")
		}), testLogger(&logBuf))
		rec := scrape(t, h, nil)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("expected 500, got %d", rec.Code)
		}
		body := rec.Body.String()
		if strings.Contains(body, "# HELP") || strings.Contains(body, "# TYPE") || strings.Contains(body, "# EOF") {
			t.Fatalf("body must not contain partial exposition: %q", body)
		}
		if !strings.Contains(logBuf.String(), "gather boom") {
			t.Fatalf("expected gather error logged, got %q", logBuf.String())
		}
	})

	t.Run("encode error", func(t *testing.T) {
		var logBuf bytes.Buffer
		reg := prometheus.NewRegistry()
		reg.MustRegister(prometheus.NewGauge(prometheus.GaugeOpts{Name: "test_gauge", Help: "test"}))
		base := newExpositionHandler(reg, testLogger(&logBuf))
		h, ok := base.(*expositionHandler)
		if !ok {
			t.Fatalf("expected *expositionHandler, got %T", base)
		}
		h.encode = func(w io.Writer, _ []*dto.MetricFamily) error {
			_, _ = io.WriteString(w, "# HELP partial_partial partial\n")
			return errors.New("encode boom")
		}
		rec := scrape(t, h, nil)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("expected 500, got %d", rec.Code)
		}
		body := rec.Body.String()
		if strings.Contains(body, "partial_partial") || strings.Contains(body, "# EOF") {
			t.Fatalf("body must not contain partial exposition: %q", body)
		}
		if !strings.Contains(logBuf.String(), "encode boom") {
			t.Fatalf("expected encode error logged, got %q", logBuf.String())
		}
	})
}

func TestHandler_CountersMonotonicAcrossScrapes(t *testing.T) {
	m := newTestMetrics(t)
	handler := m.Handler()

	first := parseExposition(t, scrape(t, handler, nil).Body.String())
	acceptedKey := `webhook_service_webhook_requests_accepted_total`
	firstAccepted, ok := first.sample(acceptedKey)
	if !ok {
		t.Fatalf("sample %s missing in first scrape", acceptedKey)
	}

	m.RecordWebhookAccepted()
	second := parseExposition(t, scrape(t, handler, nil).Body.String())
	secondAccepted, ok := second.sample(acceptedKey)
	if !ok {
		t.Fatalf("sample %s missing in second scrape", acceptedKey)
	}
	if secondAccepted < firstAccepted || secondAccepted != firstAccepted+1 {
		t.Fatalf("accepted counter %v -> %v, want increment by 1", firstAccepted, secondAccepted)
	}

	third := parseExposition(t, scrape(t, handler, nil).Body.String())
	thirdAccepted, _ := third.sample(acceptedKey)
	if thirdAccepted != secondAccepted {
		t.Fatalf("scrape reset counter: %v -> %v", secondAccepted, thirdAccepted)
	}
}

func TestInstrumentHTTP_MetricsAndLabels(t *testing.T) {
	tests := []struct {
		name      string
		method    string
		path      string
		wantRoute string
		wantMeth  string
	}{
		{"health", http.MethodGet, "/health", "/health", "GET"},
		{"webhook", http.MethodPost, "/webhook", "/webhook", "POST"},
		{"metrics", http.MethodGet, "/metrics", "/metrics", "GET"},
		{"unknown path", http.MethodGet, "/unknown", RouteOther, "GET"},
		{"health trailing slash", http.MethodGet, "/health/", RouteOther, "GET"},
		{"nested path", http.MethodGet, "/webhook/extra", RouteOther, "GET"},
		{"head preserved", http.MethodHead, "/health", "/health", "HEAD"},
		{"put preserved", http.MethodPut, "/health", "/health", "PUT"},
		{"patch preserved", http.MethodPatch, "/health", "/health", "PATCH"},
		{"delete preserved", http.MethodDelete, "/health", "/health", "DELETE"},
		{"options preserved", http.MethodOptions, "/health", "/health", "OPTIONS"},
		{"trace preserved", http.MethodTrace, "/health", "/health", "TRACE"},
		{"connect preserved", http.MethodConnect, "/health", "/health", "CONNECT"},
		{"nonstandard method", "CUSTOM", "/health", "/health", "other"},
		{"lowercase method", "get", "/health", "/health", "other"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := newTestMetrics(t)
			h := m.InstrumentHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
			}))
			req := httptest.NewRequest(tt.method, tt.path, nil)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			labels := map[string]string{"method": tt.wantMeth, "route": tt.wantRoute, "status": "200"}
			if got := gatherValue(t, m.registry, "webhook_service_http_requests_total", labels); got != 1 {
				t.Fatalf("http_requests_total{method=%q,route=%q,status=\"200\"} = %v, want 1", tt.wantMeth, tt.wantRoute, got)
			}
			histLabels := map[string]string{"method": tt.wantMeth, "route": tt.wantRoute}
			if got := gatherValue(t, m.registry, "webhook_service_http_request_duration_seconds", histLabels); got != 1 {
				t.Fatalf("duration histogram count = %v, want 1", got)
			}
		})
	}
}

func TestInstrumentHTTP_DefaultStatusAndExplicitStatus(t *testing.T) {
	t.Run("default 200 when WriteHeader not called", func(t *testing.T) {
		m := newTestMetrics(t)
		h := m.InstrumentHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("ok"))
		}))
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/health", nil))
		if got := gatherValue(t, m.registry, "webhook_service_http_requests_total", map[string]string{
			"method": "GET", "route": "/health", "status": "200",
		}); got != 1 {
			t.Fatalf("status 200 counter = %v, want 1", got)
		}
	})

	t.Run("explicit 404 status", func(t *testing.T) {
		m := newTestMetrics(t)
		h := m.InstrumentHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
		}))
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/unknown", nil))
		if got := gatherValue(t, m.registry, "webhook_service_http_requests_total", map[string]string{
			"method": "GET", "route": RouteOther, "status": "404",
		}); got != 1 {
			t.Fatalf("status 404 counter = %v, want 1", got)
		}
	})
}

func TestInstrumentHTTP_InFlightGauge(t *testing.T) {
	m := newTestMetrics(t)
	var seen float64
	h := m.InstrumentHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = gatherValue(t, m.registry, "webhook_service_http_requests_in_flight", nil)
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/health", nil))
	if seen != 1 {
		t.Fatalf("in_flight during request = %v, want 1", seen)
	}
	after := gatherValue(t, m.registry, "webhook_service_http_requests_in_flight", nil)
	if after != 0 {
		t.Fatalf("in_flight after request = %v, want 0", after)
	}
}

func TestMetrics_RecordMethodsAndNilSafety(t *testing.T) {
	m := newTestMetrics(t)
	m.RecordWebhookAccepted()
	m.RecordWebhookAccepted()
	if got := gatherValue(t, m.registry, "webhook_service_webhook_requests_accepted_total", nil); got != 2 {
		t.Fatalf("accepted = %v, want 2", got)
	}

	for _, reason := range []string{
		ReasonUnsupportedEvent,
		ReasonInvalidBody,
		ReasonInvalidSignature,
		ReasonInvalidPayload,
		ReasonQueueUnavailable,
	} {
		before := gatherValue(t, m.registry, "webhook_service_webhook_requests_rejected_total", map[string]string{"reason": reason})
		m.RecordWebhookRejected(reason)
		after := gatherValue(t, m.registry, "webhook_service_webhook_requests_rejected_total", map[string]string{"reason": reason})
		if after != before+1 {
			t.Fatalf("rejected reason %q = %v, want %v", reason, after, before+1)
		}
	}

	for _, result := range []string{ResultProcessed, ResultIgnored} {
		beforeEvents := gatherValue(t, m.registry, "webhook_service_events_processed_total", map[string]string{"result": result})
		beforeHist := gatherValue(t, m.registry, "webhook_service_event_processing_duration_seconds", map[string]string{"result": result})
		m.ObserveEventProcessing(result, 25*time.Millisecond)
		afterEvents := gatherValue(t, m.registry, "webhook_service_events_processed_total", map[string]string{"result": result})
		afterHist := gatherValue(t, m.registry, "webhook_service_event_processing_duration_seconds", map[string]string{"result": result})
		if afterEvents != beforeEvents+1 {
			t.Fatalf("events processed result %q = %v, want %v", result, afterEvents, beforeEvents+1)
		}
		if afterHist != beforeHist+1 {
			t.Fatalf("histogram count result %q = %v, want %v", result, afterHist, beforeHist+1)
		}
	}

	// nil-safe методы записи не должны паниковать.
	var nilMetrics *Metrics
	nilMetrics.RecordWebhookAccepted()
	nilMetrics.RecordWebhookRejected(ReasonInvalidBody)
	nilMetrics.ObserveEventProcessing(ResultIgnored, time.Second)
	nilMetrics.RegisterQueue(func() int { return 1 }, 1, 1)
}

func TestHandler_NoSecretsInExposition(t *testing.T) {
	// В экспозицию не должны попадать произвольные пути, методы и значения заголовков.
	m := newTestMetrics(t)
	h := m.InstrumentHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	req := httptest.NewRequest("CUSTOM", "/secret-path-with-token?token=secret-value", nil)
	req.Header.Set("Authorization", "Bearer super-secret-token")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	body := scrape(t, m.Handler(), nil).Body.String()
	for _, secret := range []string{"secret-path-with-token", "secret-value", "super-secret-token", "CUSTOM"} {
		if strings.Contains(body, secret) {
			t.Errorf("exposition contains forbidden value %q", secret)
		}
	}
}
