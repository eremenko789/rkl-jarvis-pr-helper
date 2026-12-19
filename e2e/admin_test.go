//go:build e2e

package e2e

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

type adminWebClient struct {
	baseURL string
	http    *http.Client
}

func newAdminWebClient(env e2eEnv) *adminWebClient {
	jar, _ := cookiejar.New(nil)
	return &adminWebClient{
		baseURL: env.AdminURL,
		http:    &http.Client{Timeout: 20 * time.Second, Jar: jar},
	}
}

func (c *adminWebClient) get(path string) (int, string, error) {
	resp, err := c.http.Get(c.baseURL + path)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(data), err
}

func (c *adminWebClient) postForm(path string, vals url.Values) (int, string, error) {
	resp, err := c.http.PostForm(c.baseURL+path, vals)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(data), err
}

func htmlInputValue(body, name string) string {
	re := regexp.MustCompile(`name="` + regexp.QuoteMeta(name) + `" value="([^"]*)"`)
	m := re.FindStringSubmatch(body)
	if len(m) < 2 {
		return ""
	}
	return m[1]
}

func backupNamesFromHTML(body string) []string {
	re := regexp.MustCompile(`config-[A-Za-z0-9._-]+\.yaml`)
	matches := re.FindAllString(body, -1)
	seen := map[string]bool{}
	result := make([]string, 0, len(matches))
	for _, m := range matches {
		if !seen[m] {
			seen[m] = true
			result = append(result, m)
		}
	}
	return result
}

func historyIDFromHTML(body string) string {
	re := regexp.MustCompile(`/history/([0-9a-fA-F-]{36})`)
	m := re.FindStringSubmatch(body)
	if len(m) < 2 {
		return ""
	}
	return m[1]
}

func (f *fixture) sendSignedWebhook(t *testing.T, payload []byte) (int, error) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, f.env.WebhookURL+"/webhook", bytes.NewReader(payload))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Gitea-Event", "pull_request")
	mac := hmac.New(sha256.New, []byte(f.env.WebhookSecret))
	mac.Write(payload)
	req.Header.Set("X-Gitea-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, nil
}

func waitAdminPage(client *adminWebClient, path string, timeout time.Duration, pred func(string) bool) (string, error) {
	var lastBody string
	var lastCode int
	var lastErr error
	err := waitFor(timeout, "admin page "+path, func() (bool, error) {
		code, body, err := client.get(path)
		if err != nil {
			lastErr = err
			return false, nil
		}
		lastCode, lastBody, lastErr = code, body, nil
		if code != http.StatusOK {
			return false, fmt.Errorf("status %d", code)
		}
		return pred(body), nil
	})
	if err != nil {
		return lastBody, fmt.Errorf("%w (last status=%d body=%s err=%v)", err, lastCode, truncateForError([]byte(lastBody)), lastErr)
	}
	return lastBody, nil
}

func TestE2E_AdminPanelHistoryStatisticsCatalogAndRollback(t *testing.T) {
	fx := mustFixture(t)
	sc := newScenario(
		"admin-panel",
		"Веб-панель администрирования: вход и маскирование секретов, CSRF, история принятых и отклонённых вебхуков с маскированием подписи, статистика по организациям и репозиториям, синхронизация каталога Gitea и добавление отсутствующего репозитория, изменение/отключение правила с горячим применением, бэкап и откат конфигурации, новые метрики.",
	)
	t.Cleanup(func() { sc.finish(t) })
	env := fx.env
	sc.requireNoError(t, "панель администрирования доступна", waitHTTP(env.AdminURL+"/login", webhookHealthTimeout))

	client := newAdminWebClient(env)
	// Wrong credentials are rejected without secrets in body.
	bad := newAdminWebClient(env)
	badCode, badBody, err := bad.postForm("/login", url.Values{"username": {env.AdminUser}, "password": {"wrong-password"}})
	sc.requireNoError(t, "POST /login с неверным паролем", err)
	sc.check(t, "неверный вход возвращает 401", badCode == http.StatusUnauthorized, "401", fmt.Sprintf("%d", badCode))
	sc.check(t, "сообщение об ошибке входа не раскрывает пароль",
		!strings.Contains(badBody, "wrong-password") && strings.Contains(badBody, "Неверный логин или пароль"),
		"общее сообщение без пароля", truncateForError([]byte(badBody)))

	// Valid login opens config page with masked secrets.
	loginVals := url.Values{"username": {env.AdminUser}, "password": {env.AdminPassword}}
	code, body, err := client.postForm("/login", loginVals)
	sc.requireNoError(t, "вход в панель", err)
	sc.check(t, "вход в панель: 200 и страница конфигурации", code == http.StatusOK && strings.Contains(body, "Текущая конфигурация"),
		"200 и страница конфигурации", fmt.Sprintf("status=%d", code))
	sc.check(t, "страница конфигурации маскирует секреты",
		strings.Contains(body, "********") && !strings.Contains(body, env.WebhookSecret) && !strings.Contains(body, env.MetricsToken),
		"секреты замаскированы", "проверено отсутствие открытых секретов")

	csrf := htmlInputValue(body, "_csrf")
	sc.check(t, "страница содержит CSRF-токен", len(csrf) >= 32, "случайный токен", fmt.Sprintf("длина %d", len(csrf)))

	// CSRF required for mutating requests.
	noCSRF := newAdminWebClient(env)
	// Use same cookie jar by logging in but omitting csrf.
	_, loginBody, err := noCSRF.postForm("/login", loginVals)
	sc.requireNoError(t, "повторный вход для CSRF-проверки", err)
	_ = loginBody
	csrfCode, _, err := noCSRF.postForm("/repositories/toggle", url.Values{
		"kind": {"repository"}, "repo": {"e2e/demo"},
	})
	sc.requireNoError(t, "POST без CSRF", err)
	sc.check(t, "изменяющий запрос без CSRF отклоняется", csrfCode == http.StatusForbidden, "403", fmt.Sprintf("%d", csrfCode))

	// History: rejected webhook with masked signature header.
	rejectMarker := "reject-marker-" + uniq
	req, err := http.NewRequest(http.MethodPost, env.WebhookURL+"/webhook", strings.NewReader(`{"marker":"`+rejectMarker+`"}`))
	sc.requireNoError(t, "создать отклоняемый вебхук", err)
	req.Header.Set("X-Gitea-Event", "pull_request")
	req.Header.Set("X-Gitea-Signature", "secret-sig-value")
	resp, err := http.DefaultClient.Do(req)
	sc.requireNoError(t, "отправить отклоняемый вебхук", err)
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	sc.check(t, "вебхук с неверной подписью отклонён", resp.StatusCode == http.StatusUnauthorized, "401", fmt.Sprintf("%d", resp.StatusCode))

	var rejectedDetail string
	deadline := time.Now().Add(waitTimeout)
	for {
		histBody, histErr := waitAdminPage(client, "/history?outcome=rejected&reject_reason=invalid_signature", waitTimeout, func(b string) bool {
			return historyIDFromHTML(b) != ""
		})
		if histErr == nil {
			id := historyIDFromHTML(histBody)
			detailCode, detailBody, detailErr := client.get("/history/" + id)
			if detailErr == nil && detailCode == http.StatusOK && strings.Contains(detailBody, rejectMarker) {
				rejectedDetail = detailBody
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("rejected webhook history record not found: %v", histErr)
		}
		time.Sleep(pollInterval)
	}
	sc.check(t, "история отклонённого вебхука маскирует подпись",
		strings.Contains(rejectedDetail, "invalid_signature") && strings.Contains(rejectedDetail, "[REDACTED]") &&
			!strings.Contains(rejectedDetail, "secret-sig-value"),
		"подпись замаскирована, причина invalid_signature", "проверено")

	// History: accepted webhook for unconfigured repository -> ignored with reason.
	unconfiguredRepo := "e2e/unconfigured-" + uniq
	acceptedPayload := []byte(fmt.Sprintf(`{"action":"opened","number":1,"pull_request":{"number":1,"title":"e2e","base":{"ref":"main"},"head":{"ref":"e2e","sha":"deadbeef"}},"repository":{"id":1,"name":"unconfigured-%s","full_name":"%s","html_url":""},"sender":{"id":1,"login":"e2e"}}`, uniq, unconfiguredRepo))
	delCode, err := fx.sendSignedWebhook(t, acceptedPayload)
	sc.requireNoError(t, "отправить принятый вебхук", err)
	sc.check(t, "подписанный вебхук принят", delCode == http.StatusAccepted, "202", fmt.Sprintf("%d", delCode))
	acceptedBody, err := waitAdminPage(client, "/history?repository="+url.QueryEscape(unconfiguredRepo)+"&outcome=accepted&processing_status=ignored", waitTimeout, func(b string) bool {
		return strings.Contains(b, unconfiguredRepo) && strings.Contains(b, "unconfigured_repository")
	})
	sc.requireNoError(t, "история принятого и проигнорированного вебхука", err)
	sc.check(t, "принятый вебхук записан с репозиторием и причиной игнорирования",
		strings.Contains(acceptedBody, unconfiguredRepo) && strings.Contains(acceptedBody, "unconfigured_repository"),
		"запись с репозиторием и unconfigured_repository", "найдено")
	acceptedID := historyIDFromHTML(acceptedBody)
	_, acceptedDetail, err := client.get("/history/" + acceptedID)
	sc.requireNoError(t, "детальная страница принятого вебхука", err)
	sc.check(t, "детальная запись содержит запрос и контекст события",
		strings.Contains(acceptedDetail, unconfiguredRepo) && strings.Contains(acceptedDetail, "opened") && strings.Contains(acceptedDetail, "e2e"),
		"репозиторий, действие и отправитель", "проверено")

	// Repositories/rules: record initial backups, create rule, disable it, verify hot reload.
	reposPage, err := waitAdminPage(client, "/repositories", waitTimeout, func(b string) bool { return htmlInputValue(b, "base_hash") != "" })
	sc.requireNoError(t, "страница репозиториев", err)
	baseHash := htmlInputValue(reposPage, "base_hash")
	backupsBefore, err := waitAdminPage(client, "/backups", waitTimeout, func(b string) bool { return true })
	sc.requireNoError(t, "страница бэкапов до изменений", err)
	initialBackups := map[string]bool{}
	for _, name := range backupNamesFromHTML(backupsBefore) {
		initialBackups[name] = true
	}

	newRepo := "e2e/admin-hot-" + uniq
	createCode, createBody, err := client.postForm("/repositories/new", url.Values{
		"name": {newRepo}, "base_hash": {baseHash}, "_csrf": {csrf},
	})
	sc.requireNoError(t, "создать правило репозитория через панель", err)
	sc.check(t, "правило репозитория создано через панель",
		createCode == http.StatusOK && strings.Contains(createBody, newRepo),
		"200 и репозиторий на странице", fmt.Sprintf("status=%d", createCode))

	// Refresh CSRF/base_hash from repositories page and disable the new rule.
	reposPage, err = waitAdminPage(client, "/repositories", waitTimeout, func(b string) bool { return strings.Contains(b, newRepo) })
	sc.requireNoError(t, "страница репозиториев содержит новое правило", err)
	csrf = htmlInputValue(reposPage, "_csrf")
	baseHash = htmlInputValue(reposPage, "base_hash")
	toggleCode, toggleBody, err := client.postForm("/repositories/toggle", url.Values{
		"kind": {"repository"}, "repo": {newRepo}, "base_hash": {baseHash}, "_csrf": {csrf},
	})
	sc.requireNoError(t, "отключить правило репозитория", err)
	sc.check(t, "правило отключено через панель", toggleCode == http.StatusOK && strings.Contains(toggleBody, "отключён"),
		"200 и статус отключён", fmt.Sprintf("status=%d", toggleCode))

	// Hot reload: event for disabled rule is ignored without restart.
	hotPayload := []byte(fmt.Sprintf(`{"action":"opened","number":2,"pull_request":{"number":2,"title":"hot","base":{"ref":"main"},"head":{"ref":"e2e","sha":"cafebabe"}},"repository":{"id":2,"name":"admin-hot","full_name":"%s","html_url":""},"sender":{"id":1,"login":"e2e"}}`, newRepo))
	hotCode, err := fx.sendSignedWebhook(t, hotPayload)
	sc.requireNoError(t, "отправить вебхук для отключённого правила", err)
	sc.check(t, "вебхук для отключённого правила принят", hotCode == http.StatusAccepted, "202", fmt.Sprintf("%d", hotCode))
	hotHistory, err := waitAdminPage(client, "/history?repository="+url.QueryEscape(newRepo)+"&outcome=accepted&processing_status=ignored", waitTimeout, func(b string) bool {
		return strings.Contains(b, newRepo) && strings.Contains(b, "disabled_repository")
	})
	sc.requireNoError(t, "горячее применение отключённого правила", err)
	sc.check(t, "отключённое правило применилось без перезапуска",
		strings.Contains(hotHistory, newRepo) && strings.Contains(hotHistory, "disabled_repository"),
		"ignored/disabled_repository", "найдено")

	// Backups and rollback to backup made before creating new rule.
	backupsAfter, err := waitAdminPage(client, "/backups", waitTimeout, func(b string) bool { return len(backupNamesFromHTML(b)) > 0 })
	sc.requireNoError(t, "страница бэкапов после изменений", err)
	namesAfter := backupNamesFromHTML(backupsAfter)
	rollbackBackup := ""
	for i := len(namesAfter) - 1; i >= 0; i-- {
		if !initialBackups[namesAfter[i]] {
			rollbackBackup = namesAfter[i]
			break
		}
	}
	sc.check(t, "перед изменениями создан бэкап конфигурации", rollbackBackup != "", "новый файл бэкапа", fmt.Sprintf("%v", namesAfter))
	restoreCSRF := htmlInputValue(backupsAfter, "_csrf")
	restoreHash := htmlInputValue(backupsAfter, "base_hash")
	restoreCode, restoreBody, err := client.postForm("/backups/restore", url.Values{
		"name": {rollbackBackup}, "base_hash": {restoreHash}, "_csrf": {restoreCSRF},
	})
	sc.requireNoError(t, "откатить конфигурацию из бэкапа", err)
	sc.check(t, "откат конфигурации выполнен",
		restoreCode == http.StatusOK && strings.Contains(restoreBody, "восстановлена"),
		"200 и сообщение об откате", fmt.Sprintf("status=%d", restoreCode))
	reposAfterRestore, err := waitAdminPage(client, "/repositories", waitTimeout, func(b string) bool {
		return htmlInputValue(b, "base_hash") != ""
	})
	sc.requireNoError(t, "страница репозиториев после отката", err)
	sc.check(t, "откат удалил созданное правило",
		!strings.Contains(reposAfterRestore, newRepo),
		"репозиторий отсутствует", "проверено")

	// Catalog synchronization and action to add missing repository.
	extraRepo := "e2e/catalog-" + uniq
	sc.requireNoError(t, "создать дополнительный репозиторий в Gitea", fx.gitea.ensureRepository(extraRepo))
	catalogPage, err := waitAdminPage(client, "/catalog", waitTimeout, func(b string) bool { return htmlInputValue(b, "_csrf") != "" })
	sc.requireNoError(t, "страница каталога", err)
	catalogCSRF := htmlInputValue(catalogPage, "_csrf")
	refreshCode, _, err := client.postForm("/catalog/refresh", url.Values{"_csrf": {catalogCSRF}})
	sc.requireNoError(t, "запустить ручную синхронизацию каталога", err)
	sc.check(t, "ручное обновление каталога выполнено", refreshCode == http.StatusOK, "200", fmt.Sprintf("%d", refreshCode))
	catalogPage, err = waitAdminPage(client, "/catalog", waitTimeout, func(b string) bool {
		return strings.Contains(b, extraRepo) && strings.Contains(b, "Добавить правило") && strings.Contains(b, "e2e/demo")
	})
	sc.requireNoError(t, "каталог содержит организации и репозитории Gitea", err)
	sc.check(t, "каталог показывает репозиторий без правила и действие добавления",
		strings.Contains(catalogPage, extraRepo) && strings.Contains(catalogPage, "Добавить правило") && strings.Contains(catalogPage, "правило настроено"),
		"репозитории из кэша и действие добавления", "найдено")
	_, addPage, err := client.get("/repositories/new?name=" + url.QueryEscape(extraRepo))
	sc.requireNoError(t, "форма правила для репозитория из каталога", err)
	sc.check(t, "форма добавления отсутствующего репозитория предзаполнена",
		strings.Contains(addPage, `value="`+extraRepo+`"`),
		"предзаполненное имя", "проверено")

	// Statistics grouped by organization and repository.
	statsBody, err := waitAdminPage(client, "/statistics?period=24h&organization=e2e", waitTimeout, func(b string) bool {
		return strings.Contains(b, unconfiguredRepo)
	})
	sc.requireNoError(t, "страница статистики", err)
	sc.check(t, "статистика сгруппирована по организации и репозиторию",
		strings.Contains(statsBody, "Статистика") && strings.Contains(statsBody, unconfiguredRepo) && strings.Contains(statsBody, "Длительность обработки"),
		"репозиторий и показатели статистики", "найдено")

	// New metrics families are exported.
	metricsReq, _ := http.NewRequest(http.MethodGet, env.WebhookURL+"/metrics", nil)
	metricsReq.Header.Set("Authorization", "Bearer "+env.MetricsToken)
	metricsResp, err := http.DefaultClient.Do(metricsReq)
	sc.requireNoError(t, "GET /metrics с токеном", err)
	metricsBody, _ := io.ReadAll(metricsResp.Body)
	metricsResp.Body.Close()
	metricsText := string(metricsBody)
	for _, metricName := range []string{
		"webhook_service_history_writes_total",
		"webhook_service_config_reloads_total",
		"webhook_service_gitea_sync_total",
		"webhook_service_gitea_sync_duration_seconds",
	} {
		sc.check(t, "метрика "+metricName+" экспортируется", strings.Contains(metricsText, metricName),
			"серия "+metricName, "проверено")
	}
}
