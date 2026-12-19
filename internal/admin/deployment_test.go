package admin

import (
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
