package admin

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/example/gitea-jenkins-webhook/internal/catalog"
	"github.com/example/gitea-jenkins-webhook/internal/config"
	"github.com/example/gitea-jenkins-webhook/internal/history"
	"github.com/example/gitea-jenkins-webhook/internal/metrics"
)

func parseFileConfig(t *testing.T, path string) *config.Config {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	cfg, err := config.Parse(data)
	if err != nil {
		t.Fatalf("parse config: %v\n%s", err, data)
	}
	return cfg
}

func backupCount(t *testing.T, store *ConfigStore) int {
	t.Helper()
	backups, err := store.ListBackups()
	if err != nil {
		t.Fatalf("ListBackups: %v", err)
	}
	return len(backups)
}

func TestRepositoriesRulesManagementHandlers(t *testing.T) {
	env := newAdminTestEnv(t)
	cookie, csrf := env.login("admin", "super-secret-password", nil)

	// Create repository rule from catalog-prefilled form.
	page := env.get("/repositories/new?name=org/catalog-repo", cookie)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), `value="org/catalog-repo"`) {
		t.Fatalf("new repo prefilled form: status=%d body=%s", page.Code, page.Body.String())
	}
	rec := env.post("/repositories/new", url.Values{"name": {"org/catalog-repo"}, "base_hash": {mustHash(t, env.store)}}, cookie, csrf)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("create repo status=%d body=%s", rec.Code, rec.Body.String())
	}
	cfg := parseFileConfig(t, env.path)
	if findRepositoryIndex(cfg.Repositories, "org/catalog-repo") == -1 {
		t.Fatalf("new repository not saved: %+v", cfg.Repositories)
	}
	if env.currentCfg.Repositories[len(env.currentCfg.Repositories)-1].Name != "org/catalog-repo" {
		t.Fatal("active config was not reloaded after create")
	}

	// Duplicate repository rejected without file change or backup.
	fileBefore, _ := os.ReadFile(env.path)
	backupsBefore := backupCount(t, env.store)
	dup := env.post("/repositories/new", url.Values{"name": {"org/repo"}, "base_hash": {mustHash(t, env.store)}}, cookie, csrf)
	if dup.Code != http.StatusBadRequest || !strings.Contains(dup.Body.String(), "duplicate repository name") {
		t.Fatalf("duplicate repo status=%d body=%s", dup.Code, dup.Body.String())
	}
	fileAfter, _ := os.ReadFile(env.path)
	if !bytes.Equal(fileBefore, fileAfter) || backupCount(t, env.store) != backupsBefore {
		t.Fatal("duplicate repository must not change file or backups")
	}

	// Edit check form and save.
	editPage := env.get("/repositories/checks/edit?repo=org/repo&name=check-one", cookie)
	if editPage.Code != http.StatusOK || !strings.Contains(editPage.Body.String(), "go.sum") {
		t.Fatalf("check edit form: status=%d", editPage.Code)
	}
	checkForm := url.Values{
		"repo": {"org/repo"}, "original_name": {"check-one"}, "base_hash": {mustHash(t, env.store)},
		"name": {"check-one"}, "type": {"file_blacklist"}, "enabled": {"1"},
		"context": {""}, "success_description": {""}, "failure_description": {""},
		"target_branches": {"main\nrelease/.*"}, "patterns": {"go.sum\nvendor/**"},
	}
	saved := env.post("/repositories/checks/edit", checkForm, cookie, csrf)
	if saved.Code != http.StatusSeeOther {
		t.Fatalf("save check status=%d body=%s", saved.Code, saved.Body.String())
	}
	cfg = parseFileConfig(t, env.path)
	ch := cfg.Repositories[0].Checks[0]
	if len(ch.FileBlacklist.Patterns) != 2 || len(ch.TargetBranches) != 2 {
		t.Fatalf("check not updated: %+v", ch)
	}

	// Validation error re-renders form with values and leaves file unchanged.
	fileBefore, _ = os.ReadFile(env.path)
	backupsBefore = backupCount(t, env.store)
	invalidCheck := env.post("/repositories/checks/edit", url.Values{
		"repo": {"org/repo"}, "original_name": {"check-one"}, "base_hash": {mustHash(t, env.store)},
		"name": {"check-one"}, "type": {"file_blacklist"}, "enabled": {"1"},
		"target_branches": {"main"}, "patterns": {""},
	}, cookie, csrf)
	if invalidCheck.Code != http.StatusBadRequest || !strings.Contains(invalidCheck.Body.String(), "file_blacklist.patterns") {
		t.Fatalf("invalid check status=%d body=%s", invalidCheck.Code, invalidCheck.Body.String())
	}
	if !strings.Contains(invalidCheck.Body.String(), `value="check-one"`) {
		t.Fatal("validation error form must retain entered values")
	}
	fileAfter, _ = os.ReadFile(env.path)
	if !bytes.Equal(fileBefore, fileAfter) || backupCount(t, env.store) != backupsBefore {
		t.Fatal("invalid check must not change file or backups")
	}

	// Toggle check and repository enabled flags.
	toggle := env.post("/repositories/toggle", url.Values{"kind": {"check"}, "repo": {"org/repo"}, "name": {"check-one"}, "base_hash": {mustHash(t, env.store)}}, cookie, csrf)
	if toggle.Code != http.StatusSeeOther {
		t.Fatalf("toggle check status=%d", toggle.Code)
	}
	cfg = parseFileConfig(t, env.path)
	if cfg.Repositories[0].Checks[0].IsEnabled() {
		t.Fatal("check should be disabled")
	}
	toggleRepo := env.post("/repositories/toggle", url.Values{"kind": {"repository"}, "repo": {"org/repo"}, "base_hash": {mustHash(t, env.store)}}, cookie, csrf)
	if toggleRepo.Code != http.StatusSeeOther {
		t.Fatalf("toggle repo status=%d", toggleRepo.Code)
	}
	cfg = parseFileConfig(t, env.path)
	if cfg.Repositories[0].IsEnabled() {
		t.Fatal("repository should be disabled")
	}
	// Re-enable both.
	env.post("/repositories/toggle", url.Values{"kind": {"repository"}, "repo": {"org/repo"}, "base_hash": {mustHash(t, env.store)}}, cookie, csrf)
	env.post("/repositories/toggle", url.Values{"kind": {"check"}, "repo": {"org/repo"}, "name": {"check-one"}, "base_hash": {mustHash(t, env.store)}}, cookie, csrf)
	cfg = parseFileConfig(t, env.path)
	if !cfg.Repositories[0].IsEnabled() || !cfg.Repositories[0].Checks[0].IsEnabled() {
		t.Fatal("rules should be re-enabled")
	}

	// Create trigger with multiple events.
	triggerForm := url.Values{
		"repo": {"org/repo"}, "base_hash": {mustHash(t, env.store)},
		"name": {"trigger-new"}, "type": {"jenkins_job_link"}, "enabled": {"1"},
		"events": {"opened", "closed"}, "target_branches": {"main"},
		"job_root": {""}, "job_pattern": {"^job-{{ .Number }}$"},
		"initial_delay": {"0s"}, "poll_interval": {"1s"}, "timeout": {"2s"},
		"success_comment_template": {""}, "failure_comment_template": {""},
	}
	newTriggerPage := env.get("/repositories/triggers/new?repo=org/repo", cookie)
	if newTriggerPage.Code != http.StatusOK || !strings.Contains(newTriggerPage.Body.String(), `name="events"`) {
		t.Fatalf("trigger new page: status=%d", newTriggerPage.Code)
	}
	triggerSaved := env.post("/repositories/triggers/new", triggerForm, cookie, csrf)
	if triggerSaved.Code != http.StatusSeeOther {
		t.Fatalf("save trigger status=%d body=%s", triggerSaved.Code, triggerSaved.Body.String())
	}
	cfg = parseFileConfig(t, env.path)
	if len(cfg.Repositories[0].Triggers) != 2 {
		t.Fatalf("expected 2 triggers, got %+v", cfg.Repositories[0].Triggers)
	}
	tr := cfg.Repositories[0].Triggers[1]
	if tr.Name != "trigger-new" || len(tr.Events) != 2 || tr.JenkinsJobLink == nil || tr.JenkinsJobLink.InitialDelay == nil || *tr.JenkinsJobLink.InitialDelay != 0 {
		t.Fatalf("unexpected trigger: %+v", tr)
	}

	// Invalid duration is rejected without changes.
	fileBefore, _ = os.ReadFile(env.path)
	badDuration := url.Values{
		"repo": {"org/repo"}, "base_hash": {mustHash(t, env.store)},
		"name": {"bad-trigger"}, "type": {"jenkins_job_link"}, "enabled": {"1"},
		"events": {"opened"}, "target_branches": {"main"}, "job_pattern": {"x"},
		"initial_delay": {"not-a-duration"},
	}
	badRec := env.post("/repositories/triggers/new", badDuration, cookie, csrf)
	if badRec.Code != http.StatusBadRequest || !strings.Contains(badRec.Body.String(), "длительность") {
		t.Fatalf("bad duration status=%d body=%s", badRec.Code, badRec.Body.String())
	}
	fileAfter, _ = os.ReadFile(env.path)
	if !bytes.Equal(fileBefore, fileAfter) {
		t.Fatal("bad duration must not change file")
	}

	// Edit trigger.
	editTriggerPage := env.get("/repositories/triggers/edit?repo=org/repo&name=trigger-one", cookie)
	if editTriggerPage.Code != http.StatusOK || !strings.Contains(editTriggerPage.Body.String(), "job-{{ .Number }}") {
		t.Fatalf("trigger edit page: status=%d", editTriggerPage.Code)
	}
	triggerForm.Set("original_name", "trigger-one")
	triggerForm.Set("name", "trigger-one")
	triggerForm.Set("events", "opened")
	triggerForm.Set("base_hash", mustHash(t, env.store))
	triggerEdit := env.post("/repositories/triggers/edit", triggerForm, cookie, csrf)
	if triggerEdit.Code != http.StatusSeeOther {
		t.Fatalf("edit trigger status=%d body=%s", triggerEdit.Code, triggerEdit.Body.String())
	}
	cfg = parseFileConfig(t, env.path)
	if cfg.Repositories[0].Triggers[0].Name != "trigger-one" || len(cfg.Repositories[0].Triggers[0].Events) != 1 {
		t.Fatalf("trigger not updated: %+v", cfg.Repositories[0].Triggers[0])
	}

	// Delete confirmation page and deletion of trigger/check/repository.
	confirm := env.get("/repositories/confirm-delete?kind=trigger&repo=org/repo&name=trigger-new", cookie)
	if confirm.Code != http.StatusOK || !strings.Contains(confirm.Body.String(), `/repositories/delete`) || !strings.Contains(confirm.Body.String(), "trigger-new") {
		t.Fatalf("confirm delete page: status=%d body=%s", confirm.Code, confirm.Body.String())
	}
	delTrigger := env.post("/repositories/delete", url.Values{"kind": {"trigger"}, "repo": {"org/repo"}, "name": {"trigger-new"}, "base_hash": {mustHash(t, env.store)}}, cookie, csrf)
	if delTrigger.Code != http.StatusSeeOther {
		t.Fatalf("delete trigger status=%d", delTrigger.Code)
	}
	delCheck := env.post("/repositories/delete", url.Values{"kind": {"check"}, "repo": {"org/repo"}, "name": {"check-one"}, "base_hash": {mustHash(t, env.store)}}, cookie, csrf)
	if delCheck.Code != http.StatusSeeOther {
		t.Fatalf("delete check status=%d", delCheck.Code)
	}
	cfg = parseFileConfig(t, env.path)
	if len(cfg.Repositories[0].Checks) != 0 || len(cfg.Repositories[0].Triggers) != 1 || cfg.Repositories[0].Triggers[0].Name != "trigger-one" {
		t.Fatalf("rules not deleted correctly: %+v", cfg.Repositories[0])
	}
	delTriggerOne := env.post("/repositories/delete", url.Values{"kind": {"trigger"}, "repo": {"org/repo"}, "name": {"trigger-one"}, "base_hash": {mustHash(t, env.store)}}, cookie, csrf)
	if delTriggerOne.Code != http.StatusSeeOther {
		t.Fatalf("delete trigger-one status=%d", delTriggerOne.Code)
	}
	cfg = parseFileConfig(t, env.path)
	if len(cfg.Repositories[0].Triggers) != 0 {
		t.Fatalf("trigger not deleted: %+v", cfg.Repositories[0])
	}
	missingConfirm := env.get("/repositories/confirm-delete?kind=check&repo=org/repo&name=nope", cookie)
	if missingConfirm.Code != http.StatusNotFound {
		t.Fatalf("missing rule confirm status=%d", missingConfirm.Code)
	}
	delRepo := env.post("/repositories/delete", url.Values{"kind": {"repository"}, "repo": {"org/catalog-repo"}, "base_hash": {mustHash(t, env.store)}}, cookie, csrf)
	if delRepo.Code != http.StatusSeeOther {
		t.Fatalf("delete repo status=%d", delRepo.Code)
	}
	cfg = parseFileConfig(t, env.path)
	if findRepositoryIndex(cfg.Repositories, "org/catalog-repo") != -1 {
		t.Fatal("repository not deleted")
	}

	// Conflict: external edit after opening form.
	staleHash := mustHash(t, env.store)
	external := append([]byte(testConfigYAML), []byte("\n# external\n")...)
	if err := os.WriteFile(env.path, external, 0o640); err != nil {
		t.Fatalf("external edit: %v", err)
	}
	conflict := env.post("/repositories/new", url.Values{"name": {"org/conflict"}, "base_hash": {staleHash}}, cookie, csrf)
	if conflict.Code != http.StatusConflict || !strings.Contains(conflict.Body.String(), "changed since") {
		t.Fatalf("conflict status=%d body=%s", conflict.Code, conflict.Body.String())
	}
	content, _ := os.ReadFile(env.path)
	if !bytes.Equal(content, external) {
		t.Fatal("external file change was overwritten")
	}
}

func TestCatalogPageAndRefreshHandler(t *testing.T) {
	env := newAdminTestEnv(t)
	cookie, csrf := env.login("admin", "super-secret-password", nil)
	attempt := time.Date(2026, 1, 10, 11, 0, 0, 0, time.UTC)
	success := time.Date(2026, 1, 10, 10, 0, 0, 0, time.UTC)
	env.catalog.data = &catalog.CatalogData{
		Organizations: []string{"org"},
		Repositories: []catalog.Repository{
			{FullName: "org/repo", Owner: "org", Name: "repo", HTMLURL: "https://g/org/repo"},
			{FullName: "org/new-repo", Owner: "org", Name: "new-repo", HTMLURL: "https://g/org/new-repo"},
		},
		State: catalog.SyncState{Status: catalog.StatusSuccess, LastAttemptAt: &attempt, LastSuccessAt: &success},
	}
	page := env.get("/catalog", cookie)
	if page.Code != http.StatusOK {
		t.Fatalf("catalog page status=%d", page.Code)
	}
	body := page.Body.String()
	for _, want := range []string{"org/repo", "org/new-repo", "правило настроено", "Добавить правило", "/repositories/new?name=org%2Fnew-repo", "success", "2026-01-10 10:00:00 UTC"} {
		if !strings.Contains(body, want) {
			t.Fatalf("catalog page missing %q", want)
		}
	}
	if env.catalog.calls != 1 {
		t.Fatalf("expected catalog page to read cache once, calls=%d", env.catalog.calls)
	}
	refresh := env.post("/catalog/refresh", url.Values{}, cookie, csrf)
	if refresh.Code != http.StatusSeeOther || !strings.HasPrefix(refresh.Header().Get("Location"), "/catalog") {
		t.Fatalf("catalog refresh status=%d location=%q", refresh.Code, refresh.Header().Get("Location"))
	}
	if env.syncCalls != 1 {
		t.Fatalf("expected sync trigger call, got %d", env.syncCalls)
	}

	// Error state keeps previous catalog visible.
	env.catalog.data.State.Status = catalog.StatusError
	env.catalog.data.State.Error = "access denied: status 403 Forbidden"
	errPage := env.get("/catalog", cookie)
	if errPage.Code != http.StatusOK || !strings.Contains(errPage.Body.String(), "403 Forbidden") || !strings.Contains(errPage.Body.String(), "org/repo") {
		t.Fatalf("catalog error state page: status=%d body=%s", errPage.Code, errPage.Body.String())
	}
	// HTMX refresh returns partial catalog content without full layout.
	beforeSync := env.syncCalls
	partial := env.request(http.MethodPost, "/catalog/refresh", url.Values{"_csrf": {csrf}}, cookie, "", "", func(req *http.Request) {
		req.Header.Set("HX-Request", "true")
	})
	if partial.Code != http.StatusOK {
		t.Fatalf("htmx catalog refresh status=%d body=%s", partial.Code, partial.Body.String())
	}
	if env.syncCalls != beforeSync+1 {
		t.Fatalf("htmx refresh must trigger sync, calls=%d", env.syncCalls)
	}
	if strings.Contains(partial.Body.String(), "<html") || !strings.Contains(partial.Body.String(), "org/repo") || !strings.Contains(partial.Body.String(), "<h2>Каталог") {
		t.Fatalf("htmx partial response must contain catalog content without layout: %s", partial.Body.String())
	}
	if !strings.Contains(partial.Body.String(), "Синхронизация каталога запущена") || !strings.Contains(partial.Body.String(), `hx-get="/catalog?poll=1`) {
		t.Fatalf("htmx refresh must show notice and polling hook: %s", partial.Body.String())
	}
	// Polling returns content and stops once sync attempt time changes.
	since := (env.catalog.data.State.LastAttemptAt).UTC().Format(time.RFC3339Nano)
	poll := env.request(http.MethodGet, "/catalog?poll=1&since="+url.QueryEscape(since), nil, cookie, "", "", func(req *http.Request) {
		req.Header.Set("HX-Request", "true")
	})
	if poll.Code != http.StatusOK || !strings.Contains(poll.Body.String(), "Синхронизация каталога выполняется") || !strings.Contains(poll.Body.String(), `hx-get="/catalog?poll=1`) {
		t.Fatalf("htmx poll while syncing status=%d body=%s", poll.Code, poll.Body.String())
	}
	newAttempt := attempt.Add(5 * time.Second)
	env.catalog.data.State.LastAttemptAt = &newAttempt
	env.catalog.data.State.Status = catalog.StatusSuccess
	env.catalog.data.Organizations = []string{"org-updated"}
	pollDone := env.request(http.MethodGet, "/catalog?poll=1&since="+url.QueryEscape(since), nil, cookie, "", "", func(req *http.Request) {
		req.Header.Set("HX-Request", "true")
	})
	if pollDone.Code != http.StatusOK || !strings.Contains(pollDone.Body.String(), "org-updated") || strings.Contains(pollDone.Body.String(), `hx-get="/catalog?poll=1`) {
		t.Fatalf("htmx poll after sync must stop and show fresh cache: status=%d body=%s", pollDone.Code, pollDone.Body.String())
	}
	// Reader error renders error page without panic and later recovers.
	env.catalog.err = errors.New("catalog db down")
	failPage := env.get("/catalog", cookie)
	if failPage.Code != http.StatusInternalServerError || !strings.Contains(failPage.Body.String(), "catalog db down") {
		t.Fatalf("catalog reader error: status=%d body=%s", failPage.Code, failPage.Body.String())
	}
	env.catalog.err = nil
	if okPage := env.get("/catalog", cookie); okPage.Code != http.StatusOK {
		t.Fatalf("catalog page must recover after error: %d", okPage.Code)
	}
}

func TestHistoryPagesHandlers(t *testing.T) {
	env := newAdminTestEnv(t)
	cookie, _ := env.login("admin", "super-secret-password", nil)
	now := time.Date(2026, 1, 10, 11, 0, 0, 0, time.UTC)
	env.history.deliveries = []history.Delivery{{
		ID: "11111111-1111-4111-8111-111111111111", ReceivedAt: now, HTTPStatus: 202, Outcome: history.OutcomeAccepted,
		Repository: "org-a/repo-1", Organization: "org-a", Action: "opened", PRNumber: 1, ProcessingStatus: history.ProcessingProcessed,
	}}
	env.history.total = 120

	list := env.get("/history?organization=org-a&repository=org%2Frepo-1&action=opened&outcome=rejected&reject_reason=invalid_signature&processing_status=ignored&ignored_reason=disabled_repository&pr_number=7&from=2026-01-01&to=2026-01-02T00%3A00&page=2", cookie)
	if list.Code != http.StatusOK {
		t.Fatalf("history list status=%d body=%s", list.Code, list.Body.String())
	}
	f := env.history.lastFilter
	if f.Organization != "org-a" || f.Repository != "org/repo-1" || f.Action != "opened" || f.Outcome != "rejected" ||
		f.RejectReason != "invalid_signature" || f.ProcessingStatus != "ignored" || f.IgnoredReason != "disabled_repository" ||
		f.PRNumber == nil || *f.PRNumber != 7 || f.From == nil || f.To == nil || f.Page != 2 || f.PageSize != 50 {
		t.Fatalf("unexpected parsed filter: %+v", f)
	}
	body := list.Body.String()
	for _, want := range []string{"11111111-1111-4111-8111-111111111111", "/history/11111111-1111-4111-8111-111111111111", "Всего записей: 120", "Предыдущая", "Следующая"} {
		if !strings.Contains(body, want) {
			t.Fatalf("history list missing %q", want)
		}
	}
	// Defaults.
	env.get("/history", cookie)
	if env.history.lastFilter.Page != 1 || env.history.lastFilter.PageSize != 50 || env.history.lastFilter.Outcome != "" {
		t.Fatalf("unexpected default filter: %+v", env.history.lastFilter)
	}
	// Invalid filters.
	callsBefore := env.history.listCalls
	badRange := env.get("/history?from=2026-01-02&to=2026-01-01", cookie)
	if badRange.Code != http.StatusBadRequest || !strings.Contains(badRange.Body.String(), "позже") {
		t.Fatalf("bad range status=%d", badRange.Code)
	}
	badPR := env.get("/history?pr_number=abc", cookie)
	if badPR.Code != http.StatusBadRequest {
		t.Fatalf("bad pr status=%d", badPR.Code)
	}
	badPage := env.get("/history?page=0", cookie)
	if badPage.Code != http.StatusBadRequest {
		t.Fatalf("bad page status=%d", badPage.Code)
	}
	if env.history.listCalls != callsBefore {
		t.Fatal("invalid filter must not query history reader")
	}

	// Detail.
	env.history.detail = &history.DeliveryDetail{
		Delivery: history.Delivery{
			ID: "11111111-1111-4111-8111-111111111111", ReceivedAt: now, HTTPStatus: 202, Outcome: history.OutcomeAccepted,
			Repository: "org-a/repo-1", Organization: "org-a", Action: "opened", PRNumber: 1, ProcessingStatus: history.ProcessingProcessed,
			RequestHeaders: map[string]string{"Authorization": history.Redacted, "Content-Type": "application/json"},
			RequestBody:    `{"title":"<b>hello</b>"}`, DurationMS: 42, Sender: "alice", EventHeader: "pull_request",
		},
		Checks:   []history.CheckResult{{Name: "check-one", Type: "file_blacklist", Context: "checks/check-one", Outcome: "error", Error: "boom", DurationMS: 5}},
		Triggers: []history.TriggerResult{{Name: "trigger-one", Type: "jenkins_job_link", Outcome: "failure", CommentBody: "failure comment", DurationMS: 7}},
	}
	detail := env.get("/history/11111111-1111-4111-8111-111111111111", cookie)
	if detail.Code != http.StatusOK {
		t.Fatalf("history detail status=%d body=%s", detail.Code, detail.Body.String())
	}
	dBody := detail.Body.String()
	for _, want := range []string{"Authorization", history.Redacted, "application/json", "check-one", "boom", "trigger-one", "failure comment", "42 мс", "alice"} {
		if !strings.Contains(dBody, want) {
			t.Fatalf("history detail missing %q", want)
		}
	}
	if strings.Contains(dBody, "<b>hello</b>") || !strings.Contains(dBody, "&lt;b&gt;hello&lt;/b&gt;") {
		t.Fatal("history body must be HTML-escaped")
	}
	if strings.Count(dBody, "<table") != strings.Count(dBody, `class="table-wrap"`) {
		t.Fatalf("all history detail tables must be wrapped in .table-wrap: tables=%d wraps=%d",
			strings.Count(dBody, "<table"), strings.Count(dBody, `class="table-wrap"`))
	}
	// Not found.
	env.history.detail = nil
	env.history.detailErr = history.ErrNotFound
	if nf := env.get("/history/missing", cookie); nf.Code != http.StatusNotFound || !strings.Contains(nf.Body.String(), "не найдена") {
		t.Fatalf("history not found status=%d body=%s", nf.Code, nf.Body.String())
	}
	// Invalid UUID is rejected as 404 without calling the reader.
	env.history.detailErr = errors.New("must not be called")
	callsBeforeDetail := env.history.detailCalls
	if invalid := env.get("/history/not-a-uuid", cookie); invalid.Code != http.StatusNotFound {
		t.Fatalf("invalid history id status=%d body=%s", invalid.Code, invalid.Body.String())
	}
	if env.history.detailCalls != callsBeforeDetail {
		t.Fatal("invalid UUID must not query history reader")
	}
	env.history.detailErr = errors.New("detail db error")
	env.history.detail = nil
	validID := "11111111-1111-4111-8111-111111111112"
	if er := env.get("/history/"+validID, cookie); er.Code != http.StatusInternalServerError || !strings.Contains(er.Body.String(), "detail db error") {
		t.Fatalf("history error status=%d body=%s", er.Code, er.Body.String())
	}
}

func TestCheckFormRendersAllTypeFieldsAndSavesConventionalDefaults(t *testing.T) {
	env := newAdminTestEnv(t)
	cookie, csrf := env.login("admin", "super-secret-password", nil)
	page := env.get("/repositories/checks/new?repo=org/repo", cookie)
	if page.Code != http.StatusOK {
		t.Fatalf("new check form status=%d", page.Code)
	}
	body := page.Body.String()
	for _, want := range []string{
		`data-check-type="file_blacklist"`,
		`data-check-type="conventional_commits"`,
		`data-check-type="open_prs"`,
		`name="patterns"`,
		`name="allowed_types"`,
		`name="skip_merge_commits" value="1" checked`,
		`name="title_patterns"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("check form missing %q", want)
		}
	}

	// Submitting conventional_commits without explicitly touching hidden fields preserves default skip_merge=true.
	rec := env.post("/repositories/checks/new", url.Values{
		"repo":               {"org/repo"},
		"base_hash":          {mustHash(t, env.store)},
		"name":               {"conv-new"},
		"type":               {"conventional_commits"},
		"enabled":            {"1"},
		"target_branches":    {"main"},
		"skip_merge_commits": {"1"},
		"allowed_types":      {""},
	}, cookie, csrf)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("save conventional check status=%d body=%s", rec.Code, rec.Body.String())
	}
	cfg := parseFileConfig(t, env.path)
	repoIdx := findRepositoryIndex(cfg.Repositories, "org/repo")
	checkIdx := findCheckIndex(cfg.Repositories[repoIdx].Checks, "conv-new")
	if checkIdx == -1 {
		t.Fatalf("conventional check not saved: %+v", cfg.Repositories[repoIdx].Checks)
	}
	conv := cfg.Repositories[repoIdx].Checks[checkIdx].ConventionalCommits
	if conv == nil || !conv.SkipMerge() || len(conv.AllowedTypes) == 0 {
		t.Fatalf("conventional check defaults lost: %+v", conv)
	}
}

func sampleStatisticsReport(from, to time.Time) *history.StatisticsReport {
	status := history.StatusCounts{
		Accepted: 5, Rejected: 2, Processed: 3, Ignored: 2,
		RejectedByReason: map[string]int64{"invalid_signature": 1, "invalid_payload": 1},
		IgnoredByReason:  map[string]int64{"disabled_repository": 1, "empty_repository": 1},
	}
	duration := history.DurationStats{HasData: true, Count: 3, AvgMS: 200, P95MS: 290, MaxMS: 300}
	actions := []history.ActionCount{{Action: "opened", Count: 4}}
	rules := []history.RuleResultCount{{Kind: "check", Name: "check-one", Type: "file_blacklist", Outcome: "success", Count: 1}}
	errs := []history.ErrorCause{{Kind: "check", Name: "check-two", Type: "file_blacklist", Error: "boom", Count: 2}}
	repo := history.RepoStatistics{
		Organization: "org-a", Repository: "org-a/repo-1", Status: status, Duration: duration,
		Actions: actions, RuleResults: rules, Errors: errs,
	}
	return &history.StatisticsReport{
		From: from, To: to,
		Totals: repo,
		Organizations: []history.OrganizationStatistics{{
			RepoStatistics: repo,
			Repositories:   []history.RepoStatistics{repo},
		}},
	}
}

func TestStatisticsPageHandlers(t *testing.T) {
	env := newAdminTestEnv(t)
	cookie, _ := env.login("admin", "super-secret-password", nil)
	env.history.report = sampleStatisticsReport(env.now.Add(-7*24*time.Hour), env.now)

	page := env.get("/statistics", cookie)
	if page.Code != http.StatusOK {
		t.Fatalf("statistics status=%d body=%s", page.Code, page.Body.String())
	}
	if env.history.lastStats.To != env.now || env.history.lastStats.From != env.now.Add(-7*24*time.Hour) {
		t.Fatalf("default 7d period mismatch: %+v", env.history.lastStats)
	}
	body := page.Body.String()
	for _, want := range []string{"org-a/repo-1", "check-one", "boom", "opened", "290.0", "300.0", "check-two"} {
		if !strings.Contains(body, want) {
			t.Fatalf("statistics page missing %q", want)
		}
	}
	if strings.Count(body, "<table") != strings.Count(body, `class="table-wrap"`) {
		t.Fatalf("all statistics tables must be wrapped in .table-wrap: tables=%d wraps=%d",
			strings.Count(body, "<table"), strings.Count(body, `class="table-wrap"`))
	}
	// 24h period.
	env.get("/statistics?period=24h", cookie)
	if env.history.lastStats.From != env.now.Add(-24*time.Hour) {
		t.Fatalf("24h period mismatch: %+v", env.history.lastStats)
	}
	// Custom range + filters.
	custom := env.get("/statistics?period=custom&from=2026-01-01T00:00&to=2026-01-02T00%3A00&organization=org-a&repository=org-a%2Frepo-1", cookie)
	if custom.Code != http.StatusOK {
		t.Fatalf("custom stats status=%d body=%s", custom.Code, custom.Body.String())
	}
	wantFrom := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	wantTo := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	if !env.history.lastStats.From.Equal(wantFrom) || !env.history.lastStats.To.Equal(wantTo) || env.history.lastStats.Organization != "org-a" || env.history.lastStats.Repository != "org-a/repo-1" {
		t.Fatalf("unexpected custom filter: %+v", env.history.lastStats)
	}
	// Validation errors without querying.
	callsBefore := env.history.statsCalls
	missing := env.get("/statistics?period=custom", cookie)
	if missing.Code != http.StatusBadRequest || !strings.Contains(missing.Body.String(), "Укажите начало и конец") {
		t.Fatalf("custom missing dates status=%d body=%s", missing.Code, missing.Body.String())
	}
	inverted := env.get("/statistics?period=custom&from=2026-01-03&to=2026-01-02", cookie)
	if inverted.Code != http.StatusBadRequest || !strings.Contains(inverted.Body.String(), "позже") {
		t.Fatalf("inverted range status=%d body=%s", inverted.Code, inverted.Body.String())
	}
	if env.history.statsCalls != callsBefore {
		t.Fatal("validation errors must not query statistics")
	}
	// Empty report.
	env.history.report = &history.StatisticsReport{From: env.now, To: env.now}
	empty := env.get("/statistics", cookie)
	if empty.Code != http.StatusOK || !strings.Contains(empty.Body.String(), "Нет данных за выбранный период") {
		t.Fatalf("empty statistics status=%d body=%s", empty.Code, empty.Body.String())
	}
	// No processed events message.
	noDuration := sampleStatisticsReport(env.now, env.now)
	noDuration.Totals.Duration = history.DurationStats{}
	for i := range noDuration.Organizations {
		noDuration.Organizations[i].Duration = history.DurationStats{}
	}
	env.history.report = noDuration
	noDurPage := env.get("/statistics", cookie)
	if !strings.Contains(noDurPage.Body.String(), "Нет обработанных событий") {
		t.Fatalf("expected no processed events message: %s", noDurPage.Body.String())
	}
	// Reader error then recovery.
	env.history.statsErr = errors.New("stats db down")
	fail := env.get("/statistics", cookie)
	if fail.Code != http.StatusInternalServerError || !strings.Contains(fail.Body.String(), "stats db down") {
		t.Fatalf("stats error status=%d body=%s", fail.Code, fail.Body.String())
	}
	env.history.statsErr = nil
	env.history.report = sampleStatisticsReport(env.now, env.now)
	if ok := env.get("/statistics", cookie); ok.Code != http.StatusOK {
		t.Fatalf("statistics must recover after error: %d", ok.Code)
	}
}

func TestBackupsPageAndRestoreHandlers(t *testing.T) {
	env := newAdminTestEnv(t)
	cookie, csrf := env.login("admin", "super-secret-password", nil)
	empty := env.get("/backups", cookie)
	if empty.Code != http.StatusOK || !strings.Contains(empty.Body.String(), "Бэкапов пока нет") {
		t.Fatalf("empty backups page: status=%d body=%s", empty.Code, empty.Body.String())
	}
	// Create a backup via change.
	rec := env.post("/repositories/new", url.Values{"name": {"org/repo-two"}, "base_hash": {mustHash(t, env.store)}}, cookie, csrf)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("create repo status=%d", rec.Code)
	}
	backups, _ := env.store.ListBackups()
	if len(backups) != 1 {
		t.Fatalf("expected one backup, got %d", len(backups))
	}
	backupName := backups[0].Name
	backupContent, _ := os.ReadFile(filepath.Join(env.store.BackupDir(), backupName))
	page := env.get("/backups", cookie)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), backupName) || !strings.Contains(page.Body.String(), `/backups/restore`) {
		t.Fatalf("backups page status=%d body=%s", page.Code, page.Body.String())
	}
	// Change current config again so restore has an effect.
	if r := env.post("/repositories/new", url.Values{"name": {"org/repo-three"}, "base_hash": {mustHash(t, env.store)}}, cookie, csrf); r.Code != http.StatusSeeOther {
		t.Fatalf("second create status=%d", r.Code)
	}
	restore := env.post("/backups/restore", url.Values{"name": {backupName}, "base_hash": {mustHash(t, env.store)}}, cookie, csrf)
	if restore.Code != http.StatusSeeOther || !strings.HasPrefix(restore.Header().Get("Location"), "/backups") {
		t.Fatalf("restore status=%d body=%s", restore.Code, restore.Body.String())
	}
	restored, _ := os.ReadFile(env.path)
	if !bytes.Equal(restored, backupContent) {
		t.Fatal("restored config differs from backup")
	}
	// Invalid backup file rejected.
	invalidName := "config-invalid.yaml"
	if err := os.WriteFile(filepath.Join(env.store.BackupDir(), invalidName), []byte("storage: {}\n"), 0o600); err != nil {
		t.Fatalf("write invalid backup: %v", err)
	}
	before, _ := os.ReadFile(env.path)
	invalid := env.post("/backups/restore", url.Values{"name": {invalidName}, "base_hash": {mustHash(t, env.store)}}, cookie, csrf)
	if invalid.Code != http.StatusBadRequest || !strings.Contains(invalid.Body.String(), "validation failed") {
		t.Fatalf("invalid backup restore status=%d body=%s", invalid.Code, invalid.Body.String())
	}
	after, _ := os.ReadFile(env.path)
	if !bytes.Equal(before, after) {
		t.Fatal("invalid backup restore must not change config")
	}
	// Unknown backup name and traversal are rejected.
	unknown := env.post("/backups/restore", url.Values{"name": {"config-missing.yaml"}, "base_hash": {mustHash(t, env.store)}}, cookie, csrf)
	if unknown.Code != http.StatusBadRequest {
		t.Fatalf("unknown backup status=%d body=%s", unknown.Code, unknown.Body.String())
	}
	traversal := env.post("/backups/restore", url.Values{"name": {"../escape.yaml"}, "base_hash": {mustHash(t, env.store)}}, cookie, csrf)
	if traversal.Code != http.StatusBadRequest {
		t.Fatalf("traversal backup status=%d body=%s", traversal.Code, traversal.Body.String())
	}
	// Conflict with stale base hash.
	stale := mustHash(t, env.store)
	if err := os.WriteFile(env.path, []byte(testConfigYAML+"# external\n"), 0o640); err != nil {
		t.Fatalf("external edit: %v", err)
	}
	conflict := env.post("/backups/restore", url.Values{"name": {backupName}, "base_hash": {stale}}, cookie, csrf)
	if conflict.Code != http.StatusConflict || !strings.Contains(conflict.Body.String(), "changed since") {
		t.Fatalf("restore conflict status=%d body=%s", conflict.Code, conflict.Body.String())
	}
}

func TestAdminRequestsExcludedFromWebhookHTTPMetrics(t *testing.T) {
	m := metrics.New(discardLogger())
	scrape := func() string {
		rec := httptest.NewRecorder()
		m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		body, _ := io.ReadAll(rec.Body)
		return string(body)
	}
	before := scrape()
	env := newAdminTestEnv(t)
	cookie, _ := env.login("admin", "super-secret-password", nil)
	env.get("/", cookie)
	env.get("/history", cookie)
	_ = env.get("/no-such-page", cookie)
	after := scrape()
	// Compare only webhook_service_http_* series.
	filter := func(text string) string {
		var b strings.Builder
		for _, line := range strings.Split(text, "\n") {
			if strings.HasPrefix(line, "webhook_service_http_") && !strings.HasPrefix(line, "#") {
				b.WriteString(line)
				b.WriteByte('\n')
			}
		}
		return b.String()
	}
	if filter(before) != filter(after) {
		t.Fatalf("admin requests changed webhook HTTP metrics:\nbefore:\n%s\nafter:\n%s", filter(before), filter(after))
	}
}
