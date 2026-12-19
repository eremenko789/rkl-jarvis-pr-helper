package metrics

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type grafanaDashboard struct {
	UID    string `json:"uid"`
	Title  string `json:"title"`
	Panels []struct {
		ID      int    `json:"id"`
		Type    string `json:"type"`
		Title   string `json:"title"`
		Targets []struct {
			Expr string `json:"expr"`
		} `json:"targets"`
	} `json:"panels"`
	Templating struct {
		List []struct {
			Name  string `json:"name"`
			Type  string `json:"type"`
			Query any    `json:"query"`
		} `json:"list"`
	} `json:"templating"`
}

func TestGrafanaDashboardCoversServiceMetrics(t *testing.T) {
	path := filepath.Join("..", "..", "grafana", "dashboard.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read dashboard template %s: %v", path, err)
	}

	var dashboard grafanaDashboard
	if err := json.Unmarshal(data, &dashboard); err != nil {
		t.Fatalf("dashboard template must be valid JSON: %v", err)
	}
	if dashboard.UID == "" {
		t.Fatal("dashboard uid must not be empty")
	}
	if dashboard.Title == "" {
		t.Fatal("dashboard title must not be empty")
	}
	if len(dashboard.Panels) == 0 {
		t.Fatal("dashboard must contain panels")
	}

	hasPrometheusDatasource := false
	for _, variable := range dashboard.Templating.List {
		if variable.Type == "datasource" && strings.EqualFold(strings.TrimSpace(toString(variable.Query)), "prometheus") {
			hasPrometheusDatasource = true
			break
		}
	}
	if !hasPrometheusDatasource {
		t.Fatal("dashboard must declare a Prometheus datasource template variable")
	}

	seenIDs := make(map[int]struct{}, len(dashboard.Panels))
	nonRowPanels := 0
	var targetExprs []string
	for _, panel := range dashboard.Panels {
		if panel.ID == 0 {
			t.Errorf("panel %q has zero id", panel.Title)
		}
		if _, exists := seenIDs[panel.ID]; exists {
			t.Errorf("duplicate panel id %d", panel.ID)
		}
		seenIDs[panel.ID] = struct{}{}
		if panel.Title == "" {
			t.Errorf("panel id %d has empty title", panel.ID)
		}
		if panel.Type == "row" {
			continue
		}
		nonRowPanels++
		if len(panel.Targets) == 0 {
			t.Errorf("panel %q has no PromQL targets", panel.Title)
		}
		for _, target := range panel.Targets {
			expr := strings.TrimSpace(target.Expr)
			if expr == "" {
				t.Errorf("panel %q has empty PromQL expression", panel.Title)
				continue
			}
			targetExprs = append(targetExprs, expr)
		}
	}
	allExprs := strings.Join(targetExprs, "\n")
	if nonRowPanels < 10 {
		t.Fatalf("dashboard has %d non-row panels, want at least 10", nonRowPanels)
	}

	// Каждая метрика сервиса из реестра должна быть представлена в шаблоне.
	m := New(nil)
	m.RegisterQueue(func() int { return 0 }, 10, 4)
	families, err := m.registry.Gather()
	if err != nil {
		t.Fatalf("gather metrics: %v", err)
	}
	serviceFamilies := 0
	for _, family := range families {
		name := family.GetName()
		if !strings.HasPrefix(name, "webhook_service_") {
			continue
		}
		serviceFamilies++
		if !strings.Contains(allExprs, name) {
			t.Errorf("Grafana dashboard %s does not query service metric %s in any panel target", path, name)
		}
	}
	if serviceFamilies == 0 {
		t.Fatal("no webhook_service_* metric families gathered")
	}

	// Ключевые метки должны использоваться именно в запросах соответствующих метрик.
	expectedLabels := map[string][]string{
		"webhook_service_http_requests_total":               {"route", "status"},
		"webhook_service_http_request_duration_seconds":     {"route"},
		"webhook_service_webhook_requests_rejected_total":   {"reason"},
		"webhook_service_events_processed_total":            {"result"},
		"webhook_service_event_processing_duration_seconds": {"result"},
	}
	for metricName, labels := range expectedLabels {
		var metricExprs []string
		for _, expr := range targetExprs {
			if strings.Contains(expr, metricName) {
				metricExprs = append(metricExprs, expr)
			}
		}
		joined := strings.Join(metricExprs, "\n")
		for _, label := range labels {
			if !strings.Contains(joined, label) {
				t.Errorf("Grafana dashboard %s queries %s without label %q", path, metricName, label)
			}
		}
	}

	// Ключевые стандартные метрики Go и процесса также должны запрашиваться панелями.
	for _, name := range []string{
		"go_goroutines",
		"go_memstats_alloc_bytes",
		"process_cpu_seconds_total",
		"process_resident_memory_bytes",
		"process_open_fds",
	} {
		if !strings.Contains(allExprs, name) {
			t.Errorf("Grafana dashboard %s does not query runtime metric %s in any panel target", path, name)
		}
	}
}

func toString(v any) string {
	s, _ := v.(string)
	return s
}
