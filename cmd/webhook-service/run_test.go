package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/example/gitea-jenkins-webhook/internal/admin"
	"github.com/example/gitea-jenkins-webhook/internal/catalog"
	"github.com/example/gitea-jenkins-webhook/internal/config"
	"github.com/example/gitea-jenkins-webhook/internal/history"
	"github.com/example/gitea-jenkins-webhook/internal/storage"
)

type fakeRuntimeStore struct {
	mu             sync.Mutex
	openErr        error
	migrateErr     error
	migrateCalls   int
	closed         bool
	retentionStart bool
	retentionStop  bool
	catalogData    catalog.CatalogData
}

func newFakeRuntimeStore() *fakeRuntimeStore {
	now := time.Now().UTC()
	return &fakeRuntimeStore{
		catalogData: catalog.CatalogData{
			Organizations: []string{},
			Repositories:  []catalog.Repository{},
			State:         catalog.SyncState{LastAttemptAt: &now, LastSuccessAt: &now, Status: catalog.StatusSuccess},
		},
	}
}

func (f *fakeRuntimeStore) Migrate(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.migrateCalls++
	return f.migrateErr
}

func (f *fakeRuntimeStore) RetentionLoop(ctx context.Context, _ time.Duration, _ time.Duration, _ *slog.Logger) {
	f.mu.Lock()
	f.retentionStart = true
	f.mu.Unlock()
	<-ctx.Done()
	f.mu.Lock()
	f.retentionStop = true
	f.mu.Unlock()
}

func (f *fakeRuntimeStore) Close() {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
}

func (f *fakeRuntimeStore) InsertDelivery(context.Context, history.Delivery) error { return nil }
func (f *fakeRuntimeStore) UpdateDeliveryOutcome(context.Context, string, int, string, string) error {
	return nil
}
func (f *fakeRuntimeStore) CompleteDelivery(context.Context, string, string, string, int64, time.Time) error {
	return nil
}
func (f *fakeRuntimeStore) InsertCheckResult(context.Context, history.CheckResult) error { return nil }
func (f *fakeRuntimeStore) InsertTriggerResult(context.Context, history.TriggerResult) error {
	return nil
}
func (f *fakeRuntimeStore) ListDeliveries(context.Context, history.DeliveryFilter) ([]history.Delivery, int64, error) {
	return nil, 0, nil
}
func (f *fakeRuntimeStore) GetDeliveryDetail(context.Context, string) (*history.DeliveryDetail, error) {
	return nil, history.ErrNotFound
}
func (f *fakeRuntimeStore) Statistics(context.Context, history.StatsFilter) (*history.StatisticsReport, error) {
	return &history.StatisticsReport{}, nil
}
func (f *fakeRuntimeStore) ReplaceCatalog(context.Context, []string, []catalog.Repository, time.Time) error {
	return nil
}
func (f *fakeRuntimeStore) RecordSyncError(context.Context, time.Time, string) error { return nil }
func (f *fakeRuntimeStore) GetCatalog(context.Context) (*catalog.CatalogData, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	data := f.catalogData
	return &data, nil
}

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func writeRunConfig(t *testing.T, mainAddr, adminAddr string) (string, *config.Config) {
	t.Helper()
	content := fmt.Sprintf(`server:
  listen_addr: "%s"
  worker_pool_size: 1
  queue_size: 10
admin:
  listen_addr: "%s"
jenkins:
  base_url: "http://127.0.0.1:1"
gitea:
  base_url: "http://127.0.0.1:1/api/v1"
  token: "token"
storage:
  dsn: "postgres://user:pass@localhost:5432/db"
  history_retention: 48h
repositories: []
`, mainAddr, adminAddr)
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := config.Parse([]byte(content))
	if err != nil {
		t.Fatalf("parse config: %v", err)
	}
	return path, cfg
}

func waitHTTP(t *testing.T, url string, method string) {
	t.Helper()
	client := &http.Client{Timeout: 200 * time.Millisecond}
	deadline := time.Now().Add(3 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		req, _ := http.NewRequest(method, url, nil)
		resp, err := client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
			lastErr = fmt.Errorf("status %d", resp.StatusCode)
		} else {
			lastErr = err
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("service at %s did not become available: %v", url, lastErr)
}

func TestRunApplicationOpenStoreError(t *testing.T) {
	path, cfg := writeRunConfig(t, freeAddr(t), freeAddr(t))
	store := newFakeRuntimeStore()
	deps := runDeps{
		openStore: func(context.Context, string, *slog.Logger) (runtimeStore, error) {
			return nil, errors.New("dial postgresql failed")
		},
		newAdminServer: admin.NewServer,
	}
	err := runApplication(context.Background(), path, cfg, admin.Credentials{Username: "a", Password: "b"}, deps, newDiscardLogger())
	if err == nil || !strings.Contains(err.Error(), "open storage") {
		t.Fatalf("expected open storage error, got %v", err)
	}
	_ = store
}

func TestRunApplicationMigrationErrorClosesStore(t *testing.T) {
	path, cfg := writeRunConfig(t, freeAddr(t), freeAddr(t))
	store := newFakeRuntimeStore()
	store.migrateErr = errors.New("migration 2 failed")
	deps := runDeps{
		openStore:      func(context.Context, string, *slog.Logger) (runtimeStore, error) { return store, nil },
		newAdminServer: admin.NewServer,
	}
	err := runApplication(context.Background(), path, cfg, admin.Credentials{Username: "a", Password: "b"}, deps, newDiscardLogger())
	if err == nil || !strings.Contains(err.Error(), "apply migrations") {
		t.Fatalf("expected migration error, got %v", err)
	}
	if store.migrateCalls != 1 || !store.closed {
		t.Fatalf("expected migrate call and store close, calls=%d closed=%v", store.migrateCalls, store.closed)
	}
}

func TestRunApplicationMissingAdminCredentials(t *testing.T) {
	path, cfg := writeRunConfig(t, freeAddr(t), freeAddr(t))
	store := newFakeRuntimeStore()
	deps := runDeps{
		openStore:      func(context.Context, string, *slog.Logger) (runtimeStore, error) { return store, nil },
		newAdminServer: admin.NewServer,
	}
	err := runApplication(context.Background(), path, cfg, admin.Credentials{}, deps, newDiscardLogger())
	if err == nil || !strings.Contains(err.Error(), "admin panel") {
		t.Fatalf("expected admin credentials error, got %v", err)
	}
	if !store.closed {
		t.Fatal("store must be closed on startup failure")
	}
}

func TestRunApplicationStartsAndShutsDownServersAndComponents(t *testing.T) {
	mainAddr := freeAddr(t)
	adminAddr := freeAddr(t)
	path, cfg := writeRunConfig(t, mainAddr, adminAddr)
	store := newFakeRuntimeStore()
	opened := atomic.Int32{}
	deps := runDeps{
		openStore: func(context.Context, string, *slog.Logger) (runtimeStore, error) {
			opened.Add(1)
			return store, nil
		},
		newAdminServer: admin.NewServer,
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- runApplication(ctx, path, cfg, admin.Credentials{Username: "admin", Password: "pass"}, deps, newDiscardLogger())
	}()
	waitHTTP(t, "http://"+mainAddr+"/health", http.MethodGet)
	waitHTTP(t, "http://"+adminAddr+"/login", http.MethodGet)

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runApplication returned error on shutdown: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runApplication did not stop in time")
	}
	if opened.Load() != 1 || store.migrateCalls != 1 || !store.closed {
		t.Fatalf("unexpected lifecycle: opened=%d migrate=%d closed=%v", opened.Load(), store.migrateCalls, store.closed)
	}
	store.mu.Lock()
	retStarted, retStopped := store.retentionStart, store.retentionStop
	store.mu.Unlock()
	if !retStarted || !retStopped {
		t.Fatalf("retention loop must start and stop: start=%v stop=%v", retStarted, retStopped)
	}
	// Ports must be released after graceful shutdown.
	for _, addr := range []string{mainAddr, adminAddr} {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			t.Fatalf("port %s not released: %v", addr, err)
		}
		_ = ln.Close()
	}
}

func TestRunApplicationMainServerErrorStopsAdminServer(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen busy: %v", err)
	}
	defer busy.Close()
	mainAddr := busy.Addr().String()
	adminAddr := freeAddr(t)
	path, cfg := writeRunConfig(t, mainAddr, adminAddr)
	store := newFakeRuntimeStore()
	deps := runDeps{
		openStore:      func(context.Context, string, *slog.Logger) (runtimeStore, error) { return store, nil },
		newAdminServer: admin.NewServer,
	}
	start := time.Now()
	err = runApplication(context.Background(), path, cfg, admin.Credentials{Username: "admin", Password: "pass"}, deps, newDiscardLogger())
	if err == nil {
		t.Fatal("expected main server listen error")
	}
	if time.Since(start) > 4*time.Second {
		t.Fatalf("shutdown took too long: %s", time.Since(start))
	}
	if !store.closed {
		t.Fatal("store must be closed after server error")
	}
	ln, err := net.Listen("tcp", adminAddr)
	if err != nil {
		t.Fatalf("admin server must be stopped after main error: %v", err)
	}
	_ = ln.Close()
}

func TestRunApplicationRealStorageInterfaceCompatibility(t *testing.T) {
	var _ runtimeStore = (*storage.Store)(nil)
	var _ = io.Discard
}
