package admin

import (
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/example/gitea-jenkins-webhook/internal/catalog"
	"github.com/example/gitea-jenkins-webhook/internal/history"
)

func (s *Server) catalogData(r *http.Request) (map[string]any, int) {
	data := s.baseData(r, "Каталог Gitea", "catalog")
	status := http.StatusOK
	var (
		cat *catalog.CatalogData
		err error
	)
	if s.catalog != nil {
		cat, err = s.catalog.GetCatalog(r.Context())
		if err != nil {
			data["Error"] = err.Error()
			status = http.StatusInternalServerError
		}
	}
	if cat == nil {
		cat = &catalog.CatalogData{}
	}
	configured := map[string]bool{}
	if s.currentConfig != nil {
		if cfg := s.currentConfig(); cfg != nil {
			for _, rule := range cfg.Repositories {
				configured[rule.Name] = true
			}
		}
	}
	data["Catalog"] = cat
	data["Configured"] = configured
	return data, status
}

func catalogAttemptTime(data map[string]any) string {
	cat, _ := data["Catalog"].(*catalog.CatalogData)
	if cat == nil || cat.State.LastAttemptAt == nil {
		return ""
	}
	return cat.State.LastAttemptAt.UTC().Format(time.RFC3339Nano)
}

// applyCatalogPolling добавляет HTMX-опрос до изменения времени последней попытки синхронизации.
func applyCatalogPolling(data map[string]any, since string) bool {
	if catalogAttemptTime(data) != since {
		return false
	}
	q := url.Values{"poll": {"1"}, "since": {since}}
	data["PollURL"] = "/catalog?" + q.Encode()
	return true
}

func (s *Server) handleCatalogPage(w http.ResponseWriter, r *http.Request) {
	data, status := s.catalogData(r)
	if r.Header.Get("HX-Request") == "true" {
		if r.URL.Query().Get("poll") == "1" {
			if applyCatalogPolling(data, r.URL.Query().Get("since")) {
				data["Notice"] = "Синхронизация каталога выполняется…"
			}
		}
		s.renderTemplate(w, "catalog", "catalog_content", status, data)
		return
	}
	s.render(w, "catalog", status, data)
}

func (s *Server) handleCatalogRefresh(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("HX-Request") == "true" {
		before, _ := s.catalogData(r)
		since := catalogAttemptTime(before)
		if s.triggerSync != nil {
			s.triggerSync()
		}
		data, status := s.catalogData(r)
		data["Notice"] = "Синхронизация каталога запущена"
		if !applyCatalogPolling(data, since) {
			data["Notice"] = "Каталог обновлён"
		}
		s.renderTemplate(w, "catalog", "catalog_content", status, data)
		return
	}
	if s.triggerSync != nil {
		s.triggerSync()
	}
	redirectWithFlash(w, r, "/catalog", "Синхронизация каталога запущена")
}

func parseTimeQuery(value string) (time.Time, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}, nil
	}
	layouts := []string{time.RFC3339, "2006-01-02T15:04", "2006-01-02"}
	for _, layout := range layouts {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed.UTC(), nil
		}
	}
	return time.Time{}, errors.New("некорректный формат даты/времени: " + value)
}

func parseHistoryFilter(r *http.Request) (history.DeliveryFilter, error) {
	q := r.URL.Query()
	filter := history.DeliveryFilter{
		Organization:     strings.TrimSpace(q.Get("organization")),
		Repository:       strings.TrimSpace(q.Get("repository")),
		Action:           strings.TrimSpace(q.Get("action")),
		Outcome:          strings.TrimSpace(q.Get("outcome")),
		RejectReason:     strings.TrimSpace(q.Get("reject_reason")),
		ProcessingStatus: strings.TrimSpace(q.Get("processing_status")),
		IgnoredReason:    strings.TrimSpace(q.Get("ignored_reason")),
		Page:             1,
		PageSize:         50,
	}
	if pr := strings.TrimSpace(q.Get("pr_number")); pr != "" {
		n, err := strconv.ParseInt(pr, 10, 64)
		if err != nil {
			return filter, errors.New("некорректный номер pull request")
		}
		filter.PRNumber = &n
	}
	if fromRaw := strings.TrimSpace(q.Get("from")); fromRaw != "" {
		from, err := parseTimeQuery(fromRaw)
		if err != nil {
			return filter, err
		}
		filter.From = &from
	}
	if toRaw := strings.TrimSpace(q.Get("to")); toRaw != "" {
		to, err := parseTimeQuery(toRaw)
		if err != nil {
			return filter, err
		}
		filter.To = &to
	}
	if filter.From != nil && filter.To != nil && filter.From.After(*filter.To) {
		return filter, errors.New("начало диапазона позже окончания")
	}
	if pageStr := strings.TrimSpace(q.Get("page")); pageStr != "" {
		page, err := strconv.Atoi(pageStr)
		if err != nil || page < 1 {
			return filter, errors.New("некорректный номер страницы")
		}
		filter.Page = page
	}
	return filter, nil
}

func pageURL(r *http.Request, page int) string {
	q := r.URL.Query()
	q.Set("page", strconv.Itoa(page))
	return "/history?" + q.Encode()
}

func (s *Server) handleHistoryPage(w http.ResponseWriter, r *http.Request) {
	data := s.baseData(r, "История вебхуков", "history")
	filter, err := parseHistoryFilter(r)
	if err != nil {
		data["Error"] = err.Error()
		data["Filters"] = map[string]string{}
		s.render(w, "history", http.StatusBadRequest, data)
		return
	}
	if s.history == nil {
		data["Error"] = "Хранилище истории недоступно"
		data["Filters"] = map[string]string{}
		s.render(w, "history", http.StatusInternalServerError, data)
		return
	}
	deliveries, total, err := s.history.ListDeliveries(r.Context(), filter)
	if err != nil {
		data["Error"] = err.Error()
		data["Filters"] = map[string]string{}
		s.render(w, "history", http.StatusInternalServerError, data)
		return
	}
	totalPages := int((total + int64(filter.PageSize) - 1) / int64(filter.PageSize))
	if totalPages < 1 {
		totalPages = 1
	}
	q := r.URL.Query()
	data["Filters"] = map[string]string{
		"organization":      q.Get("organization"),
		"repository":        q.Get("repository"),
		"action":            q.Get("action"),
		"outcome":           q.Get("outcome"),
		"reject_reason":     q.Get("reject_reason"),
		"processing_status": q.Get("processing_status"),
		"ignored_reason":    q.Get("ignored_reason"),
		"pr_number":         q.Get("pr_number"),
		"from":              q.Get("from"),
		"to":                q.Get("to"),
	}
	data["Deliveries"] = deliveries
	data["Total"] = total
	data["Page"] = filter.Page
	data["TotalPages"] = totalPages
	if filter.Page > 1 {
		data["HasPrev"] = true
		data["PrevURL"] = pageURL(r, filter.Page-1)
	}
	if filter.Page < totalPages {
		data["HasNext"] = true
		data["NextURL"] = pageURL(r, filter.Page+1)
	}
	s.render(w, "history", http.StatusOK, data)
}

type headerView struct {
	Name  string
	Value string
}

func (s *Server) handleHistoryDetailPage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !history.IsValidUUID(id) {
		s.renderError(w, r, http.StatusNotFound, "Запись истории не найдена")
		return
	}
	if s.history == nil {
		s.renderError(w, r, http.StatusInternalServerError, "Хранилище истории недоступно")
		return
	}
	detail, err := s.history.GetDeliveryDetail(r.Context(), id)
	if err != nil {
		if errors.Is(err, history.ErrNotFound) {
			s.renderError(w, r, http.StatusNotFound, "Запись истории не найдена")
			return
		}
		s.renderError(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	headers := make([]headerView, 0, len(detail.RequestHeaders))
	for name, value := range detail.RequestHeaders {
		headers = append(headers, headerView{Name: name, Value: value})
	}
	sort.Slice(headers, func(i, j int) bool { return headers[i].Name < headers[j].Name })
	data := s.baseData(r, "Запись истории", "history")
	data["Detail"] = detail
	data["Headers"] = headers
	s.render(w, "history_detail", http.StatusOK, data)
}

func (s *Server) handleStatisticsPage(w http.ResponseWriter, r *http.Request) {
	data := s.baseData(r, "Статистика", "statistics")
	q := r.URL.Query()
	period := strings.TrimSpace(q.Get("period"))
	if period == "" {
		period = "7d"
	}
	now := s.now().UTC()
	var (
		from time.Time
		to   time.Time
	)
	validationErr := ""
	switch period {
	case "24h":
		to = now
		from = now.Add(-24 * time.Hour)
	case "7d":
		to = now
		from = now.Add(-7 * 24 * time.Hour)
	case "30d":
		to = now
		from = now.Add(-30 * 24 * time.Hour)
	case "custom":
		var err error
		fromRaw := strings.TrimSpace(q.Get("from"))
		toRaw := strings.TrimSpace(q.Get("to"))
		if fromRaw == "" || toRaw == "" {
			validationErr = "Укажите начало и конец произвольного периода"
			break
		}
		from, err = parseTimeQuery(fromRaw)
		if err != nil {
			validationErr = err.Error()
			break
		}
		to, err = parseTimeQuery(toRaw)
		if err != nil {
			validationErr = err.Error()
			break
		}
		if from.After(to) {
			validationErr = "Начало периода позже окончания"
		}
	default:
		period = "7d"
		to = now
		from = now.Add(-7 * 24 * time.Hour)
	}
	data["Period"] = period
	data["Organization"] = q.Get("organization")
	data["Repository"] = q.Get("repository")
	data["FromValue"] = q.Get("from")
	data["ToValue"] = q.Get("to")
	if validationErr != "" {
		data["Error"] = validationErr
		s.render(w, "statistics", http.StatusBadRequest, data)
		return
	}
	if s.history == nil {
		data["Error"] = "Хранилище истории недоступно"
		s.render(w, "statistics", http.StatusInternalServerError, data)
		return
	}
	report, err := s.history.Statistics(r.Context(), history.StatsFilter{
		Organization: strings.TrimSpace(q.Get("organization")),
		Repository:   strings.TrimSpace(q.Get("repository")),
		From:         from,
		To:           to,
	})
	if err != nil {
		data["Error"] = err.Error()
		s.render(w, "statistics", http.StatusInternalServerError, data)
		return
	}
	if report == nil {
		report = &history.StatisticsReport{From: from, To: to}
	}
	data["Report"] = report
	data["Empty"] = report.Totals.Status.Accepted == 0 && report.Totals.Status.Rejected == 0 && len(report.Organizations) == 0
	data["Period"] = period
	s.render(w, "statistics", http.StatusOK, data)
}

func (s *Server) handleBackupsPage(w http.ResponseWriter, r *http.Request) {
	s.renderBackups(w, r, http.StatusOK, "")
}

func (s *Server) renderBackups(w http.ResponseWriter, r *http.Request, status int, errMsg string) {
	data := s.baseData(r, "Бэкапы конфигурации", "backups")
	backups, err := s.store.ListBackups()
	if err != nil {
		data["Error"] = err.Error()
		data["Backups"] = []BackupInfo{}
		s.render(w, "backups", http.StatusInternalServerError, data)
		return
	}
	_, hash, hashErr := s.store.RulesWithHash()
	if hashErr != nil && errMsg == "" {
		errMsg = hashErr.Error()
	}
	data["Backups"] = backups
	data["BaseHash"] = hash
	data["Error"] = errMsg
	s.render(w, "backups", status, data)
}

func (s *Server) handleRestoreBackup(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.renderBackups(w, r, http.StatusBadRequest, "некорректная форма")
		return
	}
	name := r.FormValue("name")
	baseHash := r.FormValue("base_hash")
	if _, err := s.store.RestoreBackup(baseHash, name); err != nil {
		status := errorStatus(err)
		if status == http.StatusInternalServerError && !errors.Is(err, ErrConflict) {
			status = http.StatusBadRequest
		}
		s.renderBackups(w, r, status, err.Error())
		return
	}
	redirectWithFlash(w, r, "/backups", "Конфигурация восстановлена из бэкапа")
}
