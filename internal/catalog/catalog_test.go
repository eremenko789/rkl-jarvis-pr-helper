package catalog

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/example/gitea-jenkins-webhook/internal/gitea"
)

type fakeStore struct {
	mu       sync.Mutex
	data     CatalogData
	replaces atomic.Int64
	errorsN  atomic.Int64
	replaced chan struct{}
	errCh    chan struct{}
}

func newFakeStore() *fakeStore {
	return &fakeStore{replaced: make(chan struct{}, 100), errCh: make(chan struct{}, 100)}
}

func (f *fakeStore) ReplaceCatalog(_ context.Context, orgs []string, repos []Repository, at time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.data.Organizations = append([]string(nil), orgs...)
	f.data.Repositories = append([]Repository(nil), repos...)
	f.data.State.LastAttemptAt = &at
	f.data.State.LastSuccessAt = &at
	f.data.State.Status = StatusSuccess
	f.data.State.Error = ""
	f.replaces.Add(1)
	select {
	case f.replaced <- struct{}{}:
	default:
	}
	return nil
}

func (f *fakeStore) RecordSyncError(_ context.Context, at time.Time, msg string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.data.State.LastAttemptAt = &at
	f.data.State.Status = StatusError
	f.data.State.Error = msg
	f.errorsN.Add(1)
	select {
	case f.errCh <- struct{}{}:
	default:
	}
	return nil
}

func (f *fakeStore) GetCatalog(context.Context) (*CatalogData, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	data := f.data
	data.Organizations = append([]string(nil), f.data.Organizations...)
	data.Repositories = append([]Repository(nil), f.data.Repositories...)
	return &data, nil
}

type fakeLister struct {
	mu         sync.Mutex
	orgs       []string
	repos      []gitea.RepositoryInfo
	err        error
	orgCalls   atomic.Int64
	repoCalls  atomic.Int64
	block      chan struct{}
	blockEnter chan struct{}
	blockOnce  sync.Once
}

func (f *fakeLister) ListOrganizations(context.Context) ([]string, error) {
	f.orgCalls.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	return append([]string(nil), f.orgs...), nil
}

func (f *fakeLister) ListAllRepositories(context.Context) ([]gitea.RepositoryInfo, error) {
	f.repoCalls.Add(1)
	if f.block != nil {
		f.blockOnce.Do(func() { close(f.blockEnter) })
		<-f.block
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	return append([]gitea.RepositoryInfo(nil), f.repos...), nil
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func waitReplaced(t *testing.T, store *fakeStore) {
	t.Helper()
	select {
	case <-store.replaced:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for catalog replace")
	}
}

func waitError(t *testing.T, store *fakeStore) {
	t.Helper()
	select {
	case <-store.errCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for catalog error")
	}
}

func TestServiceInitialAndManualSync(t *testing.T) {
	store := newFakeStore()
	lister := &fakeLister{
		orgs: []string{"org-a"},
		repos: []gitea.RepositoryInfo{
			{FullName: "org-a/repo-1", Owner: "org-a", Name: "repo-1", HTMLURL: "https://g/org-a/repo-1"},
		},
	}
	svc := NewService(store, lister, 0, discardLogger())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		svc.Run(ctx)
		close(done)
	}()
	waitReplaced(t, store)

	data, _ := store.GetCatalog(ctx)
	if len(data.Organizations) != 1 || len(data.Repositories) != 1 || data.State.Status != StatusSuccess {
		t.Fatalf("unexpected catalog after initial sync: %+v", data)
	}

	// Manual trigger works even when background interval is disabled.
	time.Sleep(20 * time.Millisecond)
	svc.Trigger()
	waitReplaced(t, store)
	if store.replaces.Load() != 2 {
		t.Fatalf("expected 2 syncs, got %d", store.replaces.Load())
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not stop on cancel")
	}
}

func TestServiceBackgroundIntervalAndDisabled(t *testing.T) {
	store := newFakeStore()
	now := time.Now().UTC()
	store.data.State.LastSuccessAt = &now
	store.data.State.Status = StatusSuccess
	lister := &fakeLister{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		NewService(store, lister, 20*time.Millisecond, discardLogger()).Run(ctx)
		close(done)
	}()
	waitReplaced(t, store)
	waitReplaced(t, store)
	cancel()
	<-done

	store2 := newFakeStore()
	store2.data.State.LastSuccessAt = &now
	store2.data.State.Status = StatusSuccess
	lister2 := &fakeLister{}
	ctx2, cancel2 := context.WithCancel(context.Background())
	done2 := make(chan struct{})
	go func() {
		NewService(store2, lister2, 0, discardLogger()).Run(ctx2)
		close(done2)
	}()
	time.Sleep(60 * time.Millisecond)
	cancel2()
	<-done2
	if lister2.repoCalls.Load() != 0 || store2.replaces.Load() != 0 {
		t.Fatalf("disabled background must not sync, calls=%d replaces=%d", lister2.repoCalls.Load(), store2.replaces.Load())
	}
	// Manual trigger still works with 0s interval.
	svc2 := NewService(store2, lister2, 0, discardLogger())
	ctx3, cancel3 := context.WithCancel(context.Background())
	done3 := make(chan struct{})
	go func() {
		svc2.Run(ctx3)
		close(done3)
	}()
	time.Sleep(10 * time.Millisecond)
	svc2.Trigger()
	waitReplaced(t, store2)
	cancel3()
	<-done3
}

func TestServiceCoalescesConcurrentTriggers(t *testing.T) {
	store := newFakeStore()
	now := time.Now().UTC()
	store.data.State.LastSuccessAt = &now
	lister := &fakeLister{block: make(chan struct{}), blockEnter: make(chan struct{})}
	svc := NewService(store, lister, 0, discardLogger())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		svc.Run(ctx)
		close(done)
	}()
	time.Sleep(10 * time.Millisecond)
	svc.Trigger()
	select {
	case <-lister.blockEnter:
	case <-time.After(2 * time.Second):
		t.Fatal("sync did not start")
	}
	for i := 0; i < 5; i++ {
		svc.Trigger()
	}
	close(lister.block)
	waitReplaced(t, store)
	time.Sleep(30 * time.Millisecond)
	if lister.repoCalls.Load() != 1 || store.replaces.Load() != 1 {
		t.Fatalf("concurrent triggers must coalesce: repoCalls=%d replaces=%d", lister.repoCalls.Load(), store.replaces.Load())
	}
	cancel()
	<-done
}

func TestServiceErrorKeepsCacheAndRecordsError(t *testing.T) {
	store := newFakeStore()
	store.data.Organizations = []string{"org-old"}
	store.data.Repositories = []Repository{{FullName: "org-old/repo", Owner: "org-old", Name: "repo"}}
	store.data.State.Status = StatusSuccess
	lister := &fakeLister{err: errors.New("access denied: status 403 Forbidden")}
	svc := NewService(store, lister, 0, discardLogger())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		svc.Run(ctx)
		close(done)
	}()
	// no LastSuccessAt -> initial sync fails
	waitError(t, store)
	data, _ := store.GetCatalog(ctx)
	if len(data.Organizations) != 1 || data.Organizations[0] != "org-old" || len(data.Repositories) != 1 {
		t.Fatalf("failed sync must preserve previous cache: %+v", data)
	}
	if data.State.Status != StatusError || !strings.Contains(data.State.Error, "403") {
		t.Fatalf("unexpected error state: %+v", data.State)
	}
	if strings.Contains(data.State.Error, "super-secret-token") {
		t.Fatalf("token leaked: %q", data.State.Error)
	}
	cancel()
	<-done
}

func TestServiceSaveErrorRecorded(t *testing.T) {
	store := &replaceErrorStore{fakeStore: newFakeStore()}
	lister := &fakeLister{}
	svc := NewService(store, lister, 0, discardLogger())
	svc.syncOnce(context.Background())
	if store.errorsN.Load() != 1 {
		t.Fatalf("expected sync error recorded on save failure, got %d", store.errorsN.Load())
	}
}

type replaceErrorStore struct {
	*fakeStore
}

func (s *replaceErrorStore) ReplaceCatalog(context.Context, []string, []Repository, time.Time) error {
	return errors.New("db write failed")
}
