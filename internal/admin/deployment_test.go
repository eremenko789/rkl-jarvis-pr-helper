package admin

import (
	"net/http"
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestDockerComposeMountsConfigDirectory проверяет, что config.yaml не смонтирован
// отдельным файлом: атомарная замена через rename поверх single-file bind mount не работает.
func TestAdminCSSHidesHiddenFieldsets(t *testing.T) {
	data, err := os.ReadFile("static/admin.css")
	if err != nil {
		t.Fatalf("read admin.css: %v", err)
	}
	if !strings.Contains(string(data), "[hidden] { display: none !important; }") {
		t.Fatal("admin.css must explicitly hide elements with hidden attribute despite fieldset display rule")
	}
}

func TestAdminDesignSystemAssetsServed(t *testing.T) {
	env := newAdminTestEnv(t)
	for _, asset := range []struct {
		path    string
		markers []string
	}{
		{"/static/admin.css", []string{"--rk-red: #dc2828", "@font-face", ".metric-grid", ".badge-success"}},
		{"/static/favicon.svg", []string{"#dc2828"}},
		{"/static/fonts/roboto-latin.woff2", nil},
		{"/static/fonts/roboto-cyrillic.woff2", nil},
	} {
		resp := env.get(asset.path, nil)
		if resp.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d", asset.path, resp.Code)
		}
		body := resp.Body.String()
		for _, marker := range asset.markers {
			if !strings.Contains(body, marker) {
				t.Fatalf("%s missing %q", asset.path, marker)
			}
		}
		if len(body) == 0 {
			t.Fatalf("%s is empty", asset.path)
		}
	}
	login := env.get("/login", nil)
	for _, want := range []string{"REDKIT LAB", "auth-card", "brand-mark"} {
		if !strings.Contains(login.Body.String(), want) {
			t.Fatalf("login page missing %q", want)
		}
	}
}

func TestAdminLayoutUsesSidebarAndDesignClasses(t *testing.T) {
	env := newAdminTestEnv(t)
	cookie, _ := env.login("admin", "super-secret-password", nil)
	body := env.get("/", cookie).Body.String()
	for _, want := range []string{`class="shell"`, `class="sidebar"`, `class="topbar"`, `class="brand-mark"`, `class="page-head"`, `class="card"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("layout missing %q", want)
		}
	}
}

func TestDockerComposeMountsConfigDirectory(t *testing.T) {
	data, err := os.ReadFile("../../docker-compose.yml")
	if err != nil {
		t.Fatalf("read docker-compose.yml: %v", err)
	}
	var compose struct {
		Services map[string]struct {
			Volumes []string `yaml:"volumes"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(data, &compose); err != nil {
		t.Fatalf("parse docker-compose.yml: %v", err)
	}
	service, ok := compose.Services["webhook-service"]
	if !ok {
		t.Fatal("webhook-service not found in docker-compose.yml")
	}
	configDirMounted := false
	for _, volume := range service.Volumes {
		parts := strings.Split(volume, ":")
		if len(parts) < 2 {
			continue
		}
		target := parts[1]
		if target == "/etc/webhook/config.yaml" {
			t.Fatalf("config.yaml must not be mounted as a single file: %s", volume)
		}
		if target == "/etc/webhook" {
			configDirMounted = true
		}
	}
	if !configDirMounted {
		t.Fatal("webhook-service must mount a directory at /etc/webhook for atomic config updates")
	}
}
