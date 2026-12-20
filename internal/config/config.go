// Package config предоставляет функциональность для загрузки и валидации конфигурации приложения.
package config

import (
	"bytes"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"strings"
	"text/template"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/example/gitea-jenkins-webhook/internal/conventional"
	"github.com/example/gitea-jenkins-webhook/internal/jobpattern"
)

const (
	// CheckTypeFileBlacklist — проверка, что pull request не меняет файлы из чёрного списка.
	CheckTypeFileBlacklist = "file_blacklist"
	// CheckTypeConventionalCommits — проверка, что все коммиты pull request соответствуют Conventional Commits.
	CheckTypeConventionalCommits = "conventional_commits"
	// CheckTypeOpenPRs — проверка, что в репозитории нет открытых pull request с подходящим названием.
	CheckTypeOpenPRs = "open_prs"

	// DefaultOpenPRsSkipDescription — текст статуса open_prs, когда PR пропущен по skip_title_patterns.
	DefaultOpenPRsSkipDescription = "ПР пропущен: название соответствует skip_title_patterns"

	// TriggerTypeJenkinsJobLink — триггер поиска джобы Jenkins и публикации комментария.
	TriggerTypeJenkinsJobLink = "jenkins_job_link"

	// DefaultInitialDelay — ожидание перед первым опросом Jenkins по умолчанию.
	DefaultInitialDelay = 10 * time.Second

	// DefaultHistoryRetention — срок хранения истории вебхуков по умолчанию.
	DefaultHistoryRetention = 720 * time.Hour
	// DefaultSyncInterval — интервал фоновой синхронизации каталога Gitea по умолчанию.
	DefaultSyncInterval = 24 * time.Hour
	// DefaultGitCommandTimeout — таймаут выполнения git-команд автомерджа по умолчанию.
	DefaultGitCommandTimeout = 2 * time.Minute

	// DefaultAutomergeMergeTimeout — таймаут ожидания готовности PR к слиянию по умолчанию.
	DefaultAutomergeMergeTimeout = 5 * time.Second
	// DefaultAutomergeMergePollInterval — интервал повторной попытки слияния по умолчанию.
	DefaultAutomergeMergePollInterval = 2 * time.Second
	// DefaultAutomergeMergeTitleTemplate — шаблон заголовка PR автомерджа по умолчанию.
	DefaultAutomergeMergeTitleTemplate = "Automerge {{ .SourceBranch }} -> {{ .DestinationBranch }}"
	// DefaultAutomergeConflictBranchTemplate — шаблон имени ветки разрешения конфликта по умолчанию.
	DefaultAutomergeConflictBranchTemplate = "automerge/{{ .SourceBranch }}-to-{{ .DestinationBranch }}"
	// DefaultAutomergeConflictTitleTemplate — шаблон заголовка ПР-заготовки по умолчанию.
	DefaultAutomergeConflictTitleTemplate = "WIP: Automerge conflict {{ .SourceBranch }} -> {{ .DestinationBranch }}"
	// DefaultAutomergeConflictBodyTemplate — шаблон тела ПР-заготовки по умолчанию.
	DefaultAutomergeConflictBodyTemplate = `Автомердж не смог объединить ` + "`" + `{{ .SourceBranch }}` + "`" + ` с ` + "`" + `{{ .DestinationBranch }}` + "`" + ` из-за конфликта.

Ветка для разрешения конфликта: ` + "`" + `{{ .ConflictBranch }}` + "`" + ` (от ` + "`" + `{{ .DestinationBranch }}` + "`" + `).
` + "```" + `bash
git fetch origin
git checkout {{ .ConflictBranch }}
git merge origin/{{ .SourceBranch }}
# разрешите конфликты
git add -A
git commit
git push origin {{ .ConflictBranch }}
` + "```" + `
После пуша снимите статус draft/WIP и вручную слейте ПР в ` + "`" + `{{ .DestinationBranch }}` + "`" + `.`

	maxCommitStatusContextLen = 255
)

// allowedTriggerEvents — фиксированный набор допустимых действий pull request Gitea,
// которые могут быть указаны в events триггера.
var allowedTriggerEvents = map[string]struct{}{
	"opened":                 {},
	"reopened":               {},
	"synchronized":           {},
	"closed":                 {},
	"edited":                 {},
	"labeled":                {},
	"unlabeled":              {},
	"assigned":               {},
	"unassigned":             {},
	"review_requested":       {},
	"review_request_removed": {},
	"milestoned":             {},
	"demilestoned":           {},
	"approved":               {},
	"rejected":               {},
	"updated":                {},
}

// ServerConfig содержит настройки HTTP-сервера.
type ServerConfig struct {
	ListenAddr     string `yaml:"listen_addr"`
	WebhookSecret  string `yaml:"webhook_secret"`
	WorkerPoolSize int    `yaml:"worker_pool_size"`
	QueueSize      int    `yaml:"queue_size"`
}

// JenkinsConfig содержит настройки подключения к Jenkins.
type JenkinsConfig struct {
	BaseURL            string        `yaml:"base_url"`
	Username           string        `yaml:"username"`
	APIToken           string        `yaml:"api_token"`
	PollInterval       time.Duration `yaml:"poll_interval"`
	Timeout            time.Duration `yaml:"timeout"`
	InsecureSkipVerify bool          `yaml:"insecure_skip_verify"` // Игнорировать некорректные SSL-сертификаты
}

// GiteaConfig содержит настройки подключения к Gitea.
type GiteaConfig struct {
	BaseURL            string         `yaml:"base_url"`
	Token              string         `yaml:"token"`
	MirrorDir          string         `yaml:"mirror_dir,omitempty"`
	GitBinary          string         `yaml:"git_binary,omitempty"`
	GitCommandTimeout  *time.Duration `yaml:"git_command_timeout,omitempty"`
	SyncInterval       *time.Duration `yaml:"sync_interval,omitempty"`
	InsecureSkipVerify bool           `yaml:"insecure_skip_verify"` // Игнорировать некорректные SSL-сертификаты
}

// EffectiveSyncInterval возвращает интервал фоновой синхронизации каталога Gitea.
func (c GiteaConfig) EffectiveSyncInterval() time.Duration {
	if c.SyncInterval == nil {
		return DefaultSyncInterval
	}
	return *c.SyncInterval
}

// EffectiveGitBinary возвращает путь к исполняемому файлу git (по умолчанию "git").
func (c GiteaConfig) EffectiveGitBinary() string {
	if strings.TrimSpace(c.GitBinary) == "" {
		return "git"
	}
	return strings.TrimSpace(c.GitBinary)
}

// EffectiveGitCommandTimeout возвращает таймаут выполнения одной git-команды.
func (c GiteaConfig) EffectiveGitCommandTimeout() time.Duration {
	if c.GitCommandTimeout == nil {
		return DefaultGitCommandTimeout
	}
	return *c.GitCommandTimeout
}

// AdminConfig содержит настройки веб-панели администрирования.
type AdminConfig struct {
	ListenAddr string `yaml:"listen_addr,omitempty"`
}

// StorageConfig содержит настройки хранилища PostgreSQL.
type StorageConfig struct {
	DSN              string         `yaml:"dsn"`
	HistoryRetention *time.Duration `yaml:"history_retention,omitempty"`
}

// EffectiveHistoryRetention возвращает срок хранения истории вебхуков.
func (c StorageConfig) EffectiveHistoryRetention() time.Duration {
	if c.HistoryRetention == nil {
		return DefaultHistoryRetention
	}
	return *c.HistoryRetention
}

// MetricsConfig содержит настройки экспорта метрик.
type MetricsConfig struct {
	AuthToken string `yaml:"auth_token"`
}

// RepositoryRule определяет правила обработки событий для конкретного репозитория.
// Настройки Jenkins задаются только в триггере типа jenkins_job_link.
type RepositoryRule struct {
	Name      string          `yaml:"name"`
	Enabled   *bool           `yaml:"enabled,omitempty"`
	Checks    []CheckRule     `yaml:"checks,omitempty"`
	Triggers  []TriggerRule   `yaml:"triggers,omitempty"`
	Automerge []AutomergeRule `yaml:"automerge,omitempty"`
}

// IsEnabled сообщает, включено ли правило репозитория (по умолчанию включено).
func (r RepositoryRule) IsEnabled() bool {
	return r.Enabled == nil || *r.Enabled
}

// AutomergeRule — правило автоматического переноса изменений между ветками.
type AutomergeRule struct {
	Name                   string         `yaml:"name"`
	Enabled                *bool          `yaml:"enabled,omitempty"`
	SourceBranches         []string       `yaml:"source_branches"`
	DestinationBranches    []string       `yaml:"destination_branches"`
	ForceMerge             *bool          `yaml:"force_merge,omitempty"`
	MergeTimeout           *time.Duration `yaml:"merge_timeout,omitempty"`
	MergePollInterval      *time.Duration `yaml:"merge_poll_interval,omitempty"`
	MergeTitleTemplate     string         `yaml:"merge_title_template,omitempty"`
	MergeBodyTemplate      string         `yaml:"merge_body_template,omitempty"`
	ConflictBranchTemplate string         `yaml:"conflict_branch_template,omitempty"`
	ConflictTitleTemplate  string         `yaml:"conflict_title_template,omitempty"`
	ConflictBodyTemplate   string         `yaml:"conflict_body_template,omitempty"`
	ConflictLabelIDs       []int64        `yaml:"conflict_label_ids,omitempty"`

	sourceBranches      []*regexp.Regexp   `yaml:"-"`
	destinationBranches []*regexp.Regexp   `yaml:"-"`
	mergeTitleTmpl      *template.Template `yaml:"-"`
	mergeBodyTmpl       *template.Template `yaml:"-"`
	conflictBranchTmpl  *template.Template `yaml:"-"`
	conflictTitleTmpl   *template.Template `yaml:"-"`
	conflictBodyTmpl    *template.Template `yaml:"-"`
}

// AutomergeTemplateData — данные, доступные шаблонам правила автомерджа.
type AutomergeTemplateData struct {
	SourceBranch      string
	DestinationBranch string
	ConflictBranch    string
	RuleName          string
	Repo              string
}

// IsEnabled сообщает, включено ли правило автомерджа (по умолчанию включено).
func (r AutomergeRule) IsEnabled() bool {
	return r.Enabled == nil || *r.Enabled
}

// IsForceMerge сообщает, разрешён ли обход обязательных проверок при слиянии (по умолчанию да).
func (r AutomergeRule) IsForceMerge() bool {
	return r.ForceMerge == nil || *r.ForceMerge
}

// EffectiveMergeTimeout возвращает таймаут ожидания слияния.
func (r AutomergeRule) EffectiveMergeTimeout() time.Duration {
	if r.MergeTimeout == nil {
		return DefaultAutomergeMergeTimeout
	}
	return *r.MergeTimeout
}

// EffectiveMergePollInterval возвращает интервал повторной попытки слияния.
func (r AutomergeRule) EffectiveMergePollInterval() time.Duration {
	if r.MergePollInterval == nil {
		return DefaultAutomergeMergePollInterval
	}
	return *r.MergePollInterval
}

// MatchesSourceBranch сообщает, подходит ли ветка под source_branches.
func (r AutomergeRule) MatchesSourceBranch(branch string) bool {
	if len(r.sourceBranches) > 0 {
		for _, re := range r.sourceBranches {
			if re.MatchString(branch) {
				return true
			}
		}
		return false
	}
	for _, pattern := range r.SourceBranches {
		if re, err := regexp.Compile(pattern); err == nil && re.MatchString(branch) {
			return true
		}
	}
	return false
}

// MatchesDestinationBranch сообщает, подходит ли ветка под destination_branches.
func (r AutomergeRule) MatchesDestinationBranch(branch string) bool {
	if len(r.destinationBranches) > 0 {
		for _, re := range r.destinationBranches {
			if re.MatchString(branch) {
				return true
			}
		}
		return false
	}
	for _, pattern := range r.DestinationBranches {
		if re, err := regexp.Compile(pattern); err == nil && re.MatchString(branch) {
			return true
		}
	}
	return false
}

func (r AutomergeRule) renderTemplate(compiled *template.Template, source, name string, data AutomergeTemplateData) (string, error) {
	t := compiled
	if t == nil {
		parsed, err := template.New(name).Option("missingkey=zero").Parse(source)
		if err != nil {
			return "", err
		}
		t = parsed
	}
	var buf strings.Builder
	if err := t.Execute(&buf, data); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// RenderMergeTitle рендерит заголовок PR обычного слияния.
func (r AutomergeRule) RenderMergeTitle(data AutomergeTemplateData) (string, error) {
	return r.renderTemplate(r.mergeTitleTmpl, r.MergeTitleTemplate, "merge_title", data)
}

// RenderMergeBody рендерит тело PR обычного слияния.
func (r AutomergeRule) RenderMergeBody(data AutomergeTemplateData) (string, error) {
	return r.renderTemplate(r.mergeBodyTmpl, r.MergeBodyTemplate, "merge_body", data)
}

// RenderConflictBranch рендерит имя ветки разрешения конфликта.
func (r AutomergeRule) RenderConflictBranch(data AutomergeTemplateData) (string, error) {
	return r.renderTemplate(r.conflictBranchTmpl, r.ConflictBranchTemplate, "conflict_branch", data)
}

// RenderConflictTitle рендерит заголовок ПР-заготовки.
func (r AutomergeRule) RenderConflictTitle(data AutomergeTemplateData) (string, error) {
	return r.renderTemplate(r.conflictTitleTmpl, r.ConflictTitleTemplate, "conflict_title", data)
}

// RenderConflictBody рендерит тело ПР-заготовки.
func (r AutomergeRule) RenderConflictBody(data AutomergeTemplateData) (string, error) {
	return r.renderTemplate(r.conflictBodyTmpl, r.ConflictBodyTemplate, "conflict_body", data)
}

// TriggerRule — правило триггера репозитория.
// Общие поля описывают, на какие события pull request и целевые ветки запускается триггер.
// Настройки конкретного типа лежат во вложенном объекте, ключ которого совпадает со значением Type.
type TriggerRule struct {
	Name           string   `yaml:"name"`
	Type           string   `yaml:"type"`
	Enabled        *bool    `yaml:"enabled,omitempty"`
	Events         []string `yaml:"events"`
	TargetBranches []string `yaml:"target_branches"`

	JenkinsJobLink *JenkinsJobLinkTrigger `yaml:"jenkins_job_link,omitempty"`

	targetBranches []*regexp.Regexp    `yaml:"-"`
	events         map[string]struct{} `yaml:"-"`
}

// IsEnabled сообщает, включён ли триггер (по умолчанию включён).
func (r TriggerRule) IsEnabled() bool {
	return r.Enabled == nil || *r.Enabled
}

// JenkinsJobLinkTrigger задаёт настройки триггера типа jenkins_job_link.
type JenkinsJobLinkTrigger struct {
	JobRoot                string         `yaml:"job_root,omitempty"`
	JobPattern             string         `yaml:"job_pattern"`
	InitialDelay           *time.Duration `yaml:"initial_delay,omitempty"`
	PollInterval           time.Duration  `yaml:"poll_interval,omitempty"`
	Timeout                time.Duration  `yaml:"timeout,omitempty"`
	SuccessCommentTemplate string         `yaml:"success_comment_template,omitempty"`
	FailureCommentTemplate string         `yaml:"failure_comment_template,omitempty"`
}

// EffectiveInitialDelay возвращает ожидание перед первым опросом Jenkins:
// при отсутствии initial_delay — DefaultInitialDelay, при явном значении — его.
func (t *JenkinsJobLinkTrigger) EffectiveInitialDelay() time.Duration {
	if t == nil || t.InitialDelay == nil {
		return DefaultInitialDelay
	}
	return *t.InitialDelay
}

// MatchesAction сообщает, входит ли действие pull request в events триггера.
func (r TriggerRule) MatchesAction(action string) bool {
	if r.events != nil {
		_, ok := r.events[action]
		return ok
	}
	for _, event := range r.Events {
		if event == action {
			return true
		}
	}
	return false
}

// MatchesTargetBranch сообщает, подходит ли триггер к целевой ветке pull request.
// Сравнение выполняется скомпилированными выражениями из target_branches.
func (r TriggerRule) MatchesTargetBranch(branch string) bool {
	for _, re := range r.targetBranches {
		if re.MatchString(branch) {
			return true
		}
	}
	return false
}

// FileBlacklistCheck задаёт чёрный список путей для проверки типа file_blacklist.
// Patterns — glob-шаблоны относительно корня репозитория: * и ? не переходят через /,
// ** совпадает с любым числом сегментов пути.
type FileBlacklistCheck struct {
	Patterns []string `yaml:"patterns"`
}

// ConventionalCommitsCheck задаёт настройки проверки типа conventional_commits.
// AllowedTypes — разрешённые типы коммитов (пустой список означает типы по умолчанию).
// SkipMergeCommits определяет, пропускать ли сгенерированные Git коммиты Merge/Revert;
// при отсутствии значения пропуск включён.
type ConventionalCommitsCheck struct {
	AllowedTypes     []string `yaml:"allowed_types,omitempty"`
	SkipMergeCommits *bool    `yaml:"skip_merge_commits,omitempty"`
}

// OpenPRsCheck задаёт условия проверки типа open_prs.
// TitlePatterns — регулярные выражения Go для названия открытого pull request;
// совпадение хотя бы одного названия с хотя бы одним выражением считается нарушением.
// SkipTitlePatterns — регулярные выражения Go для названия текущего pull request:
// при совпадении проверка для него пропускается и публикуется статус success.
// SkipDescription — описание статуса при пропуске (пустое значение заменяется значением по умолчанию).
type OpenPRsCheck struct {
	TitlePatterns     []string `yaml:"title_patterns"`
	SkipTitlePatterns []string `yaml:"skip_title_patterns,omitempty"`
	SkipDescription   string   `yaml:"skip_description,omitempty"`

	titlePatterns     []*regexp.Regexp `yaml:"-"`
	skipTitlePatterns []*regexp.Regexp `yaml:"-"`
}

// CheckRule — правило проверки pull request.
// Общие поля одинаковы для всех типов и описывают, когда проверка применяется
// и какой статус коммита публикуется. Настройки конкретного типа лежат во вложенном
// объекте, ключ которого совпадает со значением Type.
//
// Чтобы добавить новый тип проверки:
//  1. Завести константу CheckType*.
//  2. Добавить структуру настроек и указатель на неё в CheckRule.
//  3. Проверить поля в validateChecks.
//  4. Реализовать оценку в checks.Evaluate (или в отдельной функции типа,
//     если правилу нужны дополнительные данные, как для open_prs).
type CheckRule struct {
	Name               string   `yaml:"name"`
	Type               string   `yaml:"type"`
	Enabled            *bool    `yaml:"enabled,omitempty"`
	Context            string   `yaml:"context,omitempty"`
	SuccessDescription string   `yaml:"success_description,omitempty"`
	FailureDescription string   `yaml:"failure_description,omitempty"`
	TargetBranches     []string `yaml:"target_branches"`

	FileBlacklist       *FileBlacklistCheck       `yaml:"file_blacklist,omitempty"`
	ConventionalCommits *ConventionalCommitsCheck `yaml:"conventional_commits,omitempty"`
	OpenPRs             *OpenPRsCheck             `yaml:"open_prs,omitempty"`

	targetBranches []*regexp.Regexp `yaml:"-"`
}

// IsEnabled сообщает, включена ли проверка (по умолчанию включена).
func (r CheckRule) IsEnabled() bool {
	return r.Enabled == nil || *r.Enabled
}

// Config представляет полную конфигурацию приложения, включая настройки сервера,
// подключения к внешним сервисам и правила обработки репозиториев.
type Config struct {
	Server       ServerConfig      `yaml:"server"`
	Admin        AdminConfig       `yaml:"admin,omitempty"`
	Jenkins      JenkinsConfig     `yaml:"jenkins"`
	Gitea        GiteaConfig       `yaml:"gitea"`
	Metrics      MetricsConfig     `yaml:"metrics"`
	Storage      StorageConfig     `yaml:"storage"`
	Repositories []RepositoryRule  `yaml:"repositories"`
	RepoIndex    map[string]RepoID `yaml:"-"`
}

// RepoID представляет идентификатор репозитория с его правилами обработки.
type RepoID struct {
	Rule RepositoryRule // Правила обработки для репозитория
}

// Load загружает конфигурацию из YAML файла по указанному пути.
// Выполняет валидацию и построение индекса репозиториев.
// Возвращает загруженную и валидированную конфигурацию или ошибку.
func Load(path string) (*Config, error) {
	slog.Info("loading configuration", "path", path)
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	cfg, err := Parse(data)
	if err != nil {
		return nil, err
	}
	slog.Debug("configuration file parsed", "size_bytes", len(data))
	return cfg, nil
}

// Parse разбирает и валидирует конфигурацию из байтов YAML.
func Parse(data []byte) (*Config, error) {
	var cfg Config
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("unmarshal config: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	cfg.buildIndex()
	return &cfg, nil
}

// Validate проверяет корректность конфигурации и устанавливает значения по умолчанию
// для необязательных полей. Возвращает ошибку, если конфигурация некорректна.
func (c *Config) Validate() error {
	if c.Server.ListenAddr == "" {
		c.Server.ListenAddr = ":8080"
	}
	if c.Server.WorkerPoolSize <= 0 {
		c.Server.WorkerPoolSize = 4
	}
	if c.Server.QueueSize <= 0 {
		c.Server.QueueSize = 100
	}

	if c.Jenkins.BaseURL == "" {
		return fmt.Errorf("jenkins.base_url must be provided")
	}
	if c.Jenkins.PollInterval <= 0 {
		c.Jenkins.PollInterval = 15 * time.Second
	}
	if c.Jenkins.Timeout <= 0 {
		c.Jenkins.Timeout = 5 * time.Minute
	}

	if c.Gitea.BaseURL == "" {
		return fmt.Errorf("gitea.base_url must be provided")
	}
	if c.Gitea.Token == "" {
		return fmt.Errorf("gitea.token must be provided")
	}
	if c.Gitea.SyncInterval == nil {
		d := DefaultSyncInterval
		c.Gitea.SyncInterval = &d
	} else if *c.Gitea.SyncInterval < 0 {
		return fmt.Errorf("gitea.sync_interval must not be negative")
	}
	if c.Gitea.GitCommandTimeout == nil {
		d := DefaultGitCommandTimeout
		c.Gitea.GitCommandTimeout = &d
	} else if *c.Gitea.GitCommandTimeout <= 0 {
		return fmt.Errorf("gitea.git_command_timeout must be positive")
	}

	if c.Metrics.AuthToken != "" && strings.TrimSpace(c.Metrics.AuthToken) != c.Metrics.AuthToken {
		return fmt.Errorf("metrics.auth_token must not contain leading or trailing whitespace")
	}

	if c.Storage.DSN == "" {
		return fmt.Errorf("storage.dsn must be provided")
	}
	if c.Storage.HistoryRetention == nil {
		d := DefaultHistoryRetention
		c.Storage.HistoryRetention = &d
	} else if *c.Storage.HistoryRetention <= 0 {
		return fmt.Errorf("storage.history_retention must be positive")
	}

	seenRepoNames := make(map[string]struct{}, len(c.Repositories))
	for idx := range c.Repositories {
		if c.Repositories[idx].Name == "" {
			return fmt.Errorf("repository rule at index %d missing name", idx)
		}
		if _, ok := seenRepoNames[c.Repositories[idx].Name]; ok {
			return fmt.Errorf("duplicate repository name %q", c.Repositories[idx].Name)
		}
		seenRepoNames[c.Repositories[idx].Name] = struct{}{}
	}

	if err := c.validateChecks(); err != nil {
		return err
	}
	if err := c.validateTriggers(); err != nil {
		return err
	}
	if err := c.validateAutomerge(); err != nil {
		return err
	}

	return nil
}

// validateTriggers проверяет триггеры каждого репозитория, компилирует выражения
// целевых веток и подставляет значения по умолчанию.
func (c *Config) validateTriggers() error {
	for repoIdx := range c.Repositories {
		repo := &c.Repositories[repoIdx]
		if err := validateRepositoryTriggers(repo.Name, repo.Triggers, c.Jenkins); err != nil {
			return err
		}
	}
	return nil
}

// validateRepositoryTriggers проверяет список триггеров одного репозитория.
func validateRepositoryTriggers(repoName string, rules []TriggerRule, jenkinsCfg JenkinsConfig) error {
	seenName := make(map[string]struct{}, len(rules))

	for idx := range rules {
		tr := &rules[idx]
		if tr.Name == "" {
			return fmt.Errorf("repository %s: trigger at index %d missing name", repoName, idx)
		}
		if _, ok := seenName[tr.Name]; ok {
			return fmt.Errorf("repository %s: duplicate trigger name %q", repoName, tr.Name)
		}
		seenName[tr.Name] = struct{}{}

		if tr.Type == "" {
			return fmt.Errorf("repository %s: trigger %q missing type", repoName, tr.Name)
		}
		if len(tr.Events) == 0 {
			return fmt.Errorf("repository %s: trigger %q must define events", repoName, tr.Name)
		}
		tr.events = make(map[string]struct{}, len(tr.Events))
		for eventIdx, event := range tr.Events {
			if event == "" {
				return fmt.Errorf("repository %s: trigger %q: events[%d] must not be empty", repoName, tr.Name, eventIdx)
			}
			if _, ok := allowedTriggerEvents[event]; !ok {
				return fmt.Errorf("repository %s: trigger %q: events[%d] %q is not supported", repoName, tr.Name, eventIdx, event)
			}
			if _, ok := tr.events[event]; ok {
				return fmt.Errorf("repository %s: trigger %q: duplicate event %q", repoName, tr.Name, event)
			}
			tr.events[event] = struct{}{}
		}

		if len(tr.TargetBranches) == 0 {
			return fmt.Errorf("repository %s: trigger %q must define target_branches", repoName, tr.Name)
		}
		tr.targetBranches = make([]*regexp.Regexp, 0, len(tr.TargetBranches))
		for patternIdx, pattern := range tr.TargetBranches {
			re, err := regexp.Compile(pattern)
			if err != nil {
				return fmt.Errorf("repository %s: trigger %q: target_branches[%d] %q: %w", repoName, tr.Name, patternIdx, pattern, err)
			}
			tr.targetBranches = append(tr.targetBranches, re)
		}

		if err := tr.rejectForeignSpecs(); err != nil {
			return fmt.Errorf("repository %s: %w", repoName, err)
		}

		switch tr.Type {
		case TriggerTypeJenkinsJobLink:
			if err := validateJenkinsJobLink(repoName, tr, jenkinsCfg); err != nil {
				return err
			}
		default:
			return fmt.Errorf("repository %s: trigger %q: unknown type %q", repoName, tr.Name, tr.Type)
		}
	}

	return nil
}

// rejectForeignSpecs возвращает ошибку, если у триггера заполнены настройки чужого типа.
func (tr *TriggerRule) rejectForeignSpecs() error {
	if tr.Type != TriggerTypeJenkinsJobLink && tr.JenkinsJobLink != nil {
		return fmt.Errorf("trigger %q: jenkins_job_link settings do not belong to type %q", tr.Name, tr.Type)
	}
	return nil
}

// validateJenkinsJobLink проверяет настройки триггера jenkins_job_link
// и подставляет значения по умолчанию.
func validateJenkinsJobLink(repoName string, tr *TriggerRule, jenkinsCfg JenkinsConfig) error {
	if tr.JenkinsJobLink == nil {
		return fmt.Errorf("repository %s: trigger %q: jenkins_job_link settings are required", repoName, tr.Name)
	}
	spec := tr.JenkinsJobLink
	if spec.JobPattern == "" {
		return fmt.Errorf("repository %s: trigger %q: jenkins_job_link.job_pattern must not be empty", repoName, tr.Name)
	}
	if err := jobpattern.Validate(spec.JobPattern); err != nil {
		return fmt.Errorf("repository %s: trigger %q: invalid job_pattern template: %w", repoName, tr.Name, err)
	}
	if spec.InitialDelay != nil && *spec.InitialDelay < 0 {
		return fmt.Errorf("repository %s: trigger %q: jenkins_job_link.initial_delay must not be negative", repoName, tr.Name)
	}
	if spec.PollInterval <= 0 {
		spec.PollInterval = jenkinsCfg.PollInterval
	}
	if spec.Timeout <= 0 {
		spec.Timeout = jenkinsCfg.Timeout
	}
	if spec.SuccessCommentTemplate == "" {
		spec.SuccessCommentTemplate = "✅ Jenkins job {{ .JobName }} detected: {{ .JobURL }}"
	}
	if spec.FailureCommentTemplate == "" {
		spec.FailureCommentTemplate = "⚠️ Jenkins job not detected for PR {{ .Number }} within timeout ({{ .Timeout }})."
	}
	return nil
}

// validateAutomerge проверяет правила автомерджа каждого репозитория и требование gitea.mirror_dir.
func (c *Config) validateAutomerge() error {
	hasRules := false
	for repoIdx := range c.Repositories {
		repo := &c.Repositories[repoIdx]
		if len(repo.Automerge) > 0 {
			hasRules = true
		}
		if err := validateRepositoryAutomerge(repo.Name, repo.Automerge); err != nil {
			return err
		}
	}
	if hasRules && strings.TrimSpace(c.Gitea.MirrorDir) == "" {
		return fmt.Errorf("gitea.mirror_dir must be provided when automerge rules are configured")
	}
	return nil
}

// HasAutomergeRules сообщает, есть ли в конфигурации хотя бы одно правило автомерджа.
func (c *Config) HasAutomergeRules() bool {
	if c == nil {
		return false
	}
	for i := range c.Repositories {
		if len(c.Repositories[i].Automerge) > 0 {
			return true
		}
	}
	return false
}

// RepositoriesWithEnabledAutomerge возвращает имена репозиториев с хотя бы одним включённым правилом автомерджа.
func (c *Config) RepositoriesWithEnabledAutomerge() []string {
	if c == nil {
		return nil
	}
	var names []string
	for i := range c.Repositories {
		if !c.Repositories[i].IsEnabled() {
			continue
		}
		for j := range c.Repositories[i].Automerge {
			if c.Repositories[i].Automerge[j].IsEnabled() {
				names = append(names, c.Repositories[i].Name)
				break
			}
		}
	}
	return names
}

func validateRepositoryAutomerge(repoName string, rules []AutomergeRule) error {
	seenName := make(map[string]struct{}, len(rules))
	for idx := range rules {
		rule := &rules[idx]
		if strings.TrimSpace(rule.Name) == "" {
			return fmt.Errorf("repository %s: automerge rule at index %d missing name", repoName, idx)
		}
		if _, ok := seenName[rule.Name]; ok {
			return fmt.Errorf("repository %s: duplicate automerge rule name %q", repoName, rule.Name)
		}
		seenName[rule.Name] = struct{}{}

		compile := func(field string, patterns []string) ([]*regexp.Regexp, error) {
			if len(patterns) == 0 {
				return nil, fmt.Errorf("repository %s: automerge rule %q must define %s", repoName, rule.Name, field)
			}
			seen := make(map[string]struct{}, len(patterns))
			compiled := make([]*regexp.Regexp, 0, len(patterns))
			for i, pattern := range patterns {
				if strings.TrimSpace(pattern) == "" {
					return nil, fmt.Errorf("repository %s: automerge rule %q: %s[%d] must not be empty", repoName, rule.Name, field, i)
				}
				if _, ok := seen[pattern]; ok {
					return nil, fmt.Errorf("repository %s: automerge rule %q: duplicate %s value %q", repoName, rule.Name, field, pattern)
				}
				seen[pattern] = struct{}{}
				re, err := regexp.Compile(pattern)
				if err != nil {
					return nil, fmt.Errorf("repository %s: automerge rule %q: %s[%d] %q: %w", repoName, rule.Name, field, i, pattern, err)
				}
				compiled = append(compiled, re)
			}
			return compiled, nil
		}
		var err error
		if rule.sourceBranches, err = compile("source_branches", rule.SourceBranches); err != nil {
			return err
		}
		if rule.destinationBranches, err = compile("destination_branches", rule.DestinationBranches); err != nil {
			return err
		}

		if rule.MergeTimeout != nil && *rule.MergeTimeout <= 0 {
			return fmt.Errorf("repository %s: automerge rule %q: merge_timeout must be positive", repoName, rule.Name)
		}
		if rule.MergePollInterval != nil && *rule.MergePollInterval <= 0 {
			return fmt.Errorf("repository %s: automerge rule %q: merge_poll_interval must be positive", repoName, rule.Name)
		}
		seenLabels := make(map[int64]struct{}, len(rule.ConflictLabelIDs))
		for i, id := range rule.ConflictLabelIDs {
			if id < 0 {
				return fmt.Errorf("repository %s: automerge rule %q: conflict_label_ids[%d] must not be negative", repoName, rule.Name, i)
			}
			if _, ok := seenLabels[id]; ok {
				return fmt.Errorf("repository %s: automerge rule %q: duplicate conflict_label_ids value %d", repoName, rule.Name, id)
			}
			seenLabels[id] = struct{}{}
		}

		if rule.MergeTitleTemplate == "" {
			rule.MergeTitleTemplate = DefaultAutomergeMergeTitleTemplate
		}
		if rule.ConflictBranchTemplate == "" {
			rule.ConflictBranchTemplate = DefaultAutomergeConflictBranchTemplate
		}
		if rule.ConflictTitleTemplate == "" {
			rule.ConflictTitleTemplate = DefaultAutomergeConflictTitleTemplate
		}
		if rule.ConflictBodyTemplate == "" {
			rule.ConflictBodyTemplate = DefaultAutomergeConflictBodyTemplate
		}
		parse := func(field, source string) (*template.Template, error) {
			tmpl, err := template.New(field).Option("missingkey=zero").Parse(source)
			if err != nil {
				return nil, fmt.Errorf("repository %s: automerge rule %q: %s: %w", repoName, rule.Name, field, err)
			}
			return tmpl, nil
		}
		if rule.mergeTitleTmpl, err = parse("merge_title_template", rule.MergeTitleTemplate); err != nil {
			return err
		}
		if rule.mergeBodyTmpl, err = parse("merge_body_template", rule.MergeBodyTemplate); err != nil {
			return err
		}
		if rule.conflictBranchTmpl, err = parse("conflict_branch_template", rule.ConflictBranchTemplate); err != nil {
			return err
		}
		if rule.conflictTitleTmpl, err = parse("conflict_title_template", rule.ConflictTitleTemplate); err != nil {
			return err
		}
		if rule.conflictBodyTmpl, err = parse("conflict_body_template", rule.ConflictBodyTemplate); err != nil {
			return err
		}
	}
	return nil
}

// validateChecks проверяет проверки каждого репозитория и компилирует выражения целевых веток.
// Поле checks может отсутствовать.
func (c *Config) validateChecks() error {
	for repoIdx := range c.Repositories {
		repo := &c.Repositories[repoIdx]
		if err := validateRepositoryChecks(repo.Name, repo.Checks); err != nil {
			return err
		}
	}
	return nil
}

// validateRepositoryChecks проверяет список проверок одного репозитория.
func validateRepositoryChecks(repoName string, rules []CheckRule) error {
	seenName := make(map[string]struct{}, len(rules))
	seenContext := make(map[string]struct{}, len(rules))

	for idx := range rules {
		ch := &rules[idx]
		if ch.Name == "" {
			return fmt.Errorf("repository %s: check at index %d missing name", repoName, idx)
		}
		if _, ok := seenName[ch.Name]; ok {
			return fmt.Errorf("repository %s: duplicate check name %q", repoName, ch.Name)
		}
		seenName[ch.Name] = struct{}{}

		if ch.Type == "" {
			return fmt.Errorf("repository %s: check %q missing type", repoName, ch.Name)
		}
		if len(ch.TargetBranches) == 0 {
			return fmt.Errorf("repository %s: check %q must define target_branches", repoName, ch.Name)
		}

		ch.targetBranches = make([]*regexp.Regexp, 0, len(ch.TargetBranches))
		for patternIdx, pattern := range ch.TargetBranches {
			re, err := regexp.Compile(pattern)
			if err != nil {
				return fmt.Errorf("repository %s: check %q: target_branches[%d] %q: %w", repoName, ch.Name, patternIdx, pattern, err)
			}
			ch.targetBranches = append(ch.targetBranches, re)
		}

		if ch.Context == "" {
			ch.Context = "checks/" + ch.Name
		}
		if len(ch.Context) > maxCommitStatusContextLen {
			return fmt.Errorf("repository %s: check %q: context exceeds %d bytes", repoName, ch.Name, maxCommitStatusContextLen)
		}
		if _, ok := seenContext[ch.Context]; ok {
			return fmt.Errorf("repository %s: duplicate check context %q", repoName, ch.Context)
		}
		seenContext[ch.Context] = struct{}{}

		if err := ch.rejectForeignSpecs(); err != nil {
			return fmt.Errorf("repository %s: %w", repoName, err)
		}

		switch ch.Type {
		case CheckTypeFileBlacklist:
			if err := validateFileBlacklist(ch); err != nil {
				return fmt.Errorf("repository %s: %w", repoName, err)
			}
		case CheckTypeConventionalCommits:
			if err := validateConventionalCommits(ch); err != nil {
				return fmt.Errorf("repository %s: %w", repoName, err)
			}
		case CheckTypeOpenPRs:
			if err := validateOpenPRs(ch); err != nil {
				return fmt.Errorf("repository %s: %w", repoName, err)
			}
		default:
			return fmt.Errorf("repository %s: check %q: unknown type %q", repoName, ch.Name, ch.Type)
		}
	}

	return nil
}

// rejectForeignSpecs возвращает ошибку, если у правила заполнены настройки чужого типа.
func (ch *CheckRule) rejectForeignSpecs() error {
	if ch.Type != CheckTypeFileBlacklist && ch.FileBlacklist != nil {
		return fmt.Errorf("check %q: file_blacklist settings do not belong to type %q", ch.Name, ch.Type)
	}
	if ch.Type != CheckTypeConventionalCommits && ch.ConventionalCommits != nil {
		return fmt.Errorf("check %q: conventional_commits settings do not belong to type %q", ch.Name, ch.Type)
	}
	if ch.Type != CheckTypeOpenPRs && ch.OpenPRs != nil {
		return fmt.Errorf("check %q: open_prs settings do not belong to type %q", ch.Name, ch.Type)
	}
	return nil
}

// validateOpenPRs проверяет настройки проверки open_prs, компилирует
// регулярные выражения названий и подставляет описания статуса.
func validateOpenPRs(ch *CheckRule) error {
	if ch.OpenPRs == nil {
		return fmt.Errorf("check %q: open_prs settings are required", ch.Name)
	}
	if len(ch.OpenPRs.TitlePatterns) == 0 {
		return fmt.Errorf("check %q: open_prs.title_patterns must not be empty", ch.Name)
	}
	compiled := make([]*regexp.Regexp, 0, len(ch.OpenPRs.TitlePatterns))
	for idx, pattern := range ch.OpenPRs.TitlePatterns {
		if strings.TrimSpace(pattern) == "" {
			return fmt.Errorf("check %q: open_prs.title_patterns[%d] must not be empty", ch.Name, idx)
		}
		re, err := regexp.Compile(pattern)
		if err != nil {
			return fmt.Errorf("check %q: open_prs.title_patterns[%d] %q: %w", ch.Name, idx, pattern, err)
		}
		compiled = append(compiled, re)
	}
	ch.OpenPRs.titlePatterns = compiled
	compiledSkip := make([]*regexp.Regexp, 0, len(ch.OpenPRs.SkipTitlePatterns))
	for idx, pattern := range ch.OpenPRs.SkipTitlePatterns {
		if strings.TrimSpace(pattern) == "" {
			return fmt.Errorf("check %q: open_prs.skip_title_patterns[%d] must not be empty", ch.Name, idx)
		}
		re, err := regexp.Compile(pattern)
		if err != nil {
			return fmt.Errorf("check %q: open_prs.skip_title_patterns[%d] %q: %w", ch.Name, idx, pattern, err)
		}
		compiledSkip = append(compiledSkip, re)
	}
	ch.OpenPRs.skipTitlePatterns = compiledSkip
	if ch.OpenPRs.SkipDescription == "" {
		ch.OpenPRs.SkipDescription = DefaultOpenPRsSkipDescription
	}
	if ch.SuccessDescription == "" {
		ch.SuccessDescription = "Открытых pull request с подходящим названием нет"
	}
	if ch.FailureDescription == "" {
		ch.FailureDescription = "Найдены открытые pull request с подходящим названием"
	}
	return nil
}

// validateConventionalCommits проверяет настройки проверки conventional_commits
// и подставляет значения по умолчанию.
func validateConventionalCommits(ch *CheckRule) error {
	if ch.ConventionalCommits == nil {
		return fmt.Errorf("check %q: conventional_commits settings are required", ch.Name)
	}
	normalized := make([]string, 0, len(ch.ConventionalCommits.AllowedTypes))
	seen := make(map[string]struct{}, len(ch.ConventionalCommits.AllowedTypes))
	for idx, typ := range ch.ConventionalCommits.AllowedTypes {
		typ = strings.ToLower(strings.TrimSpace(typ))
		if typ == "" {
			return fmt.Errorf("check %q: conventional_commits.allowed_types[%d] must not be empty", ch.Name, idx)
		}
		if _, ok := seen[typ]; ok {
			continue
		}
		seen[typ] = struct{}{}
		normalized = append(normalized, typ)
	}
	if len(normalized) == 0 {
		normalized = append([]string(nil), conventional.DefaultAllowedTypes...)
	}
	ch.ConventionalCommits.AllowedTypes = normalized
	if ch.SuccessDescription == "" {
		ch.SuccessDescription = "Все коммиты соответствуют Conventional Commits"
	}
	if ch.FailureDescription == "" {
		ch.FailureDescription = "Есть коммиты, не соответствующие Conventional Commits"
	}
	return nil
}

// validateFileBlacklist проверяет настройки чёрного списка файлов и подставляет описания статуса.
func validateFileBlacklist(ch *CheckRule) error {
	if ch.FileBlacklist == nil {
		return fmt.Errorf("check %q: file_blacklist settings are required", ch.Name)
	}
	if len(ch.FileBlacklist.Patterns) == 0 {
		return fmt.Errorf("check %q: file_blacklist.patterns must not be empty", ch.Name)
	}
	for idx, pattern := range ch.FileBlacklist.Patterns {
		if err := validateFilePattern(pattern); err != nil {
			return fmt.Errorf("check %q: file_blacklist.patterns[%d]: %w", ch.Name, idx, err)
		}
	}
	if ch.SuccessDescription == "" {
		ch.SuccessDescription = "Файлы из чёрного списка не изменены"
	}
	if ch.FailureDescription == "" {
		ch.FailureDescription = "Изменены файлы из чёрного списка"
	}
	return nil
}

// validateFilePattern проверяет glob-шаблон пути относительно корня репозитория.
func validateFilePattern(pattern string) error {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return fmt.Errorf("empty pattern")
	}
	pattern = strings.ReplaceAll(pattern, "\\", "/")
	if strings.HasPrefix(pattern, "/") {
		return fmt.Errorf("pattern %q must be relative", pattern)
	}
	for _, part := range strings.Split(pattern, "/") {
		if part == "" {
			return fmt.Errorf("pattern %q contains an empty path segment", pattern)
		}
	}
	return nil
}

// MatchesTargetBranch сообщает, подходит ли правило к целевой ветке pull request.
// Сравнение выполняется скомпилированными выражениями из target_branches.
func (r CheckRule) MatchesTargetBranch(branch string) bool {
	for _, re := range r.targetBranches {
		if re.MatchString(branch) {
			return true
		}
	}
	return false
}

// MatchesTitle сообщает, подходит ли название pull request хотя бы под одно
// регулярное выражение из title_patterns. Если конфигурация не проходила
// Validate, выражения компилируются на лету.
func (c *OpenPRsCheck) MatchesTitle(title string) bool {
	if c == nil {
		return false
	}
	if len(c.titlePatterns) > 0 {
		for _, re := range c.titlePatterns {
			if re.MatchString(title) {
				return true
			}
		}
		return false
	}
	for _, pattern := range c.TitlePatterns {
		re, err := regexp.Compile(pattern)
		if err == nil && re.MatchString(title) {
			return true
		}
	}
	return false
}

// MatchesSkipTitle сообщает, нужно ли пропустить проверку open_prs для pull request
// с указанным названием: совпадение с любым выражением из skip_title_patterns.
// Если конфигурация не проходила Validate, выражения компилируются на лету.
func (c *OpenPRsCheck) MatchesSkipTitle(title string) bool {
	if c == nil {
		return false
	}
	if len(c.skipTitlePatterns) > 0 {
		for _, re := range c.skipTitlePatterns {
			if re.MatchString(title) {
				return true
			}
		}
		return false
	}
	for _, pattern := range c.SkipTitlePatterns {
		re, err := regexp.Compile(pattern)
		if err == nil && re.MatchString(title) {
			return true
		}
	}
	return false
}

// SkipMerge сообщает, нужно ли пропускать сгенерированные Git коммиты Merge/Revert.
// Для проверки conventional_commits по умолчанию пропуск включён.
func (c *ConventionalCommitsCheck) SkipMerge() bool {
	if c == nil || c.SkipMergeCommits == nil {
		return true
	}
	return *c.SkipMergeCommits
}

// AllowedTypeSet возвращает множество разрешённых типов коммитов.
// Пустой список означает типы по умолчанию.
func (c *ConventionalCommitsCheck) AllowedTypeSet() map[string]struct{} {
	if c == nil || len(c.AllowedTypes) == 0 {
		return conventional.DefaultTypeSet()
	}
	return conventional.TypeSet(c.AllowedTypes)
}

// SkipMerge сообщает, пропускаются ли для правила Merge/Revert-коммиты.
func (r CheckRule) SkipMerge() bool {
	if r.ConventionalCommits == nil {
		return true
	}
	return r.ConventionalCommits.SkipMerge()
}

// AllowedTypeSet возвращает разрешённые типы коммитов правила conventional_commits.
func (r CheckRule) AllowedTypeSet() map[string]struct{} {
	return r.ConventionalCommits.AllowedTypeSet()
}

// buildIndex строит индекс репозиториев для быстрого поиска правил по полному имени репозитория.
func (c *Config) buildIndex() {
	c.RepoIndex = make(map[string]RepoID, len(c.Repositories))
	for _, repo := range c.Repositories {
		c.RepoIndex[repo.Name] = RepoID{Rule: repo}
	}
}

// GetRepositoryRule возвращает правила обработки для репозитория с указанным полным именем.
// Возвращает правила и флаг наличия репозитория в конфигурации.
func (c *Config) GetRepositoryRule(fullName string) (RepositoryRule, bool) {
	if c.RepoIndex == nil {
		c.buildIndex()
	}
	repo, ok := c.RepoIndex[fullName]
	return repo.Rule, ok
}

// NewHTTPClient создает новый HTTP клиент с настройками TLS.
// Если insecureSkipVerify равен true, отключает проверку SSL-сертификатов.
func NewHTTPClient(insecureSkipVerify bool, timeout time.Duration) *http.Client {
	transport := &http.Transport{
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: insecureSkipVerify,
		},
	}

	if timeout <= 0 {
		timeout = 10 * time.Second
	}

	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
	}
}
