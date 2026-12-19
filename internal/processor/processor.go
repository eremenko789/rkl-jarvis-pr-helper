// Package processor предоставляет функциональность для обработки событий вебхуков от Gitea.
package processor

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"text/template"
	"time"

	"github.com/example/gitea-jenkins-webhook/internal/checks"
	"github.com/example/gitea-jenkins-webhook/internal/config"
	"github.com/example/gitea-jenkins-webhook/internal/gitea"
	"github.com/example/gitea-jenkins-webhook/internal/jenkins"
	"github.com/example/gitea-jenkins-webhook/internal/jobpattern"
	"github.com/example/gitea-jenkins-webhook/internal/metrics"
	"github.com/example/gitea-jenkins-webhook/internal/triggers"
	"github.com/example/gitea-jenkins-webhook/pkg/webhook"
)

// JenkinsClient определяет интерфейс для работы с задачами Jenkins.
type JenkinsClient interface {
	WaitForJob(ctx context.Context, pattern *regexp.Regexp, jobRoot string, timeout, interval, initialDelay time.Duration) (*jenkins.Job, error)
}

// GiteaClient определяет интерфейс для публикации комментариев и статусов в Gitea.
type GiteaClient interface {
	PostComment(ctx context.Context, repoFullName string, issueIndex int64, body string) error
	ListPullRequestFiles(ctx context.Context, repoFullName string, index int64) ([]gitea.PullRequestFile, error)
	ListPullRequestCommits(ctx context.Context, repoFullName string, index int64) ([]gitea.PullRequestCommit, error)
	ListOpenPullRequests(ctx context.Context, repoFullName string) ([]gitea.PullRequestSummary, error)
	CreateCommitStatus(ctx context.Context, repoFullName, sha string, status gitea.CommitStatus) error
}

// Option изменяет настройки создаваемого процессора.
type Option func(*Processor)

// WithMetrics передаёт процессору экземпляр метрик для учёта обработки событий.
func WithMetrics(m *metrics.Metrics) Option {
	return func(p *Processor) {
		p.metrics = m
	}
}

// Processor обрабатывает события pull request из Gitea, ожидает появления соответствующих
// задач в Jenkins и публикует комментарии с результатами в Gitea.
type Processor struct {
	cfg     *config.Config
	log     *slog.Logger
	jc      JenkinsClient
	gc      GiteaClient
	metrics *metrics.Metrics
	queue   chan webhook.PullRequestEvent
	wg      sync.WaitGroup
	started bool
	mu      sync.Mutex
}

// New создает новый процессор событий с указанной конфигурацией и клиентами.
// Если logger равен nil, используется логгер по умолчанию.
func New(cfg *config.Config, jc JenkinsClient, gc GiteaClient, logger *slog.Logger, opts ...Option) *Processor {
	if logger == nil {
		logger = slog.Default()
	}
	p := &Processor{
		cfg:   cfg,
		log:   logger,
		jc:    jc,
		gc:    gc,
		queue: make(chan webhook.PullRequestEvent, cfg.Server.QueueSize),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(p)
		}
	}
	return p
}

// QueueLength возвращает текущее число событий в очереди.
func (p *Processor) QueueLength() int {
	return len(p.queue)
}

// Start запускает процессор, создавая пул воркеров для обработки событий.
// Если процессор уже запущен, выводит предупреждение и не выполняет повторный запуск.
func (p *Processor) Start() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.started {
		p.log.Warn("processor already started")
		return
	}

	p.log.Info("starting processor",
		"worker_pool_size", p.cfg.Server.WorkerPoolSize,
		"queue_size", p.cfg.Server.QueueSize)
	for i := 0; i < p.cfg.Server.WorkerPoolSize; i++ {
		p.wg.Add(1)
		go p.worker(i)
	}
	p.started = true
	p.log.Info("processor started successfully", "workers", p.cfg.Server.WorkerPoolSize)
}

// Stop останавливает процессор, закрывая очередь и ожидая завершения всех воркеров.
func (p *Processor) Stop() {
	p.mu.Lock()
	if !p.started {
		p.mu.Unlock()
		return
	}
	p.log.Info("stopping processor, closing queue")
	close(p.queue)
	p.mu.Unlock()
	p.wg.Wait()
	p.log.Info("processor stopped, all workers finished")
}

// Enqueue добавляет событие в очередь обработки.
// Возвращает ошибку, если процессор не запущен или очередь переполнена.
func (p *Processor) Enqueue(evt webhook.PullRequestEvent) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.started {
		p.log.Error("attempted to enqueue event but processor not started")
		return errors.New("processor not started")
	}
	select {
	case p.queue <- evt:
		p.log.Debug("event enqueued",
			"repo", evt.Repository.FullName,
			"pr_number", evt.PullRequest.Number,
			"queue_length", len(p.queue))
		return nil
	default:
		p.log.Warn("processor queue is full",
			"repo", evt.Repository.FullName,
			"pr_number", evt.PullRequest.Number,
			"queue_size", p.cfg.Server.QueueSize)
		return fmt.Errorf("processor queue is full")
	}
}

// worker обрабатывает события из очереди. Запускается в отдельной горутине.
// id - уникальный идентификатор воркера для логирования.
func (p *Processor) worker(id int) {
	p.log.Debug("worker started", "worker_id", id)
	defer func() {
		p.log.Debug("worker stopped", "worker_id", id)
		p.wg.Done()
	}()
	for evt := range p.queue {
		p.log.Debug("worker processing event",
			"worker_id", id,
			"repo", evt.Repository.FullName,
			"pr_number", evt.PullRequest.Number)
		start := time.Now()
		result := p.processEvent(context.Background(), evt)
		p.metrics.ObserveEventProcessing(result, time.Since(start))
	}
}

// processEvent обрабатывает одно событие pull request:
// - проверяет наличие правила репозитория
// - выполняет проверки этого репозитория и публикует статус коммита
// - выполняет применимые триггеры репозитория в порядке объявления
func (p *Processor) processEvent(ctx context.Context, evt webhook.PullRequestEvent) string {
	p.log.Debug("processing event",
		"action", evt.Action,
		"repo", evt.Repository.FullName,
		"pr_number", evt.PullRequest.Number,
		"sender", evt.Sender.Login)

	if evt.Repository.FullName == "" {
		p.log.Warn("event missing repository", "event", evt)
		return metrics.ResultIgnored
	}

	rule, ok := p.cfg.GetRepositoryRule(evt.Repository.FullName)
	if !ok {
		p.log.Info("repository not configured, skipping", "repo", evt.Repository.FullName)
		return metrics.ResultIgnored
	}

	prNumber := p.effectivePullRequestNumber(evt)

	p.runChecks(ctx, evt, rule, prNumber)
	p.runTriggers(ctx, evt, rule, prNumber)
	return metrics.ResultProcessed
}

// runTriggers выполняет применимые к событию триггеры репозитория в порядке объявления.
func (p *Processor) runTriggers(ctx context.Context, evt webhook.PullRequestEvent, rule config.RepositoryRule, prNumber int64) {
	if len(rule.Triggers) == 0 {
		return
	}
	base := evt.PullRequest.Base.Ref
	applicable := triggers.Applicable(rule.Triggers, evt.Action, base)
	if len(applicable) == 0 {
		p.log.Debug("no triggers match event or target branch",
			"repo", evt.Repository.FullName,
			"pr", prNumber,
			"action", evt.Action,
			"base", base)
		return
	}

	p.log.Debug("running applicable triggers",
		"repo", evt.Repository.FullName,
		"pr", prNumber,
		"action", evt.Action,
		"count", len(applicable))
	for _, trigger := range applicable {
		switch trigger.Type {
		case config.TriggerTypeJenkinsJobLink:
			p.runJenkinsJobLinkTrigger(ctx, evt, trigger, prNumber)
		default:
			p.log.Error("unsupported trigger type",
				"repo", evt.Repository.FullName,
				"pr", prNumber,
				"trigger", trigger.Name,
				"type", trigger.Type)
		}
	}
}

// runJenkinsJobLinkTrigger выполняет триггер jenkins_job_link: рендерит job_pattern,
// ожидает появления задачи Jenkins с учётом initial_delay и публикует комментарий.
// Ошибки логируются и завершают только текущий триггер.
func (p *Processor) runJenkinsJobLinkTrigger(ctx context.Context, evt webhook.PullRequestEvent, trigger config.TriggerRule, prNumber int64) {
	if trigger.JenkinsJobLink == nil {
		p.log.Error("trigger jenkins_job_link settings missing",
			"repo", evt.Repository.FullName,
			"pr", prNumber,
			"trigger", trigger.Name)
		return
	}
	spec := trigger.JenkinsJobLink

	ctx = context.WithValue(ctx, "repository", evt.Repository.FullName)
	p.log.Info("processing pull request trigger",
		"repo", evt.Repository.FullName,
		"pr", prNumber,
		"title", evt.PullRequest.Title,
		"trigger", trigger.Name)

	data := map[string]any{
		"Number":  prNumber,
		"Title":   evt.PullRequest.Title,
		"Repo":    evt.Repository.FullName,
		"Sender":  evt.Sender.Login,
		"Timeout": spec.Timeout,
	}

	p.log.Debug("processing job pattern",
		"trigger", trigger.Name,
		"pattern_template", spec.JobPattern)
	pattern, err := jobpattern.Render(spec.JobPattern, data)
	if err != nil {
		p.log.Error("failed to execute pattern template",
			"err", err,
			"trigger", trigger.Name,
			"pattern_template", spec.JobPattern)
		return
	}
	p.log.Debug("pattern template executed",
		"trigger", trigger.Name,
		"compiled_pattern", pattern)
	re, err := regexp.Compile(pattern)
	if err != nil {
		p.log.Error("invalid regex pattern",
			"trigger", trigger.Name,
			"pattern", pattern,
			"err", err)
		return
	}

	initialDelay := spec.EffectiveInitialDelay()
	p.log.Info("waiting for jenkins job",
		"trigger", trigger.Name,
		"pattern", pattern,
		"job_root", spec.JobRoot,
		"timeout", spec.Timeout,
		"poll_interval", spec.PollInterval,
		"initial_delay", initialDelay)
	jobFound, err := p.jc.WaitForJob(ctx, re, spec.JobRoot, spec.Timeout, spec.PollInterval, initialDelay)
	if err == nil && jobFound != nil {
		p.log.Info("jenkins job detected",
			"trigger", trigger.Name,
			"job", jobFound.Name,
			"url", jobFound.URL,
			"full_name", jobFound.FullName)
	} else if errors.Is(err, context.DeadlineExceeded) || jobFound == nil {
		p.log.Warn("jenkins job not found within timeout",
			"trigger", trigger.Name,
			"pattern", pattern,
			"timeout", spec.Timeout)
	} else if err != nil {
		p.log.Error("error waiting for jenkins job",
			"trigger", trigger.Name,
			"pattern", pattern,
			"err", err)
	}

	var commentTemplate string
	if jobFound != nil {
		commentTemplate = spec.SuccessCommentTemplate
		data["JobName"] = jobFound.Name
		data["JobURL"] = jobFound.URL
		p.log.Debug("using success comment template",
			"trigger", trigger.Name,
			"template", commentTemplate,
			"job_name", jobFound.Name,
			"job_url", jobFound.URL)
	} else {
		commentTemplate = spec.FailureCommentTemplate
		p.log.Debug("using failure comment template",
			"trigger", trigger.Name,
			"template", commentTemplate)
	}

	body, err := executeTemplate("comment", commentTemplate, data)
	if err != nil {
		p.log.Error("failed to execute comment template",
			"err", err,
			"trigger", trigger.Name,
			"template", commentTemplate)
		return
	}

	p.log.Debug("comment template executed",
		"trigger", trigger.Name,
		"comment_body", body,
		"body_length", len(body))

	if err := p.gc.PostComment(ctx, evt.Repository.FullName, prNumber, body); err != nil {
		p.log.Error("failed to post comment to gitea",
			"err", err,
			"repo", evt.Repository.FullName,
			"pr_number", prNumber,
			"trigger", trigger.Name)
	} else {
		p.log.Info("comment posted to Gitea",
			"repo", evt.Repository.FullName,
			"pr", prNumber,
			"trigger", trigger.Name,
			"comment_length", len(body))
	}
}

// runChecks выполняет проверки репозитория, привязанные к целевой ветке pull request,
// и публикует результат статусом коммита head.
func (p *Processor) runChecks(ctx context.Context, evt webhook.PullRequestEvent, rule config.RepositoryRule, prNumber int64) {
	if len(rule.Checks) == 0 {
		return
	}
	if !isCheckAction(evt.Action) {
		p.log.Debug("skipping checks for action", "action", evt.Action)
		return
	}

	base := evt.PullRequest.Base.Ref
	applicable := checks.Applicable(rule.Checks, base)
	if len(applicable) == 0 {
		p.log.Info("no checks match target branch",
			"repo", evt.Repository.FullName,
			"pr", prNumber,
			"base", base)
		return
	}

	sha := evt.PullRequest.Head.SHA
	if sha == "" {
		p.log.Error("pull request head sha is empty, cannot set commit status",
			"repo", evt.Repository.FullName,
			"pr", prNumber)
		return
	}

	needFiles := false
	needCommits := false
	needOpenPRs := false
	currentPRTitle := evt.PullRequest.Title
	for _, rule := range applicable {
		switch rule.Type {
		case config.CheckTypeFileBlacklist:
			needFiles = true
		case config.CheckTypeConventionalCommits:
			needCommits = true
		case config.CheckTypeOpenPRs:
			if !checks.OpenPRsSkipped(rule, currentPRTitle) {
				needOpenPRs = true
			}
		}
	}

	var (
		changes    []checks.FileChange
		filesErr   error
		commits    []checks.Commit
		commitsErr error
		openPRs    []checks.OpenPR
		openPRsErr error
	)

	if needFiles {
		files, err := p.gc.ListPullRequestFiles(ctx, evt.Repository.FullName, prNumber)
		if err != nil {
			filesErr = err
			p.log.Error("failed to list pull request files",
				"err", err,
				"repo", evt.Repository.FullName,
				"pr", prNumber)
		} else {
			changes = make([]checks.FileChange, len(files))
			for i, file := range files {
				changes[i] = checks.FileChange{
					Filename:         file.Filename,
					PreviousFilename: file.PreviousFilename,
				}
			}
		}
	}

	if needCommits {
		pullCommits, err := p.gc.ListPullRequestCommits(ctx, evt.Repository.FullName, prNumber)
		if err != nil {
			commitsErr = err
			p.log.Error("failed to list pull request commits",
				"err", err,
				"repo", evt.Repository.FullName,
				"pr", prNumber)
		} else {
			commits = make([]checks.Commit, len(pullCommits))
			for i, commit := range pullCommits {
				commits[i] = checks.Commit{
					SHA:     commit.SHA,
					Message: commit.Commit.Message,
				}
			}
		}
	}

	if needOpenPRs {
		pullRequests, err := p.gc.ListOpenPullRequests(ctx, evt.Repository.FullName)
		if err != nil {
			openPRsErr = err
			p.log.Error("failed to list open pull requests",
				"err", err,
				"repo", evt.Repository.FullName,
				"pr", prNumber)
		} else {
			openPRs = make([]checks.OpenPR, len(pullRequests))
			for i, pr := range pullRequests {
				openPRs[i] = checks.OpenPR{
					Number: pr.Number,
					Title:  pr.Title,
				}
			}
		}
	}

	for _, rule := range applicable {
		var (
			outcome checks.Outcome
			evalErr error
		)
		skippedOpenPRs := checks.OpenPRsSkipped(rule, currentPRTitle)
		switch {
		case skippedOpenPRs:
			outcome, evalErr = checks.EvaluateOpenPRs(rule, currentPRTitle, openPRs)
		case rule.Type == config.CheckTypeFileBlacklist && filesErr != nil:
			outcome = checks.Outcome{
				State:       checks.StateError,
				Description: "Не удалось получить список файлов pull request",
			}
		case rule.Type == config.CheckTypeConventionalCommits && commitsErr != nil:
			outcome = checks.Outcome{
				State:       checks.StateError,
				Description: "Не удалось получить список коммитов pull request",
			}
		case rule.Type == config.CheckTypeOpenPRs && openPRsErr != nil:
			outcome = checks.Outcome{
				State:       checks.StateError,
				Description: "Не удалось получить список открытых pull request",
			}
		default:
			if rule.Type == config.CheckTypeOpenPRs {
				outcome, evalErr = checks.EvaluateOpenPRs(rule, currentPRTitle, openPRs)
			} else {
				outcome, evalErr = checks.Evaluate(rule, changes, commits)
			}
		}
		if evalErr != nil {
			p.log.Error("check evaluation failed",
				"err", evalErr,
				"check", rule.Name,
				"type", rule.Type)
			outcome = checks.Outcome{
				State:       checks.StateError,
				Description: "Не удалось выполнить проверку",
			}
		}
		p.publishCheckStatus(ctx, evt, prNumber, sha, rule, outcome)
		if rule.Type == config.CheckTypeConventionalCommits && outcome.State == checks.StateFailure {
			p.postConventionalFailureComment(ctx, evt, prNumber, rule, outcome)
		}
	}
}

func (p *Processor) postConventionalFailureComment(ctx context.Context, evt webhook.PullRequestEvent, prNumber int64, rule config.CheckRule, outcome checks.Outcome) {
	body := formatConventionalFailureComment(rule, outcome)
	if err := p.gc.PostComment(ctx, evt.Repository.FullName, prNumber, body); err != nil {
		p.log.Error("failed to post conventional commits failure comment",
			"err", err,
			"repo", evt.Repository.FullName,
			"pr", prNumber,
			"check", rule.Name)
		return
	}
	p.log.Info("conventional commits failure comment posted",
		"repo", evt.Repository.FullName,
		"pr", prNumber,
		"check", rule.Name,
		"comment_length", len(body))
}

func formatConventionalFailureComment(rule config.CheckRule, outcome checks.Outcome) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**Проверка Conventional Commits не пройдена** (`%s`)\n\n%s\n", rule.Context, rule.FailureDescription)
	b.WriteString("\nНекорректные коммиты:\n")
	for _, detail := range outcome.Details {
		fmt.Fprintf(&b, "- %s\n", detail)
	}
	return strings.TrimSpace(b.String())
}

func (p *Processor) publishCheckStatus(ctx context.Context, evt webhook.PullRequestEvent, prNumber int64, sha string, rule config.CheckRule, outcome checks.Outcome) {
	status := gitea.CommitStatus{
		State:       outcome.State,
		Context:     rule.Context,
		Description: outcome.Description,
	}
	if err := p.gc.CreateCommitStatus(ctx, evt.Repository.FullName, sha, status); err != nil {
		p.log.Error("failed to post commit status",
			"err", err,
			"repo", evt.Repository.FullName,
			"pr", prNumber,
			"sha", sha,
			"check", rule.Name,
			"context", rule.Context,
			"state", outcome.State)
		return
	}
	p.log.Info("commit status posted",
		"repo", evt.Repository.FullName,
		"pr", prNumber,
		"sha", sha,
		"check", rule.Name,
		"context", rule.Context,
		"state", outcome.State)
}

func (p *Processor) effectivePullRequestNumber(evt webhook.PullRequestEvent) int64 {
	if evt.PullRequest.Number != 0 {
		if evt.Number != 0 && evt.Number != evt.PullRequest.Number {
			p.log.Warn("pull request number mismatch",
				"repo", evt.Repository.FullName,
				"pull_request_number", evt.PullRequest.Number,
				"number", evt.Number)
		}
		return evt.PullRequest.Number
	}
	return evt.Number
}

// isCheckAction сообщает, нужно ли выполнять проверки.
// opened — создание pull request, synchronized — обновление его коммитов,
// reopened — повторное открытие с тем же набором изменений.
func isCheckAction(action string) bool {
	switch action {
	case "opened", "reopened", "synchronized":
		return true
	default:
		return false
	}
}

// executeTemplate выполняет шаблон с указанными данными и возвращает результат.
// name используется для идентификации шаблона в сообщениях об ошибках.
func executeTemplate(name, tpl string, data any) (string, error) {
	t, err := template.New(name).Parse(tpl)
	if err != nil {
		return "", err
	}
	var buf strings.Builder
	if err := t.Execute(&buf, data); err != nil {
		return "", err
	}
	return buf.String(), nil
}
