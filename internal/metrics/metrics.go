// Package metrics предоставляет реестр метрик сервиса, экспорт в формате OpenMetrics
// и HTTP-middleware для учёта запросов.
package metrics

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
)

const (
	// RouteHealth — нормализованная метка маршрута GET /health.
	RouteHealth = "/health"
	// RouteWebhook — нормализованная метка маршрута POST /webhook.
	RouteWebhook = "/webhook"
	// RouteMetrics — нормализованная метка маршрута GET /metrics.
	RouteMetrics = "/metrics"
	// RouteOther — метка для всех остальных путей.
	RouteOther = "other"

	// MethodOther — метка для нестандартных HTTP-методов.
	MethodOther = "other"

	// ReasonUnsupportedEvent — причина отказа: неподдерживаемый тип события.
	ReasonUnsupportedEvent = "unsupported_event"
	// ReasonInvalidBody — причина отказа: ошибка чтения тела запроса.
	ReasonInvalidBody = "invalid_body"
	// ReasonInvalidSignature — причина отказа: неверная подпись вебхука.
	ReasonInvalidSignature = "invalid_signature"
	// ReasonInvalidPayload — причина отказа: некорректный JSON payload.
	ReasonInvalidPayload = "invalid_payload"
	// ReasonQueueUnavailable — причина отказа: очередь недоступна или переполнена.
	ReasonQueueUnavailable = "queue_unavailable"

	// ResultProcessed — результат обработки события репозитория из конфигурации.
	ResultProcessed = "processed"
	// ResultIgnored — результат обработки события с пустым или незарегистрированным репозиторием.
	ResultIgnored = "ignored"

	// OpenMetricsContentType — точный Content-Type экспозиции OpenMetrics 1.0.0.
	OpenMetricsContentType = "application/openmetrics-text; version=1.0.0; charset=utf-8"

	// HistoryStageWebhook — этап записи истории входящего вебхука.
	HistoryStageWebhook = "webhook"
	// HistoryStageProcessing — этап записи результатов обработки.
	HistoryStageProcessing = "processing"
	// HistoryStageAutomerge — этап записи истории выполнений автомерджа.
	HistoryStageAutomerge = "automerge"

	// HistoryWriteRecorded — запись истории успешно сохранена.
	HistoryWriteRecorded = "recorded"
	// HistoryWriteFailed — ошибка сохранения записи истории.
	HistoryWriteFailed = "failed"
	// HistoryWriteDropped — запись отброшена при переполнении очереди.
	HistoryWriteDropped = "dropped"

	// ReloadSuccess — успешная перезагрузка правил.
	ReloadSuccess = "success"
	// ReloadFailure — неуспешная перезагрузка правил.
	ReloadFailure = "failure"

	// SyncSuccess — успешная синхронизация каталога Gitea.
	SyncSuccess = "success"
	// SyncFailure — неуспешная синхронизация каталога Gitea.
	SyncFailure = "failure"

	// StageWebhook — значение метки stage для истории входящих вебхуков.
	StageWebhook = "webhook"
	// StageProcessing — значение метки stage для результатов обработки.
	StageProcessing = "processing"

	// AutomergeResultMerged — успешное слияние веток.
	AutomergeResultMerged = "merged"
	// AutomergeResultUpToDate — переносить нечего.
	AutomergeResultUpToDate = "up_to_date"
	// AutomergeResultConflictPRCreated — создана ПР-заготовка при конфликте.
	AutomergeResultConflictPRCreated = "conflict_pr_created"
	// AutomergeResultConflictPRReused — переиспользована открытая ПР-заготовка.
	AutomergeResultConflictPRReused = "conflict_pr_reused"
	// AutomergeResultError — ошибка выполнения правила.
	AutomergeResultError = "error"
)

var (
	validReasons = map[string]struct{}{
		ReasonUnsupportedEvent: {},
		ReasonInvalidBody:      {},
		ReasonInvalidSignature: {},
		ReasonInvalidPayload:   {},
		ReasonQueueUnavailable: {},
	}
	validResults = map[string]struct{}{
		ResultProcessed: {},
		ResultIgnored:   {},
	}
	validHistoryStages = map[string]struct{}{
		HistoryStageWebhook:    {},
		HistoryStageProcessing: {},
		HistoryStageAutomerge:  {},
	}
	validHistoryResults = map[string]struct{}{
		HistoryWriteRecorded: {},
		HistoryWriteFailed:   {},
		HistoryWriteDropped:  {},
	}
	validOutcomes = map[string]struct{}{
		"success": {},
		"failure": {},
	}
	validAutomergeResults = map[string]struct{}{
		AutomergeResultMerged:            {},
		AutomergeResultUpToDate:          {},
		AutomergeResultConflictPRCreated: {},
		AutomergeResultConflictPRReused:  {},
		AutomergeResultError:             {},
	}
	standardMethods = map[string]struct{}{
		http.MethodGet:     {},
		http.MethodHead:    {},
		http.MethodPost:    {},
		http.MethodPut:     {},
		http.MethodPatch:   {},
		http.MethodDelete:  {},
		http.MethodConnect: {},
		http.MethodOptions: {},
		http.MethodTrace:   {},
	}
	eventProcessingBuckets = []float64{0.01, 0.05, 0.1, 0.5, 1, 5, 10, 30, 60, 120, 300, 600, 1800}
)

// Metrics хранит изолированный реестр метрик сервиса и методы их записи.
type Metrics struct {
	logger   *slog.Logger
	registry *prometheus.Registry

	httpRequests *prometheus.CounterVec
	httpDuration *prometheus.HistogramVec
	httpInFlight prometheus.Gauge

	webhookAccepted prometheus.Counter
	webhookRejected *prometheus.CounterVec

	eventsProcessed *prometheus.CounterVec
	eventDuration   *prometheus.HistogramVec

	historyWrites *prometheus.CounterVec
	configReloads *prometheus.CounterVec
	giteaSync     *prometheus.CounterVec
	giteaSyncDur  prometheus.Histogram

	automergeRuns     *prometheus.CounterVec
	automergeDuration *prometheus.HistogramVec
	mirrorDiskUsage   prometheus.Gauge
}

// New создаёт Metrics с собственным реестром, стандартными коллекторами Go/process
// и коллекторами webhook_service_*. Nil logger заменяется логгером по умолчанию.
func New(logger *slog.Logger) *Metrics {
	if logger == nil {
		logger = slog.Default()
	}
	registry := prometheus.NewRegistry()

	m := &Metrics{
		logger:   logger,
		registry: registry,
		httpRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "webhook_service_http_requests_total",
			Help: "Total number of processed HTTP requests by method, route and status.",
		}, []string{"method", "route", "status"}),
		httpDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "webhook_service_http_request_duration_seconds",
			Help:    "Duration of processed HTTP requests in seconds by method and route.",
			Buckets: prometheus.DefBuckets,
		}, []string{"method", "route"}),
		httpInFlight: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "webhook_service_http_requests_in_flight",
			Help: "Number of HTTP requests currently being processed.",
		}),
		webhookAccepted: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "webhook_service_webhook_requests_accepted_total",
			Help: "Total number of accepted webhook requests.",
		}),
		webhookRejected: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "webhook_service_webhook_requests_rejected_total",
			Help: "Total number of rejected webhook requests by reason.",
		}, []string{"reason"}),
		eventsProcessed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "webhook_service_events_processed_total",
			Help: "Total number of processed webhook events by result.",
		}, []string{"result"}),
		eventDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "webhook_service_event_processing_duration_seconds",
			Help:    "Duration of webhook event processing in seconds by result.",
			Buckets: eventProcessingBuckets,
		}, []string{"result"}),
		historyWrites: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "webhook_service_history_writes_total",
			Help: "Total number of webhook history write attempts by stage and result.",
		}, []string{"stage", "result"}),
		configReloads: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "webhook_service_config_reloads_total",
			Help: "Total number of repository rule reload attempts by result.",
		}, []string{"result"}),
		giteaSync: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "webhook_service_gitea_sync_total",
			Help: "Total number of Gitea catalog synchronization attempts by result.",
		}, []string{"result"}),
		giteaSyncDur: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "webhook_service_gitea_sync_duration_seconds",
			Help:    "Duration of Gitea catalog synchronization attempts in seconds.",
			Buckets: prometheus.DefBuckets,
		}),
		automergeRuns: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "webhook_service_automerge_runs_total",
			Help: "Total number of automerge rule executions by result.",
		}, []string{"result"}),
		automergeDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "webhook_service_automerge_run_duration_seconds",
			Help:    "Duration of automerge rule executions in seconds by result.",
			Buckets: eventProcessingBuckets,
		}, []string{"result"}),
		mirrorDiskUsage: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "webhook_service_mirror_disk_usage_bytes",
			Help: "Total disk usage of bare repository mirrors in bytes.",
		}),
	}

	registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		m.httpRequests,
		m.httpDuration,
		m.httpInFlight,
		m.webhookAccepted,
		m.webhookRejected,
		m.eventsProcessed,
		m.eventDuration,
		m.historyWrites,
		m.configReloads,
		m.giteaSync,
		m.giteaSyncDur,
		m.automergeRuns,
		m.automergeDuration,
		m.mirrorDiskUsage,
	)

	// Инициализируем фиксированные серии, чтобы каждое семейство присутствовало в
	// экспозиции с нуля, а метки не росли от произвольных значений.
	m.httpRequests.WithLabelValues(http.MethodGet, RouteHealth, strconv.Itoa(http.StatusOK))
	m.httpDuration.WithLabelValues(http.MethodGet, RouteHealth)
	for reason := range validReasons {
		m.webhookRejected.WithLabelValues(reason)
	}
	for result := range validResults {
		m.eventsProcessed.WithLabelValues(result)
		m.eventDuration.WithLabelValues(result)
	}
	for stage := range validHistoryStages {
		for result := range validHistoryResults {
			m.historyWrites.WithLabelValues(stage, result)
		}
	}
	for result := range validOutcomes {
		m.configReloads.WithLabelValues(result)
		m.giteaSync.WithLabelValues(result)
	}
	for result := range validAutomergeResults {
		m.automergeRuns.WithLabelValues(result)
		m.automergeDuration.WithLabelValues(result)
	}

	return m
}

// RecordHistoryWrite учитывает попытку записи истории с фиксированными метками.
func (m *Metrics) RecordHistoryWrite(stage, result string) {
	if m == nil {
		return
	}
	if _, ok := validHistoryStages[stage]; !ok {
		m.logger.Warn("unknown history stage ignored", "stage", stage)
		return
	}
	if _, ok := validHistoryResults[result]; !ok {
		m.logger.Warn("unknown history result ignored", "result", result)
		return
	}
	m.historyWrites.WithLabelValues(stage, result).Inc()
}

// RecordConfigReload учитывает успешную или неуспешную перезагрузку правил.
func (m *Metrics) RecordConfigReload(result string) {
	if m == nil {
		return
	}
	if _, ok := validOutcomes[result]; !ok {
		m.logger.Warn("unknown config reload result ignored", "result", result)
		return
	}
	m.configReloads.WithLabelValues(result).Inc()
}

// ObserveGiteaSync учитывает попытку синхронизации каталога и её длительность.
func (m *Metrics) ObserveGiteaSync(result string, duration time.Duration) {
	if m == nil {
		return
	}
	if _, ok := validOutcomes[result]; !ok {
		m.logger.Warn("unknown gitea sync result ignored", "result", result)
		return
	}
	m.giteaSync.WithLabelValues(result).Inc()
	m.giteaSyncDur.Observe(duration.Seconds())
}

// ObserveAutomergeRun учитывает выполнение правила автомерджа и его длительность.
func (m *Metrics) ObserveAutomergeRun(result string, duration time.Duration) {
	if m == nil {
		return
	}
	if _, ok := validAutomergeResults[result]; !ok {
		m.logger.Warn("unknown automerge result ignored", "result", result)
		return
	}
	m.automergeRuns.WithLabelValues(result).Inc()
	m.automergeDuration.WithLabelValues(result).Observe(duration.Seconds())
}

// SetMirrorDiskUsage устанавливает суммарный размер bare-зеркал в байтах.
func (m *Metrics) SetMirrorDiskUsage(bytes int64) {
	if m == nil {
		return
	}
	if bytes < 0 {
		bytes = 0
	}
	m.mirrorDiskUsage.Set(float64(bytes))
}

// Handler возвращает обработчик экспозиции метрик в формате OpenMetrics 1.0.0.
func (m *Metrics) Handler() http.Handler {
	return newExpositionHandler(m.registry, m.logger)
}

type expositionHandler struct {
	gatherer prometheus.Gatherer
	logger   *slog.Logger
	encode   func(io.Writer, []*dto.MetricFamily) error
}

// newExpositionHandler создаёт обработчик экспозиции для заданного источника метрик.
func newExpositionHandler(gatherer prometheus.Gatherer, logger *slog.Logger) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}
	return &expositionHandler{
		gatherer: gatherer,
		logger:   logger,
		encode:   encodeOpenMetrics,
	}
}

func encodeOpenMetrics(w io.Writer, families []*dto.MetricFamily) error {
	encoder := expfmt.NewEncoder(w, expfmt.NewFormat(expfmt.TypeOpenMetrics))
	for _, family := range families {
		if err := encoder.Encode(family); err != nil {
			return err
		}
	}
	if closer, ok := encoder.(expfmt.Closer); ok {
		return closer.Close()
	}
	return nil
}

// ServeHTTP собирает и кодирует метрики; при ошибке не отдаёт частичную экспозицию.
func (h *expositionHandler) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	families, err := h.gatherer.Gather()
	if err != nil {
		h.logger.Error("failed to gather metrics", "err", err)
		http.Error(w, "failed to collect metrics", http.StatusInternalServerError)
		return
	}

	var buf bytes.Buffer
	if err := h.encode(&buf, families); err != nil {
		h.logger.Error("failed to encode metrics", "err", err)
		http.Error(w, "failed to encode metrics", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", OpenMetricsContentType)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}

// InstrumentHTTP оборачивает HTTP-обработчик учётом запросов и нормализацией меток.
func (m *Metrics) InstrumentHTTP(next http.Handler) http.Handler {
	if m == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route := normalizeRoute(r.URL.Path)
		method := normalizeMethod(r.Method)

		m.httpInFlight.Inc()
		start := time.Now()
		sw := &statusResponseWriter{ResponseWriter: w, status: http.StatusOK}
		defer func() {
			duration := time.Since(start).Seconds()
			m.httpRequests.WithLabelValues(method, route, strconv.Itoa(sw.status)).Inc()
			m.httpDuration.WithLabelValues(method, route).Observe(duration)
			m.httpInFlight.Dec()
		}()

		next.ServeHTTP(sw, r)
	})
}

type statusResponseWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (w *statusResponseWriter) WriteHeader(status int) {
	if w.wroteHeader {
		return
	}
	w.status = status
	w.wroteHeader = true
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusResponseWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.wroteHeader = true
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(p)
}

func normalizeRoute(path string) string {
	switch path {
	case RouteHealth, RouteWebhook, RouteMetrics:
		return path
	default:
		return RouteOther
	}
}

func normalizeMethod(method string) string {
	if _, ok := standardMethods[method]; ok {
		return method
	}
	return MethodOther
}

// RecordWebhookAccepted увеличивает счётчик принятых вебхуков.
func (m *Metrics) RecordWebhookAccepted() {
	if m == nil {
		return
	}
	m.webhookAccepted.Inc()
}

// RecordWebhookRejected увеличивает счётчик отклонённых вебхуков с фиксированной причиной.
func (m *Metrics) RecordWebhookRejected(reason string) {
	if m == nil {
		return
	}
	if _, ok := validReasons[reason]; !ok {
		m.logger.Warn("unknown webhook rejection reason ignored", "reason", reason)
		return
	}
	m.webhookRejected.WithLabelValues(reason).Inc()
}

// ObserveEventProcessing фиксирует результат и длительность обработки события.
func (m *Metrics) ObserveEventProcessing(result string, duration time.Duration) {
	if m == nil {
		return
	}
	if _, ok := validResults[result]; !ok {
		m.logger.Warn("unknown event processing result ignored", "result", result)
		return
	}
	m.eventsProcessed.WithLabelValues(result).Inc()
	m.eventDuration.WithLabelValues(result).Observe(duration.Seconds())
}

// RegisterQueue регистрирует gauge-метрики длины очереди, ёмкости и числа воркеров.
func (m *Metrics) RegisterQueue(length func() int, capacity, workers int) {
	if m == nil {
		return
	}
	if length == nil {
		length = func() int { return 0 }
	}
	gauges := []struct {
		name  string
		help  string
		value func() float64
	}{
		{
			name:  "webhook_service_queue_length",
			help:  "Current number of events waiting in the processing queue.",
			value: func() float64 { return float64(length()) },
		},
		{
			name:  "webhook_service_queue_capacity",
			help:  "Configured capacity of the event processing queue.",
			value: func() float64 { return float64(capacity) },
		},
		{
			name:  "webhook_service_workers",
			help:  "Configured number of event processing workers.",
			value: func() float64 { return float64(workers) },
		},
	}
	for _, g := range gauges {
		gauge := prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: g.name, Help: g.help}, g.value)
		if err := m.registry.Register(gauge); err != nil {
			m.logger.Error("failed to register queue metric", "name", g.name, "err", err)
		}
	}
}
