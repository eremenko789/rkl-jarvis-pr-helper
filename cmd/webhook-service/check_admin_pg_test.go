package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type failingPingStore struct{}

func (failingPingStore) Ping(context.Context) error { return errors.New("ping failed") }
func (failingPingStore) Close()                     {}

type trackingCheckStore struct {
	pingCalls int
	closed    bool
}

func (s *trackingCheckStore) Ping(context.Context) error {
	s.pingCalls++
	return nil
}
func (s *trackingCheckStore) Close() { s.closed = true }

func TestRunCheck_PostgresUnavailable(t *testing.T) {
	prev := openStoreForCheck
	t.Cleanup(func() { openStoreForCheck = prev })
	openStoreForCheck = func(context.Context, string, *slog.Logger) (checkStore, error) {
		return nil, errors.New("dial tcp: connection refused")
	}
	configPath := writeCheckConfig(t, "http://127.0.0.1:1", "http://127.0.0.1:1", `webhook_secret: "s"`)
	var stdout, stderr bytes.Buffer
	code := runCheck(configPath, newDiscardLogger(), &stdout, &stderr)
	if code != 1 {
		t.Fatalf("expected code 1, got %d; stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "PostgreSQL is not accessible") {
		t.Fatalf("stderr = %s", stderr.String())
	}
	if strings.Contains(stdout.String(), "✓ PostgreSQL is accessible") {
		t.Fatalf("unexpected success message: %s", stdout.String())
	}
}

func TestRunCheck_PostgresPingFailure(t *testing.T) {
	prev := openStoreForCheck
	t.Cleanup(func() { openStoreForCheck = prev })
	openStoreForCheck = func(context.Context, string, *slog.Logger) (checkStore, error) {
		return failingPingStore{}, nil
	}
	configPath := writeCheckConfig(t, "http://127.0.0.1:1", "http://127.0.0.1:1", `webhook_secret: "s"`)
	var stdout, stderr bytes.Buffer
	code := runCheck(configPath, newDiscardLogger(), &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "ping failed") {
		t.Fatalf("expected ping failure, code=%d stderr=%s", code, stderr.String())
	}
}

func TestRunCheck_PostgresSuccessOnlyPingsAndCloses(t *testing.T) {
	prev := openStoreForCheck
	t.Cleanup(func() { openStoreForCheck = prev })
	store := &trackingCheckStore{}
	openStoreForCheck = func(context.Context, string, *slog.Logger) (checkStore, error) {
		return store, nil
	}
	jenkinsServer := newJenkinsMockServer(t)
	giteaServer := newGiteaMockServer(t)
	configPath := writeCheckConfig(t, jenkinsServer.URL, giteaServer.URL, `webhook_secret: "s"`)
	var stdout, stderr bytes.Buffer
	code := runCheck(configPath, newDiscardLogger(), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected success, code=%d stderr=%s", code, stderr.String())
	}
	if store.pingCalls != 1 || !store.closed {
		t.Fatalf("expected one ping and close, store=%+v", store)
	}
	if !strings.Contains(stdout.String(), "✓ PostgreSQL is accessible") {
		t.Fatalf("missing PostgreSQL success message:\n%s", stdout.String())
	}
}

func TestRunCheck_AdminEnvironmentMissingAndPresent(t *testing.T) {
	prev := openStoreForCheck
	t.Cleanup(func() { openStoreForCheck = prev })
	openStoreForCheck = func(context.Context, string, *slog.Logger) (checkStore, error) {
		return fakeCheckStore{}, nil
	}
	jenkinsServer := newJenkinsMockServer(t)
	giteaServer := newGiteaMockServer(t)
	basePath := writeCheckConfig(t, jenkinsServer.URL, giteaServer.URL, `webhook_secret: "s"`)
	content, err := os.ReadFile(basePath)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, append([]byte("admin:\n  listen_addr: \":8081\"\n"), content...), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	t.Setenv("WEBHOOK_ADMIN_USER", "")
	t.Setenv("WEBHOOK_ADMIN_PASSWORD", "secret-password-value")
	var stdout, stderr bytes.Buffer
	code := runCheck(path, newDiscardLogger(), &stdout, &stderr)
	if code != 1 {
		t.Fatalf("expected failure when admin user missing, code=%d", code)
	}
	if !strings.Contains(stderr.String(), "WEBHOOK_ADMIN_USER") || strings.Contains(stderr.String(), "secret-password-value") {
		t.Fatalf("unexpected stderr: %s", stderr.String())
	}

	t.Setenv("WEBHOOK_ADMIN_USER", "admin")
	t.Setenv("WEBHOOK_ADMIN_PASSWORD", "secret-password-value")
	stdout.Reset()
	stderr.Reset()
	code = runCheck(path, newDiscardLogger(), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected success with admin env, code=%d stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "✓ Admin panel credentials are configured") {
		t.Fatalf("missing admin success message:\n%s", stdout.String())
	}
}
