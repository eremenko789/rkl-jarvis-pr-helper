// Package automerge реализует подсистему автоматического переноса изменений
// между ветками репозиториев Gitea.
package automerge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/example/gitea-jenkins-webhook/internal/config"
	"github.com/example/gitea-jenkins-webhook/internal/gitea"
	"github.com/example/gitea-jenkins-webhook/internal/history"
	"github.com/example/gitea-jenkins-webhook/internal/metrics"
	"github.com/example/gitea-jenkins-webhook/internal/mirror"
	"github.com/example/gitea-jenkins-webhook/pkg/webhook"
)

var (
	// ErrNoApplicableRules возвращается, когда для ручного запуска нет включённых правил.
	ErrNoApplicableRules = errors.New("no applicable automerge rules")
	// ErrServiceStopped возвращается при постановке задач на остановленном сервисе.
	ErrServiceStopped = errors.New("automerge service is stopped")
	// ErrQueueFull возвращается при переполненной очереди ручных запусков.
	ErrQueueFull = errors.New("automerge queue is full")
)

// Mirror — операции менеджера bare-зеркал, необходимые автомерджу.
type Mirror interface {
	SyncRepository(ctx context.Context, repoFullName string) error
	SyncAndListBranches(ctx context.Context, repoFullName string) ([]mirror.BranchInfo, error)
	CheckMerge(ctx context.Context, repoFullName, sourceBranch, destinationBranch string) (mirror.Result, error)
	ResolveBranch(ctx context.Context, repoFullName, branch string) (string, error)
	IsAncestor(ctx context.Context, repoFullName, ancestor, descendant string) (bool, error)
}

// GiteaAPI — операции Gitea API, необходимые автомерджу.
type GiteaAPI interface {
	FindOpenPullRequest(ctx context.Context, repoFullName, head, base string) (*gitea.PullRequestSummary, error)
	GetPullRequest(ctx context.Context, repoFullName string, index int64) (gitea.PullRequestSummary, error)
	CreatePullRequest(ctx context.Context, repoFullName string, req gitea.CreatePullRequestRequest) (gitea.PullRequestSummary, error)
	MergePullRequest(ctx context.Context, repoFullName string, index int64, req gitea.MergePullRequestRequest) error
	CreateBranch(ctx context.Context, repoFullName, newBranch, oldRef string) (gitea.Branch, error)
	DeleteBranch(ctx context.Context, repoFullName, branch string) error
}

// HistoryRecorder сохраняет выполнения автомерджа.
type HistoryRecorder interface {
	SubmitAutomergeRun(run history.AutomergeRun) bool
}

// Option изменяет настройки сервиса автомерджа.
type Option func(*Service)

// WithMetrics передаёт сервису метрики автомерджа.
func WithMetrics(m *metrics.Metrics) Option {
	return func(s *Service) { s.metrics = m }
}

// Service выполняет правила автомерджа по push-событиям и ручным запускам.
type Service struct {
	cfg     atomic.Pointer[config.Config]
	cfgMu   sync.Mutex
	mirror  Mirror
	gitea   GiteaAPI
	history HistoryRecorder
	metrics *metrics.Metrics
	log     *slog.Logger

	repoMu    sync.Mutex
	repoLocks map[string]*sync.Mutex

	bgCtx   context.Context
	cancel  context.CancelFunc
	lifeMu  sync.Mutex
	stopped bool
	sem     chan struct{}
	wg      sync.WaitGroup
}

// New создаёт сервис автомерджа.
func New(cfg *config.Config, gc GiteaAPI, mm Mirror, hist HistoryRecorder, logger *slog.Logger, opts ...Option) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	workers := 4
	if cfg != nil && cfg.Server.WorkerPoolSize > 0 {
		workers = cfg.Server.WorkerPoolSize
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Service{
		mirror:    mm,
		gitea:     gc,
		history:   hist,
		log:       logger,
		repoLocks: make(map[string]*sync.Mutex),
		sem:       make(chan struct{}, workers),
		bgCtx:     ctx,
		cancel:    cancel,
	}
	s.cfg.Store(cfg)
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

// Config возвращает текущий снапшот конфигурации.
func (s *Service) Config() *config.Config {
	return s.cfg.Load()
}

// SetConfig атомарно применяет новый снапшот конфигурации и запускает фоновую
// инициализацию зеркал для репозиториев, у которых появились включённые правила.
func (s *Service) SetConfig(cfg *config.Config) {
	if cfg == nil {
		return
	}
	s.cfgMu.Lock()
	old := s.cfg.Load()
	s.cfg.Store(cfg)
	s.cfgMu.Unlock()

	oldEnabled := enabledRepoSet(old)
	for _, repo := range cfg.RepositoriesWithEnabledAutomerge() {
		if oldEnabled[repo] {
			continue
		}
		repo := repo
		if !s.launchBackground(func(ctx context.Context) error {
			return s.mirror.SyncRepository(ctx, repo)
		}) {
			s.log.Warn("automerge background mirror initialization not started", "repo", repo)
		}
	}
}

func enabledRepoSet(cfg *config.Config) map[string]bool {
	set := make(map[string]bool)
	if cfg == nil {
		return set
	}
	for _, repo := range cfg.RepositoriesWithEnabledAutomerge() {
		set[repo] = true
	}
	return set
}

// PrepareMirrors синхронно создаёт и синхронизирует зеркала всех репозиториев
// с включёнными правилами автомерджа.
func (s *Service) PrepareMirrors(ctx context.Context) error {
	cfg := s.cfg.Load()
	if cfg == nil {
		return nil
	}
	for _, repo := range cfg.RepositoriesWithEnabledAutomerge() {
		if err := s.mirror.SyncRepository(ctx, repo); err != nil {
			return fmt.Errorf("prepare mirror for %s: %w", repo, err)
		}
	}
	return nil
}

func (s *Service) launchBackground(fn func(context.Context) error) bool {
	s.lifeMu.Lock()
	if s.stopped {
		s.lifeMu.Unlock()
		return false
	}
	select {
	case s.sem <- struct{}{}:
		s.wg.Add(1)
		s.lifeMu.Unlock()
		go func() {
			defer s.wg.Done()
			defer func() { <-s.sem }()
			if err := fn(s.bgCtx); err != nil {
				s.log.Error("automerge background task failed", "err", err)
			}
		}()
		return true
	default:
		s.lifeMu.Unlock()
		return false
	}
}

// Stop отменяет новые ручные запуски и фоновые инициализации и ожидает завершения
// текущих задач в пределах timeout.
func (s *Service) Stop(timeout time.Duration) {
	s.lifeMu.Lock()
	if !s.stopped {
		s.stopped = true
		s.cancel()
	}
	s.lifeMu.Unlock()
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	if timeout <= 0 {
		<-done
		return
	}
	select {
	case <-done:
	case <-time.After(timeout):
		s.log.Warn("automerge service stop timed out", "timeout", timeout)
	}
}

// ValidateManualRun проверяет наличие применимых включённых правил для ручного запуска.
func (s *Service) ValidateManualRun(repo, ruleName string) error {
	cfg := s.cfg.Load()
	if cfg == nil {
		return ErrNoApplicableRules
	}
	rule, ok := cfg.GetRepositoryRule(repo)
	if !ok || !rule.IsEnabled() {
		return ErrNoApplicableRules
	}
	for i := range rule.Automerge {
		if !rule.Automerge[i].IsEnabled() {
			continue
		}
		if ruleName == "" || rule.Automerge[i].Name == ruleName {
			return nil
		}
	}
	return ErrNoApplicableRules
}

// SubmitManual ставит ручной запуск в очередь, не блокируя вызывающего.
func (s *Service) SubmitManual(repo, ruleName string) error {
	if err := s.ValidateManualRun(repo, ruleName); err != nil {
		return err
	}
	if !s.launchBackground(func(ctx context.Context) error {
		if err := s.RunManual(ctx, repo, ruleName); err != nil && !errors.Is(err, context.Canceled) {
			s.log.Error("manual automerge run failed", "repo", repo, "rule", ruleName, "err", err)
		}
		return nil
	}) {
		s.lifeMu.Lock()
		stopped := s.stopped
		s.lifeMu.Unlock()
		if stopped {
			return ErrServiceStopped
		}
		return ErrQueueFull
	}
	return nil
}

// RunManual синхронно выполняет ручной запуск правил для репозитория (и конкретного правила).
func (s *Service) RunManual(ctx context.Context, repo, ruleName string) error {
	if err := s.ValidateManualRun(repo, ruleName); err != nil {
		return err
	}
	lock := s.repoLock(repo)
	lock.Lock()
	defer lock.Unlock()

	cfg := s.cfg.Load()
	ruleCfg, ok := cfg.GetRepositoryRule(repo)
	if !ok || !ruleCfg.IsEnabled() {
		return ErrNoApplicableRules
	}
	var rules []config.AutomergeRule
	for i := range ruleCfg.Automerge {
		r := ruleCfg.Automerge[i]
		if !r.IsEnabled() {
			continue
		}
		if ruleName != "" && r.Name != ruleName {
			continue
		}
		rules = append(rules, r)
	}
	if len(rules) == 0 {
		return ErrNoApplicableRules
	}

	branches, err := s.mirror.SyncAndListBranches(ctx, repo)
	if err != nil {
		now := time.Now()
		for _, rule := range rules {
			s.recordFailure(repo, rule.Name, "", "", history.AutomergeTriggerManual, "", now, time.Now(), err)
		}
		return fmt.Errorf("sync mirror for %s: %w", repo, err)
	}

	modifiedDestinations := make(map[string]bool)
	for _, rule := range rules {
		var sources []string
		var destinations []string
		for _, b := range branches {
			if rule.MatchesSourceBranch(b.Name) {
				sources = append(sources, b.Name)
			}
			if rule.MatchesDestinationBranch(b.Name) {
				destinations = append(destinations, b.Name)
			}
		}
		if len(sources) == 0 {
			s.log.Info("manual automerge run has no matching source branches", "repo", repo, "rule", rule.Name)
			continue
		}
		if len(destinations) == 0 {
			now := time.Now()
			for _, src := range sources {
				s.recordFailure(repo, rule.Name, src, "", history.AutomergeTriggerManual, "", now, time.Now(), errors.New("no destination branches match rule"))
			}
			continue
		}
		for _, src := range sources {
			if modifiedDestinations[src] {
				s.log.Debug("manual automerge run skipped cascading source branch",
					"repo", repo, "rule", rule.Name, "source", src)
				continue
			}
			for _, dst := range destinations {
				if src == dst {
					continue
				}
				outcome := s.processPair(ctx, repo, rule, src, dst, history.AutomergeTriggerManual, "")
				if outcome == history.AutomergeOutcomeMerged {
					modifiedDestinations[dst] = true
				}
			}
		}
	}
	return nil
}

// HandlePush обрабатывает push-событие и применяет все подходящие правила автомерджа.
func (s *Service) HandlePush(ctx context.Context, evt webhook.PushEvent) {
	branch, ok := branchFromRef(evt.Ref)
	if !ok || branch == "" || isZeroSHA(evt.After) {
		return
	}
	repo := evt.Repository.FullName
	if repo == "" {
		return
	}
	lock := s.repoLock(repo)
	lock.Lock()
	defer lock.Unlock()

	cfg := s.cfg.Load()
	if cfg == nil {
		return
	}
	ruleCfg, ok := cfg.GetRepositoryRule(repo)
	if !ok || !ruleCfg.IsEnabled() {
		return
	}
	var rules []config.AutomergeRule
	for i := range ruleCfg.Automerge {
		r := ruleCfg.Automerge[i]
		if r.IsEnabled() && r.MatchesSourceBranch(branch) {
			rules = append(rules, r)
		}
	}
	if len(rules) == 0 {
		return
	}

	branches, err := s.mirror.SyncAndListBranches(ctx, repo)
	if err != nil {
		now := time.Now()
		for _, rule := range rules {
			s.recordFailure(repo, rule.Name, branch, "", history.AutomergeTriggerPush, evt.DeliveryID, now, time.Now(), err)
		}
		return
	}
	for _, rule := range rules {
		var destinations []string
		for _, b := range branches {
			if b.Name == branch {
				continue
			}
			if rule.MatchesDestinationBranch(b.Name) {
				destinations = append(destinations, b.Name)
			}
		}
		if len(destinations) == 0 {
			now := time.Now()
			s.recordFailure(repo, rule.Name, branch, "", history.AutomergeTriggerPush, evt.DeliveryID, now, time.Now(), errors.New("no destination branches match rule"))
			continue
		}
		for _, dst := range destinations {
			s.processPair(ctx, repo, rule, branch, dst, history.AutomergeTriggerPush, evt.DeliveryID)
		}
	}
}

func (s *Service) repoLock(repo string) *sync.Mutex {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()
	lock := s.repoLocks[repo]
	if lock == nil {
		lock = &sync.Mutex{}
		s.repoLocks[repo] = lock
	}
	return lock
}

func branchFromRef(ref string) (string, bool) {
	const prefix = "refs/heads/"
	if !strings.HasPrefix(ref, prefix) {
		return "", false
	}
	branch := strings.TrimPrefix(ref, prefix)
	return branch, branch != ""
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

func (s *Service) processPair(ctx context.Context, repo string, rule config.AutomergeRule, source, dest, trigger, deliveryID string) string {
	start := time.Now()
	run := history.AutomergeRun{
		StartedAt:         start.UTC(),
		Repository:        repo,
		RuleName:          rule.Name,
		SourceBranch:      source,
		DestinationBranch: dest,
		TriggerSource:     trigger,
		DeliveryID:        deliveryID,
	}
	finish := func(outcome string, err error) {
		now := time.Now().UTC()
		run.FinishedAt = &now
		run.DurationMS = time.Since(start).Milliseconds()
		if err != nil {
			run.Outcome = history.AutomergeOutcomeError
			run.Error = err.Error()
			s.log.Error("automerge rule execution failed",
				"repo", repo, "rule", rule.Name, "source", source, "destination", dest, "err", err)
		} else {
			run.Outcome = outcome
		}
		if s.history != nil {
			s.history.SubmitAutomergeRun(run)
		}
		if s.metrics != nil {
			s.metrics.ObserveAutomergeRun(run.Outcome, time.Since(start))
		}
	}

	check, err := s.mirror.CheckMerge(ctx, repo, source, dest)
	if err != nil {
		finish(history.AutomergeOutcomeError, err)
		return run.Outcome
	}
	if sha, err := s.mirror.ResolveBranch(ctx, repo, source); err == nil {
		run.SourceSHA = sha
	}
	if sha, err := s.mirror.ResolveBranch(ctx, repo, dest); err == nil {
		run.DestinationSHABefore = sha
		run.DestinationSHAAfter = sha
	}
	if check.UpToDate {
		finish(history.AutomergeOutcomeUpToDate, nil)
		return run.Outcome
	}
	if check.Conflict {
		s.handleConflict(ctx, repo, rule, source, dest, &run, finish)
		return run.Outcome
	}
	s.handleCleanMerge(ctx, repo, rule, source, dest, &run, finish)
	return run.Outcome
}

func templateData(repo string, rule config.AutomergeRule, source, dest string) config.AutomergeTemplateData {
	return config.AutomergeTemplateData{
		SourceBranch:      source,
		DestinationBranch: dest,
		RuleName:          rule.Name,
		Repo:              repo,
	}
}

func (s *Service) handleCleanMerge(ctx context.Context, repo string, rule config.AutomergeRule, source, dest string, run *history.AutomergeRun, finish func(string, error)) {
	data := templateData(repo, rule, source, dest)
	title, err := rule.RenderMergeTitle(data)
	if err != nil {
		finish("", fmt.Errorf("render merge title: %w", err))
		return
	}
	body, err := rule.RenderMergeBody(data)
	if err != nil {
		finish("", fmt.Errorf("render merge body: %w", err))
		return
	}
	pr, err := s.gitea.FindOpenPullRequest(ctx, repo, source, dest)
	if err != nil {
		finish("", fmt.Errorf("find open pull request: %w", err))
		return
	}
	if pr != nil {
		if isDraftOrWIP(pr) {
			finish("", fmt.Errorf("pull request #%d is draft or WIP", pr.Number))
			return
		}
	} else {
		created, err := s.gitea.CreatePullRequest(ctx, repo, gitea.CreatePullRequestRequest{
			Head: source, Base: dest, Title: title, Body: body,
		})
		if err != nil {
			if gitea.IsAlreadyExists(err) {
				found, findErr := s.gitea.FindOpenPullRequest(ctx, repo, source, dest)
				if findErr != nil {
					finish("", fmt.Errorf("find existing pull request: %w", findErr))
					return
				}
				if found == nil {
					var apiErr *gitea.APIError
					if errors.As(err, &apiErr) && apiErr.IssueID > 0 {
						existing, getErr := s.gitea.GetPullRequest(ctx, repo, apiErr.IssueID)
						if getErr != nil {
							finish("", fmt.Errorf("get existing pull request: %w", getErr))
							return
						}
						found = &existing
					}
				}
				if found == nil {
					finish("", fmt.Errorf("create pull request: %w", err))
					return
				}
				pr = found
				if isDraftOrWIP(pr) {
					finish("", fmt.Errorf("pull request #%d is draft or WIP", pr.Number))
					return
				}
			} else {
				finish("", fmt.Errorf("create pull request: %w", err))
				return
			}
		} else {
			pr = &created
		}
	}

	if pr.HeadCommitID == "" && pr.Number > 0 {
		if full, getErr := s.gitea.GetPullRequest(ctx, repo, pr.Number); getErr == nil {
			if full.HeadCommitID == "" {
				full.HeadCommitID = full.Head.SHA
			}
			pr = &full
		}
	}
	if isDraftOrWIP(pr) {
		finish("", fmt.Errorf("pull request #%d is draft or WIP", pr.Number))
		return
	}
	headCommitID := pr.HeadCommitID
	if headCommitID == "" {
		headCommitID = pr.Head.SHA
	}
	mergeReq := gitea.MergePullRequestRequest{
		Do:                     "merge",
		ForceMerge:             rule.IsForceMerge(),
		HeadCommitID:           headCommitID,
		DeleteBranchAfterMerge: false,
	}
	timeout := rule.EffectiveMergeTimeout()
	poll := rule.EffectiveMergePollInterval()
	deadline := time.Now().Add(timeout)
	for {
		err = s.gitea.MergePullRequest(ctx, repo, pr.Number, mergeReq)
		if err == nil {
			break
		}
		if !gitea.IsMergeNotReady(err) {
			finish("", fmt.Errorf("merge pull request #%d: %w", pr.Number, err))
			return
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			finish("", fmt.Errorf("merge pull request #%d timed out after %s: %w", pr.Number, timeout, err))
			return
		}
		wait := poll
		if wait > remaining {
			wait = remaining
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			finish("", ctx.Err())
			return
		case <-timer.C:
		}
	}

	run.PRNumber = pr.Number
	run.PRURL = pr.HTMLURL
	if branches, syncErr := s.mirror.SyncAndListBranches(ctx, repo); syncErr != nil {
		s.log.Warn("failed to refresh mirror after merge", "repo", repo, "err", syncErr)
	} else {
		for _, b := range branches {
			if b.Name == dest {
				run.DestinationSHAAfter = b.SHA
				break
			}
		}
	}
	finish(history.AutomergeOutcomeMerged, nil)
}

func (s *Service) handleConflict(ctx context.Context, repo string, rule config.AutomergeRule, source, dest string, run *history.AutomergeRun, finish func(string, error)) {
	data := templateData(repo, rule, source, dest)
	conflictBranch, err := rule.RenderConflictBranch(data)
	if err != nil {
		finish("", fmt.Errorf("render conflict branch: %w", err))
		return
	}
	conflictBranch = strings.TrimSpace(conflictBranch)
	if err := mirror.ValidateBranchName(conflictBranch); err != nil {
		finish("", fmt.Errorf("invalid conflict branch: %w", err))
		return
	}
	if conflictBranch == source || conflictBranch == dest {
		finish("", fmt.Errorf("conflict branch %q must differ from source and destination branches", conflictBranch))
		return
	}
	existingPR, err := s.gitea.FindOpenPullRequest(ctx, repo, conflictBranch, dest)
	if err != nil {
		finish("", fmt.Errorf("find open conflict pull request: %w", err))
		return
	}
	if existingPR != nil {
		run.ConflictBranch = conflictBranch
		run.PRNumber = existingPR.Number
		run.PRURL = existingPR.HTMLURL
		finish(history.AutomergeOutcomeConflictPRReused, nil)
		return
	}

	branchExists := false
	if _, err := s.mirror.ResolveBranch(ctx, repo, conflictBranch); err == nil {
		branchExists = true
	}
	if branchExists {
		ancestor, err := s.mirror.IsAncestor(ctx, repo, conflictBranch, dest)
		if err != nil {
			finish("", fmt.Errorf("check conflict branch ancestry: %w", err))
			return
		}
		if !ancestor {
			finish("", fmt.Errorf("conflict branch %q already exists with unmerged commits", conflictBranch))
			return
		}
		if err := s.gitea.DeleteBranch(ctx, repo, conflictBranch); err != nil {
			finish("", fmt.Errorf("delete stale conflict branch: %w", err))
			return
		}
	}
	destSHA := run.DestinationSHABefore
	if destSHA == "" {
		var err error
		destSHA, err = s.mirror.ResolveBranch(ctx, repo, dest)
		if err != nil {
			finish("", fmt.Errorf("resolve destination branch: %w", err))
			return
		}
	}
	if _, err := s.gitea.CreateBranch(ctx, repo, conflictBranch, destSHA); err != nil {
		finish("", fmt.Errorf("create conflict branch: %w", err))
		return
	}

	data.ConflictBranch = conflictBranch
	title, err := rule.RenderConflictTitle(data)
	if err != nil {
		finish("", fmt.Errorf("render conflict title: %w", err))
		return
	}
	body, err := rule.RenderConflictBody(data)
	if err != nil {
		finish("", fmt.Errorf("render conflict body: %w", err))
		return
	}
	pr, err := s.gitea.CreatePullRequest(ctx, repo, gitea.CreatePullRequestRequest{
		Head: conflictBranch, Base: dest, Title: title, Body: body,
		Labels: rule.ConflictLabelIDs, Draft: true,
	})
	if err != nil {
		finish("", fmt.Errorf("create conflict pull request: %w", err))
		return
	}
	run.ConflictBranch = conflictBranch
	run.PRNumber = pr.Number
	run.PRURL = pr.HTMLURL
	finish(history.AutomergeOutcomeConflictPRCreated, nil)
}

func isDraftOrWIP(pr *gitea.PullRequestSummary) bool {
	if pr == nil {
		return false
	}
	if pr.Draft {
		return true
	}
	title := strings.ToUpper(strings.TrimSpace(pr.Title))
	return strings.HasPrefix(title, "WIP:") || strings.HasPrefix(title, "WIP ") || strings.HasPrefix(title, "[WIP]") || strings.HasPrefix(title, "WIP]")
}

func (s *Service) recordFailure(repo, ruleName, source, dest, trigger, deliveryID string, started, finished time.Time, err error) {
	run := history.AutomergeRun{
		StartedAt:         started.UTC(),
		FinishedAt:        timePtr(finished.UTC()),
		Repository:        repo,
		RuleName:          ruleName,
		SourceBranch:      source,
		DestinationBranch: dest,
		Outcome:           history.AutomergeOutcomeError,
		Error:             err.Error(),
		TriggerSource:     trigger,
		DeliveryID:        deliveryID,
		DurationMS:        finished.Sub(started).Milliseconds(),
	}
	if s.history != nil {
		s.history.SubmitAutomergeRun(run)
	}
	if s.metrics != nil {
		s.metrics.ObserveAutomergeRun(history.AutomergeOutcomeError, finished.Sub(started))
	}
	s.log.Error("automerge execution failed", "repo", repo, "rule", ruleName, "source", source, "destination", dest, "err", err)
}

func timePtr(t time.Time) *time.Time { return &t }
