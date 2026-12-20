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
	"sync/atomic"
	"text/template"
	"time"

	"github.com/example/gitea-jenkins-webhook/internal/checks"
	"github.com/example/gitea-jenkins-webhook/internal/config"
	"github.com/example/gitea-jenkins-webhook/internal/gitea"
	"github.com/example/gitea-jenkins-webhook/internal/history"
	"github.com/example/gitea-jenkins-webhook/internal/jenkins"
	"github.com/example/gitea-jenkins-webhook/internal/jobpattern"
	"github.com/example/gitea-jenkins-webhook/internal/metrics"
	"github.com/example/gitea-jenkins-webhook/internal/triggers"
	"github.com/example/gitea-jenkins-webhook/pkg/webhook"
)

// AutomergeHandler передаёт push-события в подсистему автомерджа.
type AutomergeHandler interface {
	HandlePush(ctx context.Context, evt webhook.PushEvent)
}

// HistoryRecorder сохраняет результаты обработки события в истории.
type HistoryRecorder interface {
	SubmitProcessing(deliveryID, processingStatus, ignoredReason string, duration time.Duration, completedAt time.Time, checks []history.CheckResult, triggers []history.TriggerResult) bool
}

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

// WithHistory передаёт процессору запись результатов обработки в историю.
func WithHistory(h HistoryRecorder) Option {
	return func(p *Processor) {
		p.history = h
	}
}

// WithAutomerge передаёт процессору обработчик push-событий автомерджа.
func WithAutomerge(h AutomergeHandler) Option {
	return func(p *Processor) {
		p.automerge = h
	}
}

// Processor обрабатывает события pull request из Gitea, ожидает появления соответствующих
// задач в Jenkins и публикует комментарии с результатами в Gitea.
type Processor struct {
	cfgSnapshot atomic.Pointer[config.Config]
	log         *slog.Logger
	jc          JenkinsClient
	gc          GiteaClient
	history     HistoryRecorder
	automerge   AutomergeHandler
	metrics     *metrics.Metrics
	queue       chan webhook.Event
	wg          sync.WaitGroup
	started     bool
	mu          sync.Mutex
	pushCtx     context.Context
	cancelPush  context.CancelFunc
}

// New создает новый процессор событий с указанной конфигурацией и клиентами.
// Если logger равен nil, используется логгер по умолчанию.
func New(cfg *config.Config, jc JenkinsClient, gc GiteaClient, logger *slog.Logger, opts ...Option) *Processor {
	if logger == nil {
		logger = slog.Default()
	}
	p := &Processor{
		log:   logger,
		jc:    jc,
		gc:    gc,
		queue: make(chan webhook.Event, cfg.Server.QueueSize),
	}
	p.cfgSnapshot.Store(cfg)
	for _, opt := range opts {
		if opt != nil {
			opt(p)
		}
	}
	return p
}

// CurrentConfig возвращает текущий активный снапшот конфигурации.
func (p *Processor) CurrentConfig() *config.Config {
	return p.cfgSnapshot.Load()
}

// SetConfig атомарно заменяет активный снапшот правил без перезапуска процессора.
func (p *Processor) SetConfig(cfg *config.Config) {
	if cfg == nil {
		return
	}
	p.cfgSnapshot.Store(cfg)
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

	cfg := p.cfgSnapshot.Load()
	p.log.Info("starting processor",
		"worker_pool_size", cfg.Server.WorkerPoolSize,
		"queue_size", cfg.Server.QueueSize)
	p.pushCtx, p.cancelPush = context.WithCancel(context.Background())
	for i := 0; i < cfg.Server.WorkerPoolSize; i++ {
		p.wg.Add(1)
		go p.worker(i)
	}
	p.started = true
	p.log.Info("processor started successfully", "workers", cfg.Server.WorkerPoolSize)
}

// Stop останавливает процессор, закрывая очередь и ожидая завершения всех воркеров.
func (p *Processor) Stop() {
	p.mu.Lock()
	if !p.started {
		p.mu.Unlock()
		return
	}
	p.log.Info("stopping processor, closing queue")
	if p.cancelPush != nil {
		p.cancelPush()
		p.cancelPush = nil
	}
	close(p.queue)
	p.mu.Unlock()
	p.wg.Wait()
	p.log.Info("processor stopped, all workers finished")
}

// Enqueue добавляет событие очереди в обработку.
// Возвращает ошибку, если процессор не запущен или очередь переполнена.
func (p *Processor) Enqueue(evt webhook.Event) error {
	repo, prNumber := eventRepoAndPR(evt)
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.started {
		p.log.Error("attempted to enqueue event but processor not started")
		return errors.New("processor not started")
	}
	select {
	case p.queue <- evt:
		p.log.Debug("event enqueued",
			"repo", repo,
			"pr_number", prNumber,
			"queue_length", len(p.queue))
		return nil
	default:
		p.log.Warn("processor queue is full",
			"repo", repo,
			"pr_number", prNumber,
			"queue_size", p.cfgSnapshot.Load().Server.QueueSize)
		return fmt.Errorf("processor queue is full")
	}
}

func eventRepoAndPR(evt webhook.Event) (string, int64) {
	switch evt.Type {
	case webhook.EventTypePush:
		if evt.Push != nil {
			return evt.Push.Repository.FullName, 0
		}
	case webhook.EventTypePullRequest:
		if evt.PullRequest != nil {
			return evt.PullRequest.Repository.FullName, evt.PullRequest.PullRequest.Number
		}
	}
	return "", 0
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
		repo, prNumber := eventRepoAndPR(evt)
		p.log.Debug("worker processing event",
			"worker_id", id,
			"repo", repo,
			"pr_number", prNumber)
		start := time.Now()
		ctx := context.Background()
		if evt.Type == webhook.EventTypePush {
			ctx = p.pushCtx
			if ctx == nil {
				ctx = context.Background()
			}
		}
		result := p.processEvent(ctx, evt)
		p.metrics.ObserveEventProcessing(result, time.Since(start))
	}
}

// processEvent обрабатывает одно событие очереди: pull request проходит проверки и триггеры,
// push передаётся подсистеме автомерджа без проверок и триггеров.
func (p *Processor) processEvent(ctx context.Context, queued webhook.Event) string {
	start := time.Now()
	switch queued.Type {
	case webhook.EventTypePullRequest:
		if queued.PullRequest == nil {
			p.log.Warn("pull_request event without payload")
			return metrics.ResultIgnored
		}
		return p.processPullRequestEvent(ctx, *queued.PullRequest, start)
	case webhook.EventTypePush:
		if queued.Push == nil {
			p.log.Warn("push event without payload")
			return metrics.ResultIgnored
		}
		return p.processPushEvent(ctx, *queued.Push, start)
	default:
		p.log.Warn("unknown queued event type", "type", queued.Type)
		return metrics.ResultIgnored
	}
}

func (p *Processor) processPullRequestEvent(ctx context.Context, evt webhook.PullRequestEvent, start time.Time) string {
	prNumber := p.effectivePullRequestNumber(evt)
	p.log.Debug("processing event",
		"action", evt.Action,
		"repo", evt.Repository.FullName,
		"pr_number", prNumber,
		"sender", evt.Sender.Login)

	rule, ignoredReason, ok := p.selectRepository(evt.Repository.FullName, evt.DeliveryID, start)
	if !ok {
		return metrics.ResultIgnored
	}
	_ = ignoredReason

	checkResults := p.runChecks(ctx, evt, rule, prNumber)
	triggerResults := p.runTriggers(ctx, evt, rule, prNumber)
	p.recordProcessing(evt.DeliveryID, history.ProcessingProcessed, "", start, checkResults, triggerResults)
	return metrics.ResultProcessed
}

func (p *Processor) processPushEvent(ctx context.Context, evt webhook.PushEvent, start time.Time) string {
	rule, _, selected := p.selectRepository(evt.Repository.FullName, evt.DeliveryID, start)
	if !selected {
		return metrics.ResultIgnored
	}
	branch, ok := BranchFromRef(evt.Ref)
	if !ok || isZeroSHA(evt.After) {
		p.log.Debug("push event ignored: not a branch update",
			"repo", evt.Repository.FullName,
			"ref", evt.Ref,
			"after", evt.After)
		p.recordProcessing(evt.DeliveryID, history.ProcessingProcessed, "", start, nil, nil)
		return metrics.ResultProcessed
	}
	applicable := false
	for i := range rule.Automerge {
		r := rule.Automerge[i]
		if r.IsEnabled() && r.MatchesSourceBranch(branch) {
			applicable = true
			break
		}
	}
	if !applicable {
		p.log.Debug("push event has no applicable automerge rules",
			"repo", evt.Repository.FullName,
			"branch", branch)
		p.recordProcessing(evt.DeliveryID, history.ProcessingProcessed, "", start, nil, nil)
		return metrics.ResultProcessed
	}
	if p.automerge != nil {
		p.automerge.HandlePush(ctx, evt)
	} else {
		p.log.Warn("automerge handler is not configured, push ignored",
			"repo", evt.Repository.FullName,
			"branch", branch)
	}
	p.recordProcessing(evt.DeliveryID, history.ProcessingProcessed, "", start, nil, nil)
	return metrics.ResultProcessed
}

// BranchFromRef извлекает имя ветки из ref с префиксом refs/heads/.
func BranchFromRef(ref string) (string, bool) {
	const prefix = "refs/heads/"
	if !strings.HasPrefix(ref, prefix) {
		return "", false
	}
	branch := strings.TrimPrefix(ref, prefix)
	if branch == "" {
		return "", false
	}
	return branch, true
}

func isZeroSHA(sha string) bool {
	if sha == "" {
		return false
	}
	for _, c := range sha {
		if c != '0' {
			return false
		}
	}
	return true
}

func (p *Processor) selectRepository(repoFullName, deliveryID string, start time.Time) (config.RepositoryRule, string, bool) {
	if repoFullName == "" {
		p.log.Warn("event missing repository")
		p.recordProcessing(deliveryID, history.ProcessingIgnored, history.IgnoredReasonEmptyRepository, start, nil, nil)
		return config.RepositoryRule{}, history.IgnoredReasonEmptyRepository, false
	}
	cfg := p.cfgSnapshot.Load()
	rule, ok := cfg.GetRepositoryRule(repoFullName)
	if !ok {
		p.log.Info("repository not configured, skipping", "repo", repoFullName)
		p.recordProcessing(deliveryID, history.ProcessingIgnored, history.IgnoredReasonUnconfiguredRepository, start, nil, nil)
		return config.RepositoryRule{}, history.IgnoredReasonUnconfiguredRepository, false
	}
	if !rule.IsEnabled() {
		p.log.Info("repository rule disabled, skipping", "repo", repoFullName)
		p.recordProcessing(deliveryID, history.ProcessingIgnored, history.IgnoredReasonDisabledRepository, start, nil, nil)
		return config.RepositoryRule{}, history.IgnoredReasonDisabledRepository, false
	}
	return rule, "", true
}

func (p *Processor) recordProcessing(deliveryID, status, ignoredReason string, start time.Time, checkResults []history.CheckResult, triggerResults []history.TriggerResult) {
	if p.history == nil || deliveryID == "" {
		return
	}
	p.history.SubmitProcessing(deliveryID, status, ignoredReason, time.Since(start), time.Now().UTC(), checkResults, triggerResults)
}

// runTriggers выполняет применимые к событию триггеры репозитория в порядке объявления.
func (p *Processor) runTriggers(ctx context.Context, evt webhook.PullRequestEvent, rule config.RepositoryRule, prNumber int64) []history.TriggerResult {
	var results []history.TriggerResult
	if len(rule.Triggers) == 0 {
		return results
	}
	base := evt.PullRequest.Base.Ref
	applicable := triggers.Applicable(rule.Triggers, evt.Action, base)
	if len(applicable) == 0 {
		p.log.Debug("no triggers match event or target branch",
			"repo", evt.Repository.FullName,
			"pr", prNumber,
			"action", evt.Action,
			"base", base)
		return results
	}

	p.log.Debug("running applicable triggers",
		"repo", evt.Repository.FullName,
		"pr", prNumber,
		"action", evt.Action,
		"count", len(applicable))
	for _, trigger := range applicable {
		start := time.Now()
		var result history.TriggerResult
		switch trigger.Type {
		case config.TriggerTypeJenkinsJobLink:
			result = p.runJenkinsJobLinkTrigger(ctx, evt, trigger, prNumber)
		default:
			p.log.Error("unsupported trigger type",
				"repo", evt.Repository.FullName,
				"pr", prNumber,
				"trigger", trigger.Name,
				"type", trigger.Type)
			continue
		}
		result.DeliveryID = evt.DeliveryID
		result.Name = trigger.Name
		result.Type = trigger.Type
		result.DurationMS = time.Since(start).Milliseconds()
		results = append(results, result)
	}
	return results
}

// runJenkinsJobLinkTrigger выполняет триггер jenkins_job_link: рендерит job_pattern,
// ожидает появления задачи Jenkins с учётом initial_delay и публикует комментарий.
// Ошибки логируются и завершают только текущий триггер.
func (p *Processor) runJenkinsJobLinkTrigger(ctx context.Context, evt webhook.PullRequestEvent, trigger config.TriggerRule, prNumber int64) history.TriggerResult {
	result := history.TriggerResult{}
	if trigger.JenkinsJobLink == nil {
		p.log.Error("trigger jenkins_job_link settings missing",
			"repo", evt.Repository.FullName,
			"pr", prNumber,
			"trigger", trigger.Name)
		result.Outcome = history.ResultError
		result.Error = "jenkins_job_link settings missing"
		return result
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
		result.Outcome = history.ResultError
		result.Error = err.Error()
		return result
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
		result.Outcome = history.ResultError
		result.Error = err.Error()
		return result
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
	switch {
	case err == nil && jobFound != nil:
		p.log.Info("jenkins job detected",
			"trigger", trigger.Name,
			"job", jobFound.Name,
			"url", jobFound.URL,
			"full_name", jobFound.FullName)
		result.Outcome = history.ResultSuccess
	case errors.Is(err, context.DeadlineExceeded) || (err == nil && jobFound == nil):
		p.log.Warn("jenkins job not found within timeout",
			"trigger", trigger.Name,
			"pattern", pattern,
			"timeout", spec.Timeout)
		result.Outcome = history.ResultFailure
	default:
		p.log.Error("error waiting for jenkins job",
			"trigger", trigger.Name,
			"pattern", pattern,
			"err", err)
		result.Outcome = history.ResultError
		result.Error = err.Error()
	}

	var commentTemplate string
	if jobFound != nil {
		commentTemplate = spec.SuccessCommentTemplate
		data["JobName"] = jobFound.Name
		data["JobURL"] = jobFound.URL
		result.JobName = jobFound.Name
		result.JobURL = jobFound.URL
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
		result.Outcome = history.ResultError
		result.Error = err.Error()
		return result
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
		result.Outcome = history.ResultError
		result.Error = err.Error()
		return result
	}
	p.log.Info("comment posted to Gitea",
		"repo", evt.Repository.FullName,
		"pr", prNumber,
		"trigger", trigger.Name,
		"comment_length", len(body))
	result.CommentBody = body
	return result
}

// runChecks выполняет проверки репозитория, привязанные к целевой ветке pull request,
// и публикует результат статусом коммита head.
func (p *Processor) runChecks(ctx context.Context, evt webhook.PullRequestEvent, rule config.RepositoryRule, prNumber int64) []history.CheckResult {
	var results []history.CheckResult
	if len(rule.Checks) == 0 {
		return results
	}
	if !isCheckAction(evt.Action) {
		p.log.Debug("skipping checks for action", "action", evt.Action)
		return results
	}

	base := evt.PullRequest.Base.Ref
	applicable := checks.Applicable(rule.Checks, base)
	if len(applicable) == 0 {
		p.log.Info("no checks match target branch",
			"repo", evt.Repository.FullName,
			"pr", prNumber,
			"base", base)
		return results
	}

	sha := evt.PullRequest.Head.SHA
	if sha == "" {
		p.log.Error("pull request head sha is empty, cannot set commit status",
			"repo", evt.Repository.FullName,
			"pr", prNumber)
		return results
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
		checkStart := time.Now()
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
		errText := ""
		if evalErr != nil {
			p.log.Error("check evaluation failed",
				"err", evalErr,
				"check", rule.Name,
				"type", rule.Type)
			outcome = checks.Outcome{
				State:       checks.StateError,
				Description: "Не удалось выполнить проверку",
			}
			errText = evalErr.Error()
		}
		if outcome.State == checks.StateError && errText == "" {
			switch {
			case rule.Type == config.CheckTypeFileBlacklist && filesErr != nil:
				errText = filesErr.Error()
			case rule.Type == config.CheckTypeConventionalCommits && commitsErr != nil:
				errText = commitsErr.Error()
			case rule.Type == config.CheckTypeOpenPRs && openPRsErr != nil:
				errText = openPRsErr.Error()
			default:
				errText = outcome.Description
			}
		}
		p.publishCheckStatus(ctx, evt, prNumber, sha, rule, outcome)
		if rule.Type == config.CheckTypeConventionalCommits && outcome.State == checks.StateFailure {
			p.postConventionalFailureComment(ctx, evt, prNumber, rule, outcome)
		}
		results = append(results, history.CheckResult{
			DeliveryID:  evt.DeliveryID,
			Name:        rule.Name,
			Type:        rule.Type,
			Context:     rule.Context,
			Outcome:     outcome.State,
			Description: outcome.Description,
			Error:       errText,
			DurationMS:  time.Since(checkStart).Milliseconds(),
		})
	}
	return results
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
