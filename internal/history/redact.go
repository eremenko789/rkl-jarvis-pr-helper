package history

import (
	"net/url"
	"strings"

	"github.com/example/gitea-jenkins-webhook/internal/config"
)

// Redacted — фиксированная маска для секретных значений.
const Redacted = "[REDACTED]"

var sensitiveRequestHeaders = map[string]struct{}{
	"authorization":       {},
	"proxy-authorization": {},
	"cookie":              {},
	"set-cookie":          {},
	"x-gitea-signature":   {},
}

// CollectSecrets собирает значения секретов конфигурации и пароль администратора для маскирования.
func CollectSecrets(cfg *config.Config, adminPassword string) []string {
	if cfg == nil {
		if adminPassword == "" {
			return nil
		}
		return []string{adminPassword}
	}
	values := []string{
		cfg.Server.WebhookSecret,
		cfg.Jenkins.APIToken,
		cfg.Gitea.Token,
		cfg.Metrics.AuthToken,
		cfg.Storage.DSN,
		adminPassword,
	}
	if cfg.Storage.DSN != "" {
		if parsed, err := url.Parse(cfg.Storage.DSN); err == nil && parsed.User != nil {
			if password, ok := parsed.User.Password(); ok {
				values = append(values, password)
			}
		}
	}
	return deduplicateSecrets(values)
}

func deduplicateSecrets(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	return result
}

func maskSecrets(value string, secrets []string) string {
	if value == "" {
		return value
	}
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		value = strings.ReplaceAll(value, secret, Redacted)
	}
	return value
}

// SanitizeDelivery маскирует секреты в заголовках и теле запроса до сохранения.
func SanitizeDelivery(d *Delivery, secrets []string) {
	if d == nil {
		return
	}
	if d.RequestHeaders != nil {
		sanitized := make(map[string]string, len(d.RequestHeaders))
		for key, value := range d.RequestHeaders {
			if _, sensitive := sensitiveRequestHeaders[strings.ToLower(key)]; sensitive {
				sanitized[key] = Redacted
				continue
			}
			sanitized[key] = maskSecrets(value, secrets)
		}
		d.RequestHeaders = sanitized
	}
	d.RequestBody = maskSecrets(d.RequestBody, secrets)
}

// SanitizeCheckResult маскирует секреты в текстовых полях результата проверки.
func SanitizeCheckResult(r *CheckResult, secrets []string) {
	if r == nil {
		return
	}
	r.Context = maskSecrets(r.Context, secrets)
	r.Description = maskSecrets(r.Description, secrets)
	r.Error = maskSecrets(r.Error, secrets)
}

// SanitizeAutomergeRun маскирует секреты в текстовых полях выполнения автомерджа.
func SanitizeAutomergeRun(r *AutomergeRun, secrets []string) {
	if r == nil {
		return
	}
	r.Repository = maskSecrets(r.Repository, secrets)
	r.RuleName = maskSecrets(r.RuleName, secrets)
	r.SourceBranch = maskSecrets(r.SourceBranch, secrets)
	r.DestinationBranch = maskSecrets(r.DestinationBranch, secrets)
	r.SourceSHA = maskSecrets(r.SourceSHA, secrets)
	r.DestinationSHABefore = maskSecrets(r.DestinationSHABefore, secrets)
	r.DestinationSHAAfter = maskSecrets(r.DestinationSHAAfter, secrets)
	r.ConflictBranch = maskSecrets(r.ConflictBranch, secrets)
	r.PRURL = maskSecrets(r.PRURL, secrets)
	r.Error = maskSecrets(r.Error, secrets)
}

// SanitizeTriggerResult маскирует секреты в текстовых полях результата триггера.
func SanitizeTriggerResult(r *TriggerResult, secrets []string) {
	if r == nil {
		return
	}
	r.JobName = maskSecrets(r.JobName, secrets)
	r.JobURL = maskSecrets(r.JobURL, secrets)
	r.CommentBody = maskSecrets(r.CommentBody, secrets)
	r.Error = maskSecrets(r.Error, secrets)
}
