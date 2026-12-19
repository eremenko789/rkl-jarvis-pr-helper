package storage

import (
	"context"
	"fmt"
	"time"

	"github.com/example/gitea-jenkins-webhook/internal/catalog"
)

// ReplaceCatalog атомарно заменяет кэш организаций и репозиториев Gitea.
func (s *Store) ReplaceCatalog(ctx context.Context, organizations []string, repositories []catalog.Repository, syncedAt time.Time) error {
	at := syncedAt.UTC()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin replace catalog: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `DELETE FROM gitea_organizations`); err != nil {
		return fmt.Errorf("clear organizations: %w", err)
	}
	for _, org := range organizations {
		if _, err := tx.Exec(ctx, `
			INSERT INTO gitea_organizations (name, synced_at)
			VALUES ($1, $2)
			ON CONFLICT (name) DO UPDATE SET synced_at = EXCLUDED.synced_at`, org, at); err != nil {
			return fmt.Errorf("upsert organization: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM gitea_repositories`); err != nil {
		return fmt.Errorf("clear repositories: %w", err)
	}
	for _, repo := range repositories {
		if _, err := tx.Exec(ctx, `
			INSERT INTO gitea_repositories (full_name, owner, name, html_url, archived, synced_at)
			VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (full_name) DO UPDATE SET
				owner = EXCLUDED.owner,
				name = EXCLUDED.name,
				html_url = EXCLUDED.html_url,
				archived = EXCLUDED.archived,
				synced_at = EXCLUDED.synced_at`,
			repo.FullName, repo.Owner, repo.Name, repo.HTMLURL, repo.Archived, at); err != nil {
			return fmt.Errorf("upsert repository: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO gitea_sync_state (id, last_attempt_at, last_success_at, status, error)
		VALUES (1, $1, $1, $2, '')
		ON CONFLICT (id) DO UPDATE SET
			last_attempt_at = EXCLUDED.last_attempt_at,
			last_success_at = EXCLUDED.last_success_at,
			status = EXCLUDED.status,
			error = ''`, at, catalog.StatusSuccess); err != nil {
		return fmt.Errorf("upsert sync state: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit replace catalog: %w", err)
	}
	return nil
}

// RecordSyncError фиксирует ошибку синхронизации, сохраняя предыдущий кэш каталога.
func (s *Store) RecordSyncError(ctx context.Context, attemptedAt time.Time, errMsg string) error {
	at := attemptedAt.UTC()
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO gitea_sync_state (id, last_attempt_at, last_success_at, status, error)
		VALUES (1, $1, NULL, $2, $3)
		ON CONFLICT (id) DO UPDATE SET
			last_attempt_at = EXCLUDED.last_attempt_at,
			status = EXCLUDED.status,
			error = EXCLUDED.error`, at, catalog.StatusError, errMsg); err != nil {
		return fmt.Errorf("record sync error: %w", err)
	}
	return nil
}

// GetCatalog возвращает сохранённый каталог и состояние синхронизации.
func (s *Store) GetCatalog(ctx context.Context) (*catalog.CatalogData, error) {
	data := &catalog.CatalogData{
		Organizations: []string{},
		Repositories:  []catalog.Repository{},
	}
	orgRows, err := s.pool.Query(ctx, `SELECT name FROM gitea_organizations ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("list catalog organizations: %w", err)
	}
	for orgRows.Next() {
		var name string
		if err := orgRows.Scan(&name); err != nil {
			orgRows.Close()
			return nil, fmt.Errorf("scan catalog organization: %w", err)
		}
		data.Organizations = append(data.Organizations, name)
	}
	if err := orgRows.Err(); err != nil {
		orgRows.Close()
		return nil, fmt.Errorf("iterate catalog organizations: %w", err)
	}
	orgRows.Close()

	repoRows, err := s.pool.Query(ctx, `
		SELECT full_name, owner, name, html_url, archived
		FROM gitea_repositories ORDER BY full_name`)
	if err != nil {
		return nil, fmt.Errorf("list catalog repositories: %w", err)
	}
	for repoRows.Next() {
		var repo catalog.Repository
		if err := repoRows.Scan(&repo.FullName, &repo.Owner, &repo.Name, &repo.HTMLURL, &repo.Archived); err != nil {
			repoRows.Close()
			return nil, fmt.Errorf("scan catalog repository: %w", err)
		}
		data.Repositories = append(data.Repositories, repo)
	}
	if err := repoRows.Err(); err != nil {
		repoRows.Close()
		return nil, fmt.Errorf("iterate catalog repositories: %w", err)
	}
	repoRows.Close()

	var (
		lastAttempt, lastSuccess *time.Time
		status, errText          string
	)
	err = s.pool.QueryRow(ctx, `
		SELECT last_attempt_at, last_success_at, status, error
		FROM gitea_sync_state WHERE id = 1`).Scan(&lastAttempt, &lastSuccess, &status, &errText)
	if err != nil && !isNoRows(err) {
		return nil, fmt.Errorf("get catalog sync state: %w", err)
	}
	if lastAttempt != nil {
		utc := lastAttempt.UTC()
		data.State.LastAttemptAt = &utc
	}
	if lastSuccess != nil {
		utc := lastSuccess.UTC()
		data.State.LastSuccessAt = &utc
	}
	data.State.Status = status
	data.State.Error = errText
	return data, nil
}
