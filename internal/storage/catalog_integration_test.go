//go:build integration

package storage

import (
	"context"
	"testing"
	"time"

	"github.com/example/gitea-jenkins-webhook/internal/catalog"
)

func TestIntegrationCatalogReplaceAndError(t *testing.T) {
	s := newMigratedStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	repos := []catalog.Repository{
		{FullName: "org-a/repo-1", Owner: "org-a", Name: "repo-1", HTMLURL: "https://g/org-a/repo-1"},
		{FullName: "user/repo-2", Owner: "user", Name: "repo-2", HTMLURL: "https://g/user/repo-2", Archived: true},
	}
	if err := s.ReplaceCatalog(ctx, []string{"org-a", "org-b"}, repos, now); err != nil {
		t.Fatalf("ReplaceCatalog: %v", err)
	}
	data, err := s.GetCatalog(ctx)
	if err != nil {
		t.Fatalf("GetCatalog: %v", err)
	}
	if len(data.Organizations) != 2 || data.Organizations[0] != "org-a" || len(data.Repositories) != 2 || !data.Repositories[1].Archived {
		t.Fatalf("unexpected catalog: %+v", data)
	}
	if data.State.Status != catalog.StatusSuccess || data.State.LastSuccessAt == nil || data.State.LastAttemptAt == nil {
		t.Fatalf("unexpected sync state: %+v", data.State)
	}

	// Second sync removes stale entries.
	later := now.Add(time.Minute)
	if err := s.ReplaceCatalog(ctx, []string{"org-b"}, []catalog.Repository{repos[0]}, later); err != nil {
		t.Fatalf("second ReplaceCatalog: %v", err)
	}
	data, err = s.GetCatalog(ctx)
	if err != nil {
		t.Fatalf("GetCatalog second: %v", err)
	}
	if len(data.Organizations) != 1 || data.Organizations[0] != "org-b" || len(data.Repositories) != 1 || data.Repositories[0].FullName != "org-a/repo-1" {
		t.Fatalf("unexpected catalog after second sync: %+v", data)
	}

	// Error keeps previous cache and last success, updates status and error.
	attempt := later.Add(time.Minute)
	if err := s.RecordSyncError(ctx, attempt, "access denied: status 403 Forbidden"); err != nil {
		t.Fatalf("RecordSyncError: %v", err)
	}
	data, err = s.GetCatalog(ctx)
	if err != nil {
		t.Fatalf("GetCatalog after error: %v", err)
	}
	if len(data.Organizations) != 1 || data.Organizations[0] != "org-b" || len(data.Repositories) != 1 {
		t.Fatalf("error must preserve cache: %+v", data)
	}
	if data.State.Status != catalog.StatusError || data.State.Error == "" || data.State.LastSuccessAt == nil || !data.State.LastSuccessAt.Equal(later) {
		t.Fatalf("unexpected state after error: %+v", data.State)
	}

	// Catalog survives empty replace and errors from closed store don't panic.
	s.Close()
	if _, err := s.GetCatalog(ctx); err == nil {
		t.Fatal("expected error from closed store")
	}
}
