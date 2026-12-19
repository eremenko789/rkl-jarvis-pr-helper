//go:build integration

package storage

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/example/gitea-jenkins-webhook/internal/history"
)

func testDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("TEST_DATABASE_DSN not set, skipping PostgreSQL integration test")
	}
	return dsn
}

func openRaw(t *testing.T) *Store {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := Open(ctx, testDSN(t), nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return s
}

func resetSchema(t *testing.T, s *Store) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := s.pool.Exec(ctx, "DROP SCHEMA public CASCADE; CREATE SCHEMA public"); err != nil {
		t.Fatalf("reset schema: %v", err)
	}
}

func newMigratedStore(t *testing.T) *Store {
	t.Helper()
	s := openRaw(t)
	t.Cleanup(s.Close)
	resetSchema(t, s)
	if err := s.Migrate(context.Background()); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	return s
}

func TestIntegrationOpenPingAndErrors(t *testing.T) {
	s := openRaw(t)
	t.Cleanup(s.Close)
	if err := s.Ping(context.Background()); err != nil {
		t.Fatalf("Ping: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := Open(ctx, "postgres://user:supersecret@127.0.0.1:1/db?connect_timeout=1", nil)
	if err == nil {
		t.Fatal("expected error for unreachable PostgreSQL")
	}
	if strings.Contains(err.Error(), "supersecret") {
		t.Fatalf("password leaked: %v", err)
	}

	s.Close()
	if err := s.Ping(context.Background()); err == nil {
		t.Fatal("expected error after Close")
	}
}

func TestIntegrationMigrations(t *testing.T) {
	s := openRaw(t)
	t.Cleanup(s.Close)
	resetSchema(t, s)
	if err := s.Migrate(context.Background()); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if err := s.Migrate(context.Background()); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}

	ctx := context.Background()
	var count int
	if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM schema_migrations").Scan(&count); err != nil {
		t.Fatalf("count migrations: %v", err)
	}
	if count == 0 {
		t.Fatal("expected applied migrations")
	}
	for _, table := range []string{"webhook_deliveries", "webhook_check_results", "webhook_trigger_results", "gitea_organizations", "gitea_repositories", "gitea_sync_state"} {
		var reg *string
		if err := s.pool.QueryRow(ctx, "SELECT to_regclass($1)", table).Scan(&reg); err != nil || reg == nil {
			t.Fatalf("table %s not created (err=%v)", table, err)
		}
	}
	var idx int
	if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM pg_indexes WHERE tablename = 'webhook_deliveries'").Scan(&idx); err != nil || idx < 5 {
		t.Fatalf("expected delivery indexes, got %d err=%v", idx, err)
	}

	// Failing migration is rolled back and does not partially apply.
	resetSchema(t, s)
	fsys := fstest.MapFS{
		"migrations/0001_ok.sql":  &fstest.MapFile{Data: []byte("CREATE TABLE t_ok (id int);")},
		"migrations/0002_bad.sql": &fstest.MapFile{Data: []byte("CREATE TABLE t_bad (id int); SELECT * FROM missing_table;")},
	}
	if err := applyMigrations(ctx, s.pool, fsys); err == nil {
		t.Fatal("expected migration error")
	}
	var okTable, badTable *string
	_ = s.pool.QueryRow(ctx, "SELECT to_regclass('t_ok')").Scan(&okTable)
	_ = s.pool.QueryRow(ctx, "SELECT to_regclass('t_bad')").Scan(&badTable)
	if okTable == nil {
		t.Fatal("first migration should be applied")
	}
	if badTable != nil {
		t.Fatal("failing migration must be rolled back")
	}
	var versions int
	if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM schema_migrations").Scan(&versions); err != nil || versions != 1 {
		t.Fatalf("expected only 1 recorded migration, got %d err=%v", versions, err)
	}
}

func TestIntegrationHistoryAndRetention(t *testing.T) {
	s := newMigratedStore(t)
	ctx := context.Background()
	base := time.Now().UTC().Truncate(time.Second)

	insert := func(d history.Delivery) {
		t.Helper()
		if err := s.InsertDelivery(ctx, d); err != nil {
			t.Fatalf("InsertDelivery(%s): %v", d.ID, err)
		}
	}
	complete := func(id, status, ignoredReason string, duration int64, at time.Time) {
		t.Helper()
		if err := s.CompleteDelivery(ctx, id, status, ignoredReason, duration, at); err != nil {
			t.Fatalf("CompleteDelivery(%s): %v", id, err)
		}
	}

	insert(history.Delivery{
		ID: "11111111-1111-4111-8111-111111111111", ReceivedAt: base.Add(-40 * 24 * time.Hour),
		HTTPStatus: 202, Outcome: history.OutcomeAccepted, Repository: "org-a/repo-1", Organization: "org-a",
		Action: "opened", PRNumber: 1, Sender: "alice", EventHeader: "pull_request",
		RequestHeaders: map[string]string{"X-Test": "v", "Cookie": "[REDACTED]"}, RequestBody: `{"title":"old"}`,
	})
	complete("11111111-1111-4111-8111-111111111111", history.ProcessingProcessed, "", 100, base.Add(-40*24*time.Hour))
	insert(history.Delivery{
		ID: "22222222-2222-4222-8222-222222222222", ReceivedAt: base.Add(-30 * time.Minute),
		HTTPStatus: 202, Outcome: history.OutcomeAccepted, Repository: "org-a/repo-1", Organization: "org-a",
		Action: "synchronized", PRNumber: 2, Sender: "bob", EventHeader: "pull_request",
		RequestHeaders: map[string]string{"X-Test": "fresh"}, RequestBody: `{"title":"fresh"}`,
	})
	complete("22222222-2222-4222-8222-222222222222", history.ProcessingProcessed, "", 300, base.Add(-30*time.Minute))
	if err := s.InsertCheckResult(ctx, history.CheckResult{DeliveryID: "22222222-2222-4222-8222-222222222222", Name: "c2", Type: "file_blacklist", Context: "checks/c2", Outcome: history.ResultFailure, Description: "bad", DurationMS: 12}); err != nil {
		t.Fatalf("InsertCheckResult: %v", err)
	}
	if err := s.InsertTriggerResult(ctx, history.TriggerResult{DeliveryID: "22222222-2222-4222-8222-222222222222", Name: "t2", Type: "jenkins_job_link", Outcome: history.ResultSuccess, JobName: "job-2", JobURL: "https://j/2", CommentBody: "done", DurationMS: 42}); err != nil {
		t.Fatalf("InsertTriggerResult: %v", err)
	}
	if err := s.InsertCheckResult(ctx, history.CheckResult{DeliveryID: "11111111-1111-4111-8111-111111111111", Name: "c1", Type: "file_blacklist", Outcome: history.ResultSuccess, DurationMS: 5}); err != nil {
		t.Fatalf("InsertCheckResult old: %v", err)
	}

	// Accepted inserted then corrected to rejected.
	insert(history.Delivery{
		ID: "33333333-3333-4333-8333-333333333333", ReceivedAt: base.Add(-20 * time.Minute),
		HTTPStatus: 202, Outcome: history.OutcomeAccepted, Repository: "org-b/repo-2", Organization: "org-b",
		Action: "opened", PRNumber: 3, RequestHeaders: map[string]string{},
	})
	if err := s.UpdateDeliveryOutcome(ctx, "33333333-3333-4333-8333-333333333333", 401, history.OutcomeRejected, history.RejectReasonInvalidSignature); err != nil {
		t.Fatalf("UpdateDeliveryOutcome: %v", err)
	}
	if err := s.UpdateDeliveryOutcome(ctx, "missing-id", 400, history.OutcomeRejected, "x"); err == nil {
		t.Fatal("expected error updating missing delivery")
	}

	insert(history.Delivery{
		ID: "44444444-4444-4444-8444-444444444444", ReceivedAt: base.Add(-15 * time.Minute),
		HTTPStatus: 400, Outcome: history.OutcomeRejected, RejectReason: history.RejectReasonInvalidPayload,
		RequestHeaders: map[string]string{}, RequestBody: "not-json",
	})
	insert(history.Delivery{
		ID: "55555555-5555-4555-8555-555555555555", ReceivedAt: base.Add(-10 * time.Minute),
		HTTPStatus: 202, Outcome: history.OutcomeAccepted, ProcessingStatus: history.ProcessingIgnored,
		IgnoredReason: history.IgnoredReasonUnconfiguredRepository, RequestHeaders: map[string]string{},
	})
	insert(history.Delivery{
		ID: "66666666-6666-4666-8666-666666666666", ReceivedAt: base.Add(-5 * time.Minute),
		HTTPStatus: 202, Outcome: history.OutcomeAccepted, Repository: "org-a/repo-1", Organization: "org-a",
		Action: "opened", ProcessingStatus: history.ProcessingIgnored, IgnoredReason: history.IgnoredReasonDisabledRepository,
		RequestHeaders: map[string]string{},
	})

	// List/filter/pagination checks.
	all, total, err := s.ListDeliveries(ctx, history.DeliveryFilter{})
	if err != nil {
		t.Fatalf("ListDeliveries: %v", err)
	}
	if total != 6 || len(all) != 6 {
		t.Fatalf("expected 6 deliveries, got total=%d len=%d", total, len(all))
	}
	if all[0].ID != "66666666-6666-4666-8666-666666666666" {
		t.Fatalf("expected newest first ordering, got %s", all[0].ID)
	}
	orgA, orgATotal, err := s.ListDeliveries(ctx, history.DeliveryFilter{Organization: "org-a"})
	if err != nil || orgATotal != 3 || len(orgA) != 3 {
		t.Fatalf("filter org-a: total=%d len=%d err=%v", orgATotal, len(orgA), err)
	}
	repo1, repoTotal, err := s.ListDeliveries(ctx, history.DeliveryFilter{Repository: "org-a/repo-1"})
	if err != nil || repoTotal != 3 || len(repo1) != 3 {
		t.Fatalf("filter repo: total=%d len=%d err=%v", repoTotal, len(repo1), err)
	}
	rejected, rejectedTotal, err := s.ListDeliveries(ctx, history.DeliveryFilter{Outcome: history.OutcomeRejected})
	if err != nil || rejectedTotal != 2 || len(rejected) != 2 {
		t.Fatalf("filter rejected: total=%d len=%d err=%v", rejectedTotal, len(rejected), err)
	}
	byReason, reasonTotal, err := s.ListDeliveries(ctx, history.DeliveryFilter{RejectReason: history.RejectReasonInvalidPayload})
	if err != nil || reasonTotal != 1 || len(byReason) != 1 || byReason[0].ID != "44444444-4444-4444-8444-444444444444" {
		t.Fatalf("filter reason: total=%d len=%d err=%v", reasonTotal, len(byReason), err)
	}
	ignored, ignoredTotal, err := s.ListDeliveries(ctx, history.DeliveryFilter{ProcessingStatus: history.ProcessingIgnored})
	if err != nil || ignoredTotal != 2 || len(ignored) != 2 {
		t.Fatalf("filter ignored: total=%d len=%d err=%v", ignoredTotal, len(ignored), err)
	}
	ignoredDisabled, disabledTotal, err := s.ListDeliveries(ctx, history.DeliveryFilter{IgnoredReason: history.IgnoredReasonDisabledRepository})
	if err != nil || disabledTotal != 1 || len(ignoredDisabled) != 1 {
		t.Fatalf("filter ignored reason: total=%d len=%d err=%v", disabledTotal, len(ignoredDisabled), err)
	}
	action, actionTotal, err := s.ListDeliveries(ctx, history.DeliveryFilter{Action: "synchronized"})
	if err != nil || actionTotal != 1 || len(action) != 1 || action[0].ID != "22222222-2222-4222-8222-222222222222" {
		t.Fatalf("filter action: total=%d len=%d err=%v", actionTotal, len(action), err)
	}
	pr := int64(3)
	byPR, prTotal, err := s.ListDeliveries(ctx, history.DeliveryFilter{PRNumber: &pr})
	if err != nil || prTotal != 1 || len(byPR) != 1 || byPR[0].ID != "33333333-3333-4333-8333-333333333333" {
		t.Fatalf("filter pr: total=%d len=%d err=%v", prTotal, len(byPR), err)
	}
	from := base.Add(-25 * time.Minute)
	to := base.Add(-16 * time.Minute)
	byTime, timeTotal, err := s.ListDeliveries(ctx, history.DeliveryFilter{From: &from, To: &to})
	if err != nil || timeTotal != 1 || len(byTime) != 1 || byTime[0].ID != "33333333-3333-4333-8333-333333333333" {
		t.Fatalf("filter time: total=%d len=%d err=%v", timeTotal, len(byTime), err)
	}
	page2, pageTotal, err := s.ListDeliveries(ctx, history.DeliveryFilter{Page: 2, PageSize: 2})
	if err != nil || pageTotal != 6 || len(page2) != 2 || page2[0].ID != "44444444-4444-4444-8444-444444444444" || page2[1].ID != "33333333-3333-4333-8333-333333333333" {
		t.Fatalf("pagination: total=%d len=%d err=%v", pageTotal, len(page2), err)
	}

	// Detail.
	detail, err := s.GetDeliveryDetail(ctx, "22222222-2222-4222-8222-222222222222")
	if err != nil {
		t.Fatalf("GetDeliveryDetail: %v", err)
	}
	if detail.Repository != "org-a/repo-1" || detail.RequestBody != `{"title":"fresh"}` || len(detail.Checks) != 1 || len(detail.Triggers) != 1 {
		t.Fatalf("unexpected detail: %+v", detail)
	}
	if detail.Checks[0].Name != "c2" || detail.Triggers[0].JobName != "job-2" || detail.Triggers[0].CommentBody != "done" {
		t.Fatalf("unexpected results: %+v %+v", detail.Checks, detail.Triggers)
	}
	if _, err := s.GetDeliveryDetail(ctx, "00000000-0000-4000-8000-000000000000"); !errors.Is(err, history.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
	if _, err := s.GetDeliveryDetail(ctx, "not-a-uuid"); !errors.Is(err, history.ErrNotFound) {
		t.Fatalf("invalid UUID must return ErrNotFound, got %v", err)
	}

	// Retention deletes old deliveries and cascades results.
	deleted, err := s.CleanupExpired(ctx, base.Add(-30*24*time.Hour), 1000)
	if err != nil || deleted != 1 {
		t.Fatalf("CleanupExpired deleted=%d err=%v", deleted, err)
	}
	if _, err := s.GetDeliveryDetail(ctx, "11111111-1111-4111-8111-111111111111"); !errors.Is(err, history.ErrNotFound) {
		t.Fatalf("old delivery should be deleted: %v", err)
	}
	var oldChecks int
	if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM webhook_check_results WHERE delivery_id = '11111111-1111-4111-8111-111111111111'").Scan(&oldChecks); err != nil || oldChecks != 0 {
		t.Fatalf("old check results must cascade delete: count=%d err=%v", oldChecks, err)
	}
	if _, err := s.GetDeliveryDetail(ctx, "22222222-2222-4222-8222-222222222222"); err != nil {
		t.Fatalf("fresh delivery must remain: %v", err)
	}
}

func TestIntegrationStatistics(t *testing.T) {
	s := newMigratedStore(t)
	ctx := context.Background()
	base := time.Now().UTC().Truncate(time.Second)

	insert := func(d history.Delivery) {
		t.Helper()
		if err := s.InsertDelivery(ctx, d); err != nil {
			t.Fatalf("InsertDelivery(%s): %v", d.ID, err)
		}
	}
	complete := func(id, status, ignoredReason string, duration int64, at time.Time) {
		t.Helper()
		if err := s.CompleteDelivery(ctx, id, status, ignoredReason, duration, at); err != nil {
			t.Fatalf("CompleteDelivery(%s): %v", id, err)
		}
	}
	addCheck := func(id, name, typ, outcome, desc, errText string, dur int64) {
		t.Helper()
		if err := s.InsertCheckResult(ctx, history.CheckResult{DeliveryID: id, Name: name, Type: typ, Context: "ctx", Outcome: outcome, Description: desc, Error: errText, DurationMS: dur}); err != nil {
			t.Fatalf("InsertCheckResult: %v", err)
		}
	}
	addTrigger := func(id, name, typ, outcome, errText string, dur int64) {
		t.Helper()
		if err := s.InsertTriggerResult(ctx, history.TriggerResult{DeliveryID: id, Name: name, Type: typ, Outcome: outcome, Error: errText, DurationMS: dur}); err != nil {
			t.Fatalf("InsertTriggerResult: %v", err)
		}
	}

	id1 := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	id2 := "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	id3 := "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	id4 := "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	id5 := "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"
	id6 := "ffffffff-ffff-4fff-8fff-ffffffffffff"
	id7 := "12121212-1212-4121-8121-121212121212"

	insert(history.Delivery{ID: id1, ReceivedAt: base.Add(-2 * time.Hour), HTTPStatus: 202, Outcome: history.OutcomeAccepted, Repository: "org-a/repo-1", Organization: "org-a", Action: "opened", PRNumber: 1})
	complete(id1, history.ProcessingProcessed, "", 100, base.Add(-2*time.Hour))
	addCheck(id1, "check-one", "file_blacklist", history.ResultSuccess, "ok", "", 10)
	addTrigger(id1, "trig-one", "jenkins_job_link", history.ResultSuccess, "", 20)

	insert(history.Delivery{ID: id2, ReceivedAt: base.Add(-1 * time.Hour), HTTPStatus: 202, Outcome: history.OutcomeAccepted, Repository: "org-a/repo-1", Organization: "org-a", Action: "synchronized", PRNumber: 2})
	complete(id2, history.ProcessingProcessed, "", 300, base.Add(-time.Hour))
	addCheck(id2, "check-two", "file_blacklist", history.ResultError, "", "boom", 30)
	addTrigger(id2, "trig-two", "jenkins_job_link", history.ResultError, "jenkins failed", 40)

	insert(history.Delivery{ID: id3, ReceivedAt: base.Add(-45 * time.Minute), HTTPStatus: 202, Outcome: history.OutcomeAccepted, Repository: "org-a/repo-2", Organization: "org-a", Action: "opened", PRNumber: 3})
	complete(id3, history.ProcessingProcessed, "", 200, base.Add(-45*time.Minute))
	for i := 0; i < 21; i++ {
		addCheck(id3, fmt.Sprintf("err-%02d", i), "open_prs", history.ResultError, "", fmt.Sprintf("err %02d", i), 1)
	}

	insert(history.Delivery{ID: id4, ReceivedAt: base.Add(-30 * time.Minute), HTTPStatus: 401, Outcome: history.OutcomeRejected, RejectReason: history.RejectReasonInvalidSignature, Repository: "org-b/repo-3", Organization: "org-b", Action: "opened", PRNumber: 4})
	insert(history.Delivery{ID: id5, ReceivedAt: base.Add(-20 * time.Minute), HTTPStatus: 202, Outcome: history.OutcomeAccepted, Repository: "org-a/repo-2", Organization: "org-a", Action: "opened", PRNumber: 5, ProcessingStatus: history.ProcessingIgnored, IgnoredReason: history.IgnoredReasonDisabledRepository})
	insert(history.Delivery{ID: id6, ReceivedAt: base.Add(-10 * time.Minute), HTTPStatus: 400, Outcome: history.OutcomeRejected, RejectReason: history.RejectReasonInvalidPayload})
	insert(history.Delivery{ID: id7, ReceivedAt: base.Add(-5 * time.Minute), HTTPStatus: 202, Outcome: history.OutcomeAccepted, ProcessingStatus: history.ProcessingIgnored, IgnoredReason: history.IgnoredReasonEmptyRepository})

	report, err := s.Statistics(ctx, history.StatsFilter{From: base.Add(-24 * time.Hour), To: base.Add(time.Minute)})
	if err != nil {
		t.Fatalf("Statistics: %v", err)
	}
	if report.Totals.Status.Accepted != 5 || report.Totals.Status.Rejected != 2 || report.Totals.Status.Processed != 3 || report.Totals.Status.Ignored != 2 {
		t.Fatalf("unexpected total statuses: %+v", report.Totals.Status)
	}
	if report.Totals.Status.RejectedByReason[history.RejectReasonInvalidPayload] != 1 ||
		report.Totals.Status.IgnoredByReason[history.IgnoredReasonEmptyRepository] != 1 ||
		report.Totals.Status.IgnoredByReason[history.IgnoredReasonDisabledRepository] != 1 {
		t.Fatalf("unexpected reason counts: %+v", report.Totals.Status)
	}
	if len(report.Organizations) != 2 || report.Organizations[0].Organization != "org-a" || len(report.Organizations[0].Repositories) != 2 {
		t.Fatalf("unexpected organizations: %+v", report.Organizations)
	}
	orgA := report.Organizations[0]
	if orgA.Status.Accepted != 4 || orgA.Status.Processed != 3 || orgA.Status.Ignored != 1 {
		t.Fatalf("unexpected org-a statuses: %+v", orgA.Status)
	}
	if !orgA.Duration.HasData || orgA.Duration.Count != 3 || orgA.Duration.MaxMS != 300 || orgA.Duration.P95MS < 289 || orgA.Duration.P95MS > 291 {
		t.Fatalf("unexpected org-a duration: %+v", orgA.Duration)
	}
	repo1 := orgA.Repositories[0]
	if repo1.Repository != "org-a/repo-1" || repo1.Duration.Count != 2 || repo1.Duration.MaxMS != 300 || repo1.Status.Accepted != 2 {
		t.Fatalf("unexpected repo-1 stats: %+v", repo1)
	}
	if !report.Totals.Duration.HasData || report.Totals.Duration.Count != 3 {
		t.Fatalf("unexpected overall duration: %+v", report.Totals.Duration)
	}
	if len(report.Totals.Actions) != 2 || report.Totals.Actions[0].Action != "opened" || report.Totals.Actions[0].Count != 4 {
		t.Fatalf("unexpected overall actions: %+v", report.Totals.Actions)
	}
	foundCheck := false
	for _, rr := range report.Totals.RuleResults {
		if rr.Kind == "check" && rr.Name == "check-one" && rr.Outcome == "success" && rr.Count == 1 {
			foundCheck = true
		}
	}
	if !foundCheck {
		t.Fatalf("expected check-one result in %+v", report.Totals.RuleResults)
	}
	if len(report.Totals.Errors) != 20 {
		t.Fatalf("expected top 20 error causes, got %d", len(report.Totals.Errors))
	}
	for i := 1; i < len(report.Totals.Errors); i++ {
		if report.Totals.Errors[i-1].Count < report.Totals.Errors[i].Count {
			t.Fatalf("error causes not sorted by count: %+v", report.Totals.Errors)
		}
	}

	// Filtered statistics by organization.
	filtered, err := s.Statistics(ctx, history.StatsFilter{Organization: "org-a", From: base.Add(-24 * time.Hour), To: base.Add(time.Minute)})
	if err != nil {
		t.Fatalf("filtered Statistics: %v", err)
	}
	if len(filtered.Organizations) != 1 || filtered.Totals.Status.Accepted != 4 || filtered.Totals.Status.Rejected != 0 {
		t.Fatalf("unexpected filtered report: %+v", filtered.Totals.Status)
	}
	// Filtered by repository.
	byRepo, err := s.Statistics(ctx, history.StatsFilter{Organization: "org-a", Repository: "org-a/repo-1", From: base.Add(-24 * time.Hour), To: base.Add(time.Minute)})
	if err != nil {
		t.Fatalf("repo Statistics: %v", err)
	}
	if len(byRepo.Organizations) != 1 || len(byRepo.Organizations[0].Repositories) != 1 || byRepo.Totals.Status.Accepted != 2 {
		t.Fatalf("unexpected repo report: %+v", byRepo)
	}
	// Empty period gives empty report with no error.
	empty, err := s.Statistics(ctx, history.StatsFilter{From: base.Add(-48 * time.Hour), To: base.Add(-47 * time.Hour)})
	if err != nil {
		t.Fatalf("empty Statistics: %v", err)
	}
	if empty.Totals.Status.Accepted != 0 || empty.Totals.Duration.HasData || len(empty.Organizations) != 0 {
		t.Fatalf("unexpected empty report: %+v", empty)
	}
}

func TestIntegrationStoreErrorsDoNotPanic(t *testing.T) {
	s := newMigratedStore(t)
	ctx := context.Background()
	s.Close()
	if _, _, err := s.ListDeliveries(ctx, history.DeliveryFilter{}); err == nil {
		t.Fatal("expected error from closed store ListDeliveries")
	}
	if _, err := s.Statistics(ctx, history.StatsFilter{From: time.Now().Add(-time.Hour), To: time.Now()}); err == nil {
		t.Fatal("expected error from closed store Statistics")
	}
	if _, err := s.CleanupExpired(ctx, time.Now(), 10); err == nil {
		t.Fatal("expected error from closed store CleanupExpired")
	}
	if err := s.InsertDelivery(ctx, history.Delivery{ID: "x"}); err == nil {
		t.Fatal("expected error from closed store InsertDelivery")
	}
}

func TestIntegrationRetentionLoop(t *testing.T) {
	s := newMigratedStore(t)
	ctx := context.Background()
	old := time.Now().UTC().Add(-48 * time.Hour)
	if err := s.InsertDelivery(ctx, history.Delivery{ID: "99999999-9999-4999-8999-999999999999", ReceivedAt: old, HTTPStatus: 202, Outcome: history.OutcomeAccepted}); err != nil {
		t.Fatalf("InsertDelivery: %v", err)
	}
	loopCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		s.RetentionLoop(loopCtx, 24*time.Hour, time.Hour, nil)
		close(done)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		_, total, err := s.ListDeliveries(ctx, history.DeliveryFilter{})
		if err == nil && total == 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("RetentionLoop did not stop after cancel")
	}
	_, total, err := s.ListDeliveries(ctx, history.DeliveryFilter{})
	if err != nil || total != 0 {
		t.Fatalf("old delivery not cleaned by RetentionLoop: total=%d err=%v", total, err)
	}
}
