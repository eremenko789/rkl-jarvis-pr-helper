// Package server предоставляет HTTP-сервер для приема вебхуков от Gitea.
package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/example/gitea-jenkins-webhook/internal/config"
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

// Server представляет HTTP-сервер для обработки вебхуков от Gitea.
type Server struct {
	cfg       *config.Config
	processor *processor.Processor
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
	s.log.Debug("webhook event type", "event", event)
	if event != "pull_request" {
		s.log.Info("unsupported gitea event", "event", event)
		s.metrics.RecordWebhookRejected(metrics.ReasonUnsupportedEvent)
		http.Error(w, "unsupported event", http.StatusBadRequest)
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		s.log.Error("read webhook body", "err", err)
		s.metrics.RecordWebhookRejected(metrics.ReasonInvalidBody)
		http.Error(w, "failed to read body", http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	s.log.Debug("webhook request body", "body", string(body), "size_bytes", len(body))

	if s.cfg.Server.WebhookSecret != "" {
		signature := r.Header.Get(headerSignature)
		s.log.Debug("verifying webhook signature", "signature_header", signature)
		if err := verifySignature(body, signature, s.cfg.Server.WebhookSecret); err != nil {
			s.log.Warn("invalid webhook signature", "err", err)
			s.metrics.RecordWebhookRejected(metrics.ReasonInvalidSignature)
			http.Error(w, "invalid signature", http.StatusUnauthorized)
			return
		}
		s.log.Debug("webhook signature verified successfully")
	} else {
		s.log.Debug("webhook secret not configured, skipping signature verification")
	}

	var prEvent webhook.PullRequestEvent
	if err := json.NewDecoder(bytes.NewReader(body)).Decode(&prEvent); err != nil {
		s.log.Error("decode webhook payload", "err", err)
		s.metrics.RecordWebhookRejected(metrics.ReasonInvalidPayload)
		http.Error(w, "invalid payload", http.StatusBadRequest)
		return
	}
	prEvent.Timestamp = time.Now()

	s.log.Info("webhook payload decoded",
		"action", prEvent.Action,
		"repo", prEvent.Repository.FullName,
		"pr_number", prEvent.PullRequest.Number,
		"sender", prEvent.Sender.Login)
	s.log.Debug("webhook event details",
		"event", prEvent,
		"timestamp", prEvent.Timestamp)

	if err := s.processor.Enqueue(prEvent); err != nil {
		s.log.Error("enqueue event", "err", err)
		s.metrics.RecordWebhookRejected(metrics.ReasonQueueUnavailable)
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}

	s.log.Info("webhook event enqueued successfully",
		"repo", prEvent.Repository.FullName,
		"pr_number", prEvent.PullRequest.Number)
	s.metrics.RecordWebhookAccepted()
	w.WriteHeader(http.StatusAccepted)
	s.log.Debug("webhook response sent", "status", http.StatusAccepted)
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
