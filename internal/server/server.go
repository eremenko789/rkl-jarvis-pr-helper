// Package server предоставляет HTTP-сервер для приема вебхуков от Gitea.
package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/example/gitea-jenkins-webhook/internal/config"
	"github.com/example/gitea-jenkins-webhook/internal/history"
	"github.com/example/gitea-jenkins-webhook/internal/metrics"
	"github.com/example/gitea-jenkins-webhook/internal/processor"
	"github.com/example/gitea-jenkins-webhook/pkg/webhook"
)

const (
	headerEvent     = "X-Gitea-Event"     // HTTP-заголовок с типом события Gitea
	headerSignature = "X-Gitea-Signature" // HTTP-заголовок с подписью вебхука
)

// Option изменяет настройки создаваемого сервера.
type Option func(*Server)

// WithMetrics передаёт серверу общий экземпляр метрик. При nil или отсутствии
// опции сервер создаёт собственный экземпляр.
func WithMetrics(m *metrics.Metrics) Option {
	return func(s *Server) {
		s.metrics = m
	}
}

// HistoryRecorder сохраняет входящие вебхуки и исправления их исхода.
type HistoryRecorder interface {
	SubmitDelivery(history.Delivery) bool
	SubmitOutcomeUpdate(id string, httpStatus int, outcome, rejectReason string) bool
}

// WithHistory передаёт серверу запись входящих вебхуков в историю.
func WithHistory(h HistoryRecorder) Option {
	return func(s *Server) {
		s.history = h
	}
}

// Server представляет HTTP-сервер для обработки вебхуков от Gitea.
type Server struct {
	cfg       *config.Config
	processor *processor.Processor
	history   HistoryRecorder
	server    *http.Server
	log       *slog.Logger
	metrics   *metrics.Metrics
}

// New создает новый HTTP-сервер с указанной конфигурацией и процессором событий.
// Если logger равен nil, используется логгер по умолчанию.
// Регистрирует обработчики для /health, /webhook и /metrics.
func New(cfg *config.Config, proc *processor.Processor, logger *slog.Logger, opts ...Option) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	s := &Server{
		cfg:       cfg,
		processor: proc,
		log:       logger,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	if s.metrics == nil {
		s.metrics = metrics.New(logger)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", s.handleHealth)
	mux.HandleFunc("POST /webhook", s.handleWebhook)
	mux.HandleFunc("GET /metrics", s.handleMetrics)

	s.server = &http.Server{
		Addr:              cfg.Server.ListenAddr,
		Handler:           s.metrics.InstrumentHTTP(mux),
		ReadHeaderTimeout: 5 * time.Second,
	}
	return s
}

// Run запускает HTTP-сервер и обрабатывает сигналы завершения для корректного завершения работы.
// Запускает процессор перед стартом сервера и останавливает его при завершении.
// Возвращает ошибку, если произошла ошибка при запуске или завершении сервера.
func (s *Server) Run(ctx context.Context) error {
	s.log.Info("starting processor")
	s.processor.Start()
	defer func() {
		s.log.Info("stopping processor")
		s.processor.Stop()
	}()

	errCh := make(chan error, 1)
	go func() {
		s.log.Info("starting HTTP server", "addr", s.server.Addr)
		if err := s.server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			s.log.Error("HTTP server error", "err", err)
			errCh <- err
		}
	}()

	select {
	case <-ctx.Done():
		s.log.Info("shutting down HTTP server", "reason", ctx.Err())
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := s.server.Shutdown(shutdownCtx); err != nil {
			s.log.Error("server shutdown error", "err", err)
			return fmt.Errorf("server shutdown: %w", err)
		}
		s.log.Info("HTTP server shut down successfully")
		return nil
	case err := <-errCh:
		return err
	}
}

// handleHealth обрабатывает запросы проверки здоровья сервиса (GET /health).
// Всегда возвращает статус 200 OK с телом "ok".
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	s.log.Debug("health check request",
		"method", r.Method,
		"remote_addr", r.RemoteAddr,
		"user_agent", r.UserAgent())
	s.log.Debug("health check request headers", "headers", r.Header)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
	s.log.Debug("health check response sent", "status", http.StatusOK)
}

// handleWebhook обрабатывает вебхуки от Gitea (POST /webhook).
// Проверяет тип события, валидирует подпись (если настроен секрет),
// декодирует payload и добавляет событие в очередь обработки.
func (s *Server) handleWebhook(w http.ResponseWriter, r *http.Request) {
	s.log.Info("webhook request received",
		"method", r.Method,
		"remote_addr", r.RemoteAddr,
		"user_agent", r.UserAgent())
	s.log.Debug("webhook request headers", "headers", r.Header)

	event := r.Header.Get(headerEvent)
	delivery := history.Delivery{
		ID:             newDeliveryID(),
		ReceivedAt:     time.Now().UTC(),
		EventHeader:    event,
		RemoteAddr:     r.RemoteAddr,
		RequestHeaders: flattenRequestHeaders(r.Header),
	}
	submitRejected := func(status int, reason string) {
		if s.history == nil {
			return
		}
		rejected := delivery
		rejected.HTTPStatus = status
		rejected.Outcome = history.OutcomeRejected
		rejected.RejectReason = reason
		s.history.SubmitDelivery(rejected)
	}
	s.log.Debug("webhook event type", "event", event)
	if event != "pull_request" && event != "push" {
		s.log.Info("unsupported gitea event", "event", event)
		s.metrics.RecordWebhookRejected(metrics.ReasonUnsupportedEvent)
		submitRejected(http.StatusBadRequest, history.RejectReasonUnsupportedEvent)
		http.Error(w, "unsupported event", http.StatusBadRequest)
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		s.log.Error("read webhook body", "err", err)
		s.metrics.RecordWebhookRejected(metrics.ReasonInvalidBody)
		submitRejected(http.StatusBadRequest, history.RejectReasonInvalidBody)
		http.Error(w, "failed to read body", http.StatusBadRequest)
		return
	}
	defer r.Body.Close()
	delivery.RequestBody = string(body)

	s.log.Debug("webhook request body", "body", string(body), "size_bytes", len(body))

	if s.cfg.Server.WebhookSecret != "" {
		signature := r.Header.Get(headerSignature)
		s.log.Debug("verifying webhook signature", "signature_header", signature)
		if err := verifySignature(body, signature, s.cfg.Server.WebhookSecret); err != nil {
			s.log.Warn("invalid webhook signature", "err", err)
			s.metrics.RecordWebhookRejected(metrics.ReasonInvalidSignature)
			submitRejected(http.StatusUnauthorized, history.RejectReasonInvalidSignature)
			http.Error(w, "invalid signature", http.StatusUnauthorized)
			return
		}
		s.log.Debug("webhook signature verified successfully")
	} else {
		s.log.Debug("webhook secret not configured, skipping signature verification")
	}

	var (
		queueEvent  webhook.Event
		repoFull    string
		prNumber    int64
		action      string
		senderLogin string
	)
	switch event {
	case "pull_request":
		var prEvent webhook.PullRequestEvent
		if err := json.NewDecoder(bytes.NewReader(body)).Decode(&prEvent); err != nil {
			s.log.Error("decode webhook payload", "err", err)
			s.metrics.RecordWebhookRejected(metrics.ReasonInvalidPayload)
			submitRejected(http.StatusBadRequest, history.RejectReasonInvalidPayload)
			http.Error(w, "invalid payload", http.StatusBadRequest)
			return
		}
		prEvent.Timestamp = time.Now()
		prEvent.DeliveryID = delivery.ID
		delivery.Repository = prEvent.Repository.FullName
		delivery.Organization = organizationFromFullName(prEvent.Repository.FullName)
		delivery.Action = prEvent.Action
		delivery.PRNumber = effectivePullRequestNumber(prEvent)
		delivery.Sender = prEvent.Sender.Login
		repoFull = prEvent.Repository.FullName
		prNumber = prEvent.PullRequest.Number
		action = prEvent.Action
		senderLogin = prEvent.Sender.Login
		queueEvent = webhook.NewPullRequestEvent(prEvent)
		s.log.Debug("webhook event details", "event", prEvent, "timestamp", prEvent.Timestamp)
	case "push":
		var pushEvent webhook.PushEvent
		if err := json.NewDecoder(bytes.NewReader(body)).Decode(&pushEvent); err != nil {
			s.log.Error("decode webhook push payload", "err", err)
			s.metrics.RecordWebhookRejected(metrics.ReasonInvalidPayload)
			submitRejected(http.StatusBadRequest, history.RejectReasonInvalidPayload)
			http.Error(w, "invalid payload", http.StatusBadRequest)
			return
		}
		pushEvent.Timestamp = time.Now()
		pushEvent.DeliveryID = delivery.ID
		delivery.Repository = pushEvent.Repository.FullName
		delivery.Organization = organizationFromFullName(pushEvent.Repository.FullName)
		delivery.Action = "push"
		delivery.PRNumber = 0
		delivery.Sender = pushEvent.Sender.Login
		repoFull = pushEvent.Repository.FullName
		prNumber = 0
		action = "push"
		senderLogin = pushEvent.Sender.Login
		queueEvent = webhook.NewPushEvent(pushEvent)
		s.log.Debug("webhook push event details", "event", pushEvent, "timestamp", pushEvent.Timestamp)
	}

	s.log.Info("webhook payload decoded",
		"action", action,
		"repo", repoFull,
		"pr_number", prNumber,
		"sender", senderLogin)

	delivery.HTTPStatus = http.StatusAccepted
	delivery.Outcome = history.OutcomeAccepted
	submitted := false
	if s.history != nil {
		submitted = s.history.SubmitDelivery(delivery)
	}

	if err := s.processor.Enqueue(queueEvent); err != nil {
		s.log.Error("enqueue event", "err", err)
		if submitted && s.history != nil {
			s.history.SubmitOutcomeUpdate(delivery.ID, http.StatusServiceUnavailable, history.OutcomeRejected, history.RejectReasonQueueUnavailable)
		}
		s.metrics.RecordWebhookRejected(metrics.ReasonQueueUnavailable)
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}

	s.log.Info("webhook event enqueued successfully",
		"repo", repoFull,
		"pr_number", prNumber)
	s.metrics.RecordWebhookAccepted()
	w.WriteHeader(http.StatusAccepted)
	s.log.Debug("webhook response sent", "status", http.StatusAccepted)
}

var deliveryFallbackCounter atomic.Uint64

func newDeliveryID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		n := deliveryFallbackCounter.Add(1)
		binary.BigEndian.PutUint64(b[:8], uint64(time.Now().UnixNano()))
		binary.BigEndian.PutUint64(b[8:], n)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func flattenRequestHeaders(headers http.Header) map[string]string {
	if len(headers) == 0 {
		return map[string]string{}
	}
	result := make(map[string]string, len(headers))
	for key, values := range headers {
		result[key] = strings.Join(values, ", ")
	}
	return result
}

func organizationFromFullName(fullName string) string {
	owner, _, ok := strings.Cut(fullName, "/")
	if !ok {
		return ""
	}
	return owner
}

func effectivePullRequestNumber(evt webhook.PullRequestEvent) int64 {
	if evt.PullRequest.Number != 0 {
		return evt.PullRequest.Number
	}
	return evt.Number
}

// handleMetrics обрабатывает GET /metrics: при заданном metrics.auth_token
// проверяет bearer-токен за постоянное время и делегирует экспозицию обработчику метрик.
func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	expected := s.cfg.Metrics.AuthToken
	if expected != "" && !authorizeMetrics(r.Header.Get("Authorization"), expected) {
		s.log.Warn("metrics request unauthorized",
			"method", r.Method,
			"remote_addr", r.RemoteAddr)
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	s.metrics.Handler().ServeHTTP(w, r)
}

// authorizeMetrics проверяет заголовок Authorization: Bearer <token>.
// Схема Bearer сравнивается без учёта регистра, токен — за постоянное время.
func authorizeMetrics(header, expected string) bool {
	token, ok := parseBearerToken(header)
	if !ok {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(token), []byte(expected)) == 1
}

func parseBearerToken(header string) (string, bool) {
	if header == "" {
		return "", false
	}
	scheme, value, ok := strings.Cut(header, " ")
	if !ok || value == "" || strings.HasPrefix(value, " ") {
		return "", false
	}
	if !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	return value, true
}

// verifySignature проверяет подпись вебхука от Gitea.
// Сравнивает переданную подпись с вычисленной подписью на основе payload и секрета.
func verifySignature(payload []byte, signature, secret string) error {
	if signature == "" {
		return fmt.Errorf("missing signature header")
	}
	signature = normalizeSignature(signature)
	expected := computeSignature(payload, secret)
	if !hmac.Equal([]byte(signature), []byte(expected)) {
		return fmt.Errorf("signature mismatch")
	}
	return nil
}

// computeSignature вычисляет HMAC-SHA256 подпись для payload с использованием секрета.
// Возвращает подпись в виде hex-строки.
func computeSignature(payload []byte, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payload)
	return hex.EncodeToString(mac.Sum(nil))
}

// normalizeSignature нормализует подпись, удаляя префикс "sha256=" если он присутствует.
func normalizeSignature(sig string) string {
	s := strings.TrimSpace(sig)
	if strings.HasPrefix(s, "sha256=") {
		return strings.TrimPrefix(s, "sha256=")
	}
	return s
}
