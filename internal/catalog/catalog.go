// Package catalog синхронизирует и кэширует организации и репозитории Gitea.
package catalog

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/example/gitea-jenkins-webhook/internal/gitea"
	"github.com/example/gitea-jenkins-webhook/internal/metrics"
)

const (
	StatusSuccess = "success"
	StatusError   = "error"
)

// Repository — репозиторий в кэше каталога.
type Repository struct {
	FullName string
	Owner    string
	Name     string
	HTMLURL  string
	Archived bool
}

// SyncState — состояние последней синхронизации каталога.
type SyncState struct {
	LastAttemptAt *time.Time
	LastSuccessAt *time.Time
	Status        string
	Error         string
}

// CatalogData — сохранённый каталог и состояние синхронизации.
type CatalogData struct {
	Organizations []string
	Repositories  []Repository
	State         SyncState
}

// Store — операции хранения каталога.
type Store interface {
	ReplaceCatalog(ctx context.Context, organizations []string, repositories []Repository, syncedAt time.Time) error
	RecordSyncError(ctx context.Context, attemptedAt time.Time, errMsg string) error
	GetCatalog(ctx context.Context) (*CatalogData, error)
}

// GiteaLister — источник списка организаций и репозиториев Gitea.
type GiteaLister interface {
	ListOrganizations(ctx context.Context) ([]string, error)
	ListAllRepositories(ctx context.Context) ([]gitea.RepositoryInfo, error)
}

// Option изменяет настройки сервиса синхронизации.
type Option func(*Service)

// WithMetrics передаёт сервису синхронизации экземпляр метрик.
func WithMetrics(m *metrics.Metrics) Option {
	return func(s *Service) {
		s.metrics = m
	}
}

// Service выполняет фоновую и ручную синхронизацию каталога Gitea.
type Service struct {
	store    Store
	client   GiteaLister
	interval time.Duration
	logger   *slog.Logger
	metrics  *metrics.Metrics

	mu      sync.Mutex
	syncing bool
	pending bool
	wake    chan struct{}
}

// NewService создаёт сервис синхронизации каталога.
func NewService(store Store, client GiteaLister, interval time.Duration, logger *slog.Logger, opts ...Option) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	s := &Service{
		store:    store,
		client:   client,
		interval: interval,
		logger:   logger,
		wake:     make(chan struct{}, 1),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

// Trigger запрашивает ручную синхронизацию. Запросы во время уже выполняющейся
// синхронизации объединяются с текущей и не запускают параллельную.
func (s *Service) Trigger() {
	s.mu.Lock()
	if s.syncing {
		s.mu.Unlock()
		return
	}
	s.pending = true
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Run запускает цикл синхронизации: первичную при отсутствии успешной, периодическую
// и обработку ручных запросов. Останавливается при отмене ctx.
func (s *Service) Run(ctx context.Context) {
	if data, err := s.store.GetCatalog(ctx); err != nil || data == nil || data.State.LastSuccessAt == nil {
		if err != nil {
			s.logger.Warn("failed to read catalog state", "err", err)
		}
		if ctx.Err() == nil {
			s.syncOnce(ctx)
		}
	}

	var ticker *time.Ticker
	var tickCh <-chan time.Time
	if s.interval > 0 {
		ticker = time.NewTicker(s.interval)
		defer ticker.Stop()
		tickCh = ticker.C
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-tickCh:
			if ctx.Err() == nil {
				s.syncOnce(ctx)
			}
		case <-s.wake:
			s.mu.Lock()
			if !s.pending {
				s.mu.Unlock()
				continue
			}
			s.pending = false
			s.mu.Unlock()
			if ctx.Err() == nil {
				s.syncOnce(ctx)
			}
		}
	}
}

func (s *Service) syncOnce(ctx context.Context) {
	s.mu.Lock()
	if s.syncing {
		s.mu.Unlock()
		return
	}
	s.syncing = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.syncing = false
		s.mu.Unlock()
	}()

	start := time.Now()
	attemptAt := start.UTC()
	orgs, err := s.client.ListOrganizations(ctx)
	var repos []gitea.RepositoryInfo
	if err == nil {
		repos, err = s.client.ListAllRepositories(ctx)
	}
	if err != nil {
		s.logger.Error("gitea catalog synchronization failed", "err", err)
		if recordErr := s.store.RecordSyncError(ctx, attemptAt, err.Error()); recordErr != nil {
			s.logger.Error("failed to record catalog sync error", "err", recordErr)
		}
		s.metrics.ObserveGiteaSync(metrics.SyncFailure, time.Since(start))
		return
	}
	catalogRepos := make([]Repository, len(repos))
	for i, repo := range repos {
		catalogRepos[i] = Repository{
			FullName: repo.FullName,
			Owner:    repo.Owner,
			Name:     repo.Name,
			HTMLURL:  repo.HTMLURL,
			Archived: repo.Archived,
		}
	}
	if err := s.store.ReplaceCatalog(ctx, orgs, catalogRepos, time.Now().UTC()); err != nil {
		s.logger.Error("failed to save gitea catalog", "err", err)
		if recordErr := s.store.RecordSyncError(ctx, attemptAt, err.Error()); recordErr != nil {
			s.logger.Error("failed to record catalog sync error", "err", recordErr)
		}
		s.metrics.ObserveGiteaSync(metrics.SyncFailure, time.Since(start))
		return
	}
	s.logger.Info("gitea catalog synchronized",
		"organizations", len(orgs),
		"repositories", len(catalogRepos))
	s.metrics.ObserveGiteaSync(metrics.SyncSuccess, time.Since(start))
}
