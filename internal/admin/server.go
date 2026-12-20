package admin

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/example/gitea-jenkins-webhook/internal/catalog"
	"github.com/example/gitea-jenkins-webhook/internal/config"
	"github.com/example/gitea-jenkins-webhook/internal/history"
	"github.com/example/gitea-jenkins-webhook/internal/mirror"
)

//go:embed templates/*.html
var templateFiles embed.FS

//go:embed static/*
var staticFiles embed.FS

// HistoryReader — чтение истории и статистики для страниц панели.
type HistoryReader interface {
	ListDeliveries(ctx context.Context, filter history.DeliveryFilter) ([]history.Delivery, int64, error)
	GetDeliveryDetail(ctx context.Context, id string) (*history.DeliveryDetail, error)
	Statistics(ctx context.Context, filter history.StatsFilter) (*history.StatisticsReport, error)
}

// CatalogReader — чтение кэша каталога Gitea для страниц панели.
type CatalogReader interface {
	GetCatalog(ctx context.Context) (*catalog.CatalogData, error)
}

// AutomergeHistoryReader — чтение истории выполнений автомерджа.
type AutomergeHistoryReader interface {
	ListAutomergeRuns(ctx context.Context, filter history.AutomergeRunFilter) ([]history.AutomergeRun, int64, error)
	GetAutomergeRun(ctx context.Context, id int64) (*history.AutomergeRun, error)
}

// AutomergeRunner — постановка ручного запуска автомерджа.
type AutomergeRunner interface {
	SubmitManual(repo, ruleName string) error
}

// MirrorAdmin — операции с bare-зеркалами для страниц панели.
type MirrorAdmin interface {
	ListMirrors() ([]mirror.MirrorInfo, error)
	ListBranches(ctx context.Context, repoFullName string) ([]mirror.BranchInfo, error)
	Prune(ctx context.Context, repoFullName string) error
	Delete(ctx context.Context, repoFullName string) error
}

// ServerOption изменяет настройки сервера панели.
type ServerOption func(*Server)

// WithCredentials задаёт учётные данные администратора.
func WithCredentials(c Credentials) ServerOption {
	return func(s *Server) { s.creds = c }
}

// WithLogger задаёт логгер панели.
func WithLogger(logger *slog.Logger) ServerOption {
	return func(s *Server) {
		if logger != nil {
			s.logger = logger
		}
	}
}

// WithCurrentConfig задаёт поставщика текущей действующей конфигурации.
func WithCurrentConfig(fn func() *config.Config) ServerOption {
	return func(s *Server) { s.currentConfig = fn }
}

// WithHistoryReader задаёт источник истории и статистики.
func WithHistoryReader(reader HistoryReader) ServerOption {
	return func(s *Server) { s.history = reader }
}

// WithCatalog задаёт источник каталога и запуск синхронизации.
func WithCatalog(reader CatalogReader, trigger func()) ServerOption {
	return func(s *Server) {
		s.catalog = reader
		s.triggerSync = trigger
	}
}

// WithAutomergeHistoryReader задаёт источник истории выполнений автомерджа.
func WithAutomergeHistoryReader(reader AutomergeHistoryReader) ServerOption {
	return func(s *Server) { s.automergeHistory = reader }
}

// WithAutomergeRunner задаёт постановщик ручных запусков автомерджа.
func WithAutomergeRunner(runner AutomergeRunner) ServerOption {
	return func(s *Server) { s.automergeRunner = runner }
}

// WithMirrorAdmin задаёт менеджер зеркал для страниц панели.
func WithMirrorAdmin(m MirrorAdmin) ServerOption {
	return func(s *Server) { s.mirrors = m }
}

// WithClock задаёт источник текущего времени для страниц панели.
func WithClock(now func() time.Time) ServerOption {
	return func(s *Server) {
		if now != nil {
			s.now = now
		}
	}
}

// Server — HTTP-слушатель веб-панели администрирования.
type Server struct {
	listenAddr       string
	creds            Credentials
	store            *ConfigStore
	currentConfig    func() *config.Config
	history          HistoryReader
	catalog          CatalogReader
	triggerSync      func()
	automergeHistory AutomergeHistoryReader
	automergeRunner  AutomergeRunner
	mirrors          MirrorAdmin
	logger           *slog.Logger
	now              func() time.Time

	sessions  *sessionStore
	limiter   *loginRateLimiter
	templates map[string]*template.Template
	handler   http.Handler
}

// NewServer создаёт сервер панели. При пустом listenAddr панель отключена.
func NewServer(listenAddr string, configStore *ConfigStore, opts ...ServerOption) (*Server, error) {
	if listenAddr != "" {
		// Credentials are validated after options are applied below.
	}
	s := &Server{
		listenAddr: listenAddr,
		store:      configStore,
		logger:     slog.Default(),
		now:        time.Now,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	if listenAddr != "" {
		if s.creds.Username == "" || s.creds.Password == "" {
			return nil, errors.New("admin panel credentials are not configured")
		}
	}
	if s.logger == nil {
		s.logger = slog.Default()
	}
	if s.now == nil {
		s.now = time.Now
	}
	s.sessions = newSessionStore(sessionTTL, s.now)
	s.limiter = newLoginRateLimiter(loginMaxFailures, loginWindow, s.now)
	templates, err := parseTemplates()
	if err != nil {
		return nil, fmt.Errorf("parse admin templates: %w", err)
	}
	s.templates = templates
	s.handler = s.buildHandler()
	return s, nil
}

// Enabled сообщает, включена ли панель.
func (s *Server) Enabled() bool {
	return s != nil && s.listenAddr != ""
}

// Handler возвращает HTTP-обработчик панели (без отдельного слушателя).
func (s *Server) Handler() http.Handler {
	if s == nil {
		return http.NotFoundHandler()
	}
	return s.handler
}

// Run запускает отдельный HTTP-слушатель панели и корректно останавливает его при отмене ctx.
func (s *Server) Run(ctx context.Context) error {
	if !s.Enabled() {
		return nil
	}
	httpServer := &http.Server{
		Addr:              s.listenAddr,
		Handler:           s.handler,
		ReadHeaderTimeout: 5 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		s.logger.Info("starting admin panel HTTP server", "addr", s.listenAddr)
		if err := httpServer.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()
	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("admin server shutdown: %w", err)
		}
		return nil
	case err := <-errCh:
		return fmt.Errorf("admin server: %w", err)
	}
}

func templateFuncs() template.FuncMap {
	return template.FuncMap{
		"formatTime": func(t time.Time) string {
			if t.IsZero() {
				return "—"
			}
			return t.UTC().Format("2006-01-02 15:04:05 UTC")
		},
		"formatTimePtr": func(t *time.Time) string {
			if t == nil || t.IsZero() {
				return "—"
			}
			return t.UTC().Format("2006-01-02 15:04:05 UTC")
		},
		"formatMS": func(ms float64) string {
			if ms == 0 {
				return "0"
			}
			return fmt.Sprintf("%.1f", ms)
		},
		"join": strings.Join,
		"add":  func(a, b int) int { return a + b },
		"sub":  func(a, b int) int { return a - b },
		"derefBool": func(b *bool) bool {
			return b == nil || *b
		},
	}
}

func parseTemplates() (map[string]*template.Template, error) {
	pages := []string{
		"login.html", "config.html", "repositories.html", "repo_new.html",
		"check_form.html", "trigger_form.html", "confirm_delete.html", "catalog.html",
		"history.html", "history_detail.html", "statistics.html", "backups.html", "error.html",
		"automerge.html", "automerge_rule_form.html", "automerge_history.html",
		"automerge_history_detail.html", "automerge_mirrors.html",
	}
	result := make(map[string]*template.Template, len(pages))
	for _, page := range pages {
		tmpl, err := template.New("layout").Funcs(templateFuncs()).ParseFS(templateFiles, "templates/layout.html", "templates/"+page)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", page, err)
		}
		result[strings.TrimSuffix(page, ".html")] = tmpl
	}
	return result, nil
}

type sessionContextKey struct{}

func sessionFromContext(ctx context.Context) (session, bool) {
	sess, ok := ctx.Value(sessionContextKey{}).(session)
	return sess, ok
}

func isSecureRequest(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func isMutatingMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		return host
	}
	return r.RemoteAddr
}

func (s *Server) buildHandler() http.Handler {
	mux := http.NewServeMux()
	staticSub, err := fs.Sub(staticFiles, "static")
	if err == nil {
		staticHandler := http.StripPrefix("/static/", http.FileServer(http.FS(staticSub)))
		mux.Handle("GET /static/", staticHandler)
	}
	mux.HandleFunc("GET /login", s.handleLoginPage)
	mux.HandleFunc("POST /login", s.handleLoginSubmit)

	mux.Handle("POST /logout", s.protect(http.HandlerFunc(s.handleLogout)))
	mux.Handle("GET /{$}", s.protect(http.HandlerFunc(s.handleConfigPage)))
	mux.Handle("GET /repositories", s.protect(http.HandlerFunc(s.handleRepositoriesPage)))
	mux.Handle("GET /repositories/new", s.protect(http.HandlerFunc(s.handleNewRepositoryPage)))
	mux.Handle("POST /repositories/new", s.protect(http.HandlerFunc(s.handleNewRepositorySubmit)))
	mux.Handle("POST /repositories/toggle", s.protect(http.HandlerFunc(s.handleToggleRepository)))
	mux.Handle("GET /repositories/confirm-delete", s.protect(http.HandlerFunc(s.handleConfirmDeletePage)))
	mux.Handle("POST /repositories/delete", s.protect(http.HandlerFunc(s.handleDeleteRepository)))
	mux.Handle("GET /repositories/checks/new", s.protect(http.HandlerFunc(s.handleNewCheckPage)))
	mux.Handle("POST /repositories/checks/new", s.protect(http.HandlerFunc(s.handleSaveCheck)))
	mux.Handle("GET /repositories/checks/edit", s.protect(http.HandlerFunc(s.handleEditCheckPage)))
	mux.Handle("POST /repositories/checks/edit", s.protect(http.HandlerFunc(s.handleSaveCheck)))
	mux.Handle("GET /repositories/triggers/new", s.protect(http.HandlerFunc(s.handleNewTriggerPage)))
	mux.Handle("POST /repositories/triggers/new", s.protect(http.HandlerFunc(s.handleSaveTrigger)))
	mux.Handle("GET /repositories/triggers/edit", s.protect(http.HandlerFunc(s.handleEditTriggerPage)))
	mux.Handle("POST /repositories/triggers/edit", s.protect(http.HandlerFunc(s.handleSaveTrigger)))
	mux.Handle("GET /catalog", s.protect(http.HandlerFunc(s.handleCatalogPage)))
	mux.Handle("POST /catalog/refresh", s.protect(http.HandlerFunc(s.handleCatalogRefresh)))
	mux.Handle("GET /history", s.protect(http.HandlerFunc(s.handleHistoryPage)))
	mux.Handle("GET /history/{id}", s.protect(http.HandlerFunc(s.handleHistoryDetailPage)))
	mux.Handle("GET /statistics", s.protect(http.HandlerFunc(s.handleStatisticsPage)))
	mux.Handle("GET /backups", s.protect(http.HandlerFunc(s.handleBackupsPage)))
	mux.Handle("POST /backups/restore", s.protect(http.HandlerFunc(s.handleRestoreBackup)))
	mux.Handle("GET /automerge", s.protect(http.HandlerFunc(s.handleAutomergePage)))
	mux.Handle("GET /automerge/rules/new", s.protect(http.HandlerFunc(s.handleNewAutomergeRulePage)))
	mux.Handle("POST /automerge/rules/new", s.protect(http.HandlerFunc(s.handleSaveAutomergeRule)))
	mux.Handle("GET /automerge/rules/edit", s.protect(http.HandlerFunc(s.handleEditAutomergeRulePage)))
	mux.Handle("POST /automerge/rules/edit", s.protect(http.HandlerFunc(s.handleSaveAutomergeRule)))
	mux.Handle("POST /automerge/rules/toggle", s.protect(http.HandlerFunc(s.handleAutomergeRuleToggle)))
	mux.Handle("GET /automerge/rules/confirm-delete", s.protect(http.HandlerFunc(s.handleConfirmDeletePage)))
	mux.Handle("POST /automerge/rules/delete", s.protect(http.HandlerFunc(s.handleAutomergeRuleDelete)))
	mux.Handle("GET /automerge/history", s.protect(http.HandlerFunc(s.handleAutomergeHistoryPage)))
	mux.Handle("GET /automerge/history/{id}", s.protect(http.HandlerFunc(s.handleAutomergeHistoryDetailPage)))
	mux.Handle("GET /automerge/mirrors", s.protect(http.HandlerFunc(s.handleAutomergeMirrorsPage)))
	mux.Handle("POST /automerge/mirrors/prune", s.protect(http.HandlerFunc(s.handleAutomergeMirrorPrune)))
	mux.Handle("POST /automerge/mirrors/delete", s.protect(http.HandlerFunc(s.handleAutomergeMirrorDelete)))
	mux.Handle("POST /automerge/run", s.protect(http.HandlerFunc(s.handleAutomergeRun)))
	return s.securityHeaders(mux)
}

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) protect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(sessionCookieName)
		if err != nil {
			s.unauthorized(w, r)
			return
		}
		sess, ok := s.sessions.get(cookie.Value)
		if !ok {
			s.unauthorized(w, r)
			return
		}
		if isMutatingMethod(r.Method) {
			token := r.Header.Get("X-CSRF-Token")
			if token == "" {
				if err := r.ParseForm(); err != nil {
					http.Error(w, "forbidden", http.StatusForbidden)
					return
				}
				token = r.FormValue("_csrf")
			}
			if token == "" || !secureEqual(token, sess.CSRFToken) {
				s.logger.Warn("admin CSRF check failed", "remote_addr", r.RemoteAddr, "path", r.URL.Path)
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
		}
		ctx := context.WithValue(r.Context(), sessionContextKey{}, sess)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Server) unauthorized(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	http.Error(w, "unauthorized", http.StatusUnauthorized)
}

func (s *Server) baseData(r *http.Request, title, active string) map[string]any {
	data := map[string]any{
		"Title":  title,
		"Active": active,
		"Flash":  r.URL.Query().Get("flash"),
	}
	if sess, ok := sessionFromContext(r.Context()); ok {
		data["Username"] = sess.Username
		data["CSRFToken"] = sess.CSRFToken
	}
	return data
}

func (s *Server) render(w http.ResponseWriter, page string, status int, data map[string]any) {
	s.renderTemplate(w, page, "layout", status, data)
}

func (s *Server) renderTemplate(w http.ResponseWriter, page, templateName string, status int, data map[string]any) {
	tmpl, ok := s.templates[page]
	if !ok {
		s.logger.Error("unknown admin template", "page", page)
		http.Error(w, "template not found", http.StatusInternalServerError)
		return
	}
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, templateName, data); err != nil {
		s.logger.Error("failed to render admin page", "page", page, "template", templateName, "err", err)
		http.Error(w, "failed to render page", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

func (s *Server) renderError(w http.ResponseWriter, r *http.Request, status int, message string) {
	data := s.baseData(r, "Ошибка", "")
	data["Error"] = message
	s.render(w, "error", status, data)
}

func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	http.NotFound(w, r)
}
