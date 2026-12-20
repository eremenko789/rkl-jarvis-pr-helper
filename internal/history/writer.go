package history

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/example/gitea-jenkins-webhook/internal/metrics"
)

const (
	defaultWriterQueueSize = 1024
	defaultWriteTimeout    = 5 * time.Second
)

type historyMetrics interface {
	RecordHistoryWrite(stage, result string)
}

type command struct {
	stage   string
	execute func(ctx context.Context) error
}

// Writer — асинхронный писатель истории с ограниченной очередью.
type Writer struct {
	store   Store
	secrets []string
	logger  *slog.Logger
	metrics historyMetrics

	queue  chan command
	mu     sync.Mutex
	closed bool
	wg     sync.WaitGroup
}

// Option изменяет настройки писателя истории.
type Option func(*Writer)

// WithMetrics передаёт писателю экземпляр метрик.
func WithMetrics(m *metrics.Metrics) Option {
	return func(w *Writer) {
		if m != nil {
			w.metrics = m
		}
	}
}

// NewWriter создаёт писатель истории. Если logger равен nil, используется логгер по умолчанию.
func NewWriter(store Store, secrets []string, logger *slog.Logger, opts ...Option) *Writer {
	if logger == nil {
		logger = slog.Default()
	}
	w := &Writer{
		store:   store,
		secrets: append([]string(nil), secrets...),
		logger:  logger,
		queue:   make(chan command, defaultWriterQueueSize),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(w)
		}
	}
	return w
}

// Start запускает горутину-писателя.
func (w *Writer) Start() {
	w.wg.Add(1)
	go w.run()
}

func (w *Writer) run() {
	defer w.wg.Done()
	for cmd := range w.queue {
		ctx, cancel := context.WithTimeout(context.Background(), defaultWriteTimeout)
		err := cmd.execute(ctx)
		cancel()
		if err != nil {
			w.logger.Error("failed to write history record", "stage", cmd.stage, "err", err)
			w.record(cmd.stage, metrics.HistoryWriteFailed)
			continue
		}
		w.record(cmd.stage, metrics.HistoryWriteRecorded)
	}
}

func (w *Writer) record(stage, result string) {
	if w.metrics == nil {
		return
	}
	w.metrics.RecordHistoryWrite(stage, result)
}

func (w *Writer) submit(stage string, execute func(ctx context.Context) error) bool {
	cmd := command{stage: stage, execute: execute}
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		w.logger.Warn("history writer is stopped, record dropped", "stage", stage)
		w.record(stage, metrics.HistoryWriteDropped)
		return false
	}
	select {
	case w.queue <- cmd:
		w.mu.Unlock()
		return true
	default:
		w.mu.Unlock()
		w.logger.Warn("history queue is full, record dropped", "stage", stage)
		w.record(stage, metrics.HistoryWriteDropped)
		return false
	}
}

// SubmitDelivery ставит в очередь запись входящего вебхука.
func (w *Writer) SubmitDelivery(d Delivery) bool {
	sanitized := d
	SanitizeDelivery(&sanitized, w.secrets)
	return w.submit(metrics.HistoryStageWebhook, func(ctx context.Context) error {
		return w.store.InsertDelivery(ctx, sanitized)
	})
}

// SubmitOutcomeUpdate ставит в очередь исправление исхода и причины отказа вебхука.
func (w *Writer) SubmitOutcomeUpdate(id string, httpStatus int, outcome, rejectReason string) bool {
	return w.submit(metrics.HistoryStageWebhook, func(ctx context.Context) error {
		return w.store.UpdateDeliveryOutcome(ctx, id, httpStatus, outcome, rejectReason)
	})
}

// SubmitProcessing ставит в очередь завершение обработки события и результаты правил.
func (w *Writer) SubmitProcessing(deliveryID, processingStatus, ignoredReason string, duration time.Duration, completedAt time.Time, checks []CheckResult, triggers []TriggerResult) bool {
	sanitizedChecks := make([]CheckResult, len(checks))
	for i := range checks {
		sanitizedChecks[i] = checks[i]
		SanitizeCheckResult(&sanitizedChecks[i], w.secrets)
	}
	sanitizedTriggers := make([]TriggerResult, len(triggers))
	for i := range triggers {
		sanitizedTriggers[i] = triggers[i]
		SanitizeTriggerResult(&sanitizedTriggers[i], w.secrets)
	}
	return w.submit(metrics.HistoryStageProcessing, func(ctx context.Context) error {
		if err := w.store.CompleteDelivery(ctx, deliveryID, processingStatus, ignoredReason, duration.Milliseconds(), completedAt); err != nil {
			return err
		}
		for _, result := range sanitizedChecks {
			if err := w.store.InsertCheckResult(ctx, result); err != nil {
				return err
			}
		}
		for _, result := range sanitizedTriggers {
			if err := w.store.InsertTriggerResult(ctx, result); err != nil {
				return err
			}
		}
		return nil
	})
}

// SubmitAutomergeRun ставит в очередь запись выполнения правила автомерджа.
// Ошибка записи не прерывает выполнение; запись отбрасывается при заполненной очереди.
func (w *Writer) SubmitAutomergeRun(run AutomergeRun) bool {
	store, ok := w.store.(AutomergeRunStore)
	if !ok {
		w.logger.Warn("history store does not support automerge runs, record dropped", "repository", run.Repository)
		w.record(metrics.HistoryStageAutomerge, metrics.HistoryWriteDropped)
		return false
	}
	sanitized := run
	SanitizeAutomergeRun(&sanitized, w.secrets)
	return w.submit(metrics.HistoryStageAutomerge, func(ctx context.Context) error {
		return store.InsertAutomergeRun(ctx, sanitized)
	})
}

// Stop перестаёт принимать записи, закрывает очередь и ждёт дренажа в пределах timeout.
func (w *Writer) Stop(timeout time.Duration) {
	w.mu.Lock()
	if !w.closed {
		w.closed = true
		close(w.queue)
	}
	w.mu.Unlock()

	done := make(chan struct{})
	go func() {
		w.wg.Wait()
		close(done)
	}()
	if timeout <= 0 {
		<-done
		return
	}
	select {
	case <-done:
	case <-time.After(timeout):
		w.logger.Warn("history writer drain timed out", "timeout", timeout)
	}
}
