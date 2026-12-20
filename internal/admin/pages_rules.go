package admin

import (
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/example/gitea-jenkins-webhook/internal/config"
)

func enabledBoolPtr(v bool) *bool { return &v }

var triggerEventNames = []string{
	"opened", "reopened", "synchronized", "closed", "edited", "labeled", "unlabeled",
	"assigned", "unassigned", "review_requested", "review_request_removed",
	"milestoned", "demilestoned", "approved", "rejected", "updated",
}

func splitLines(text string) []string {
	raw := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	result := make([]string, 0, len(raw))
	for _, line := range raw {
		line = strings.TrimSpace(line)
		if line != "" {
			result = append(result, line)
		}
	}
	return result
}

func findRepositoryIndex(rules []config.RepositoryRule, name string) int {
	for i := range rules {
		if rules[i].Name == name {
			return i
		}
	}
	return -1
}

func findCheckIndex(checks []config.CheckRule, name string) int {
	for i := range checks {
		if checks[i].Name == name {
			return i
		}
	}
	return -1
}

func findAutomergeIndex(rules []config.AutomergeRule, name string) int {
	for i := range rules {
		if rules[i].Name == name {
			return i
		}
	}
	return -1
}

func findTriggerIndex(triggers []config.TriggerRule, name string) int {
	for i := range triggers {
		if triggers[i].Name == name {
			return i
		}
	}
	return -1
}

func formChecked(r *http.Request, name string) bool {
	val := r.FormValue(name)
	return val == "1" || val == "on" || val == "true"
}

func (s *Server) handleRepositoriesPage(w http.ResponseWriter, r *http.Request) {
	data := s.baseData(r, "Репозитории и правила", "repositories")
	rules, hash, err := s.store.RulesWithHash()
	if err != nil {
		data["Error"] = err.Error()
		s.render(w, "repositories", http.StatusInternalServerError, data)
		return
	}
	data["Rules"] = rules
	data["BaseHash"] = hash
	s.render(w, "repositories", http.StatusOK, data)
}

func (s *Server) handleNewRepositoryPage(w http.ResponseWriter, r *http.Request) {
	data := s.baseData(r, "Новый репозиторий", "repositories")
	_, hash, err := s.store.RulesWithHash()
	if err != nil {
		data["Error"] = err.Error()
		s.render(w, "repo_new", http.StatusInternalServerError, data)
		return
	}
	data["BaseHash"] = hash
	data["Name"] = r.URL.Query().Get("name")
	s.render(w, "repo_new", http.StatusOK, data)
}

func (s *Server) handleNewRepositorySubmit(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.renderError(w, r, http.StatusBadRequest, "некорректная форма")
		return
	}
	data := s.baseData(r, "Новый репозиторий", "repositories")
	name := strings.TrimSpace(r.FormValue("name"))
	baseHash := r.FormValue("base_hash")
	rules, _, err := s.store.RulesWithHash()
	if err != nil {
		data["Error"] = err.Error()
		data["BaseHash"] = baseHash
		data["Name"] = name
		s.render(w, "repo_new", http.StatusInternalServerError, data)
		return
	}
	rules = append(rules, config.RepositoryRule{Name: name})
	if _, err := s.store.SaveRepositories(baseHash, rules); err != nil {
		data["Error"] = err.Error()
		data["BaseHash"] = baseHash
		data["Name"] = name
		status := errorStatus(err)
		if status == http.StatusInternalServerError {
			status = http.StatusBadRequest
		}
		s.render(w, "repo_new", status, data)
		return
	}
	redirectWithFlash(w, r, "/repositories", "Репозиторий добавлен")
}

func (s *Server) handleToggleRepository(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.renderError(w, r, http.StatusBadRequest, "некорректная форма")
		return
	}
	kind := r.FormValue("kind")
	repoName := r.FormValue("repo")
	targetName := r.FormValue("name")
	baseHash := r.FormValue("base_hash")
	rules, _, err := s.store.RulesWithHash()
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	repoIdx := findRepositoryIndex(rules, repoName)
	if repoIdx == -1 {
		s.renderError(w, r, http.StatusNotFound, "репозиторий не найден")
		return
	}
	repo := &rules[repoIdx]
	switch kind {
	case "repository", "":
		repo.Enabled = enabledBoolPtr(!repo.IsEnabled())
	case "check":
		idx := findCheckIndex(repo.Checks, targetName)
		if idx == -1 {
			s.renderError(w, r, http.StatusNotFound, "проверка не найдена")
			return
		}
		repo.Checks[idx].Enabled = enabledBoolPtr(!repo.Checks[idx].IsEnabled())
	case "trigger":
		idx := findTriggerIndex(repo.Triggers, targetName)
		if idx == -1 {
			s.renderError(w, r, http.StatusNotFound, "триггер не найден")
			return
		}
		repo.Triggers[idx].Enabled = enabledBoolPtr(!repo.Triggers[idx].IsEnabled())
	case "automerge":
		idx := findAutomergeIndex(repo.Automerge, targetName)
		if idx == -1 {
			s.renderError(w, r, http.StatusNotFound, "правило автомерджа не найдено")
			return
		}
		repo.Automerge[idx].Enabled = enabledBoolPtr(!repo.Automerge[idx].IsEnabled())
	default:
		s.renderError(w, r, http.StatusBadRequest, "неизвестный тип правила")
		return
	}
	if _, err := s.store.SaveRepositories(baseHash, rules); err != nil {
		s.renderError(w, r, errorStatus(err), err.Error())
		return
	}
	redirectWithFlash(w, r, "/repositories", "Состояние правила изменено")
}

func (s *Server) handleConfirmDeletePage(w http.ResponseWriter, r *http.Request) {
	kind := r.URL.Query().Get("kind")
	repoName := r.URL.Query().Get("repo")
	targetName := r.URL.Query().Get("name")
	rules, hash, err := s.store.RulesWithHash()
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	if !targetExists(rules, kind, repoName, targetName) {
		s.renderError(w, r, http.StatusNotFound, "правило не найдено")
		return
	}
	data := s.baseData(r, "Подтверждение удаления", "repositories")
	data["Kind"] = kind
	data["Repo"] = repoName
	data["Name"] = targetName
	data["BaseHash"] = hash
	data["Action"] = "/repositories/delete"
	data["CancelURL"] = "/repositories"
	if kind == "automerge" {
		data["Active"] = "automerge"
		data["Action"] = "/automerge/rules/delete"
		data["CancelURL"] = "/automerge?repo=" + url.QueryEscape(repoName)
	}
	s.render(w, "confirm_delete", http.StatusOK, data)
}

func targetExists(rules []config.RepositoryRule, kind, repoName, targetName string) bool {
	repoIdx := findRepositoryIndex(rules, repoName)
	if repoIdx == -1 {
		return false
	}
	switch kind {
	case "repository":
		return true
	case "check":
		return findCheckIndex(rules[repoIdx].Checks, targetName) != -1
	case "trigger":
		return findTriggerIndex(rules[repoIdx].Triggers, targetName) != -1
	case "automerge":
		return findAutomergeIndex(rules[repoIdx].Automerge, targetName) != -1
	default:
		return false
	}
}

func (s *Server) handleDeleteRepository(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.renderError(w, r, http.StatusBadRequest, "некорректная форма")
		return
	}
	kind := r.FormValue("kind")
	repoName := r.FormValue("repo")
	targetName := r.FormValue("name")
	baseHash := r.FormValue("base_hash")
	rules, _, err := s.store.RulesWithHash()
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	repoIdx := findRepositoryIndex(rules, repoName)
	if repoIdx == -1 {
		s.renderError(w, r, http.StatusNotFound, "репозиторий не найден")
		return
	}
	switch kind {
	case "repository":
		rules = append(rules[:repoIdx], rules[repoIdx+1:]...)
	case "check":
		idx := findCheckIndex(rules[repoIdx].Checks, targetName)
		if idx == -1 {
			s.renderError(w, r, http.StatusNotFound, "проверка не найдена")
			return
		}
		rules[repoIdx].Checks = append(rules[repoIdx].Checks[:idx], rules[repoIdx].Checks[idx+1:]...)
	case "trigger":
		idx := findTriggerIndex(rules[repoIdx].Triggers, targetName)
		if idx == -1 {
			s.renderError(w, r, http.StatusNotFound, "триггер не найден")
			return
		}
		rules[repoIdx].Triggers = append(rules[repoIdx].Triggers[:idx], rules[repoIdx].Triggers[idx+1:]...)
	case "automerge":
		idx := findAutomergeIndex(rules[repoIdx].Automerge, targetName)
		if idx == -1 {
			s.renderError(w, r, http.StatusNotFound, "правило автомерджа не найдено")
			return
		}
		rules[repoIdx].Automerge = append(rules[repoIdx].Automerge[:idx], rules[repoIdx].Automerge[idx+1:]...)
	default:
		s.renderError(w, r, http.StatusBadRequest, "неизвестный тип правила")
		return
	}
	if _, err := s.store.SaveRepositories(baseHash, rules); err != nil {
		s.renderError(w, r, errorStatus(err), err.Error())
		return
	}
	redirectWithFlash(w, r, "/repositories", "Правило удалено")
}

// --- Check forms ---

type checkFormData struct {
	Repo               string
	OriginalName       string
	BaseHash           string
	ActionURL          string
	Name               string
	Type               string
	Context            string
	SuccessDescription string
	FailureDescription string
	Enabled            bool
	SkipMergeCommits   bool
	TargetBranchesText string
	PatternsText       string
	AllowedTypesText   string
	TitlePatternsText  string
	SkipTitleText      string
	SkipDescription    string
}

func checkFormFromRule(rule config.CheckRule, repo, baseHash, actionURL string, isNew bool, originalName string) checkFormData {
	form := checkFormData{
		Repo:               repo,
		OriginalName:       originalName,
		BaseHash:           baseHash,
		ActionURL:          actionURL,
		Name:               rule.Name,
		Type:               rule.Type,
		Context:            rule.Context,
		SuccessDescription: rule.SuccessDescription,
		FailureDescription: rule.FailureDescription,
		Enabled:            rule.IsEnabled(),
		SkipMergeCommits:   rule.SkipMerge(),
		TargetBranchesText: strings.Join(rule.TargetBranches, "\n"),
	}
	if isNew {
		form.Type = config.CheckTypeFileBlacklist
		form.Enabled = true
		form.SkipMergeCommits = true
	}
	if rule.FileBlacklist != nil {
		form.PatternsText = strings.Join(rule.FileBlacklist.Patterns, "\n")
	}
	if rule.ConventionalCommits != nil {
		form.AllowedTypesText = strings.Join(rule.ConventionalCommits.AllowedTypes, "\n")
	}
	if rule.OpenPRs != nil {
		form.TitlePatternsText = strings.Join(rule.OpenPRs.TitlePatterns, "\n")
		form.SkipTitleText = strings.Join(rule.OpenPRs.SkipTitlePatterns, "\n")
		form.SkipDescription = rule.OpenPRs.SkipDescription
	}
	return form
}

func checkFormFromRequest(r *http.Request) checkFormData {
	return checkFormData{
		Repo:               r.FormValue("repo"),
		OriginalName:       r.FormValue("original_name"),
		BaseHash:           r.FormValue("base_hash"),
		ActionURL:          r.URL.Path,
		Name:               r.FormValue("name"),
		Type:               r.FormValue("type"),
		Context:            r.FormValue("context"),
		SuccessDescription: r.FormValue("success_description"),
		FailureDescription: r.FormValue("failure_description"),
		Enabled:            formChecked(r, "enabled"),
		SkipMergeCommits:   formChecked(r, "skip_merge_commits"),
		TargetBranchesText: r.FormValue("target_branches"),
		PatternsText:       r.FormValue("patterns"),
		AllowedTypesText:   r.FormValue("allowed_types"),
		TitlePatternsText:  r.FormValue("title_patterns"),
		SkipTitleText:      r.FormValue("skip_title_patterns"),
		SkipDescription:    r.FormValue("skip_description"),
	}
}

func checkRuleFromForm(form checkFormData) config.CheckRule {
	rule := config.CheckRule{
		Name:               strings.TrimSpace(form.Name),
		Type:               strings.TrimSpace(form.Type),
		Enabled:            enabledBoolPtr(form.Enabled),
		Context:            strings.TrimSpace(form.Context),
		SuccessDescription: strings.TrimSpace(form.SuccessDescription),
		FailureDescription: strings.TrimSpace(form.FailureDescription),
		TargetBranches:     splitLines(form.TargetBranchesText),
	}
	switch rule.Type {
	case config.CheckTypeFileBlacklist:
		rule.FileBlacklist = &config.FileBlacklistCheck{Patterns: splitLines(form.PatternsText)}
	case config.CheckTypeConventionalCommits:
		rule.ConventionalCommits = &config.ConventionalCommitsCheck{
			AllowedTypes:     splitLines(form.AllowedTypesText),
			SkipMergeCommits: enabledBoolPtr(form.SkipMergeCommits),
		}
	case config.CheckTypeOpenPRs:
		rule.OpenPRs = &config.OpenPRsCheck{
			TitlePatterns:     splitLines(form.TitlePatternsText),
			SkipTitlePatterns: splitLines(form.SkipTitleText),
			SkipDescription:   strings.TrimSpace(form.SkipDescription),
		}
	}
	return rule
}

func (s *Server) handleNewCheckPage(w http.ResponseWriter, r *http.Request) {
	repoName := r.URL.Query().Get("repo")
	rules, hash, err := s.store.RulesWithHash()
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	if findRepositoryIndex(rules, repoName) == -1 {
		s.renderError(w, r, http.StatusNotFound, "репозиторий не найден")
		return
	}
	form := checkFormFromRule(config.CheckRule{}, repoName, hash, "/repositories/checks/new", true, "")
	s.renderCheckForm(w, r, http.StatusOK, form, "Новая проверка", "")
}

func (s *Server) handleEditCheckPage(w http.ResponseWriter, r *http.Request) {
	repoName := r.URL.Query().Get("repo")
	checkName := r.URL.Query().Get("name")
	rules, hash, err := s.store.RulesWithHash()
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	repoIdx := findRepositoryIndex(rules, repoName)
	if repoIdx == -1 {
		s.renderError(w, r, http.StatusNotFound, "репозиторий не найден")
		return
	}
	idx := findCheckIndex(rules[repoIdx].Checks, checkName)
	if idx == -1 {
		s.renderError(w, r, http.StatusNotFound, "проверка не найдена")
		return
	}
	form := checkFormFromRule(rules[repoIdx].Checks[idx], repoName, hash, "/repositories/checks/edit", false, checkName)
	s.renderCheckForm(w, r, http.StatusOK, form, "Проверка", "")
}

func (s *Server) renderCheckForm(w http.ResponseWriter, r *http.Request, status int, form checkFormData, title, errMsg string) {
	data := s.baseData(r, title, "repositories")
	data["Form"] = form
	data["Error"] = errMsg
	s.render(w, "check_form", status, data)
}

func (s *Server) handleSaveCheck(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.renderError(w, r, http.StatusBadRequest, "некорректная форма")
		return
	}
	form := checkFormFromRequest(r)
	rule := checkRuleFromForm(form)
	rules, _, err := s.store.RulesWithHash()
	if err != nil {
		s.renderCheckForm(w, r, http.StatusInternalServerError, form, "Проверка", err.Error())
		return
	}
	repoIdx := findRepositoryIndex(rules, form.Repo)
	if repoIdx == -1 {
		s.renderError(w, r, http.StatusNotFound, "репозиторий не найден")
		return
	}
	if form.OriginalName != "" {
		idx := findCheckIndex(rules[repoIdx].Checks, form.OriginalName)
		if idx == -1 {
			s.renderError(w, r, http.StatusNotFound, "проверка не найдена")
			return
		}
		rules[repoIdx].Checks[idx] = rule
	} else {
		rules[repoIdx].Checks = append(rules[repoIdx].Checks, rule)
	}
	if _, err := s.store.SaveRepositories(form.BaseHash, rules); err != nil {
		status := errorStatus(err)
		if status == http.StatusInternalServerError {
			status = http.StatusBadRequest
		}
		s.renderCheckForm(w, r, status, form, "Проверка", err.Error())
		return
	}
	redirectWithFlash(w, r, "/repositories", "Проверка сохранена")
}

// --- Trigger forms ---

type eventOption struct {
	Name    string
	Checked bool
}

type triggerFormData struct {
	Repo                   string
	OriginalName           string
	BaseHash               string
	ActionURL              string
	Name                   string
	Type                   string
	Enabled                bool
	Events                 []eventOption
	TargetBranchesText     string
	JobRoot                string
	JobPattern             string
	InitialDelay           string
	PollInterval           string
	Timeout                string
	SuccessCommentTemplate string
	FailureCommentTemplate string
}

func triggerFormFromRule(rule config.TriggerRule, repo, baseHash, actionURL string, isNew bool, originalName string) triggerFormData {
	form := triggerFormData{
		Repo:               repo,
		OriginalName:       originalName,
		BaseHash:           baseHash,
		ActionURL:          actionURL,
		Name:               rule.Name,
		Type:               rule.Type,
		Enabled:            rule.IsEnabled(),
		TargetBranchesText: strings.Join(rule.TargetBranches, "\n"),
	}
	if isNew {
		form.Type = config.TriggerTypeJenkinsJobLink
		form.Enabled = true
	}
	selected := map[string]bool{}
	for _, event := range rule.Events {
		selected[event] = true
	}
	for _, event := range triggerEventNames {
		form.Events = append(form.Events, eventOption{Name: event, Checked: selected[event]})
	}
	if spec := rule.JenkinsJobLink; spec != nil {
		form.JobRoot = spec.JobRoot
		form.JobPattern = spec.JobPattern
		if spec.InitialDelay != nil {
			form.InitialDelay = spec.InitialDelay.String()
		}
		if spec.PollInterval > 0 {
			form.PollInterval = spec.PollInterval.String()
		}
		if spec.Timeout > 0 {
			form.Timeout = spec.Timeout.String()
		}
		form.SuccessCommentTemplate = spec.SuccessCommentTemplate
		form.FailureCommentTemplate = spec.FailureCommentTemplate
	}
	return form
}

func triggerFormFromRequest(r *http.Request) triggerFormData {
	selected := map[string]bool{}
	for _, event := range r.Form["events"] {
		selected[event] = true
	}
	form := triggerFormData{
		Repo:                   r.FormValue("repo"),
		OriginalName:           r.FormValue("original_name"),
		BaseHash:               r.FormValue("base_hash"),
		ActionURL:              r.URL.Path,
		Name:                   r.FormValue("name"),
		Type:                   r.FormValue("type"),
		Enabled:                formChecked(r, "enabled"),
		TargetBranchesText:     r.FormValue("target_branches"),
		JobRoot:                r.FormValue("job_root"),
		JobPattern:             r.FormValue("job_pattern"),
		InitialDelay:           r.FormValue("initial_delay"),
		PollInterval:           r.FormValue("poll_interval"),
		Timeout:                r.FormValue("timeout"),
		SuccessCommentTemplate: r.FormValue("success_comment_template"),
		FailureCommentTemplate: r.FormValue("failure_comment_template"),
	}
	for _, event := range triggerEventNames {
		form.Events = append(form.Events, eventOption{Name: event, Checked: selected[event]})
	}
	return form
}

func parseOptionalDuration(value string) (*time.Duration, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, nil
	}
	d, err := time.ParseDuration(value)
	if err != nil {
		return nil, err
	}
	return &d, nil
}

func parseZeroDuration(value string) (time.Duration, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, nil
	}
	return time.ParseDuration(value)
}

func triggerRuleFromForm(form triggerFormData) (config.TriggerRule, error) {
	events := make([]string, 0)
	for _, option := range form.Events {
		if option.Checked {
			events = append(events, option.Name)
		}
	}
	initialDelay, err := parseOptionalDuration(form.InitialDelay)
	if err != nil {
		return config.TriggerRule{}, err
	}
	pollInterval, err := parseZeroDuration(form.PollInterval)
	if err != nil {
		return config.TriggerRule{}, err
	}
	timeout, err := parseZeroDuration(form.Timeout)
	if err != nil {
		return config.TriggerRule{}, err
	}
	rule := config.TriggerRule{
		Name:           strings.TrimSpace(form.Name),
		Type:           strings.TrimSpace(form.Type),
		Enabled:        enabledBoolPtr(form.Enabled),
		Events:         events,
		TargetBranches: splitLines(form.TargetBranchesText),
		JenkinsJobLink: &config.JenkinsJobLinkTrigger{
			JobRoot:                strings.TrimSpace(form.JobRoot),
			JobPattern:             strings.TrimSpace(form.JobPattern),
			InitialDelay:           initialDelay,
			PollInterval:           pollInterval,
			Timeout:                timeout,
			SuccessCommentTemplate: form.SuccessCommentTemplate,
			FailureCommentTemplate: form.FailureCommentTemplate,
		},
	}
	return rule, nil
}

func (s *Server) handleNewTriggerPage(w http.ResponseWriter, r *http.Request) {
	repoName := r.URL.Query().Get("repo")
	rules, hash, err := s.store.RulesWithHash()
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	if findRepositoryIndex(rules, repoName) == -1 {
		s.renderError(w, r, http.StatusNotFound, "репозиторий не найден")
		return
	}
	form := triggerFormFromRule(config.TriggerRule{}, repoName, hash, "/repositories/triggers/new", true, "")
	s.renderTriggerForm(w, r, http.StatusOK, form, "Новый триггер", "")
}

func (s *Server) handleEditTriggerPage(w http.ResponseWriter, r *http.Request) {
	repoName := r.URL.Query().Get("repo")
	triggerName := r.URL.Query().Get("name")
	rules, hash, err := s.store.RulesWithHash()
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	repoIdx := findRepositoryIndex(rules, repoName)
	if repoIdx == -1 {
		s.renderError(w, r, http.StatusNotFound, "репозиторий не найден")
		return
	}
	idx := findTriggerIndex(rules[repoIdx].Triggers, triggerName)
	if idx == -1 {
		s.renderError(w, r, http.StatusNotFound, "триггер не найден")
		return
	}
	form := triggerFormFromRule(rules[repoIdx].Triggers[idx], repoName, hash, "/repositories/triggers/edit", false, triggerName)
	s.renderTriggerForm(w, r, http.StatusOK, form, "Триггер", "")
}

func (s *Server) renderTriggerForm(w http.ResponseWriter, r *http.Request, status int, form triggerFormData, title, errMsg string) {
	data := s.baseData(r, title, "repositories")
	data["Form"] = form
	data["Error"] = errMsg
	s.render(w, "trigger_form", status, data)
}

func (s *Server) handleSaveTrigger(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.renderError(w, r, http.StatusBadRequest, "некорректная форма")
		return
	}
	form := triggerFormFromRequest(r)
	rule, parseErr := triggerRuleFromForm(form)
	if parseErr != nil {
		s.renderTriggerForm(w, r, http.StatusBadRequest, form, "Триггер", "некорректная длительность: "+parseErr.Error())
		return
	}
	rules, _, err := s.store.RulesWithHash()
	if err != nil {
		s.renderTriggerForm(w, r, http.StatusInternalServerError, form, "Триггер", err.Error())
		return
	}
	repoIdx := findRepositoryIndex(rules, form.Repo)
	if repoIdx == -1 {
		s.renderError(w, r, http.StatusNotFound, "репозиторий не найден")
		return
	}
	if form.OriginalName != "" {
		idx := findTriggerIndex(rules[repoIdx].Triggers, form.OriginalName)
		if idx == -1 {
			s.renderError(w, r, http.StatusNotFound, "триггер не найден")
			return
		}
		rules[repoIdx].Triggers[idx] = rule
	} else {
		rules[repoIdx].Triggers = append(rules[repoIdx].Triggers, rule)
	}
	if _, err := s.store.SaveRepositories(form.BaseHash, rules); err != nil {
		status := errorStatus(err)
		if status == http.StatusInternalServerError {
			status = http.StatusBadRequest
		}
		s.renderTriggerForm(w, r, status, form, "Триггер", err.Error())
		return
	}
	redirectWithFlash(w, r, "/repositories", "Триггер сохранён")
}
