package admin

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/example/gitea-jenkins-webhook/internal/config"
)

const secretMask = "********"

func (s *Server) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(sessionCookieName); err == nil {
		if _, ok := s.sessions.get(cookie.Value); ok {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
	}
	data := map[string]any{"Title": "Вход в панель", "Error": ""}
	s.render(w, "login", http.StatusOK, data)
}

func (s *Server) handleLoginSubmit(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if !s.limiter.TryAcquire(ip) {
		data := map[string]any{"Title": "Вход в панель", "Error": "Слишком много попыток входа. Повторите позже."}
		s.render(w, "login", http.StatusTooManyRequests, data)
		return
	}
	if err := r.ParseForm(); err != nil {
		data := map[string]any{"Title": "Вход в панель", "Error": "Неверный логин или пароль"}
		s.render(w, "login", http.StatusUnauthorized, data)
		return
	}
	username := r.FormValue("username")
	password := r.FormValue("password")
	if !s.creds.Verify(username, password) {
		s.render(w, "login", http.StatusUnauthorized, map[string]any{"Title": "Вход в панель", "Error": "Неверный логин или пароль"})
		return
	}
	s.limiter.Reset(ip)
	token, _, err := s.sessions.create(s.creds.Username)
	if err != nil {
		s.logger.Error("failed to create admin session", "err", err)
		s.render(w, "login", http.StatusInternalServerError, map[string]any{"Title": "Вход в панель", "Error": "Не удалось создать сессию"})
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isSecureRequest(r),
		MaxAge:   int(sessionTTL.Seconds()),
	})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(sessionCookieName); err == nil {
		s.sessions.delete(cookie.Value)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isSecureRequest(r),
		MaxAge:   -1,
	})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func maskSecretValue(value string) string {
	if value == "" {
		return ""
	}
	return secretMask
}

// maskConfig возвращает копию конфигурации с замаскированными секретами.
func maskConfig(cfg *config.Config) *config.Config {
	if cfg == nil {
		return nil
	}
	masked := *cfg
	masked.Server.WebhookSecret = maskSecretValue(cfg.Server.WebhookSecret)
	masked.Jenkins.APIToken = maskSecretValue(cfg.Jenkins.APIToken)
	masked.Gitea.Token = maskSecretValue(cfg.Gitea.Token)
	masked.Metrics.AuthToken = maskSecretValue(cfg.Metrics.AuthToken)
	masked.Storage.DSN = maskSecretValue(cfg.Storage.DSN)
	return &masked
}

func (s *Server) handleConfigPage(w http.ResponseWriter, r *http.Request) {
	data := s.baseData(r, "Текущая конфигурация", "config")
	if s.currentConfig == nil {
		data["Error"] = "Конфигурация недоступна"
		s.render(w, "config", http.StatusInternalServerError, data)
		return
	}
	cfg := s.currentConfig()
	if cfg == nil {
		data["Error"] = "Конфигурация недоступна"
		s.render(w, "config", http.StatusInternalServerError, data)
		return
	}
	data["Config"] = maskConfig(cfg)
	s.render(w, "config", http.StatusOK, data)
}

func isValidationError(err error) bool {
	return errors.Is(err, ErrValidation)
}

func isConflictError(err error) bool {
	return errors.Is(err, ErrConflict)
}

func errorStatus(err error) int {
	switch {
	case isValidationError(err):
		return http.StatusBadRequest
	case isConflictError(err):
		return http.StatusConflict
	default:
		return http.StatusInternalServerError
	}
}

func redirectWithFlash(w http.ResponseWriter, r *http.Request, path, message string) {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	target := path
	if message != "" {
		target = path + sep + "flash=" + url.QueryEscape(message)
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}
