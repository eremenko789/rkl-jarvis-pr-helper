package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/example/gitea-jenkins-webhook/internal/admin"
	"github.com/example/gitea-jenkins-webhook/internal/config"
	"github.com/example/gitea-jenkins-webhook/internal/metrics"
	"github.com/example/gitea-jenkins-webhook/internal/mirror"
)

type runFakeMirror struct {
	mu         sync.Mutex
	prepared   []string
	prepareErr error
	order      *[]string
	orderMu    *sync.Mutex
}

func (f *runFakeMirror) record(s string) {
	if f.order == nil {
		return
	}
	f.orderMu.Lock()
	*f.order = append(*f.order, s)
	f.orderMu.Unlock()
}
func (f *runFakeMirror) SyncRepository(ctx context.Context, repo string) error {
	f.mu.Lock()
	f.prepared = append(f.prepared, repo)
	err := f.prepareErr
	f.mu.Unlock()
	f.record("prepare:" + repo)
	return err
}
func (f *runFakeMirror) SyncAndListBranches(context.Context, string) ([]mirror.BranchInfo, error) {
	return nil, nil
}
func (f *runFakeMirror) CheckMerge(context.Context, string, string, string) (mirror.Result, error) {
	return mirror.Result{UpToDate: true}, nil
}
func (f *runFakeMirror) ResolveBranch(context.Context, string, string) (string, error) {
	return "", errors.New("not found")
}
func (f *runFakeMirror) IsAncestor(context.Context, string, string, string) (bool, error) {
	return false, nil
}
func (f *runFakeMirror) ListMirrors() ([]mirror.MirrorInfo, error) { return nil, nil }
func (f *runFakeMirror) ListBranches(context.Context, string) ([]mirror.BranchInfo, error) {
	return nil, nil
}
func (f *runFakeMirror) Prune(context.Context, string) error  { return nil }
func (f *runFakeMirror) Delete(context.Context, string) error { return nil }

func writeAutomergeRunConfig(t *testing.T, mainAddr, adminAddr, mirrorDir string) (string, *config.Config) {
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
  mirror_dir: "%s"
storage:
  dsn: "postgres://user:pass@localhost:5432/db"
repositories:
  - name: "org/repo"
    automerge:
      - name: "rc-to-dev"
        source_branches: ["^rc$"]
        destination_branches: ["^dev$"]
`, mainAddr, adminAddr, mirrorDir)
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Parse([]byte(content))
	if err != nil {
		t.Fatal(err)
	}
	return path, cfg
}

func TestRunApplicationAutomergePreparationErrors(t *testing.T) {
	manualAddr := freeAddr(t)
	adminAddr := freeAddr(t)
	dir := t.TempDir()
	path, cfg := writeAutomergeRunConfig(t, manualAddr, adminAddr, dir)

	t.Run("git check error", func(t *testing.T) {
		store := newFakeRuntimeStore()
		called := false
		deps := defaultRunDeps()
		deps.openStore = func(context.Context, string, *slog.Logger) (runtimeStore, error) { return store, nil }
		deps.checkGit = func(context.Context) error { return errors.New("no git") }
		deps.prepareDir = func(string) error { called = true; return nil }
		err := runApplication(context.Background(), path, cfg, admin.Credentials{Username: "a", Password: "b"}, deps, newDiscardLogger())
		if err == nil || !strings.Contains(err.Error(), "git check") {
			t.Fatalf("expected git check error, got %v", err)
		}
		if called {
			t.Fatal("dir should not be prepared after git check failure")
		}
		if !store.closed {
			t.Fatal("store must close")
		}
	})

	t.Run("mirror dir error", func(t *testing.T) {
		store := newFakeRuntimeStore()
		deps := defaultRunDeps()
		deps.openStore = func(context.Context, string, *slog.Logger) (runtimeStore, error) { return store, nil }
		deps.checkGit = func(context.Context) error { return nil }
		deps.prepareDir = func(dir string) error { return errors.New("read-only") }
		err := runApplication(context.Background(), path, cfg, admin.Credentials{Username: "a", Password: "b"}, deps, newDiscardLogger())
		if err == nil || !strings.Contains(err.Error(), "prepare mirror directory") {
			t.Fatalf("expected mirror dir error, got %v", err)
		}
	})

	t.Run("mirror prepare sync error", func(t *testing.T) {
		store := newFakeRuntimeStore()
		fm := &runFakeMirror{prepareErr: errors.New("fetch failed")}
		deps := defaultRunDeps()
		deps.openStore = func(context.Context, string, *slog.Logger) (runtimeStore, error) { return store, nil }
		deps.checkGit = func(context.Context) error { return nil }
		deps.prepareDir = func(dir string) error { return os.MkdirAll(dir, 0o755) }
		deps.newMirror = func(*config.Config, *slog.Logger, *metrics.Metrics) (mirrorService, error) {
			return fm, nil
		}
		err := runApplication(context.Background(), path, cfg, admin.Credentials{Username: "a", Password: "b"}, deps, newDiscardLogger())
		if err == nil || !strings.Contains(err.Error(), "prepare automerge mirrors") {
			t.Fatalf("expected prepare mirrors error, got %v", err)
		}
		if len(fm.prepared) != 1 || fm.prepared[0] != "org/repo" {
			t.Fatalf("prepared = %v", fm.prepared)
		}
	})
}

func TestRunApplicationAutomergeSuccessPreparesBeforeServers(t *testing.T) {
	mainAddr := freeAddr(t)
	adminAddr := freeAddr(t)
	dir := t.TempDir()
	path, cfg := writeAutomergeRunConfig(t, mainAddr, adminAddr, dir)
	store := newFakeRuntimeStore()
	fm := &runFakeMirror{}
	var order []string
	var orderMu sync.Mutex
	fm.order = &order
	fm.orderMu = &orderMu
	mirrorCreated := false
	deps := defaultRunDeps()
	deps.openStore = func(context.Context, string, *slog.Logger) (runtimeStore, error) { return store, nil }
	deps.checkGit = func(context.Context) error {
		orderMu.Lock()
		order = append(order, "checkgit")
		orderMu.Unlock()
		return nil
	}
	deps.prepareDir = func(d string) error {
		orderMu.Lock()
		order = append(order, "preparedir")
		orderMu.Unlock()
		return os.MkdirAll(d, 0o755)
	}
	deps.newMirror = func(*config.Config, *slog.Logger, *metrics.Metrics) (mirrorService, error) {
		mirrorCreated = true
		return fm, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- runApplication(ctx, path, cfg, admin.Credentials{Username: "admin", Password: "pass"}, deps, newDiscardLogger())
	}()
	waitHTTP(t, "http://"+mainAddr+"/health", http.MethodGet)
	waitHTTP(t, "http://"+adminAddr+"/login", http.MethodGet)
	orderMu.Lock()
	prepIdx := -1
	for i, s := range order {
		if s == "prepare:org/repo" {
			prepIdx = i
		}
	}
	hasCheck := len(order) > 0 && order[0] == "checkgit"
	orderMu.Unlock()
	if !mirrorCreated || !hasCheck || prepIdx < 0 || len(fm.prepared) != 1 {
		t.Fatalf("preparation not executed: created=%v order=%v prepared=%v", mirrorCreated, order, fm.prepared)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("shutdown error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("did not shut down")
	}
}

func TestRunApplicationWithoutAutomergeSkipsPreparation(t *testing.T) {
	mainAddr := freeAddr(t)
	adminAddr := freeAddr(t)
	path, cfg := writeRunConfig(t, mainAddr, adminAddr)
	store := newFakeRuntimeStore()
	called := false
	deps := defaultRunDeps()
	deps.openStore = func(context.Context, string, *slog.Logger) (runtimeStore, error) { return store, nil }
	deps.checkGit = func(context.Context) error { called = true; return errors.New("must not be called") }
	deps.prepareDir = func(string) error { called = true; return errors.New("must not be called") }
	deps.newMirror = func(*config.Config, *slog.Logger, *metrics.Metrics) (mirrorService, error) {
		called = true
		return nil, errors.New("must not be called")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- runApplication(ctx, path, cfg, admin.Credentials{Username: "admin", Password: "pass"}, deps, newDiscardLogger())
	}()
	waitHTTP(t, "http://"+mainAddr+"/health", http.MethodGet)
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("shutdown error: %v", err)
	}
	if called {
		t.Fatal("automerge preparation must be skipped without rules")
	}
}

func writeCheckAutomergeConfig(t *testing.T, jenkinsURL, giteaURL, mirrorDir string) string {
	t.Helper()
	content := fmt.Sprintf(`server:
  listen_addr: ":0"
  webhook_secret: "s"
  worker_pool_size: 1
  queue_size: 10
jenkins:
  base_url: "%s"
gitea:
  base_url: "%s"
  token: "test-token"
  mirror_dir: "%s"
  git_binary: "/custom/git"
  git_command_timeout: 10s
storage:
  dsn: "postgres://user:pass@localhost:5432/db"
repositories:
  - name: "org/repo"
    automerge:
      - name: "rc-to-dev"
        source_branches: ["^rc$"]
        destination_branches: ["^dev$"]
`, jenkinsURL, giteaURL, mirrorDir)
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRunCheckAutomergeEnvironment(t *testing.T) {
	jenkinsSrv := newJenkinsMockServer(t)
	giteaSrv := newGiteaMockServer(t)
	dir := t.TempDir()
	configPath := writeCheckAutomergeConfig(t, jenkinsSrv.URL, giteaSrv.URL, dir)

	origGit, origDir := checkAutomergeGitSupport, checkMirrorDirWritable
	t.Cleanup(func() { checkAutomergeGitSupport, checkMirrorDirWritable = origGit, origDir })

	gotGitBinary := ""
	checkAutomergeGitSupport = func(_ context.Context, binary string) error { gotGitBinary = binary; return nil }
	checkMirrorDirWritable = checkMirrorDir
	var stdout, stderr bytes.Buffer
	code := runCheck(configPath, newDiscardLogger(), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected success code 0, got %d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	if gotGitBinary != "/custom/git" {
		t.Fatalf("git check binary = %q, want /custom/git", gotGitBinary)
	}
	if !strings.Contains(stdout.String(), "✓ Git supports merge-tree --write-tree") || !strings.Contains(stdout.String(), "is writable") {
		t.Fatalf("expected automerge checks success:\n%s", stdout.String())
	}

	// Git failure -> code 1.
	checkAutomergeGitSupport = func(context.Context, string) error { return errors.New("unsupported") }
	stdout.Reset()
	stderr.Reset()
	code = runCheck(configPath, newDiscardLogger(), &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "Automerge git check failed") {
		t.Fatalf("expected git failure code 1, code=%d stderr=%s", code, stderr.String())
	}

	// Mirror directory missing -> code 1.
	checkAutomergeGitSupport = func(context.Context, string) error { return nil }
	checkMirrorDirWritable = checkMirrorDir
	configPath2 := writeCheckAutomergeConfig(t, jenkinsSrv.URL, giteaSrv.URL, filepath.Join(dir, "missing"))
	stdout.Reset()
	stderr.Reset()
	code = runCheck(configPath2, newDiscardLogger(), &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "Automerge mirror directory check failed") {
		t.Fatalf("expected mirror dir failure code 1, code=%d stderr=%s", code, stderr.String())
	}

	// Without rules checks skipped without warnings.
	paths := writeCheckConfig(t, jenkinsSrv.URL, giteaSrv.URL, `webhook_secret: "s"`)
	checkAutomergeGitSupport = func(context.Context, string) error { t.Fatal("git check must be skipped"); return nil }
	checkMirrorDirWritable = func(string) error { t.Fatal("mirror dir check must be skipped"); return nil }
	stdout.Reset()
	stderr.Reset()
	code = runCheck(paths, newDiscardLogger(), &stdout, &stderr)
	if code != 0 || strings.Contains(stdout.String(), "Git supports") || strings.Contains(stdout.String(), "Mirror directory") {
		t.Fatalf("automerge checks not skipped: code=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
}
