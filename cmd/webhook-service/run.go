package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/example/gitea-jenkins-webhook/internal/admin"
	"github.com/example/gitea-jenkins-webhook/internal/automerge"
	"github.com/example/gitea-jenkins-webhook/internal/catalog"
	"github.com/example/gitea-jenkins-webhook/internal/config"
	"github.com/example/gitea-jenkins-webhook/internal/gitea"
	"github.com/example/gitea-jenkins-webhook/internal/history"
	"github.com/example/gitea-jenkins-webhook/internal/jenkins"
	"github.com/example/gitea-jenkins-webhook/internal/metrics"
	"github.com/example/gitea-jenkins-webhook/internal/mirror"
	"github.com/example/gitea-jenkins-webhook/internal/processor"
	"github.com/example/gitea-jenkins-webhook/internal/server"
	"github.com/example/gitea-jenkins-webhook/internal/storage"
)

// runtimeStore объединяет хранилище истории, статистики и каталога, используемое приложением.
type runtimeStore interface {
	history.Store
	admin.HistoryReader
	catalog.Store
	Migrate(ctx context.Context) error
	RetentionLoop(ctx context.Context, retention, interval time.Duration, logger *slog.Logger)
	Close()
}

// mirrorService объединяет возможности менеджера зеркал для автомерджа и панели.
type mirrorService interface {
	automerge.Mirror
	admin.MirrorAdmin
}

type runDeps struct {
	openStore      func(ctx context.Context, dsn string, logger *slog.Logger) (runtimeStore, error)
	newAdminServer func(addr string, store *admin.ConfigStore, opts ...admin.ServerOption) (*admin.Server, error)
	checkGit       func(ctx context.Context) error
	prepareDir     func(dir string) error
	newMirror      func(cfg *config.Config, logger *slog.Logger, m *metrics.Metrics) (mirrorService, error)
}

func defaultRunDeps() runDeps {
	return runDeps{
		openStore: func(ctx context.Context, dsn string, logger *slog.Logger) (runtimeStore, error) {
			return storage.Open(ctx, dsn, logger)
		},
		newAdminServer: admin.NewServer,
		checkGit:       mirror.CheckGitSupport,
		prepareDir:     ensureWritableDir,
		newMirror: func(cfg *config.Config, logger *slog.Logger, m *metrics.Metrics) (mirrorService, error) {
			return mirror.New(cfg.Gitea.MirrorDir, cfg.Gitea.BaseURL, cfg.Gitea.Token, cfg.Gitea.InsecureSkipVerify, logger,
				mirror.WithGitBinary(cfg.Gitea.EffectiveGitBinary()),
				mirror.WithGitCommandTimeout(cfg.Gitea.EffectiveGitCommandTimeout()),
				mirror.WithDiskUsageCallback(m.SetMirrorDiskUsage)), nil
		},
	}
}

func ensureWritableDir(dir string) error {
	if dir == "" {
		return fmt.Errorf("mirror directory is empty")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create mirror directory: %w", err)
	}
	f, err := os.CreateTemp(dir, ".webhook-mirror-check-*")
	if err != nil {
		return fmt.Errorf("mirror directory is not writable: %w", err)
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return nil
}

// runCommand запускает вебхук-сервис. Загружает конфигурацию, инициализирует клиенты
// для работы с Jenkins и Gitea, создает процессор и сервер, затем запускает сервер
// и обрабатывает сигналы завершения для корректного завершения работы.
func runCommand() {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	configPath := fs.String("config", "config.yaml", "Path to configuration file")
	debugFlag := fs.Bool("debug", false, "Enable debug logging")
	fs.Parse(os.Args[1:])

	logger := setupLogger(*debugFlag)
	logger.Info("starting webhook service", "config_path", *configPath, "debug", *debugFlag)

	cfg, err := config.Load(*configPath)
	if err != nil {
		logger.Error("failed to load config", "err", err)
		os.Exit(1)
	}
	creds, err := admin.CredentialsForAdmin(cfg.Admin.ListenAddr, os.Getenv)
	if err != nil {
		logger.Error("invalid admin panel credentials", "err", err)
		os.Exit(1)
	}
	logger.Info("configuration loaded successfully",
		"server_addr", cfg.Server.ListenAddr,
		"worker_pool_size", cfg.Server.WorkerPoolSize,
		"queue_size", cfg.Server.QueueSize,
		"repositories_count", len(cfg.Repositories))

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := runApplication(ctx, *configPath, cfg, creds, defaultRunDeps(), logger); err != nil {
		logger.Error("service terminated with error", "err", err)
		os.Exit(1)
	}
	logger.Info("webhook service stopped")
}

// runApplication запускает все компоненты сервиса и корректно останавливает их при отмене ctx
// или ошибке любого HTTP-сервера.
func runApplication(ctx context.Context, configPath string, cfg *config.Config, creds admin.Credentials, deps runDeps, logger *slog.Logger) error {
	if logger == nil {
		logger = slog.Default()
	}
	startupCtx, cancelStartup := context.WithTimeout(ctx, 10*time.Second)
	defer cancelStartup()

	store, err := deps.openStore(startupCtx, cfg.Storage.DSN, logger)
	if err != nil {
		return fmt.Errorf("open storage: %w", err)
	}
	defer store.Close()

	if err := store.Migrate(startupCtx); err != nil {
		return fmt.Errorf("apply migrations: %w", err)
	}

	m := metrics.New(logger)
	secrets := history.CollectSecrets(cfg, creds.Password)
	histWriter := history.NewWriter(store, secrets, logger, history.WithMetrics(m))
	histWriter.Start()

	loopCtx, cancelLoop := context.WithCancel(ctx)
	defer cancelLoop()
	go store.RetentionLoop(loopCtx, cfg.Storage.EffectiveHistoryRetention(), time.Hour, logger)

	jenkinsHTTPClient := config.NewHTTPClient(cfg.Jenkins.InsecureSkipVerify, 10*time.Second)
	jClient := jenkins.NewClient(cfg.Jenkins.BaseURL, cfg.Jenkins.Username, cfg.Jenkins.APIToken, jenkinsHTTPClient, logger)

	giteaHTTPClient := config.NewHTTPClient(cfg.Gitea.InsecureSkipVerify, 10*time.Second)
	gClient := gitea.NewClient(cfg.Gitea.BaseURL, cfg.Gitea.Token, giteaHTTPClient, logger)

	syncService := catalog.NewService(store, gClient, cfg.Gitea.EffectiveSyncInterval(), logger, catalog.WithMetrics(m))
	go syncService.Run(loopCtx)

	var (
		mirrorMgr mirrorService
		autoSvc   *automerge.Service
	)
	if cfg.HasAutomergeRules() {
		if err := deps.checkGit(startupCtx); err != nil {
			return fmt.Errorf("automerge git check: %w", err)
		}
		if err := deps.prepareDir(cfg.Gitea.MirrorDir); err != nil {
			return fmt.Errorf("prepare mirror directory: %w", err)
		}
		mirrorMgr, err = deps.newMirror(cfg, logger, m)
		if err != nil {
			return fmt.Errorf("initialize mirror manager: %w", err)
		}
		autoSvc = automerge.New(cfg, gClient, mirrorMgr, histWriter, logger, automerge.WithMetrics(m))
		prepareCtx, cancelPrepare := context.WithTimeout(ctx, 5*time.Minute)
		err = autoSvc.PrepareMirrors(prepareCtx)
		cancelPrepare()
		if err != nil {
			autoSvc.Stop(5 * time.Second)
			return fmt.Errorf("prepare automerge mirrors: %w", err)
		}
	} else if cfg.Gitea.MirrorDir != "" {
		// Зеркала могут понадобиться после добавления правил из панели без перезапуска.
		mirrorMgr, err = deps.newMirror(cfg, logger, m)
		if err != nil {
			return fmt.Errorf("initialize mirror manager: %w", err)
		}
		autoSvc = automerge.New(cfg, gClient, mirrorMgr, histWriter, logger, automerge.WithMetrics(m))
	}

	logger.Info("initializing processor and server")
	procOpts := []processor.Option{processor.WithMetrics(m), processor.WithHistory(histWriter)}
	if autoSvc != nil {
		procOpts = append(procOpts, processor.WithAutomerge(autoSvc))
	}
	proc := processor.New(cfg, jClient, gClient, logger, procOpts...)
	m.RegisterQueue(proc.QueueLength, cfg.Server.QueueSize, cfg.Server.WorkerPoolSize)
	mainSrv := server.New(cfg, proc, logger, server.WithMetrics(m), server.WithHistory(histWriter))

	var adminSrv *admin.Server
	if cfg.Admin.ListenAddr != "" {
		reload := func(newCfg *config.Config) {
			proc.SetConfig(newCfg)
			if autoSvc != nil {
				autoSvc.SetConfig(newCfg)
			}
		}
		configStore := admin.NewConfigStore(configPath, logger, reload, admin.WithConfigStoreMetrics(m))
		adminOpts := []admin.ServerOption{
			admin.WithCredentials(creds),
			admin.WithLogger(logger),
			admin.WithCurrentConfig(proc.CurrentConfig),
			admin.WithHistoryReader(store),
			admin.WithCatalog(store, syncService.Trigger),
		}
		if reader, ok := store.(admin.AutomergeHistoryReader); ok {
			adminOpts = append(adminOpts, admin.WithAutomergeHistoryReader(reader))
		}
		if autoSvc != nil {
			adminOpts = append(adminOpts, admin.WithAutomergeRunner(autoSvc))
		}
		if mirrorMgr != nil {
			adminOpts = append(adminOpts, admin.WithMirrorAdmin(mirrorMgr))
		}
		adminSrv, err = deps.newAdminServer(cfg.Admin.ListenAddr, configStore, adminOpts...)
		if err != nil {
			if autoSvc != nil {
				autoSvc.Stop(5 * time.Second)
			}
			return fmt.Errorf("initialize admin panel: %w", err)
		}
	}

	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()

	errCh := make(chan error, 2)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		errCh <- mainSrv.Run(runCtx)
	}()
	if adminSrv != nil && adminSrv.Enabled() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errCh <- adminSrv.Run(runCtx)
		}()
	}

	firstErr := <-errCh
	cancelRun()
	wg.Wait()
	if autoSvc != nil {
		autoSvc.Stop(5 * time.Second)
	}
	cancelLoop()
	histWriter.Stop(5 * time.Second)
	return firstErr
}
