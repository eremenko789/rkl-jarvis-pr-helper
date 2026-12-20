package storage

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/example/gitea-jenkins-webhook/internal/history"
)

const automergeRunColumns = `id, started_at, finished_at, repository, rule_name, source_branch, destination_branch,
	source_sha, destination_sha_before, destination_sha_after, outcome, conflict_branch,
	pr_number, pr_url, error, trigger_source, COALESCE(delivery_id::text, ''), duration_ms`

func scanAutomergeRun(row interface{ Scan(...any) error }) (history.AutomergeRun, error) {
	var (
		r          history.AutomergeRun
		finishedAt *time.Time
		startedAt  time.Time
	)
	if err := row.Scan(
		&r.ID, &startedAt, &finishedAt, &r.Repository, &r.RuleName, &r.SourceBranch, &r.DestinationBranch,
		&r.SourceSHA, &r.DestinationSHABefore, &r.DestinationSHAAfter, &r.Outcome, &r.ConflictBranch,
		&r.PRNumber, &r.PRURL, &r.Error, &r.TriggerSource, &r.DeliveryID, &r.DurationMS,
	); err != nil {
		return r, err
	}
	r.StartedAt = startedAt.UTC()
	if finishedAt != nil {
		utc := finishedAt.UTC()
		r.FinishedAt = &utc
	}
	return r, nil
}

// InsertAutomergeRun сохраняет запись о выполнении правила автомерджа.
func (s *Store) InsertAutomergeRun(ctx context.Context, run history.AutomergeRun) error {
	if s == nil || s.pool == nil {
		return errors.New("store is not initialized")
	}
	startedAt := run.StartedAt
	if startedAt.IsZero() {
		startedAt = time.Now().UTC()
	}
	var deliveryID any
	if run.DeliveryID != "" {
		deliveryID = run.DeliveryID
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO automerge_runs (
			started_at, finished_at, repository, rule_name, source_branch, destination_branch,
			source_sha, destination_sha_before, destination_sha_after, outcome, conflict_branch,
			pr_number, pr_url, error, trigger_source, delivery_id, duration_ms
		) VALUES (
			$1, $2, $3, $4, $5, $6,
			$7, $8, $9, $10, $11,
			$12, $13, $14, $15, $16, $17
		)`,
		startedAt.UTC(), run.FinishedAt, run.Repository, run.RuleName, run.SourceBranch, run.DestinationBranch,
		run.SourceSHA, run.DestinationSHABefore, run.DestinationSHAAfter, run.Outcome, run.ConflictBranch,
		run.PRNumber, run.PRURL, run.Error, run.TriggerSource, deliveryID, run.DurationMS)
	if err != nil {
		return fmt.Errorf("insert automerge run: %w", err)
	}
	return nil
}

// GetAutomergeRun возвращает запись выполнения по идентификатору.
func (s *Store) GetAutomergeRun(ctx context.Context, id int64) (*history.AutomergeRun, error) {
	if s == nil || s.pool == nil {
		return nil, errors.New("store is not initialized")
	}
	if id <= 0 {
		return nil, history.ErrNotFound
	}
	row := s.pool.QueryRow(ctx, "SELECT "+automergeRunColumns+" FROM automerge_runs WHERE id = $1", id)
	run, err := scanAutomergeRun(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, history.ErrNotFound
		}
		return nil, fmt.Errorf("get automerge run: %w", err)
	}
	return &run, nil
}

// ListAutomergeRuns возвращает страницу истории выполнений автомерджа от новых к старым.
func (s *Store) ListAutomergeRuns(ctx context.Context, filter history.AutomergeRunFilter) ([]history.AutomergeRun, int64, error) {
	if s == nil || s.pool == nil {
		return nil, 0, errors.New("store is not initialized")
	}
	page := filter.Page
	if page <= 0 {
		page = 1
	}
	pageSize := filter.PageSize
	if pageSize <= 0 {
		pageSize = 50
	}
	where := `WHERE ($1 = '' OR repository = $1)
		AND ($2 = '' OR rule_name = $2)
		AND ($3 = '' OR outcome = $3)
		AND ($4 = '' OR source_branch = $4)
		AND ($5 = '' OR destination_branch = $5)
		AND ($6 = '' OR trigger_source = $6)
		AND ($7::timestamptz IS NULL OR started_at >= $7)
		AND ($8::timestamptz IS NULL OR started_at < $8)`
	args := []any{
		filter.Repository, filter.RuleName, filter.Outcome,
		filter.SourceBranch, filter.DestinationBranch, filter.TriggerSource,
		filter.From, filter.To,
	}
	var total int64
	if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM automerge_runs "+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count automerge runs: %w", err)
	}
	query := "SELECT " + automergeRunColumns + " FROM automerge_runs " + where + " ORDER BY started_at DESC, id DESC LIMIT $9 OFFSET $10"
	rows, err := s.pool.Query(ctx, query, append(args, pageSize, (page-1)*pageSize)...)
	if err != nil {
		return nil, 0, fmt.Errorf("list automerge runs: %w", err)
	}
	defer rows.Close()
	runs := make([]history.AutomergeRun, 0)
	for rows.Next() {
		run, err := scanAutomergeRun(rows)
		if err != nil {
			return nil, 0, fmt.Errorf("scan automerge run: %w", err)
		}
		runs = append(runs, run)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate automerge runs: %w", err)
	}
	return runs, total, nil
}
