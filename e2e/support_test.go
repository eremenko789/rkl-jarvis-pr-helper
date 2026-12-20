//go:build e2e

package e2e

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	repoDemo              = "e2e/demo"
	repoTimeout           = "e2e/timeout"
	repoOpenPRs           = "e2e/openprs"
	repoAutomerge         = "e2e/automerge"
	repoAutomergeConflict = "e2e/automerge-conflict"
	repoAutomergePanel    = "e2e/automerge-panel"

	ctxFileBlacklist       = "checks/file-blacklist"
	ctxConventionalCommits = "checks/conventional-commits"
	ctxOpenPRs             = "checks/open-prs"

	webhookHealthTimeout = 60 * time.Second
	waitTimeout          = 25 * time.Second
	pollInterval         = 250 * time.Millisecond
)

var (
	runToken = time.Now().Format("20060102-150405")
	uniq     = strconv.FormatInt(time.Now().UnixNano(), 10)

	reportMu  sync.Mutex
	scenarios []Scenario

	fixtureOnce sync.Once
	fixtureInst *fixture
	fixtureErr  error
)

// Scenario — результат одного e2e-сценария для отчёта.
type Scenario struct {
	ID           string           `json:"id"`
	Name         string           `json:"name"`
	Description  string           `json:"description"`
	Status       string           `json:"status"`
	StartedAt    string           `json:"startedAt"`
	DurationMs   int64            `json:"durationMs"`
	Checks       []ScenarioCheck  `json:"checks"`
	Statuses     []StatusSnapshot `json:"statuses,omitempty"`
	Comments     []string         `json:"comments,omitempty"`
	GiteaURL     string           `json:"giteaUrl,omitempty"`
	GiteaTitle   string           `json:"giteaTitle,omitempty"`
	JenkinsURL   string           `json:"jenkinsUrl,omitempty"`
	JenkinsTitle string           `json:"jenkinsTitle,omitempty"`
	GrafanaURL   string           `json:"grafanaUrl,omitempty"`
	GrafanaTitle string           `json:"grafanaTitle,omitempty"`
}

// ScenarioCheck — одна проверка внутри сценария.
type ScenarioCheck struct {
	Name     string `json:"name"`
	Passed   bool   `json:"passed"`
	Expected string `json:"expected"`
	Actual   string `json:"actual"`
}

// StatusSnapshot — снимок статуса коммита из Gitea для отчёта.
type StatusSnapshot struct {
	Context     string `json:"context"`
	State       string `json:"state"`
	Description string `json:"description"`
}

// Results — содержимое results.json, которое читает генератор отчёта.
type Results struct {
	RunID       string     `json:"runId"`
	GeneratedAt string     `json:"generatedAt"`
	WebhookURL  string     `json:"webhookUrl"`
	GiteaURL    string     `json:"giteaUrl"`
	JenkinsURL  string     `json:"jenkinsUrl"`
	GrafanaURL  string     `json:"grafanaUrl"`
	Total       int        `json:"total"`
	Passed      int        `json:"passed"`
	Failed      int        `json:"failed"`
	Scenarios   []Scenario `json:"scenarios"`
}

// TestMain сохраняет results.json для генератора отчёта даже при падении тестов.
func TestMain(m *testing.M) {
	code := m.Run()
	if err := writeResults(); err != nil {
		fmt.Fprintf(os.Stderr, "failed to write e2e results: %v\n", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

func writeResults() error {
	reportMu.Lock()
	items := append([]Scenario(nil), scenarios...)
	reportMu.Unlock()

	passed, failed := 0, 0
	for _, sc := range items {
		if sc.Status == "passed" {
			passed++
		} else {
			failed++
		}
	}
	env := loadEnv()
	res := Results{
		RunID:       runToken,
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		WebhookURL:  env.WebhookURL,
		GiteaURL:    env.GiteaURL,
		JenkinsURL:  env.JenkinsURL,
		GrafanaURL:  env.GrafanaURL,
		Total:       len(items),
		Passed:      passed,
		Failed:      failed,
		Scenarios:   items,
	}
	data, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return err
	}
	path := env.ResultsPath
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

type e2eEnv struct {
	GiteaURL         string
	GiteaUser        string
	GiteaPassword    string
	JenkinsURL       string
	JenkinsUser      string
	JenkinsPassword  string
	WebhookURL       string
	AdminURL         string
	AdminUser        string
	AdminPassword    string
	WebhookTargetURL string
	WebhookSecret    string
	MetricsToken     string
	PrometheusURL    string
	GrafanaURL       string
	GrafanaUser      string
	GrafanaPassword  string
	ResultsPath      string
}

func loadEnv() e2eEnv {
	return e2eEnv{
		GiteaURL:         strings.TrimRight(envOr("GITEA_URL", "http://localhost:3000"), "/"),
		GiteaUser:        envOr("GITEA_USER", "e2e"),
		GiteaPassword:    envOr("GITEA_PASSWORD", "e2e-password"),
		JenkinsURL:       strings.TrimRight(envOr("JENKINS_URL", "http://localhost:8080"), "/"),
		JenkinsUser:      envOr("JENKINS_USER", "admin"),
		JenkinsPassword:  envOr("JENKINS_PASSWORD", "admin"),
		WebhookURL:       strings.TrimRight(envOr("WEBHOOK_URL", "http://localhost:18081"), "/"),
		AdminURL:         strings.TrimRight(envOr("ADMIN_URL", "http://localhost:18082"), "/"),
		AdminUser:        envOr("E2E_ADMIN_USER", "e2e-admin"),
		AdminPassword:    envOr("E2E_ADMIN_PASSWORD", "e2e-admin-password"),
		WebhookTargetURL: envOr("E2E_WEBHOOK_TARGET_URL", "http://webhook-service:8080/webhook"),
		WebhookSecret:    envOr("E2E_WEBHOOK_SECRET", "e2e-webhook-secret"),
		MetricsToken:     envOr("E2E_METRICS_TOKEN", "e2e-metrics-token"),
		PrometheusURL:    strings.TrimRight(envOr("PROMETHEUS_URL", "http://localhost:9090"), "/"),
		GrafanaURL:       strings.TrimRight(envOr("GRAFANA_URL", "http://localhost:3001"), "/"),
		GrafanaUser:      envOr("GRAFANA_USER", "admin"),
		GrafanaPassword:  envOr("GRAFANA_PASSWORD", "admin"),
		ResultsPath:      envOr("E2E_RESULTS", filepath.Join("reports", "results.json")),
	}
}

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

type fixture struct {
	env     e2eEnv
	gitea   *giteaClient
	jenkins *jenkinsClient
}

func mustFixture(t *testing.T) *fixture {
	t.Helper()
	fixtureOnce.Do(func() {
		fixtureInst, fixtureErr = initFixture()
	})
	if fixtureErr != nil {
		t.Fatalf("e2e stand is not ready: %v", fixtureErr)
	}
	return fixtureInst
}

func initFixture() (*fixture, error) {
	env := loadEnv()
	if err := waitHTTP(env.WebhookURL+"/health", webhookHealthTimeout); err != nil {
		return nil, fmt.Errorf("webhook-service is not accessible at %s: %w", env.WebhookURL, err)
	}

	gc := newGiteaClient(env)
	jc := newJenkinsClient(env)

	if err := gc.ensureRepository(repoDemo); err != nil {
		return nil, err
	}
	if err := gc.ensureRepository(repoTimeout); err != nil {
		return nil, err
	}
	if err := gc.ensureRepository(repoOpenPRs); err != nil {
		return nil, err
	}
	if err := gc.ensureWebhook(repoDemo, env.WebhookTargetURL, env.WebhookSecret); err != nil {
		return nil, err
	}
	if err := gc.ensureWebhook(repoTimeout, env.WebhookTargetURL, env.WebhookSecret); err != nil {
		return nil, err
	}
	if err := gc.ensureWebhook(repoOpenPRs, env.WebhookTargetURL, env.WebhookSecret); err != nil {
		return nil, err
	}
	for _, repo := range []string{repoAutomerge, repoAutomergeConflict, repoAutomergePanel} {
		if err := gc.ensureRepository(repo); err != nil {
			return nil, err
		}
		if err := gc.ensureWebhook(repo, env.WebhookTargetURL, env.WebhookSecret); err != nil {
			return nil, err
		}
	}
	if err := jc.checkAccessibility(); err != nil {
		return nil, err
	}
	return &fixture{env: env, gitea: gc, jenkins: jc}, nil
}

func waitHTTP(rawURL string, timeout time.Duration) error {
	client := &http.Client{Timeout: 5 * time.Second}
	deadline := time.Now().Add(timeout)
	var lastErr error
	for {
		resp, err := client.Get(rawURL)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
			lastErr = fmt.Errorf("status %s", resp.Status)
		} else {
			lastErr = err
		}
		if time.Now().After(deadline) {
			return lastErr
		}
		time.Sleep(pollInterval)
	}
}

type giteaClient struct {
	baseURL string
	user    string
	pass    string
	http    *http.Client
}

func newGiteaClient(env e2eEnv) *giteaClient {
	return &giteaClient{
		baseURL: env.GiteaURL + "/api/v1",
		user:    env.GiteaUser,
		pass:    env.GiteaPassword,
		http:    &http.Client{Timeout: 20 * time.Second},
	}
}

func (g *giteaClient) request(method, path string, body any, out any) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, g.baseURL+path, reader)
	if err != nil {
		return 0, nil, err
	}
	req.SetBasicAuth(g.user, g.pass)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := g.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, nil, err
	}
	if out != nil && len(data) > 0 && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if err := json.Unmarshal(data, out); err != nil {
			return resp.StatusCode, data, fmt.Errorf("decode response %s %s: %w; body=%s", method, path, err, string(data))
		}
	}
	return resp.StatusCode, data, nil
}

func splitRepo(fullName string) (string, string, error) {
	parts := strings.SplitN(fullName, "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", fmt.Errorf("invalid repository full name %q", fullName)
	}
	return parts[0], parts[1], nil
}

func escapeContentPath(path string) string {
	parts := strings.Split(path, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.Join(parts, "/")
}

func (g *giteaClient) ensureRepository(fullName string) error {
	owner, repo, err := splitRepo(fullName)
	if err != nil {
		return err
	}
	status, _, err := g.request(http.MethodGet, fmt.Sprintf("/repos/%s/%s", owner, repo), nil, nil)
	if err != nil {
		return err
	}
	if status == http.StatusOK {
		return nil
	}
	if status != http.StatusNotFound {
		return fmt.Errorf("check repository %s: unexpected status %d", fullName, status)
	}
	if owner != g.user {
		return fmt.Errorf("cannot create repository %s: owner differs from Gitea user %s", fullName, g.user)
	}
	status, data, err := g.request(http.MethodPost, "/user/repos", map[string]any{
		"name":           repo,
		"auto_init":      true,
		"default_branch": "main",
		"private":        false,
	}, nil)
	if err != nil {
		return err
	}
	if status != http.StatusCreated {
		return fmt.Errorf("create repository %s: status %d: %s", fullName, status, string(data))
	}
	return nil
}

func (g *giteaClient) ensureWebhook(fullName, targetURL, secret string) error {
	owner, repo, err := splitRepo(fullName)
	if err != nil {
		return err
	}
	var hooks []struct {
		ID     int64 `json:"id"`
		Config struct {
			URL string `json:"url"`
		} `json:"config"`
	}
	status, data, err := g.request(http.MethodGet, fmt.Sprintf("/repos/%s/%s/hooks", owner, repo), nil, &hooks)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("list hooks %s: status %d: %s", fullName, status, string(data))
	}
	for _, hook := range hooks {
		if hook.Config.URL == targetURL {
			status, _, err := g.request(http.MethodDelete, fmt.Sprintf("/repos/%s/%s/hooks/%d", owner, repo, hook.ID), nil, nil)
			if err != nil {
				return err
			}
			if status != http.StatusNoContent && status != http.StatusOK {
				return fmt.Errorf("delete old hook %d: status %d", hook.ID, status)
			}
		}
	}
	status, data, err = g.request(http.MethodPost, fmt.Sprintf("/repos/%s/%s/hooks", owner, repo), map[string]any{
		"type":   "gitea",
		"active": true,
		"events": []string{"pull_request", "push"},
		"config": map[string]any{
			"url":          targetURL,
			"content_type": "json",
			"secret":       secret,
		},
	}, nil)
	if err != nil {
		return err
	}
	if status != http.StatusCreated {
		return fmt.Errorf("create webhook %s: status %d: %s", fullName, status, string(data))
	}
	return nil
}

func (g *giteaClient) createBranch(fullName, branch, from string) error {
	owner, repo, err := splitRepo(fullName)
	if err != nil {
		return err
	}
	status, data, err := g.request(http.MethodPost, fmt.Sprintf("/repos/%s/%s/branches", owner, repo), map[string]any{
		"new_branch_name": branch,
		"old_branch_name": from,
	}, nil)
	if err != nil {
		return err
	}
	if status != http.StatusCreated {
		return fmt.Errorf("create branch %s: status %d: %s", branch, status, string(data))
	}
	return nil
}

func (g *giteaClient) createFile(fullName, branch, filePath, content, message string) error {
	owner, repo, err := splitRepo(fullName)
	if err != nil {
		return err
	}
	status, data, err := g.request(http.MethodPost,
		fmt.Sprintf("/repos/%s/%s/contents/%s", owner, repo, escapeContentPath(filePath)),
		map[string]any{
			"content": base64.StdEncoding.EncodeToString([]byte(content)),
			"message": message,
			"branch":  branch,
		}, nil)
	if err != nil {
		return err
	}
	if status != http.StatusCreated {
		return fmt.Errorf("create file %s: status %d: %s", filePath, status, string(data))
	}
	return nil
}

type prBranch struct {
	Ref string `json:"ref"`
	SHA string `json:"sha"`
}

type prResponse struct {
	Number int64    `json:"number"`
	State  string   `json:"state"`
	Title  string   `json:"title"`
	Body   string   `json:"body"`
	Draft  bool     `json:"draft"`
	Merged bool     `json:"merged"`
	Head   prBranch `json:"head"`
	Base   prBranch `json:"base"`
}

func (g *giteaClient) createPR(fullName, head, base, title, body string) (prResponse, error) {
	owner, repo, err := splitRepo(fullName)
	if err != nil {
		return prResponse{}, err
	}
	var pr prResponse
	status, data, err := g.request(http.MethodPost, fmt.Sprintf("/repos/%s/%s/pulls", owner, repo), map[string]any{
		"head":  head,
		"base":  base,
		"title": title,
		"body":  body,
	}, &pr)
	if err != nil {
		return prResponse{}, err
	}
	if status != http.StatusCreated {
		return prResponse{}, fmt.Errorf("create pull request: status %d: %s", status, string(data))
	}
	return pr, nil
}

func (g *giteaClient) getPR(fullName string, index int64) (prResponse, error) {
	owner, repo, err := splitRepo(fullName)
	if err != nil {
		return prResponse{}, err
	}
	var pr prResponse
	status, data, err := g.request(http.MethodGet, fmt.Sprintf("/repos/%s/%s/pulls/%d", owner, repo, index), nil, &pr)
	if err != nil {
		return prResponse{}, err
	}
	if status != http.StatusOK {
		return prResponse{}, fmt.Errorf("get pull request %d: status %d: %s", index, status, string(data))
	}
	return pr, nil
}

func (g *giteaClient) reopenPR(fullName string, index int64) error {
	owner, repo, err := splitRepo(fullName)
	if err != nil {
		return err
	}
	status, data, err := g.request(http.MethodPatch, fmt.Sprintf("/repos/%s/%s/pulls/%d", owner, repo, index), map[string]any{
		"state": "open",
	}, nil)
	if err != nil {
		return err
	}
	if status != http.StatusOK && status != http.StatusCreated {
		return fmt.Errorf("reopen pull request %d: status %d: %s", index, status, string(data))
	}
	return nil
}

func (g *giteaClient) listPRs(fullName, state string) ([]prResponse, error) {
	owner, repo, err := splitRepo(fullName)
	if err != nil {
		return nil, err
	}
	var prs []prResponse
	status, data, err := g.request(http.MethodGet,
		fmt.Sprintf("/repos/%s/%s/pulls?state=%s&limit=50", owner, repo, url.QueryEscape(state)), nil, &prs)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("list pull requests: status %d: %s", status, string(data))
	}
	return prs, nil
}

func (g *giteaClient) closePR(fullName string, index int64) error {
	owner, repo, err := splitRepo(fullName)
	if err != nil {
		return err
	}
	status, data, err := g.request(http.MethodPatch, fmt.Sprintf("/repos/%s/%s/pulls/%d", owner, repo, index), map[string]any{
		"state": "closed",
	}, nil)
	if err != nil {
		return err
	}
	if status != http.StatusOK && status != http.StatusCreated {
		return fmt.Errorf("close pull request %d: status %d: %s", index, status, string(data))
	}
	return nil
}

func (f *fixture) closeAllOpenPRs(t *testing.T, sc *scenarioRecorder, repo string) {
	t.Helper()
	for {
		openPRs, err := f.gitea.listPRs(repo, "open")
		sc.requireNoError(t, "получить открытые PR репозитория "+repo, err)
		if len(openPRs) == 0 {
			return
		}
		for _, pr := range openPRs {
			sc.requireNoError(t, fmt.Sprintf("закрыть PR #%d в %s", pr.Number, repo),
				f.gitea.closePR(repo, pr.Number))
		}
	}
}

func (f *fixture) closePRInCleanup(t *testing.T, repo string, index int64) {
	t.Helper()
	t.Cleanup(func() {
		if err := f.gitea.closePR(repo, index); err != nil {
			t.Logf("cleanup: close pull request %s#%d: %v", repo, index, err)
		}
	})
}

func (g *giteaClient) mergePR(fullName string, index int64) error {
	owner, repo, err := splitRepo(fullName)
	if err != nil {
		return err
	}
	status, data, err := g.request(http.MethodPost, fmt.Sprintf("/repos/%s/%s/pulls/%d/merge", owner, repo, index), map[string]any{
		"do":                        "merge",
		"force_merge":               true,
		"delete_branch_after_merge": false,
	}, nil)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("merge pull request %d: status %d: %s", index, status, string(data))
	}
	return nil
}

func (g *giteaClient) updatePRTitle(fullName string, index int64, title string) error {
	owner, repo, err := splitRepo(fullName)
	if err != nil {
		return err
	}
	status, data, err := g.request(http.MethodPatch, fmt.Sprintf("/repos/%s/%s/pulls/%d", owner, repo, index), map[string]any{
		"title": title,
	}, nil)
	if err != nil {
		return err
	}
	if status != http.StatusOK && status != http.StatusCreated {
		return fmt.Errorf("update pull request %d title: status %d: %s", index, status, string(data))
	}
	return nil
}

func (g *giteaClient) branchExists(fullName, branch string) (bool, error) {
	owner, repo, err := splitRepo(fullName)
	if err != nil {
		return false, err
	}
	status, _, err := g.request(http.MethodGet, fmt.Sprintf("/repos/%s/%s/branches/%s", owner, repo, url.PathEscape(branch)), nil, nil)
	if err != nil {
		return false, err
	}
	if status == http.StatusNotFound {
		return false, nil
	}
	if status != http.StatusOK {
		return false, fmt.Errorf("check branch %s: status %d", branch, status)
	}
	return true, nil
}

func (g *giteaClient) branchSHA(fullName, branch string) (string, error) {
	owner, repo, err := splitRepo(fullName)
	if err != nil {
		return "", err
	}
	var b struct {
		Commit struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	status, data, err := g.request(http.MethodGet, fmt.Sprintf("/repos/%s/%s/branches/%s", owner, repo, url.PathEscape(branch)), nil, &b)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("get branch %s: status %d: %s", branch, status, string(data))
	}
	return b.Commit.ID, nil
}

type commitInfo struct {
	SHA    string `json:"sha"`
	Commit struct {
		Message string `json:"message"`
	} `json:"commit"`
	Parents []struct {
		SHA string `json:"sha"`
	} `json:"parents"`
}

func (g *giteaClient) latestCommit(fullName, branch string) (commitInfo, error) {
	owner, repo, err := splitRepo(fullName)
	if err != nil {
		return commitInfo{}, err
	}
	var commits []commitInfo
	status, data, err := g.request(http.MethodGet, fmt.Sprintf("/repos/%s/%s/commits?sha=%s&limit=1", owner, repo, url.QueryEscape(branch)), nil, &commits)
	if err != nil {
		return commitInfo{}, err
	}
	if status != http.StatusOK || len(commits) == 0 {
		return commitInfo{}, fmt.Errorf("get latest commit %s: status %d: %s", branch, status, string(data))
	}
	return commits[0], nil
}

func (g *giteaClient) fileSHA(fullName, branch, filePath string) (string, error) {
	owner, repo, err := splitRepo(fullName)
	if err != nil {
		return "", err
	}
	var file struct {
		SHA string `json:"sha"`
	}
	status, data, err := g.request(http.MethodGet, fmt.Sprintf("/repos/%s/%s/contents/%s?ref=%s", owner, repo, escapeContentPath(filePath), url.QueryEscape(branch)), nil, &file)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("get file %s@%s: status %d: %s", filePath, branch, status, string(data))
	}
	return file.SHA, nil
}

func (g *giteaClient) updateFile(fullName, branch, filePath, sha, content, message string) error {
	owner, repo, err := splitRepo(fullName)
	if err != nil {
		return err
	}
	status, data, err := g.request(http.MethodPut, fmt.Sprintf("/repos/%s/%s/contents/%s", owner, repo, escapeContentPath(filePath)), map[string]any{
		"content": base64.StdEncoding.EncodeToString([]byte(content)),
		"message": message,
		"branch":  branch,
		"sha":     sha,
	}, nil)
	if err != nil {
		return err
	}
	if status != http.StatusOK && status != http.StatusCreated {
		return fmt.Errorf("update file %s@%s: status %d: %s", filePath, branch, status, string(data))
	}
	return nil
}

func (f *fixture) sendSignedPushWebhook(t *testing.T, payload []byte) (int, error) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, f.env.WebhookURL+"/webhook", bytes.NewReader(payload))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Gitea-Event", "push")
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

type commitStatus struct {
	Status      string `json:"status"`
	State       string `json:"state"`
	Context     string `json:"context"`
	Description string `json:"description"`
}

func (s commitStatus) effectiveState() string {
	if s.Status != "" {
		return s.Status
	}
	return s.State
}

func (g *giteaClient) listStatuses(fullName, sha string) ([]commitStatus, error) {
	owner, repo, err := splitRepo(fullName)
	if err != nil {
		return nil, err
	}
	var combined struct {
		Statuses []commitStatus `json:"statuses"`
	}
	status, data, err := g.request(http.MethodGet,
		fmt.Sprintf("/repos/%s/%s/commits/%s/status", owner, repo, url.PathEscape(sha)), nil, &combined)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("get commit statuses: status %d: %s", status, string(data))
	}
	return combined.Statuses, nil
}

type issueComment struct {
	ID   int64  `json:"id"`
	Body string `json:"body"`
}

func (g *giteaClient) listComments(fullName string, index int64) ([]issueComment, error) {
	owner, repo, err := splitRepo(fullName)
	if err != nil {
		return nil, err
	}
	var comments []issueComment
	status, data, err := g.request(http.MethodGet,
		fmt.Sprintf("/repos/%s/%s/issues/%d/comments", owner, repo, index), nil, &comments)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("list comments: status %d: %s", status, string(data))
	}
	return comments, nil
}

type jenkinsClient struct {
	baseURL string
	user    string
	pass    string
	http    *http.Client
}

func newJenkinsClient(env e2eEnv) *jenkinsClient {
	jar, _ := cookiejar.New(nil)
	return &jenkinsClient{
		baseURL: env.JenkinsURL,
		user:    env.JenkinsUser,
		pass:    env.JenkinsPassword,
		http:    &http.Client{Timeout: 30 * time.Second, Jar: jar},
	}
}

func (j *jenkinsClient) checkAccessibility() error {
	req, err := http.NewRequest(http.MethodGet, j.baseURL+"/api/json", nil)
	if err != nil {
		return err
	}
	req.SetBasicAuth(j.user, j.pass)
	resp, err := j.http.Do(req)
	if err != nil {
		return fmt.Errorf("jenkins is not accessible at %s: %w", j.baseURL, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("jenkins api returned %s", resp.Status)
	}
	return nil
}

type crumb struct {
	Field string `json:"crumbRequestField"`
	Value string `json:"crumb"`
}

func (j *jenkinsClient) getCrumb() (crumb, error) {
	req, err := http.NewRequest(http.MethodGet, j.baseURL+"/crumbIssuer/api/json", nil)
	if err != nil {
		return crumb{}, err
	}
	req.SetBasicAuth(j.user, j.pass)
	resp, err := j.http.Do(req)
	if err != nil {
		return crumb{}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == http.StatusNotFound {
		return crumb{}, nil
	}
	if resp.StatusCode != http.StatusOK {
		return crumb{}, fmt.Errorf("jenkins crumb: status %s: %s", resp.Status, string(body))
	}
	var c crumb
	if err := json.Unmarshal(body, &c); err != nil {
		return crumb{}, fmt.Errorf("decode jenkins crumb: %w", err)
	}
	return c, nil
}

func (j *jenkinsClient) do(method, path string, body []byte, contentType string, withCrumb bool) (int, []byte, error) {
	req, err := http.NewRequest(method, j.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.SetBasicAuth(j.user, j.pass)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if withCrumb {
		c, err := j.getCrumb()
		if err != nil {
			return 0, nil, err
		}
		if c.Field != "" {
			req.Header.Set(c.Field, c.Value)
		}
	}
	resp, err := j.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	return resp.StatusCode, data, err
}

func (j *jenkinsClient) createJob(name, description, echoText string) error {
	cfg := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<project>
  <description>%s</description>
  <keepDependencies>false</keepDependencies>
  <properties/>
  <scm class="hudson.scm.NullSCM"/>
  <canRoam>true</canRoam>
  <disabled>false</disabled>
  <blockBuildWhenDownstreamBuilding>false</blockBuildWhenDownstreamBuilding>
  <blockBuildWhenUpstreamBuilding>false</blockBuildWhenUpstreamBuilding>
  <triggers/>
  <concurrentBuild>false</concurrentBuild>
  <builders>
    <hudson.tasks.Shell>
      <command>echo "%s"</command>
    </hudson.tasks.Shell>
  </builders>
  <publishers/>
  <buildWrappers/>
</project>
`, html.EscapeString(description), html.EscapeString(echoText))
	status, data, err := j.do(http.MethodPost, "/createItem?name="+url.QueryEscape(name), []byte(cfg), "application/xml", true)
	if err != nil {
		return err
	}
	if status != http.StatusOK && status != http.StatusCreated {
		return fmt.Errorf("create jenkins job %s: status %d: %s", name, status, truncateForError(data))
	}
	return nil
}

func (j *jenkinsClient) triggerBuild(name string) error {
	status, data, err := j.do(http.MethodPost, "/job/"+url.PathEscape(name)+"/build", nil, "", true)
	if err != nil {
		return err
	}
	if status != http.StatusCreated && status != http.StatusOK {
		return fmt.Errorf("trigger jenkins job %s build: status %d: %s", name, status, truncateForError(data))
	}
	return nil
}

type buildInfo struct {
	Number   int    `json:"number"`
	Building bool   `json:"building"`
	Result   string `json:"result"`
}

func (j *jenkinsClient) lastBuild(name string) (buildInfo, error) {
	var info buildInfo
	status, data, err := j.do(http.MethodGet, "/job/"+url.PathEscape(name)+"/lastBuild/api/json?tree=number,building,result", nil, "", false)
	if err != nil {
		return info, err
	}
	if status != http.StatusOK {
		return info, fmt.Errorf("lastBuild %s: status %d: %s", name, status, truncateForError(data))
	}
	if err := json.Unmarshal(data, &info); err != nil {
		return info, err
	}
	return info, nil
}

func truncateForError(data []byte) string {
	const maxLen = 300
	s := strings.TrimSpace(string(data))
	if len(s) > maxLen {
		return s[:maxLen] + "..."
	}
	return s
}

type scenarioRecorder struct {
	sc    Scenario
	start time.Time
}

func newScenario(id, description string) *scenarioRecorder {
	return &scenarioRecorder{
		sc: Scenario{
			ID:          id,
			Name:        id,
			Description: description,
			Status:      "passed",
			StartedAt:   time.Now().UTC().Format(time.RFC3339),
		},
		start: time.Now(),
	}
}

func (s *scenarioRecorder) check(t *testing.T, name string, passed bool, expected, actual string) bool {
	t.Helper()
	s.sc.Checks = append(s.sc.Checks, ScenarioCheck{
		Name:     name,
		Passed:   passed,
		Expected: expected,
		Actual:   actual,
	})
	if !passed {
		t.Errorf("%s: expected %q, got %q", name, expected, actual)
	}
	return passed
}

func (s *scenarioRecorder) requireNoError(t *testing.T, name string, err error) {
	t.Helper()
	actual := "без ошибки"
	if err != nil {
		actual = err.Error()
	}
	s.sc.Checks = append(s.sc.Checks, ScenarioCheck{
		Name:     name,
		Passed:   err == nil,
		Expected: "без ошибки",
		Actual:   actual,
	})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

func (s *scenarioRecorder) finish(t *testing.T) {
	s.sc.DurationMs = time.Since(s.start).Milliseconds()
	if t.Failed() {
		s.sc.Status = "failed"
	}
	reportMu.Lock()
	scenarios = append(scenarios, s.sc)
	reportMu.Unlock()
}

func waitFor(timeout time.Duration, description string, fn func() (bool, error)) error {
	deadline := time.Now().Add(timeout)
	var lastErr error
	for {
		ok, err := fn()
		if err == nil && ok {
			return nil
		}
		if err != nil {
			lastErr = err
		}
		if time.Now().After(deadline) {
			if lastErr != nil {
				return fmt.Errorf("timeout waiting for %s: %w", description, lastErr)
			}
			return fmt.Errorf("timeout waiting for %s", description)
		}
		time.Sleep(pollInterval)
	}
}

func (f *fixture) openPR(t *testing.T, sc *scenarioRecorder, repo, branch, filePath, content, commitMessage, title string) prResponse {
	t.Helper()
	sc.requireNoError(t, "создать ветку "+branch, f.gitea.createBranch(repo, branch, "main"))
	sc.requireNoError(t, "добавить коммит "+commitMessage, f.gitea.createFile(repo, branch, filePath, content, commitMessage))
	pr, err := f.gitea.createPR(repo, branch, "main", title, "Автоматический e2e-сценарий")
	sc.requireNoError(t, "открыть pull request "+title, err)
	return pr
}

func (f *fixture) createJenkinsJob(t *testing.T, sc *scenarioRecorder, prNumber int64, description string) string {
	t.Helper()
	name := fmt.Sprintf("PR-%d-build", prNumber)
	return f.createJenkinsJobNamed(t, sc, name, description, fmt.Sprintf("E2E build for pull request #%d", prNumber))
}

func (f *fixture) createOpenPRsJenkinsJob(t *testing.T, sc *scenarioRecorder, prNumber int64, description string) string {
	t.Helper()
	name := fmt.Sprintf("openprs-PR-%d-build", prNumber)
	return f.createJenkinsJobNamed(t, sc, name, description, fmt.Sprintf("E2E open_prs build for pull request #%d", prNumber))
}

func (f *fixture) createJenkinsJobNamed(t *testing.T, sc *scenarioRecorder, name, description, echoText string) string {
	t.Helper()
	err := f.jenkins.createJob(name, description, echoText)
	sc.requireNoError(t, "создать джобу Jenkins "+name, err)
	return name
}

func (f *fixture) triggerBuild(t *testing.T, sc *scenarioRecorder, jobName string) {
	t.Helper()
	sc.requireNoError(t, "запустить сборку Jenkins "+jobName, f.jenkins.triggerBuild(jobName))
}

func (f *fixture) waitStatusContexts(t *testing.T, sc *scenarioRecorder, repo, sha string, contexts []string, timeout time.Duration) []commitStatus {
	t.Helper()
	var latest []commitStatus
	err := waitFor(timeout, "статусы коммита "+sha, func() (bool, error) {
		statuses, err := f.gitea.listStatuses(repo, sha)
		if err != nil {
			return false, err
		}
		latest = statuses
		present := make(map[string]struct{}, len(statuses))
		for _, st := range statuses {
			present[st.Context] = struct{}{}
		}
		for _, ctx := range contexts {
			if _, ok := present[ctx]; !ok {
				return false, nil
			}
		}
		return true, nil
	})
	sc.requireNoError(t, "статусы проверок опубликованы", err)
	return latest
}

func statusByContext(statuses []commitStatus, ctx string) commitStatus {
	for _, st := range statuses {
		if st.Context == ctx {
			return st
		}
	}
	return commitStatus{}
}

func (f *fixture) waitComment(t *testing.T, sc *scenarioRecorder, repo string, index int64, mustContain []string, timeout time.Duration) []issueComment {
	t.Helper()
	var latest []issueComment
	err := waitFor(timeout, fmt.Sprintf("комментарий в PR #%d", index), func() (bool, error) {
		comments, err := f.gitea.listComments(repo, index)
		if err != nil {
			return false, err
		}
		latest = comments
		for _, c := range comments {
			if commentContainsAll(c.Body, mustContain) {
				return true, nil
			}
		}
		return false, nil
	})
	sc.requireNoError(t, "комментарий ожидаемого содержания появился в PR", err)
	return latest
}

func commentContainsAll(body string, parts []string) bool {
	for _, part := range parts {
		if !strings.Contains(body, part) {
			return false
		}
	}
	return true
}

func containsComment(comments []issueComment, parts []string) bool {
	for _, c := range comments {
		if commentContainsAll(c.Body, parts) {
			return true
		}
	}
	return false
}

func (f *fixture) waitBuildSuccess(t *testing.T, sc *scenarioRecorder, jobName string, timeout time.Duration) buildInfo {
	t.Helper()
	var info buildInfo
	err := waitFor(timeout, "сборка Jenkins "+jobName, func() (bool, error) {
		last, err := f.jenkins.lastBuild(jobName)
		if err != nil {
			return false, err
		}
		info = last
		if last.Building || last.Result == "" {
			return false, nil
		}
		return true, nil
	})
	sc.requireNoError(t, "сборка Jenkins завершилась", err)
	return info
}

func (f *fixture) captureFinalState(t *testing.T, sc *scenarioRecorder, repo string, prNumber int64, sha string) {
	t.Helper()
	pr, err := f.gitea.getPR(repo, prNumber)
	if err == nil && pr.Head.SHA != "" {
		sha = pr.Head.SHA
	}
	if sha != "" {
		if statuses, err := f.gitea.listStatuses(repo, sha); err == nil {
			snapshots := make([]StatusSnapshot, 0, len(statuses))
			for _, st := range statuses {
				snapshots = append(snapshots, StatusSnapshot{
					Context:     st.Context,
					State:       st.effectiveState(),
					Description: st.Description,
				})
			}
			sc.sc.Statuses = snapshots
		}
	}
	if comments, err := f.gitea.listComments(repo, prNumber); err == nil {
		bodies := make([]string, 0, len(comments))
		for _, c := range comments {
			bodies = append(bodies, c.Body)
		}
		sc.sc.Comments = bodies
	}
}

func (f *fixture) giteaPRURL(repo string, prNumber int64) string {
	return fmt.Sprintf("%s/%s/pulls/%d", f.env.GiteaURL, repo, prNumber)
}

func (f *fixture) jenkinsJobURL(jobName string) string {
	return fmt.Sprintf("%s/job/%s/", f.env.JenkinsURL, jobName)
}

type prometheusQueryResult struct {
	Metric map[string]string `json:"metric"`
	Value  []any             `json:"value"`
}

func prometheusResultValue(result prometheusQueryResult) string {
	if len(result.Value) < 2 {
		return ""
	}
	if value, ok := result.Value[1].(string); ok {
		return value
	}
	return fmt.Sprint(result.Value[1])
}

type prometheusQueryResponse struct {
	Status string `json:"status"`
	Data   struct {
		ResultType string                  `json:"resultType"`
		Result     []prometheusQueryResult `json:"result"`
	} `json:"data"`
}

func prometheusQuery(client *http.Client, baseURL, query string) ([]prometheusQueryResult, error) {
	u := baseURL + "/api/v1/query?query=" + url.QueryEscape(query)
	resp, err := client.Get(u)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("prometheus query status %s: %s", resp.Status, truncateForError(body))
	}
	var out prometheusQueryResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("decode prometheus query response: %w", err)
	}
	if out.Status != "success" {
		return nil, fmt.Errorf("prometheus query not successful: %s", truncateForError(body))
	}
	return out.Data.Result, nil
}

func grafanaAPIRequest(client *http.Client, method, baseURL, path, user, password string) (int, []byte, error) {
	req, err := http.NewRequest(method, baseURL+path, nil)
	if err != nil {
		return 0, nil, err
	}
	req.SetBasicAuth(user, password)
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	return resp.StatusCode, data, err
}
