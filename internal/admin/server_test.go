package admin

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/example/gitea-jenkins-webhook/internal/catalog"
	"github.com/example/gitea-jenkins-webhook/internal/config"
	"github.com/example/gitea-jenkins-webhook/internal/history"
)

type fakeHistoryReader struct {
	mu          sync.Mutex
	deliveries  []history.Delivery
	total       int64
	listErr     error
	detail      *history.DeliveryDetail
	detailErr   error
	report      *history.StatisticsReport
	statsErr    error
	lastFilter  history.DeliveryFilter
	lastStats   history.StatsFilter
	listCalls   int
	detailCalls int
	statsCalls  int
}

func (f *fakeHistoryReader) ListDeliveries(_ context.Context, filter history.DeliveryFilter) ([]history.Delivery, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listCalls++
	f.lastFilter = filter
	return f.deliveries, f.total, f.listErr
}

func (f *fakeHistoryReader) GetDeliveryDetail(_ context.Context, _ string) (*history.DeliveryDetail, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.detailCalls++
	return f.detail, f.detailErr
}

func (f *fakeHistoryReader) Statistics(_ context.Context, filter history.StatsFilter) (*history.StatisticsReport, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statsCalls++
	f.lastStats = filter
	return f.report, f.statsErr
}

type fakeCatalogReader struct {
	mu    sync.Mutex
	data  *catalog.CatalogData
	err   error
	calls int
}

func (f *fakeCatalogReader) GetCatalog(context.Context) (*catalog.CatalogData, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	return f.data, nil
}

type adminTestEnv struct {
	t          *testing.T
	server     *Server
	handler    http.Handler
	store      *ConfigStore
	path       string
	currentCfg *config.Config
	history    *fakeHistoryReader
	catalog    *fakeCatalogReader
	syncCalls  int
	now        time.Time
	logBuf     *bytes.Buffer
}

func newAdminTestEnv(t *testing.T) *adminTestEnv {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(testConfigYAML), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	initial, err := config.Parse([]byte(testConfigYAML))
	if err != nil {
		t.Fatalf("parse initial config: %v", err)
	}
	env := &adminTestEnv{
		t:          t,
		path:       path,
		currentCfg: initial,
		history:    &fakeHistoryReader{},
		catalog:    &fakeCatalogReader{data: &catalog.CatalogData{}},
		now:        time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC),
		logBuf:     &bytes.Buffer{},
	}
	logger := slog.New(slog.NewTextHandler(env.logBuf, nil))
	env.store = NewConfigStore(path, logger, func(cfg *config.Config) {
		env.currentCfg = cfg
	})
	srv, err := NewServer(":8081", env.store,
		WithCredentials(Credentials{Username: "admin", Password: "super-secret-password"}),
		WithLogger(logger),
		WithCurrentConfig(func() *config.Config { return env.currentCfg }),
		WithHistoryReader(env.history),
		WithCatalog(env.catalog, func() { env.syncCalls++ }),
		WithClock(func() time.Time { return env.now }),
	)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	env.server = srv
	env.handler = srv.Handler()
	return env
}

func (e *adminTestEnv) request(method, target string, vals url.Values, cookie *http.Cookie, csrf, remote string, mutate func(*http.Request)) *httptest.ResponseRecorder {
	e.t.Helper()
	if vals != nil && csrf != "" {
		vals.Set("_csrf", csrf)
	}
	var body io.Reader
	if vals != nil {
		body = strings.NewReader(vals.Encode())
	}
	req := httptest.NewRequest(method, target, body)
	if vals != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if remote != "" {
		req.RemoteAddr = remote
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if mutate != nil {
		mutate(req)
	}
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	return rec
}

func (e *adminTestEnv) get(target string, cookie *http.Cookie) *httptest.ResponseRecorder {
	return e.request(http.MethodGet, target, nil, cookie, "", "", nil)
}

func (e *adminTestEnv) post(target string, vals url.Values, cookie *http.Cookie, csrf string) *httptest.ResponseRecorder {
	return e.request(http.MethodPost, target, vals, cookie, csrf, "", nil)
}

func (e *adminTestEnv) login(user, pass string, mutate func(*http.Request)) (*http.Cookie, string) {
	e.t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(url.Values{"username": {user}, "password": {pass}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.RemoteAddr = "127.0.0.1:41000"
	if mutate != nil {
		mutate(req)
	}
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		e.t.Fatalf("login status = %d body=%s", rec.Code, rec.Body.String())
	}
	var cookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName {
			cookie = c
		}
	}
	if cookie == nil {
		e.t.Fatal("session cookie not set")
	}
	sess, ok := e.server.sessions.get(cookie.Value)
	if !ok {
		e.t.Fatal("session not found")
	}
	return cookie, sess.CSRFToken
}

func TestAdminNewServerRequiresCredentials(t *testing.T) {
	dir := t.TempDir()
	store := NewConfigStore(filepath.Join(dir, "config.yaml"), nil, nil)
	if _, err := NewServer(":8081", store); err == nil {
		t.Fatal("expected error when admin enabled without credentials")
	}
	disabled, err := NewServer("", store)
	if err != nil {
		t.Fatalf("disabled panel should not require credentials: %v", err)
	}
	if disabled.Enabled() {
		t.Fatal("panel must be disabled")
	}
	if err := disabled.Run(context.Background()); err != nil {
		t.Fatalf("disabled Run should return nil: %v", err)
	}
}

func TestAdminListenerLifecycle(t *testing.T) {
	env := newAdminTestEnv(t)
	// Free port for listener test.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	srv, err := NewServer(addr, env.store, WithCredentials(Credentials{Username: "admin", Password: "pass"}), WithLogger(discardLogger()))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx) }()
	deadline := time.Now().Add(2 * time.Second)
	var resp *http.Response
	for time.Now().Before(deadline) {
		resp, err = http.Get("http://" + addr + "/login")
		if err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("admin listener not reachable: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login status = %d", resp.StatusCode)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run shutdown error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("admin Run did not stop")
	}

	// Listen error: occupy the port.
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen busy: %v", err)
	}
	defer busy.Close()
	srvBusy, err := NewServer(busy.Addr().String(), env.store, WithCredentials(Credentials{Username: "admin", Password: "pass"}), WithLogger(discardLogger()))
	if err != nil {
		t.Fatalf("NewServer busy: %v", err)
	}
	if err := srvBusy.Run(context.Background()); err == nil {
		t.Fatal("expected listen error on busy port")
	}
}

func TestAdminAuthSessionsCSRFAndLogout(t *testing.T) {
	env := newAdminTestEnv(t)
	secret := env.server.creds.Password
	// Unauthenticated GET redirects to login and does not expose config.
	resp := env.get("/", nil)
	if resp.Code != http.StatusSeeOther || resp.Header().Get("Location") != "/login" {
		t.Fatalf("unauth GET status=%d location=%q", resp.Code, resp.Header().Get("Location"))
	}
	if strings.Contains(resp.Body.String(), "keep-secret") || strings.Contains(resp.Body.String(), "PostgreSQL") {
		t.Fatalf("protected page content leaked: %s", resp.Body.String())
	}
	// Unauthenticated POST -> 401.
	orig, _ := os.ReadFile(env.path)
	postResp := env.request(http.MethodPost, "/repositories/toggle", url.Values{"kind": {"repository"}, "repo": {"org/repo"}}, nil, "", "", nil)
	if postResp.Code != http.StatusUnauthorized {
		t.Fatalf("unauth POST status=%d", postResp.Code)
	}
	after, _ := os.ReadFile(env.path)
	if !bytes.Equal(orig, after) {
		t.Fatal("unauth POST must not change config")
	}

	// Invalid login: 401, generic message, no secret in log/body.
	req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(url.Values{"username": {"admin"}, "password": {"wrong-password-value"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.RemoteAddr = "127.0.0.1:42000"
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad login status=%d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "wrong-password-value") || strings.Contains(rec.Body.String(), secret) {
		t.Fatalf("login response leaked credentials: %s", rec.Body.String())
	}
	if strings.Contains(env.logBuf.String(), "wrong-password-value") || strings.Contains(env.logBuf.String(), secret) {
		t.Fatalf("log leaked credentials: %s", env.logBuf.String())
	}

	// Valid login cookie attributes (HTTP).
	cookie, csrf := env.login("admin", "super-secret-password", nil)
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode || cookie.Path != "/" || cookie.Secure || cookie.MaxAge != 12*3600 {
		t.Fatalf("unexpected cookie attributes: %+v", cookie)
	}
	if len(csrf) < 32 {
		t.Fatalf("expected random csrf token, got %q", csrf)
	}

	// Secure flag for HTTPS/X-Forwarded-Proto.
	httpsReq := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(url.Values{"username": {"admin"}, "password": {"super-secret-password"}}.Encode()))
	httpsReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	httpsReq.Header.Set("X-Forwarded-Proto", "https")
	httpsReq.RemoteAddr = "127.0.0.1:42001"
	httpsRec := httptest.NewRecorder()
	env.handler.ServeHTTP(httpsRec, httpsReq)
	if httpsRec.Code != http.StatusSeeOther {
		t.Fatalf("https login status=%d", httpsRec.Code)
	}
	for _, c := range httpsRec.Result().Cookies() {
		if c.Name == sessionCookieName && !c.Secure {
			t.Fatalf("cookie must be Secure over HTTPS: %+v", c)
		}
	}

	// CSRF: missing and foreign tokens -> 403 and file unchanged.
	fileBefore, _ := os.ReadFile(env.path)
	missingCSRF := env.post("/repositories/toggle", url.Values{"kind": {"repository"}, "repo": {"org/repo"}, "base_hash": {mustHash(t, env.store)}}, cookie, "")
	if missingCSRF.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF status=%d", missingCSRF.Code)
	}
	foreignCSRF := env.post("/repositories/toggle", url.Values{"kind": {"repository"}, "repo": {"org/repo"}, "base_hash": {mustHash(t, env.store)}}, cookie, "foreign-token")
	if foreignCSRF.Code != http.StatusForbidden {
		t.Fatalf("foreign CSRF status=%d", foreignCSRF.Code)
	}
	fileAfter, _ := os.ReadFile(env.path)
	if !bytes.Equal(fileBefore, fileAfter) {
		t.Fatal("CSRF failures must not modify file")
	}
	// GET does not require CSRF token.
	getResp := env.get("/repositories", cookie)
	if getResp.Code != http.StatusOK {
		t.Fatalf("GET repositories status=%d", getResp.Code)
	}
	// Valid CSRF token passes.
	toggle := env.post("/repositories/toggle", url.Values{"kind": {"repository"}, "repo": {"org/repo"}, "base_hash": {mustHash(t, env.store)}}, cookie, csrf)
	if toggle.Code != http.StatusSeeOther {
		t.Fatalf("valid toggle status=%d body=%s", toggle.Code, toggle.Body.String())
	}

	// Logout invalidates session and clears cookie.
	logout := env.post("/logout", url.Values{}, cookie, csrf)
	if logout.Code != http.StatusSeeOther || logout.Header().Get("Location") != "/login" {
		t.Fatalf("logout status=%d location=%q", logout.Code, logout.Header().Get("Location"))
	}
	cleared := false
	for _, c := range logout.Result().Cookies() {
		if c.Name == sessionCookieName && c.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Fatal("logout must clear session cookie")
	}
	afterLogout := env.get("/", cookie)
	if afterLogout.Code != http.StatusSeeOther || afterLogout.Header().Get("Location") != "/login" {
		t.Fatalf("old session must be invalid after logout: status=%d", afterLogout.Code)
	}

	// Session expiry after 12h.
	cookie2, csrf2 := env.login("admin", "super-secret-password", nil)
	if env.get("/", cookie2).Code != http.StatusOK {
		t.Fatal("fresh session must work")
	}
	env.now = env.now.Add(12*time.Hour + time.Second)
	expired := env.get("/", cookie2)
	if expired.Code != http.StatusSeeOther || expired.Header().Get("Location") != "/login" {
		t.Fatalf("expired session must be rejected: status=%d", expired.Code)
	}
	_ = csrf2
}

func mustHash(t *testing.T, store *ConfigStore) string {
	t.Helper()
	_, hash, err := store.RulesWithHash()
	if err != nil {
		t.Fatalf("RulesWithHash: %v", err)
	}
	return hash
}

func TestAdminLoginRateLimit(t *testing.T) {
	env := newAdminTestEnv(t)
	remote := "10.0.0.5:1234"
	for i := 0; i < 5; i++ {
		req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(url.Values{"username": {"admin"}, "password": {"bad"}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.RemoteAddr = remote
		rec := httptest.NewRecorder()
		env.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d status=%d", i+1, rec.Code)
		}
	}
	// 6th attempt with correct password is still blocked.
	req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(url.Values{"username": {"admin"}, "password": {"super-secret-password"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.RemoteAddr = remote
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 after 5 failures, got %d", rec.Code)
	}
	// Another IP is unaffected.
	env.login("admin", "super-secret-password", func(r *http.Request) { r.RemoteAddr = "10.0.0.6:1234" })
	// After window expires first IP can login again.
	env.now = env.now.Add(time.Minute + time.Second)
	env.login("admin", "super-secret-password", func(r *http.Request) { r.RemoteAddr = remote })

	// Success resets failure counter.
	limitRemote := "10.0.0.7:1234"
	for i := 0; i < 3; i++ {
		r := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(url.Values{"username": {"admin"}, "password": {"bad"}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.RemoteAddr = limitRemote
		rec := httptest.NewRecorder()
		env.handler.ServeHTTP(rec, r)
	}
	env.login("admin", "super-secret-password", func(r *http.Request) { r.RemoteAddr = limitRemote })
	for i := 0; i < 5; i++ {
		r := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(url.Values{"username": {"admin"}, "password": {"bad"}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.RemoteAddr = limitRemote
		rec := httptest.NewRecorder()
		env.handler.ServeHTTP(rec, r)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("after reset attempt %d expected 401, got %d", i+1, rec.Code)
		}
	}
}

func TestAdminSecurityHeadersConfigMaskingAndLogs(t *testing.T) {
	env := newAdminTestEnv(t)
	loginPage := env.get("/login", nil)
	if loginPage.Code != http.StatusOK {
		t.Fatalf("login page status=%d", loginPage.Code)
	}
	checkSecurityHeaders(t, loginPage)

	cookie, csrf := env.login("admin", "super-secret-password", nil)
	resp := env.get("/", cookie)
	if resp.Code != http.StatusOK {
		t.Fatalf("config page status=%d", resp.Code)
	}
	checkSecurityHeaders(t, resp)
	body := resp.Body.String()
	for _, want := range []string{"server.listen_addr", ":9090", "jenkins.base_url", "gitea.base_url", "storage.history_retention", "org/repo", "check-one", "trigger-one"} {
		if !strings.Contains(body, want) {
			t.Fatalf("config page missing %q", want)
		}
	}
	for _, secret := range []string{"keep-secret", "jenkins-token", "gitea-token", "postgres://user:pass@localhost:5432/db"} {
		if strings.Contains(body, secret) {
			t.Fatalf("config page leaked secret %q", secret)
		}
	}
	if strings.Count(body, secretMask) < 4 {
		t.Fatalf("expected masked secret values, body=%s", body)
	}
	// Global settings are read-only: no edit forms/inputs for them.
	for _, forbidden := range []string{`name="webhook_secret"`, `name="api_token"`, `name="listen_addr"`, `action="/config`} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("config page must not allow global settings editing (%s)", forbidden)
		}
	}
	// Panels have navigation links.
	for _, pagePath := range []string{"/repositories", "/catalog", "/history", "/statistics", "/backups"} {
		if !strings.Contains(body, `href="`+pagePath+`"`) {
			t.Fatalf("navigation link %s missing", pagePath)
		}
	}
	// Unknown path/method.
	if env.get("/unknown-path", cookie).Code != http.StatusNotFound {
		t.Fatal("unknown admin path must return 404")
	}
	wrongMethod := env.request(http.MethodPost, "/statistics", url.Values{}, cookie, csrf, "", nil)
	if wrongMethod.Code != http.StatusMethodNotAllowed {
		t.Fatalf("wrong method status=%d", wrongMethod.Code)
	}
	// Logs must not contain secrets, session tokens, or CSRF tokens.
	if strings.Contains(env.logBuf.String(), secretMask) || strings.Contains(env.logBuf.String(), cookie.Value) || strings.Contains(env.logBuf.String(), csrf) {
		t.Fatalf("logs leaked sensitive data: %s", env.logBuf.String())
	}
}

func checkSecurityHeaders(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q", rec.Header().Get("Cache-Control"))
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q", rec.Header().Get("X-Content-Type-Options"))
	}
	csp := rec.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "frame-ancestors 'none'") || strings.Contains(csp, "http://") || strings.Contains(csp, "https://") {
		t.Fatalf("unexpected CSP: %q", csp)
	}
}

func TestAdminHTMLCautionEscapesValues(t *testing.T) {
	env := newAdminTestEnv(t)
	cookie, csrf := env.login("admin", "super-secret-password", nil)
	hash := mustHash(t, env.store)
	rec := env.post("/repositories/new", url.Values{"name": {`<script>alert(1)</script>/repo`}, "base_hash": {hash}}, cookie, csrf)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("create repo status=%d body=%s", rec.Code, rec.Body.String())
	}
	page := env.get("/repositories", cookie)
	body := page.Body.String()
	if strings.Contains(body, `<script>alert(1)</script>`) {
		t.Fatal("user-supplied value must be escaped in HTML")
	}
	if !strings.Contains(body, "&lt;script&gt;alert(1)&lt;/script&gt;/repo") {
		t.Fatalf("escaped repository name missing: %s", body)
	}
}

func TestAdminAllPagesRender(t *testing.T) {
	env := newAdminTestEnv(t)
	cookie, _ := env.login("admin", "super-secret-password", nil)
	for _, p := range []string{"/", "/repositories", "/repositories/new?name=org/new", "/catalog", "/history", "/statistics", "/backups"} {
		resp := env.get(p, cookie)
		if resp.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", p, resp.Code, resp.Body.String())
		}
		if !strings.Contains(resp.Header().Get("Content-Type"), "text/html") {
			t.Fatalf("GET %s content-type=%q", p, resp.Header().Get("Content-Type"))
		}
	}
	// Dynamic forms and detail pages compile/render too.
	if resp := env.get("/repositories/checks/new?repo=org/repo", cookie); resp.Code != http.StatusOK {
		t.Fatalf("check new status=%d body=%s", resp.Code, resp.Body.String())
	}
	if resp := env.get("/repositories/triggers/new?repo=org/repo", cookie); resp.Code != http.StatusOK {
		t.Fatalf("trigger new status=%d body=%s", resp.Code, resp.Body.String())
	}
	if resp := env.get("/repositories/checks/edit?repo=org/repo&name=check-one", cookie); resp.Code != http.StatusOK {
		t.Fatalf("check edit status=%d body=%s", resp.Code, resp.Body.String())
	}
	if resp := env.get("/repositories/confirm-delete?kind=repository&repo=org/repo", cookie); resp.Code != http.StatusOK {
		t.Fatalf("confirm delete status=%d body=%s", resp.Code, resp.Body.String())
	}
}
