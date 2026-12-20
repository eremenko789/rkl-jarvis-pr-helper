package admin

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/example/gitea-jenkins-webhook/internal/automerge"
	"github.com/example/gitea-jenkins-webhook/internal/config"
	"github.com/example/gitea-jenkins-webhook/internal/history"
	"github.com/example/gitea-jenkins-webhook/internal/mirror"
)

const automergeAdminConfigYAML = `server:
  listen_addr: ":8080"
  webhook_secret: "secret-webhook"
  worker_pool_size: 4
  queue_size: 100
jenkins:
  base_url: "http://jenkins"
  username: "u"
  api_token: "secret-jenkins"
gitea:
  base_url: "http://gitea/api/v1"
  token: "secret-gitea"
  mirror_dir: "/var/lib/webhook/mirrors"
storage:
  dsn: "postgres://u:secretpass@localhost/db"
repositories:
  - name: "org/repo"
    automerge:
      - name: "rc-to-dev"
        source_branches: ["^rc$"]
        destination_branches: ["^dev$", "^staging$"]
        merge_title_template: "M {{ .SourceBranch }} -> {{ .DestinationBranch }}"
        merge_body_template: "body"
`

type fakeAutomergeHistory struct {
	runs       []history.AutomergeRun
	total      int64
	listErr    error
	getErr     error
	lastFilter history.AutomergeRunFilter
}

func (f *fakeAutomergeHistory) ListAutomergeRuns(_ context.Context, filter history.AutomergeRunFilter) ([]history.AutomergeRun, int64, error) {
	f.lastFilter = filter
	if f.listErr != nil {
		return nil, 0, f.listErr
	}
	return f.runs, f.total, nil
}
func (f *fakeAutomergeHistory) GetAutomergeRun(_ context.Context, id int64) (*history.AutomergeRun, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	for i := range f.runs {
		if f.runs[i].ID == id {
			r := f.runs[i]
			return &r, nil
		}
	}
	return nil, history.ErrNotFound
}

type fakeMirrorAdmin struct {
	mu        sync.Mutex
	mirrors   []mirror.MirrorInfo
	listErr   error
	branches  map[string][]mirror.BranchInfo
	branchErr error
	pruned    []string
	deleted   []string
}

func (f *fakeMirrorAdmin) ListMirrors() ([]mirror.MirrorInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	return append([]mirror.MirrorInfo(nil), f.mirrors...), nil
}
func (f *fakeMirrorAdmin) ListBranches(_ context.Context, repo string) ([]mirror.BranchInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.branchErr != nil {
		return nil, f.branchErr
	}
	return f.branches[repo], nil
}
func (f *fakeMirrorAdmin) Prune(_ context.Context, repo string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pruned = append(f.pruned, repo)
	return nil
}
func (f *fakeMirrorAdmin) Delete(_ context.Context, repo string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, repo)
	return nil
}

type fakeRunner struct {
	mu    sync.Mutex
	calls []string
	err   error
	block chan struct{}
}

func (f *fakeRunner) SubmitManual(repo, ruleName string) error {
	if f.block != nil {
		<-f.block
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, repo+"|"+ruleName)
	return f.err
}

func newAutomergeAdminEnv(t *testing.T) (*adminTestEnv, *fakeAutomergeHistory, *fakeMirrorAdmin, *fakeRunner) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(automergeAdminConfigYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	initial, err := config.Parse([]byte(automergeAdminConfigYAML))
	if err != nil {
		t.Fatal(err)
	}
	amHist := &fakeAutomergeHistory{}
	mirrors := &fakeMirrorAdmin{mirrors: []mirror.MirrorInfo{{Repo: "org/repo", Path: "/var/lib/webhook/mirrors/org/repo.git", Size: 1234}}, branches: map[string][]mirror.BranchInfo{"org/repo": {{Name: "rc", SHA: "a"}, {Name: "dev", SHA: "b"}, {Name: "staging", SHA: "c"}}}}
	runner := &fakeRunner{}
	env := &adminTestEnv{t: t, path: path, currentCfg: initial, history: &fakeHistoryReader{}, catalog: &fakeCatalogReader{}, now: time.Now(), logBuf: &bytes.Buffer{}}
	logger := slog.New(slog.NewTextHandler(env.logBuf, nil))
	env.store = NewConfigStore(path, logger, func(cfg *config.Config) { env.currentCfg = cfg })
	srv, err := NewServer(":8081", env.store,
		WithCredentials(Credentials{Username: "admin", Password: "super-secret-password"}),
		WithLogger(logger),
		WithCurrentConfig(func() *config.Config { return env.currentCfg }),
		WithHistoryReader(env.history),
		WithAutomergeHistoryReader(amHist),
		WithAutomergeRunner(runner),
		WithMirrorAdmin(mirrors),
		WithClock(func() time.Time { return env.now }),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.server = srv
	env.handler = srv.Handler()
	return env, amHist, mirrors, runner
}

func (e *adminTestEnv) authedClient() (*http.Cookie, string) {
	e.t.Helper()
	return e.login("admin", "super-secret-password", nil)
}

func TestAutomergeConfigStoreCRUDValidationAndPreserveGlobals(t *testing.T) {
	env, _, _, _ := newAutomergeAdminEnv(t)
	_, hash, err := env.store.RulesWithHash()
	if err != nil {
		t.Fatal(err)
	}
	newRule := config.AutomergeRule{
		Name: "feature-to-dev", Enabled: boolPtrAdmin(true),
		SourceBranches: []string{"^feature/"}, DestinationBranches: []string{"^dev$"},
		MergeTitleTemplate: "Custom {{ .SourceBranch }} -> {{ .DestinationBranch }}",
		ConflictLabelIDs:   []int64{12},
	}
	cfg, err := env.store.SaveAutomergeRule(hash, "org/repo", "", newRule)
	if err != nil {
		t.Fatalf("SaveAutomergeRule: %v", err)
	}
	if len(cfg.Repositories[0].Automerge) != 2 || cfg.Repositories[0].Automerge[1].Name != "feature-to-dev" || cfg.Gitea.MirrorDir != "/var/lib/webhook/mirrors" {
		t.Fatalf("saved config wrong: %+v gitea=%+v", cfg.Repositories[0].Automerge, cfg.Gitea)
	}
	backupsBefore, _ := env.store.ListBackups()
	if len(backupsBefore) != 1 {
		t.Fatalf("backups = %d", len(backupsBefore))
	}
	// Validation error leaves config/backups unchanged.
	_, hash, _ = env.store.RulesWithHash()
	bad := newRule
	bad.Name = "bad"
	bad.SourceBranches = []string{"["}
	if _, err := env.store.SaveAutomergeRule(hash, "org/repo", "", bad); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected validation error, got %v", err)
	}
	data, _ := os.ReadFile(env.path)
	if strings.Contains(string(data), "bad") {
		t.Fatal("invalid rule written")
	}
	backupsAfter, _ := env.store.ListBackups()
	if len(backupsAfter) != len(backupsBefore) {
		t.Fatal("backup created on validation failure")
	}
	// Update existing.
	_, hash, _ = env.store.RulesWithHash()
	updated := newRule
	updated.Name = "feature-to-dev"
	updated.MergeTitleTemplate = "Updated"
	if _, err := env.store.SaveAutomergeRule(hash, "org/repo", "feature-to-dev", updated); err != nil {
		t.Fatalf("update: %v", err)
	}
	// Toggle.
	_, hash, _ = env.store.RulesWithHash()
	if _, err := env.store.ToggleAutomergeRule(hash, "org/repo", "feature-to-dev"); err != nil {
		t.Fatalf("toggle: %v", err)
	}
	if env.currentCfg.Repositories[0].Automerge[1].IsEnabled() {
		t.Fatal("toggle did not disable")
	}
	// Delete rule.
	_, hash, _ = env.store.RulesWithHash()
	if _, err := env.store.DeleteAutomergeRule(hash, "org/repo", "feature-to-dev"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	// Delete repository removes checks/triggers/automerge.
	_, hash, _ = env.store.RulesWithHash()
	cfg, err = env.store.SaveRepositories(hash, []config.RepositoryRule{})
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Repositories) != 0 {
		t.Fatalf("repos = %+v", cfg.Repositories)
	}
	// Existing backup/restore still works and preserves automerge.
	restored, err := env.store.RestoreBackup(autoMustHash(t, env.store), backupsBefore[0].Name)
	if err != nil {
		t.Fatalf("RestoreBackup: %v", err)
	}
	if len(restored.Repositories[0].Automerge) != 1 || restored.Repositories[0].Automerge[0].Name != "rc-to-dev" {
		t.Fatalf("restored automerge = %+v", restored.Repositories[0].Automerge)
	}
}

func autoMustHash(t *testing.T, s *ConfigStore) string {
	t.Helper()
	_, hash, err := s.RulesWithHash()
	if err != nil {
		t.Fatal(err)
	}
	return hash
}

func boolPtrAdmin(v bool) *bool { return &v }

func TestAutomergePageGraphNoMirrorEmptyAndUnknown(t *testing.T) {
	env, _, mirrors, _ := newAutomergeAdminEnv(t)
	cookie, _ := env.authedClient()
	rec := env.request(http.MethodGet, "/automerge?repo=org/repo", nil, cookie, "", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"automerge-graph", "org/repo", "rc", "dev", "staging", "rc-to-dev", "graph-node"} {
		if !strings.Contains(body, want) {
			t.Fatalf("page missing %q", want)
		}
	}
	if count := strings.Count(body, `class="graph-node"`); count < 3 {
		t.Fatalf("graph nodes = %d", count)
	}
	if !strings.Contains(body, `data-enabled="true"`) {
		t.Fatal("missing enabled edge marker")
	}
	if strings.Contains(body, "http://gitea") || strings.Contains(body, "https://cdn") {
		t.Fatal("graph page must not reference external resources")
	}

	// Disabled rule distinct.
	_, hash, _ := env.store.RulesWithHash()
	if _, err := env.store.ToggleAutomergeRule(hash, "org/repo", "rc-to-dev"); err != nil {
		t.Fatal(err)
	}
	rec = env.request(http.MethodGet, "/automerge?repo=org/repo", nil, cookie, "", "", nil)
	body = rec.Body.String()
	if !strings.Contains(body, `data-enabled="false"`) || !strings.Contains(body, "edge-disabled") || !strings.Contains(body, "отключено") {
		t.Fatalf("disabled rule not distinguished:\n%s", body)
	}

	// Mirror missing: no Gitea calls, badge shown, config nodes displayed.
	mirrors.branchErr = errors.New("mirror not found")
	rec = env.request(http.MethodGet, "/automerge?repo=org/repo", nil, cookie, "", "", nil)
	body = rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "зеркало не создано") || !strings.Contains(body, "^dev$") {
		t.Fatalf("no-mirror page wrong: status=%d body=%.500s", rec.Code, body)
	}

	// Unknown repo 404.
	rec = env.request(http.MethodGet, "/automerge?repo=org/unknown", nil, cookie, "", "", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown repo status = %d", rec.Code)
	}

	// Empty automerge list state.
	_, hash, _ = env.store.RulesWithHash()
	rules, _, _ := env.store.RulesWithHash()
	rules[0].Automerge = nil
	if _, err := env.store.SaveRepositories(hash, rules); err != nil {
		t.Fatal(err)
	}
	rec = env.request(http.MethodGet, "/automerge?repo=org/repo", nil, cookie, "", "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "нет правил автомерджа") || !strings.Contains(rec.Body.String(), "/automerge/rules/new") {
		t.Fatalf("empty state missing: %s", rec.Body.String())
	}
}

func TestAutomergeRuleFormsValidationPreserveInputAndRedirect(t *testing.T) {
	env, _, _, _ := newAutomergeAdminEnv(t)
	cookie, csrf := env.authedClient()
	rec := env.request(http.MethodGet, "/automerge/rules/new?repo=org/repo", nil, cookie, "", "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "merge_title_template") {
		t.Fatalf("new form status=%d", rec.Code)
	}
	baseHash := htmlInputValueTest(rec.Body.String(), "base_hash")
	vals := url.Values{
		"repo": {"org/repo"}, "base_hash": {baseHash}, "name": {"bad"},
		"enabled": {"1"}, "force_merge": {"1"}, "source_branches": {"["}, "destination_branches": {"^dev$"},
		"merge_title_template": {"My {{ .SourceBranch }}"}, "conflict_label_ids": {"1, 2"},
	}
	rec = env.request(http.MethodPost, "/automerge/rules/new", vals, cookie, csrf, "", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid form status = %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "My {{ .SourceBranch }}") || !strings.Contains(rec.Body.String(), "bad") {
		t.Fatal("form input not preserved on validation error")
	}
	if backups, _ := env.store.ListBackups(); len(backups) != 0 {
		t.Fatal("backup created for invalid form")
	}
	// Valid create -> 303 redirect to automerge page.
	vals.Set("source_branches", "^feature/")
	vals.Set("name", "feature-to-dev")
	rec = env.request(http.MethodPost, "/automerge/rules/new", vals, cookie, csrf, "", nil)
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/automerge?repo=org%2Frepo") {
		t.Fatalf("valid create status=%d location=%q", rec.Code, rec.Header().Get("Location"))
	}
	if len(env.currentCfg.Repositories[0].Automerge) != 2 {
		t.Fatal("rule not applied to current config")
	}
	// Edit page loads.
	rec = env.request(http.MethodGet, "/automerge/rules/edit?repo=org/repo&name=feature-to-dev", nil, cookie, "", "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "My {{ .SourceBranch }}") {
		t.Fatalf("edit form status=%d", rec.Code)
	}
	// CSRF and auth required for toggle/delete/manual run.
	rec = env.request(http.MethodPost, "/automerge/rules/toggle", url.Values{"repo": {"org/repo"}, "name": {"feature-to-dev"}}, nil, "", "", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth toggle status=%d", rec.Code)
	}
	rec = env.request(http.MethodPost, "/automerge/rules/toggle", url.Values{"repo": {"org/repo"}, "name": {"feature-to-dev"}}, cookie, "", "", nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("no-csrf toggle status=%d", rec.Code)
	}
}

func htmlInputValueTest(body, name string) string {
	re := regexp.MustCompile(`name="` + regexp.QuoteMeta(name) + `" value="([^"]*)"`)
	m := re.FindStringSubmatch(body)
	if len(m) < 2 {
		return ""
	}
	return m[1]
}

func TestAutomergeHistoryPages(t *testing.T) {
	env, amHist, _, _ := newAutomergeAdminEnv(t)
	cookie, _ := env.authedClient()
	now := time.Now().UTC()
	amHist.runs = []history.AutomergeRun{{ID: 1, StartedAt: now, FinishedAt: &now, Repository: "org/repo", RuleName: "rc-to-dev", SourceBranch: "rc", DestinationBranch: "dev", SourceSHA: "sha-src", DestinationSHABefore: "sha-before", DestinationSHAAfter: "sha-after", Outcome: history.AutomergeOutcomeConflictPRCreated, ConflictBranch: "automerge/rc-to-dev", PRNumber: 7, PRURL: "http://gitea/org/repo/pulls/7", TriggerSource: history.AutomergeTriggerManual, DurationMS: 123}}
	amHist.total = 1
	rec := env.request(http.MethodGet, "/automerge/history?repository=org%2Frepo&rule=rc-to-dev&outcome=error&source_branch=rc&destination_branch=dev&trigger_source=push&from=2026-01-01&to=2026-01-02", nil, cookie, "", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("history status=%d", rec.Code)
	}
	body := rec.Body.String()
	if amHist.lastFilter.Repository != "org/repo" || amHist.lastFilter.RuleName != "rc-to-dev" || amHist.lastFilter.Outcome != "error" || amHist.lastFilter.SourceBranch != "rc" || amHist.lastFilter.DestinationBranch != "dev" || amHist.lastFilter.TriggerSource != "push" || amHist.lastFilter.PageSize != 50 || amHist.lastFilter.From == nil || amHist.lastFilter.To == nil {
		t.Fatalf("filter = %+v", amHist.lastFilter)
	}
	if !strings.Contains(body, "/automerge/history/1") || !strings.Contains(body, "conflict_pr_created") {
		t.Fatalf("history body missing run")
	}
	rec = env.request(http.MethodGet, "/automerge/history/1", nil, cookie, "", "", nil)
	body = rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("detail status=%d", rec.Code)
	}
	for _, want := range []string{"sha-src", "sha-before", "sha-after", "automerge/rc-to-dev", "http://gitea/org/repo/pulls/7", "123"} {
		if !strings.Contains(body, want) {
			t.Fatalf("detail missing %q", want)
		}
	}
	if rec = env.request(http.MethodGet, "/automerge/history/2", nil, cookie, "", "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("missing id status=%d", rec.Code)
	}
	if rec = env.request(http.MethodGet, "/automerge/history/abc", nil, cookie, "", "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("invalid id status=%d", rec.Code)
	}
	amHist.listErr = errors.New("db unavailable")
	rec = env.request(http.MethodGet, "/automerge/history", nil, cookie, "", "", nil)
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "db unavailable") {
		t.Fatalf("db error page status=%d", rec.Code)
	}
	amHist.listErr = nil
	amHist.getErr = errors.New("db detail error")
	rec = env.request(http.MethodGet, "/automerge/history/1", nil, cookie, "", "", nil)
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "db detail error") {
		t.Fatalf("detail db error status=%d", rec.Code)
	}
}

func TestAutomergeMirrorsPageAndActions(t *testing.T) {
	env, amHist, mirrors, _ := newAutomergeAdminEnv(t)
	cookie, csrf := env.authedClient()
	amHist.runs = []history.AutomergeRun{{ID: 1, Outcome: history.AutomergeOutcomeMerged, StartedAt: time.Now()}}
	rec := env.request(http.MethodGet, "/automerge/mirrors", nil, cookie, "", "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "org/repo") || !strings.Contains(rec.Body.String(), "1234") || !strings.Contains(rec.Body.String(), "1234 байт") {
		t.Fatalf("mirrors page status=%d body=%s", rec.Code, rec.Body.String())
	}
	// Error/empty directory.
	mirrors.listErr = os.ErrNotExist
	rec = env.request(http.MethodGet, "/automerge/mirrors", nil, cookie, "", "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "не найдены") {
		t.Fatalf("empty mirrors page status=%d body=%s", rec.Code, rec.Body.String())
	}
	mirrors.listErr = nil
	// Prune/delete require auth + CSRF and only known mirror.
	if rec = env.request(http.MethodPost, "/automerge/mirrors/prune", url.Values{"repo": {"org/repo"}}, nil, "", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth prune status=%d", rec.Code)
	}
	if rec = env.request(http.MethodPost, "/automerge/mirrors/prune", url.Values{"repo": {"org/repo"}}, cookie, "", "", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("no csrf prune status=%d", rec.Code)
	}
	if rec = env.request(http.MethodPost, "/automerge/mirrors/prune", url.Values{"repo": {"org/other"}}, cookie, csrf, "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown mirror prune status=%d", rec.Code)
	}
	if rec = env.request(http.MethodPost, "/automerge/mirrors/prune", url.Values{"repo": {"org/repo"}}, cookie, csrf, "", nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("prune status=%d", rec.Code)
	}
	if len(mirrors.pruned) != 1 || mirrors.pruned[0] != "org/repo" {
		t.Fatalf("pruned = %v", mirrors.pruned)
	}
	if rec = env.request(http.MethodPost, "/automerge/mirrors/delete", url.Values{"repo": {"org/repo"}}, cookie, csrf, "", nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("delete status=%d", rec.Code)
	}
	if len(mirrors.deleted) != 1 {
		t.Fatalf("deleted = %v", mirrors.deleted)
	}
	// History remains available after delete.
	rec = env.request(http.MethodGet, "/automerge/history", nil, cookie, "", "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "merged") {
		t.Fatalf("history lost after mirror delete")
	}
}

func TestAutomergeManualRunHandler(t *testing.T) {
	env, _, _, runner := newAutomergeAdminEnv(t)
	cookie, csrf := env.authedClient()
	if rec := env.request(http.MethodPost, "/automerge/run", url.Values{"repo": {"org/repo"}, "rule": {"rc-to-dev"}}, nil, "", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth run status=%d", rec.Code)
	}
	if rec := env.request(http.MethodPost, "/automerge/run", url.Values{"repo": {"org/repo"}, "rule": {"rc-to-dev"}}, cookie, "", "", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("no csrf run status=%d", rec.Code)
	}
	rec := env.request(http.MethodPost, "/automerge/run", url.Values{"repo": {"org/repo"}, "rule": {"rc-to-dev"}}, cookie, csrf, "", nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("run status=%d", rec.Code)
	}
	if len(runner.calls) != 1 || runner.calls[0] != "org/repo|rc-to-dev" {
		t.Fatalf("runner calls = %v", runner.calls)
	}
	// no applicable rules -> message without panicking
	runner.err = automerge.ErrNoApplicableRules
	rec = env.request(http.MethodPost, "/automerge/run", url.Values{"repo": {"org/repo"}, "rule": {"disabled"}}, cookie, csrf, "", nil)
	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "flash=") {
		t.Fatalf("no-rules run response=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
	// Config page shows automerge and mirror_dir.
	rec = env.request(http.MethodGet, "/", nil, cookie, "", "", nil)
	body := rec.Body.String()
	if !strings.Contains(body, "gitea.mirror_dir") || !strings.Contains(body, "/var/lib/webhook/mirrors") || !strings.Contains(body, "rc-to-dev") || strings.Contains(body, "secret-gitea") {
		t.Fatalf("config page missing automerge or leaked secret")
	}
	// Navigation includes automerge.
	if !strings.Contains(body, `href="/automerge"`) {
		t.Fatal("navigation missing automerge link")
	}
}
