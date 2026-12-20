//go:build integration

package storage

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/example/gitea-jenkins-webhook/internal/history"
)

func TestIntegrationAutomergeRunsMigrationAndCRUD(t *testing.T) {
	s := newMigratedStore(t)
	ctx := context.Background()
	// idempotent migrate
	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	var reg *string
	if err := s.pool.QueryRow(ctx, "SELECT to_regclass('automerge_runs')").Scan(&reg); err != nil || reg == nil {
		t.Fatalf("automerge_runs table missing: err=%v", err)
	}
	var idx int
	if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM pg_indexes WHERE tablename = 'automerge_runs'").Scan(&idx); err != nil || idx < 4 {
		t.Fatalf("expected >=4 automerge_runs indexes, got %d err=%v", idx, err)
	}
	base := time.Now().UTC().Truncate(time.Second)
	outcomes := []string{
		history.AutomergeOutcomeMerged, history.AutomergeOutcomeUpToDate,
		history.AutomergeOutcomeConflictPRCreated, history.AutomergeOutcomeConflictPRReused,
		history.AutomergeOutcomeError,
	}
	for i, outcome := range outcomes {
		run := history.AutomergeRun{
			StartedAt:  base.Add(-time.Duration(len(outcomes)-i) * time.Minute),
			Repository: "org/repo", RuleName: "rc-to-dev", SourceBranch: "rc", DestinationBranch: "dev",
			SourceSHA: "src", DestinationSHABefore: "before", DestinationSHAAfter: "after",
			Outcome: outcome, ConflictBranch: "automerge/rc-to-dev", PRNumber: int64(i + 1),
			PRURL: "http://pr", Error: "", TriggerSource: history.AutomergeTriggerPush,
			DeliveryID: "11111111-1111-4111-8111-111111111111", DurationMS: 42,
		}
		if i == len(outcomes)-1 {
			run.Error = "boom"
			run.TriggerSource = history.AutomergeTriggerManual
			run.DeliveryID = ""
		}
		if err := s.InsertAutomergeRun(ctx, run); err != nil {
			t.Fatalf("InsertAutomergeRun %s: %v", outcome, err)
		}
	}
	runs, total, err := s.ListAutomergeRuns(ctx, history.AutomergeRunFilter{})
	if err != nil || total != 5 || len(runs) != 5 {
		t.Fatalf("list all: len=%d total=%d err=%v", len(runs), total, err)
	}
	if runs[0].Outcome != history.AutomergeOutcomeError || runs[0].DeliveryID != "" || runs[4].Outcome != history.AutomergeOutcomeMerged {
		t.Fatalf("unexpected order/content: first=%+v last=%+v", runs[0], runs[4])
	}
	one, err := s.GetAutomergeRun(ctx, runs[0].ID)
	if err != nil || one.Error != "boom" || one.TriggerSource != history.AutomergeTriggerManual {
		t.Fatalf("GetAutomergeRun = %+v err=%v", one, err)
	}
	if _, err := s.GetAutomergeRun(ctx, 999999); !errors.Is(err, history.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
	// filters
	filtered, total, err := s.ListAutomergeRuns(ctx, history.AutomergeRunFilter{Outcome: history.AutomergeOutcomeMerged, TriggerSource: history.AutomergeTriggerPush, Repository: "org/repo", RuleName: "rc-to-dev", SourceBranch: "rc", DestinationBranch: "dev"})
	if err != nil || total != 1 || len(filtered) != 1 {
		t.Fatalf("filtered: len=%d total=%d err=%v", len(filtered), total, err)
	}
	from := base.Add(-4*time.Minute - 30*time.Second)
	to := base
	byTime, total, err := s.ListAutomergeRuns(ctx, history.AutomergeRunFilter{From: &from, To: &to, Page: 1, PageSize: 2})
	if err != nil || total < 4 || len(byTime) > 2 {
		t.Fatalf("time/pagination: len=%d total=%d err=%v", len(byTime), total, err)
	}
	// retention deletes old runs, keeps fresh and tables.
	if err := s.InsertAutomergeRun(ctx, history.AutomergeRun{
		StartedAt: base.Add(-48 * time.Hour), Repository: "org/repo", RuleName: "old", SourceBranch: "a", DestinationBranch: "b",
		Outcome: history.AutomergeOutcomeError, TriggerSource: history.AutomergeTriggerPush,
	}); err != nil {
		t.Fatal(err)
	}
	deleted, err := s.CleanupExpired(ctx, base.Add(-24*time.Hour), 1000)
	if err != nil || deleted != 1 {
		t.Fatalf("CleanupExpired deleted=%d err=%v", deleted, err)
	}
	after, total, err := s.ListAutomergeRuns(ctx, history.AutomergeRunFilter{})
	if err != nil || total != 5 || len(after) != 5 {
		t.Fatalf("fresh runs affected: total=%d len=%d err=%v", total, len(after), err)
	}
}
