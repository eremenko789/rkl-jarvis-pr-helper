package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/example/gitea-jenkins-webhook/internal/admin"
	"github.com/example/gitea-jenkins-webhook/internal/config"
	"github.com/example/gitea-jenkins-webhook/internal/gitea"
	"github.com/example/gitea-jenkins-webhook/internal/jenkins"
	"github.com/example/gitea-jenkins-webhook/internal/jobpattern"
	"github.com/example/gitea-jenkins-webhook/internal/mirror"
	"github.com/example/gitea-jenkins-webhook/internal/storage"
)

var (
	checkAutomergeGitSupport = func(ctx context.Context, binary string) error {
		return mirror.New("", "", "", false, nil, mirror.WithGitBinary(binary)).CheckGitSupport(ctx)
	}
	checkMirrorDirWritable = checkMirrorDir
)

func checkMirrorDir(dir string) error {
	if dir == "" {
		return fmt.Errorf("gitea.mirror_dir is empty")
	}
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("gitea.mirror_dir is not accessible: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("gitea.mirror_dir is not a directory")
	}
	f, err := os.CreateTemp(dir, ".webhook-mirror-check-*")
	if err != nil {
		return fmt.Errorf("gitea.mirror_dir is not writable: %w", err)
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return nil
}

// checkStore — минимальный интерфейс хранилища для проверки подключения PostgreSQL.
type checkStore interface {
	Ping(ctx context.Context) error
	Close()
}

// openStoreForCheck открывает хранилище PostgreSQL для команды check.
// Переменная подменяется в тестах, чтобы не требовать реальную БД.
var openStoreForCheck = func(ctx context.Context, dsn string, logger *slog.Logger) (checkStore, error) {
	return storage.Open(ctx, dsn, logger)
}

// checkResult хранит результаты проверки конфигурации и подключений.
type checkResult struct {
	passed   int // Количество успешных проверок
	errors   int // Количество ошибок
	warnings int // Количество предупреждений
}

// checkCommand выполняет проверку конфигурации и доступности сервисов.
// Проверяет наличие и валидность файла конфигурации, доступность Jenkins и Gitea,
// а также корректность настроек репозиториев и задач Jenkins.
func checkCommand() {
	fs := flag.NewFlagSet("check", flag.ExitOnError)
	configPath := fs.String("config", "", "Path to configuration file")
	debugFlag := fs.Bool("debug", false, "Enable debug logging")
	fs.Parse(os.Args[1:])

	if *configPath == "" {
		fmt.Fprintf(os.Stderr, "ERROR: -config flag is required\n")
		os.Exit(1)
	}

	logger := setupLogger(*debugFlag)
	os.Exit(runCheck(*configPath, logger, os.Stdout, os.Stderr))
}

// runCheck выполняет проверки команды check и возвращает код выхода.
func runCheck(configPath string, logger *slog.Logger, stdout, stderr io.Writer) int {
	result := &checkResult{}

	fmt.Fprintln(stdout, "Checking configuration...")
	fmt.Fprintln(stdout)

	// Stage 1: Check if config file exists
	if err := checkConfigFileExists(configPath); err != nil {
		fmt.Fprintf(stderr, "ERROR: Configuration file not found: %s\n", configPath)
		return 1
	}

	// Stage 2: Load and validate configuration
	cfg, err := config.Load(configPath)
	if err != nil {
		fmt.Fprintf(stderr, "ERROR: Failed to load configuration: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, "✓ Configuration file loaded and validated")
	result.passed++

	// Stage 3: Validate server configuration
	if err := validateServerConfig(cfg); err != nil {
		fmt.Fprintf(stderr, "ERROR: Server configuration invalid: %v\n", err)
		result.errors++
		return 1
	}
	fmt.Fprintln(stdout, "✓ Server configuration is valid")
	result.passed++

	if cfg.Server.WebhookSecret == "" {
		fmt.Fprintln(stdout, "⚠ Warning: server.webhook_secret is not set; webhook signature verification is disabled")
		result.warnings++
	}

	// Additional check: admin panel credentials are required when panel is enabled.
	if cfg.Admin.ListenAddr != "" {
		if _, err := admin.CredentialsForAdmin(cfg.Admin.ListenAddr, os.Getenv); err != nil {
			fmt.Fprintf(stderr, "✗ Admin panel configuration invalid: %v\n", err)
			result.errors++
			return 1
		}
		fmt.Fprintln(stdout, "✓ Admin panel credentials are configured")
		result.passed++
	}

	ctx := context.Background()
	if cfg.HasAutomergeRules() {
		if err := checkAutomergeGitSupport(ctx, cfg.Gitea.EffectiveGitBinary()); err != nil {
			fmt.Fprintf(stderr, "✗ Automerge git check failed: %v\n", err)
			result.errors++
		} else {
			fmt.Fprintln(stdout, "✓ Git supports merge-tree --write-tree")
			result.passed++
		}
		if err := checkMirrorDirWritable(cfg.Gitea.MirrorDir); err != nil {
			fmt.Fprintf(stderr, "✗ Automerge mirror directory check failed: %v\n", err)
			result.errors++
		} else {
			fmt.Fprintf(stdout, "✓ Mirror directory %s is writable\n", cfg.Gitea.MirrorDir)
			result.passed++
		}
	}

	// Additional check: PostgreSQL accessibility without changing schema or data.
	checkCtx, cancelCheck := context.WithTimeout(ctx, 10*time.Second)
	store, err := openStoreForCheck(checkCtx, cfg.Storage.DSN, logger)
	if err != nil {
		cancelCheck()
		fmt.Fprintf(stderr, "✗ PostgreSQL is not accessible: %v\n", err)
		result.errors++
		return 1
	}
	pingErr := store.Ping(checkCtx)
	cancelCheck()
	store.Close()
	if pingErr != nil {
		fmt.Fprintf(stderr, "✗ PostgreSQL is not accessible: %v\n", pingErr)
		result.errors++
		return 1
	}
	fmt.Fprintln(stdout, "✓ PostgreSQL is accessible")
	result.passed++

	// Stage 4: Check Jenkins accessibility
	jenkinsHTTPClient := config.NewHTTPClient(cfg.Jenkins.InsecureSkipVerify, 10*time.Second)
	jClient := jenkins.NewClient(cfg.Jenkins.BaseURL, cfg.Jenkins.Username, cfg.Jenkins.APIToken, jenkinsHTTPClient, logger)
	if err := jClient.CheckAccessibility(ctx); err != nil {
		fmt.Fprintf(stderr, "✗ Jenkins is not accessible at %s: %v\n", cfg.Jenkins.BaseURL, err)
		result.errors++
		return 1
	}
	fmt.Fprintf(stdout, "✓ Jenkins is accessible at %s\n", cfg.Jenkins.BaseURL)
	result.passed++

	// Stage 5: Check Gitea accessibility
	giteaHTTPClient := config.NewHTTPClient(cfg.Gitea.InsecureSkipVerify, 10*time.Second)
	gClient := gitea.NewClient(cfg.Gitea.BaseURL, cfg.Gitea.Token, giteaHTTPClient, logger)
	if err := gClient.CheckAccessibility(ctx); err != nil {
		fmt.Fprintf(stderr, "✗ Gitea is not accessible at %s: %v\n", cfg.Gitea.BaseURL, err)
		result.errors++
		return 1
	}
	fmt.Fprintf(stdout, "✓ Gitea is accessible at %s\n", cfg.Gitea.BaseURL)
	result.passed++

	// Stage 6: Check Gitea repository access (optional)
	if len(cfg.Repositories) > 0 {
		firstRepo := cfg.Repositories[0]
		owner, repo, err := splitRepoName(firstRepo.Name)
		if err == nil {
			if err := gClient.GetRepository(ctx, owner, repo); err != nil {
				fmt.Fprintln(stdout, "⚠ Warning: Could not verify repository access (this is not critical)")
				result.warnings++
			} else {
				fmt.Fprintln(stdout, "✓ Gitea repository access verified")
				result.passed++
			}
		} else {
			fmt.Fprintln(stdout, "⚠ Warning: Could not verify repository access (this is not critical)")
			result.warnings++
		}
	} else {
		fmt.Fprintln(stdout, "⚠ Warning: No repositories configured, skipping repository access check")
		result.warnings++
	}

	// Stage 7: Check repositories
	fmt.Fprintln(stdout)
	fmt.Fprintln(stdout, "Checking repositories:")
	for _, repoRule := range cfg.Repositories {
		fmt.Fprintf(stdout, "  Repository: %s\n", repoRule.Name)
		checkRepository(ctx, repoRule, jClient, gClient, result, stdout)
	}

	// Print summary
	fmt.Fprintln(stdout)
	fmt.Fprintf(stdout, "Summary: %d checks passed, %d errors, %d warnings\n", result.passed, result.errors, result.warnings)

	if result.errors > 0 {
		return 1
	}
	return 0
}

// checkConfigFileExists проверяет существование файла конфигурации по указанному пути.
func checkConfigFileExists(path string) error {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return fmt.Errorf("configuration file not found: %s", path)
	}
	return nil
}

// validateServerConfig проверяет корректность настроек сервера в конфигурации.
// Проверяет наличие обязательных полей: listen_addr, worker_pool_size, queue_size.
func validateServerConfig(cfg *config.Config) error {
	if cfg.Server.ListenAddr == "" {
		return fmt.Errorf("server.listen_addr must be provided")
	}
	if cfg.Server.WorkerPoolSize <= 0 {
		return fmt.Errorf("server.worker_pool_size must be > 0")
	}
	if cfg.Server.QueueSize <= 0 {
		return fmt.Errorf("server.queue_size must be > 0")
	}
	return nil
}

// checkRepository выполняет проверку настроек репозитория:
//   - существование репозитория в Gitea
//   - для каждого триггера jenkins_job_link в порядке объявления: существование
//     корневой директории задач, наличие задач и соответствие задач шаблону job_pattern
func checkRepository(ctx context.Context, repoRule config.RepositoryRule, jClient *jenkins.Client, gClient *gitea.Client, result *checkResult, stdout io.Writer) {
	// 7.1: Check repository exists in Gitea
	owner, repo, err := splitRepoName(repoRule.Name)
	if err != nil {
		fmt.Fprintf(stdout, "  ✗ Invalid repository name format: %s\n", repoRule.Name)
		result.errors++
		return
	}

	if err := gClient.GetRepository(ctx, owner, repo); err != nil {
		if strings.Contains(err.Error(), "not found") {
			fmt.Fprintf(stdout, "  ✗ Repository %s does not exist in Gitea\n", repoRule.Name)
		} else if strings.Contains(err.Error(), "access denied") {
			fmt.Fprintf(stdout, "  ✗ No access to repository %s in Gitea\n", repoRule.Name)
		} else {
			fmt.Fprintf(stdout, "  ✗ Failed to check repository %s: %v\n", repoRule.Name, err)
		}
		result.errors++
		return
	}
	fmt.Fprintf(stdout, "  ✓ Repository %s exists in Gitea\n", repoRule.Name)
	result.passed++

	for _, trigger := range repoRule.Triggers {
		if trigger.Type != config.TriggerTypeJenkinsJobLink {
			continue
		}
		checkJenkinsJobLinkTrigger(ctx, trigger, jClient, result, stdout)
	}
}

// checkJenkinsJobLinkTrigger проверяет настройки Jenkins одного триггера jenkins_job_link.
// Ошибка увеличивает счётчик ошибок и завершает проверку только текущего триггера.
func checkJenkinsJobLinkTrigger(ctx context.Context, trigger config.TriggerRule, jClient *jenkins.Client, result *checkResult, stdout io.Writer) {
	spec := trigger.JenkinsJobLink
	if spec == nil {
		return
	}

	// 7.2: Check job_root in Jenkins (if specified)
	if spec.JobRoot != "" {
		if err := jClient.CheckJobRootExists(ctx, spec.JobRoot); err != nil {
			if strings.Contains(err.Error(), "not found") {
				fmt.Fprintf(stdout, "  ✗ Job root \"%s\" does not exist in Jenkins\n", spec.JobRoot)
			} else if strings.Contains(err.Error(), "access denied") {
				fmt.Fprintf(stdout, "  ✗ No access to job root \"%s\" in Jenkins\n", spec.JobRoot)
			} else {
				fmt.Fprintf(stdout, "  ✗ Failed to check job root \"%s\": %v\n", spec.JobRoot, err)
			}
			result.errors++
			return
		}
		fmt.Fprintf(stdout, "  ✓ Job root \"%s\" exists in Jenkins\n", spec.JobRoot)
		result.passed++
	}

	// 7.3: Check for jobs in root
	jobs, err := jClient.GetJobs(ctx, spec.JobRoot)
	if err != nil {
		fmt.Fprintf(stdout, "  ✗ Failed to get jobs from root \"%s\": %v\n", getJobRootDisplay(spec.JobRoot), err)
		result.errors++
		return
	}

	if len(jobs) == 0 {
		fmt.Fprintf(stdout, "  ⚠ No jobs found in root \"%s\"\n", getJobRootDisplay(spec.JobRoot))
		result.warnings++
	} else {
		fmt.Fprintf(stdout, "  ✓ Found %d job(s) in root \"%s\"\n", len(jobs), getJobRootDisplay(spec.JobRoot))
		result.passed++
	}

	// 7.4: Check job pattern match
	if len(jobs) > 0 {
		rendered, err := jobpattern.RenderCheck(spec.JobPattern)
		if err != nil {
			fmt.Fprintf(stdout, "  ✗ Invalid job pattern \"%s\": %v\n", spec.JobPattern, err)
			result.errors++
			return
		}
		pattern, err := regexp.Compile(rendered)
		if err != nil {
			fmt.Fprintf(stdout, "  ✗ Invalid job pattern \"%s\": invalid regex pattern: %v\n", spec.JobPattern, err)
			result.errors++
			return
		}

		matched := false
		for _, job := range jobs {
			if pattern.MatchString(job.Name) || pattern.MatchString(job.FullName) {
				matched = true
				break
			}
		}

		if matched {
			fmt.Fprintln(stdout, "  ✓ Job pattern matches at least one job")
			result.passed++
		} else {
			fmt.Fprintf(stdout, "  ✗ No jobs match pattern \"%s\"\n", spec.JobPattern)
			result.errors++
		}
	} else {
		fmt.Fprintln(stdout, "  ⚠ Warning: Could not verify job pattern (no jobs found)")
		result.warnings++
	}
}

// splitRepoName разделяет полное имя репозитория (формат "owner/repo") на владельца и имя репозитория.
func splitRepoName(fullName string) (string, string, error) {
	parts := strings.SplitN(fullName, "/", 2)
	if len(parts) != 2 {
		return "", "", fmt.Errorf("invalid repository name format: %s", fullName)
	}
	return parts[0], parts[1], nil
}

// getJobRootDisplay возвращает строковое представление корневой директории задач для отображения.
// Если jobRoot пуст, возвращает "root".
func getJobRootDisplay(jobRoot string) string {
	if jobRoot == "" {
		return "root"
	}
	return jobRoot
}
