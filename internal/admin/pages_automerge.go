package admin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/example/gitea-jenkins-webhook/internal/automerge"
	"github.com/example/gitea-jenkins-webhook/internal/config"
	"github.com/example/gitea-jenkins-webhook/internal/history"
)

type graphNodeView struct {
	ID       string
	Label    string
	X        int
	Y        int
	IsSource bool
	IsDest   bool
}

type graphEdgeView struct {
	Label   string
	Class   string
	Enabled bool
	X1      int
	Y1      int
	X2      int
	Y2      int
	TextX   int
	TextY   int
	Source  string
	Dest    string
}

type graphView struct {
	Width  int
	Height int
	Nodes  []graphNodeView
	Edges  []graphEdgeView
}

func buildGraph(rules []config.AutomergeRule, branches []string) graphView {
	branchSet := make(map[string]bool, len(branches))
	for _, b := range branches {
		branchSet[b] = true
	}
	type edgePair struct {
		src, dst string
		rule     config.AutomergeRule
	}
	var pairs []edgePair
	nodeSet := map[string]bool{}
	sourceSet := map[string]bool{}
	destSet := map[string]bool{}
	for _, rule := range rules {
		var sources, dests []string
		for _, b := range branches {
			if rule.MatchesSourceBranch(b) {
				sources = append(sources, b)
			}
			if rule.MatchesDestinationBranch(b) {
				dests = append(dests, b)
			}
		}
		if len(sources) == 0 {
			sources = append(sources, rule.SourceBranches...)
		}
		if len(dests) == 0 {
			dests = append(dests, rule.DestinationBranches...)
		}
		for _, s := range sources {
			for _, d := range dests {
				if s == d {
					continue
				}
				pairs = append(pairs, edgePair{src: s, dst: d, rule: rule})
				nodeSet[s] = true
				nodeSet[d] = true
				sourceSet[s] = true
				destSet[d] = true
			}
		}
	}
	var names []string
	for n := range nodeSet {
		names = append(names, n)
	}
	sort.Strings(names)
	layer := make(map[string]int, len(names))
	for _, n := range names {
		layer[n] = 0
	}
	for iter := 0; iter < len(names)+1; iter++ {
		changed := false
		for _, p := range pairs {
			if layer[p.dst] <= layer[p.src] && layer[p.src] < len(names) {
				layer[p.dst] = layer[p.src] + 1
				changed = true
			}
		}
		if !changed {
			break
		}
	}
	maxLayer := 0
	for _, l := range layer {
		if l > maxLayer {
			maxLayer = l
		}
	}
	maxPerLayer := 1
	perLayer := map[int]int{}
	for _, n := range names {
		perLayer[layer[n]]++
		if perLayer[layer[n]] > maxPerLayer {
			maxPerLayer = perLayer[layer[n]]
		}
	}
	const nodeW, nodeH, colW, rowH, padX, padY = 210, 40, 280, 80, 40, 40
	nodePos := make(map[string]graphNodeView, len(names))
	indexInLayer := map[int]int{}
	for _, n := range names {
		l := layer[n]
		row := indexInLayer[l]
		indexInLayer[l] = row + 1
		nodePos[n] = graphNodeView{
			ID: n, Label: n,
			X: padX + l*colW, Y: padY + row*rowH,
			IsSource: sourceSet[n], IsDest: destSet[n],
		}
	}
	var nodes []graphNodeView
	for _, n := range names {
		nodes = append(nodes, nodePos[n])
	}
	var edges []graphEdgeView
	for _, p := range pairs {
		from := nodePos[p.src]
		to := nodePos[p.dst]
		class := "edge-enabled"
		if !p.rule.IsEnabled() {
			class = "edge-disabled"
		}
		edge := graphEdgeView{
			Label: p.rule.Name, Class: class, Enabled: p.rule.IsEnabled(),
			Source: p.src, Dest: p.dst,
			X1: from.X + nodeW, Y1: from.Y + nodeH/2,
			X2: to.X, Y2: to.Y + nodeH/2,
		}
		edge.TextX = (edge.X1 + edge.X2) / 2
		edge.TextY = (edge.Y1+edge.Y2)/2 - 6
		edges = append(edges, edge)
	}
	width := padX*2 + (maxLayer+1)*colW - (colW - nodeW)
	if width < 360 {
		width = 360
	}
	height := padY*2 + maxPerLayer*rowH - (rowH - nodeH)
	if height < 120 {
		height = 120
	}
	return graphView{Width: width, Height: height, Nodes: nodes, Edges: edges}
}

func (s *Server) automergeRepoSelection(r *http.Request) (*config.Config, config.RepositoryRule, bool) {
	if s.currentConfig == nil {
		return nil, config.RepositoryRule{}, false
	}
	cfg := s.currentConfig()
	if cfg == nil {
		return nil, config.RepositoryRule{}, false
	}
	repoName := strings.TrimSpace(r.URL.Query().Get("repo"))
	if repoName == "" {
		for _, repo := range cfg.Repositories {
			if len(repo.Automerge) > 0 {
				return cfg, repo, true
			}
		}
		if len(cfg.Repositories) > 0 {
			return cfg, cfg.Repositories[0], true
		}
		return cfg, config.RepositoryRule{}, false
	}
	for _, repo := range cfg.Repositories {
		if repo.Name == repoName {
			return cfg, repo, true
		}
	}
	return cfg, config.RepositoryRule{}, false
}

func (s *Server) handleAutomergePage(w http.ResponseWriter, r *http.Request) {
	cfg, repo, ok := s.automergeRepoSelection(r)
	_ = cfg
	if !ok {
		s.renderError(w, r, http.StatusNotFound, "репозиторий не найден")
		return
	}
	data := s.baseData(r, "Автомердж", "automerge")
	data["Repo"] = repo.Name
	data["Rules"] = repo.Automerge
	if _, hash, err := s.store.RulesWithHash(); err == nil {
		data["BaseHash"] = hash
	}
	data["Repositories"] = s.automergeRepoList()
	if s.mirrors != nil {
		branches, err := s.mirrors.ListBranches(r.Context(), repo.Name)
		if err != nil {
			data["MirrorPresent"] = false
			data["Graph"] = buildGraph(repo.Automerge, nil)
		} else {
			data["MirrorPresent"] = true
			names := make([]string, 0, len(branches))
			for _, b := range branches {
				names = append(names, b.Name)
			}
			data["Graph"] = buildGraph(repo.Automerge, names)
		}
	} else {
		data["MirrorPresent"] = false
		data["Graph"] = buildGraph(repo.Automerge, nil)
	}
	s.render(w, "automerge", http.StatusOK, data)
}

func (s *Server) automergeRepoList() []string {
	if s.currentConfig == nil {
		return nil
	}
	cfg := s.currentConfig()
	if cfg == nil {
		return nil
	}
	var names []string
	for _, repo := range cfg.Repositories {
		names = append(names, repo.Name)
	}
	return names
}

type automergeRuleFormData struct {
	Repo                    string
	OriginalName            string
	BaseHash                string
	ActionURL               string
	Name                    string
	Enabled                 bool
	ForceMerge              bool
	SourceBranchesText      string
	DestinationBranchesText string
	MergeTimeout            string
	MergePollInterval       string
	MergeTitleTemplate      string
	MergeBodyTemplate       string
	ConflictBranchTemplate  string
	ConflictTitleTemplate   string
	ConflictBodyTemplate    string
	ConflictLabelIDs        string
}

func automergeFormFromRule(rule config.AutomergeRule, repo, baseHash, actionURL string, isNew bool, originalName string) automergeRuleFormData {
	form := automergeRuleFormData{
		Repo: repo, OriginalName: originalName, BaseHash: baseHash, ActionURL: actionURL,
		Name: rule.Name, Enabled: rule.IsEnabled(), ForceMerge: rule.IsForceMerge(),
		SourceBranchesText:      strings.Join(rule.SourceBranches, "\n"),
		DestinationBranchesText: strings.Join(rule.DestinationBranches, "\n"),
		MergeTitleTemplate:      rule.MergeTitleTemplate,
		MergeBodyTemplate:       rule.MergeBodyTemplate,
		ConflictBranchTemplate:  rule.ConflictBranchTemplate,
		ConflictTitleTemplate:   rule.ConflictTitleTemplate,
		ConflictBodyTemplate:    rule.ConflictBodyTemplate,
	}
	if rule.MergeTimeout != nil {
		form.MergeTimeout = rule.MergeTimeout.String()
	}
	if rule.MergePollInterval != nil {
		form.MergePollInterval = rule.MergePollInterval.String()
	}
	labels := make([]string, 0, len(rule.ConflictLabelIDs))
	for _, id := range rule.ConflictLabelIDs {
		labels = append(labels, strconv.FormatInt(id, 10))
	}
	form.ConflictLabelIDs = strings.Join(labels, ", ")
	if isNew {
		form.Enabled = true
		form.ForceMerge = true
		form.MergeTitleTemplate = config.DefaultAutomergeMergeTitleTemplate
		form.ConflictBranchTemplate = config.DefaultAutomergeConflictBranchTemplate
		form.ConflictTitleTemplate = config.DefaultAutomergeConflictTitleTemplate
		form.ConflictBodyTemplate = config.DefaultAutomergeConflictBodyTemplate
	}
	return form
}

func automergeFormFromRequest(r *http.Request) automergeRuleFormData {
	return automergeRuleFormData{
		Repo: r.FormValue("repo"), OriginalName: r.FormValue("original_name"),
		BaseHash: r.FormValue("base_hash"), ActionURL: r.URL.Path,
		Name: r.FormValue("name"), Enabled: formChecked(r, "enabled"), ForceMerge: formChecked(r, "force_merge"),
		SourceBranchesText: r.FormValue("source_branches"), DestinationBranchesText: r.FormValue("destination_branches"),
		MergeTimeout: r.FormValue("merge_timeout"), MergePollInterval: r.FormValue("merge_poll_interval"),
		MergeTitleTemplate: r.FormValue("merge_title_template"), MergeBodyTemplate: r.FormValue("merge_body_template"),
		ConflictBranchTemplate: r.FormValue("conflict_branch_template"), ConflictTitleTemplate: r.FormValue("conflict_title_template"),
		ConflictBodyTemplate: r.FormValue("conflict_body_template"), ConflictLabelIDs: r.FormValue("conflict_label_ids"),
	}
}

func parseLabelIDs(raw string) ([]int64, error) {
	normalized := strings.NewReplacer(",", " ", "\n", " ", "\r", " ", "\t", " ").Replace(raw)
	var ids []int64
	for _, field := range strings.Fields(normalized) {
		id, err := strconv.ParseInt(field, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("некорректный идентификатор метки %q", field)
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func automergeRuleFromForm(form automergeRuleFormData) (config.AutomergeRule, error) {
	timeout, err := parseOptionalDuration(form.MergeTimeout)
	if err != nil {
		return config.AutomergeRule{}, fmt.Errorf("некорректный merge_timeout: %w", err)
	}
	poll, err := parseOptionalDuration(form.MergePollInterval)
	if err != nil {
		return config.AutomergeRule{}, fmt.Errorf("некорректный merge_poll_interval: %w", err)
	}
	labels, err := parseLabelIDs(form.ConflictLabelIDs)
	if err != nil {
		return config.AutomergeRule{}, err
	}
	return config.AutomergeRule{
		Name:                   strings.TrimSpace(form.Name),
		Enabled:                enabledBoolPtr(form.Enabled),
		SourceBranches:         splitLines(form.SourceBranchesText),
		DestinationBranches:    splitLines(form.DestinationBranchesText),
		ForceMerge:             enabledBoolPtr(form.ForceMerge),
		MergeTimeout:           timeout,
		MergePollInterval:      poll,
		MergeTitleTemplate:     form.MergeTitleTemplate,
		MergeBodyTemplate:      form.MergeBodyTemplate,
		ConflictBranchTemplate: form.ConflictBranchTemplate,
		ConflictTitleTemplate:  form.ConflictTitleTemplate,
		ConflictBodyTemplate:   form.ConflictBodyTemplate,
		ConflictLabelIDs:       labels,
	}, nil
}

func (s *Server) renderAutomergeForm(w http.ResponseWriter, r *http.Request, status int, form automergeRuleFormData, title, errMsg string) {
	data := s.baseData(r, title, "automerge")
	data["Form"] = form
	data["Error"] = errMsg
	s.render(w, "automerge_rule_form", status, data)
}

func (s *Server) handleNewAutomergeRulePage(w http.ResponseWriter, r *http.Request) {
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
	form := automergeFormFromRule(config.AutomergeRule{}, repoName, hash, "/automerge/rules/new", true, "")
	s.renderAutomergeForm(w, r, http.StatusOK, form, "Новое правило автомерджа", "")
}

func (s *Server) handleEditAutomergeRulePage(w http.ResponseWriter, r *http.Request) {
	repoName := r.URL.Query().Get("repo")
	ruleName := r.URL.Query().Get("name")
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
	idx := findAutomergeIndex(rules[repoIdx].Automerge, ruleName)
	if idx == -1 {
		s.renderError(w, r, http.StatusNotFound, "правило автомерджа не найдено")
		return
	}
	form := automergeFormFromRule(rules[repoIdx].Automerge[idx], repoName, hash, "/automerge/rules/edit", false, ruleName)
	s.renderAutomergeForm(w, r, http.StatusOK, form, "Правило автомерджа", "")
}

func (s *Server) handleSaveAutomergeRule(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.renderError(w, r, http.StatusBadRequest, "некорректная форма")
		return
	}
	form := automergeFormFromRequest(r)
	rule, parseErr := automergeRuleFromForm(form)
	if parseErr != nil {
		s.renderAutomergeForm(w, r, http.StatusBadRequest, form, "Правило автомерджа", parseErr.Error())
		return
	}
	rules, _, err := s.store.RulesWithHash()
	if err != nil {
		s.renderAutomergeForm(w, r, http.StatusInternalServerError, form, "Правило автомерджа", err.Error())
		return
	}
	repoIdx := findRepositoryIndex(rules, form.Repo)
	if repoIdx == -1 {
		s.renderError(w, r, http.StatusNotFound, "репозиторий не найден")
		return
	}
	if form.OriginalName != "" {
		idx := findAutomergeIndex(rules[repoIdx].Automerge, form.OriginalName)
		if idx == -1 {
			s.renderError(w, r, http.StatusNotFound, "правило автомерджа не найдено")
			return
		}
		rules[repoIdx].Automerge[idx] = rule
	} else {
		rules[repoIdx].Automerge = append(rules[repoIdx].Automerge, rule)
	}
	if _, err := s.store.SaveRepositories(form.BaseHash, rules); err != nil {
		status := errorStatus(err)
		if status == http.StatusInternalServerError {
			status = http.StatusBadRequest
		}
		s.renderAutomergeForm(w, r, status, form, "Правило автомерджа", err.Error())
		return
	}
	redirectWithFlash(w, r, "/automerge?repo="+url.QueryEscape(form.Repo), "Правило автомерджа сохранено")
}

func (s *Server) handleAutomergeRuleToggle(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.renderError(w, r, http.StatusBadRequest, "некорректная форма")
		return
	}
	repo := r.FormValue("repo")
	name := r.FormValue("name")
	if _, err := s.store.ToggleAutomergeRule(r.FormValue("base_hash"), repo, name); err != nil {
		s.renderError(w, r, errorStatus(err), err.Error())
		return
	}
	redirectWithFlash(w, r, "/automerge?repo="+url.QueryEscape(repo), "Состояние правила автомерджа изменено")
}

func (s *Server) handleAutomergeRuleDelete(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.renderError(w, r, http.StatusBadRequest, "некорректная форма")
		return
	}
	repo := r.FormValue("repo")
	if _, err := s.store.DeleteAutomergeRule(r.FormValue("base_hash"), repo, r.FormValue("name")); err != nil {
		s.renderError(w, r, errorStatus(err), err.Error())
		return
	}
	redirectWithFlash(w, r, "/automerge?repo="+url.QueryEscape(repo), "Правило автомерджа удалено")
}

func (s *Server) handleAutomergeRenderConfirmDelete(w http.ResponseWriter, r *http.Request) {
	// Используется через общий /repositories/confirm-delete?kind=automerge
	http.Redirect(w, r, "/repositories/confirm-delete?"+r.URL.RawQuery, http.StatusSeeOther)
}

func parseAutomergeHistoryFilter(r *http.Request) (history.AutomergeRunFilter, error) {
	q := r.URL.Query()
	filter := history.AutomergeRunFilter{
		Repository:        strings.TrimSpace(q.Get("repository")),
		RuleName:          strings.TrimSpace(q.Get("rule")),
		Outcome:           strings.TrimSpace(q.Get("outcome")),
		SourceBranch:      strings.TrimSpace(q.Get("source_branch")),
		DestinationBranch: strings.TrimSpace(q.Get("destination_branch")),
		TriggerSource:     strings.TrimSpace(q.Get("trigger_source")),
		Page:              1, PageSize: 50,
	}
	if fromRaw := strings.TrimSpace(q.Get("from")); fromRaw != "" {
		from, err := parseTimeQuery(fromRaw)
		if err != nil {
			return filter, err
		}
		filter.From = &from
	}
	if toRaw := strings.TrimSpace(q.Get("to")); toRaw != "" {
		to, err := parseTimeQuery(toRaw)
		if err != nil {
			return filter, err
		}
		filter.To = &to
	}
	if filter.From != nil && filter.To != nil && filter.From.After(*filter.To) {
		return filter, errors.New("начало диапазона позже окончания")
	}
	if pageStr := strings.TrimSpace(q.Get("page")); pageStr != "" {
		page, err := strconv.Atoi(pageStr)
		if err != nil || page < 1 {
			return filter, errors.New("некорректный номер страницы")
		}
		filter.Page = page
	}
	return filter, nil
}

func automergeHistoryPageURL(r *http.Request, page int) string {
	q := r.URL.Query()
	q.Set("page", strconv.Itoa(page))
	return "/automerge/history?" + q.Encode()
}

func (s *Server) handleAutomergeHistoryPage(w http.ResponseWriter, r *http.Request) {
	data := s.baseData(r, "История автомерджа", "automerge")
	filter, err := parseAutomergeHistoryFilter(r)
	if err != nil {
		data["Error"] = err.Error()
		data["Filters"] = map[string]string{}
		s.render(w, "automerge_history", http.StatusBadRequest, data)
		return
	}
	q := r.URL.Query()
	data["Filters"] = map[string]string{
		"repository": q.Get("repository"), "rule": q.Get("rule"), "outcome": q.Get("outcome"),
		"source_branch": q.Get("source_branch"), "destination_branch": q.Get("destination_branch"),
		"trigger_source": q.Get("trigger_source"), "from": q.Get("from"), "to": q.Get("to"),
	}
	if s.automergeHistory == nil {
		data["Error"] = "Хранилище истории автомерджа недоступно"
		s.render(w, "automerge_history", http.StatusInternalServerError, data)
		return
	}
	runs, total, err := s.automergeHistory.ListAutomergeRuns(r.Context(), filter)
	if err != nil {
		data["Error"] = err.Error()
		s.render(w, "automerge_history", http.StatusInternalServerError, data)
		return
	}
	totalPages := int((total + int64(filter.PageSize) - 1) / int64(filter.PageSize))
	if totalPages < 1 {
		totalPages = 1
	}
	data["Runs"] = runs
	data["Total"] = total
	data["Page"] = filter.Page
	data["TotalPages"] = totalPages
	if filter.Page > 1 {
		data["HasPrev"] = true
		data["PrevURL"] = automergeHistoryPageURL(r, filter.Page-1)
	}
	if filter.Page < totalPages {
		data["HasNext"] = true
		data["NextURL"] = automergeHistoryPageURL(r, filter.Page+1)
	}
	s.render(w, "automerge_history", http.StatusOK, data)
}

func (s *Server) handleAutomergeHistoryDetailPage(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		s.renderError(w, r, http.StatusNotFound, "Запись истории не найдена")
		return
	}
	if s.automergeHistory == nil {
		s.renderError(w, r, http.StatusInternalServerError, "Хранилище истории автомерджа недоступно")
		return
	}
	run, err := s.automergeHistory.GetAutomergeRun(r.Context(), id)
	if err != nil {
		if errors.Is(err, history.ErrNotFound) {
			s.renderError(w, r, http.StatusNotFound, "Запись истории не найдена")
			return
		}
		s.renderError(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	data := s.baseData(r, "Выполнение автомерджа", "automerge")
	data["Run"] = run
	s.render(w, "automerge_history_detail", http.StatusOK, data)
}

func (s *Server) handleAutomergeMirrorsPage(w http.ResponseWriter, r *http.Request) {
	data := s.baseData(r, "Зеркала автомерджа", "automerge")
	if s.mirrors == nil {
		data["Mirrors"] = []any{}
		data["Error"] = "Менеджер зеркал недоступен"
		s.render(w, "automerge_mirrors", http.StatusOK, data)
		return
	}
	mirrors, err := s.mirrors.ListMirrors()
	if err != nil {
		data["Mirrors"] = []any{}
		data["Empty"] = true
		data["Notice"] = "Каталог зеркал отсутствует или недоступен: " + err.Error()
		s.render(w, "automerge_mirrors", http.StatusOK, data)
		return
	}
	var total int64
	for _, m := range mirrors {
		total += m.Size
	}
	data["Mirrors"] = mirrors
	data["Total"] = total
	data["Empty"] = len(mirrors) == 0
	s.render(w, "automerge_mirrors", http.StatusOK, data)
}

func (s *Server) mirrorAllowed(ctx context.Context, repo string) bool {
	if s.mirrors == nil {
		return false
	}
	mirrors, err := s.mirrors.ListMirrors()
	if err != nil {
		return false
	}
	for _, m := range mirrors {
		if m.Repo == repo {
			return true
		}
	}
	return false
}

func (s *Server) handleAutomergeMirrorPrune(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.renderError(w, r, http.StatusBadRequest, "некорректная форма")
		return
	}
	repo := r.FormValue("repo")
	if !s.mirrorAllowed(r.Context(), repo) {
		s.renderError(w, r, http.StatusNotFound, "зеркало не найдено")
		return
	}
	if err := s.mirrors.Prune(r.Context(), repo); err != nil {
		s.renderError(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	redirectWithFlash(w, r, "/automerge/mirrors", "Зеркало очищено (prune)")
}

func (s *Server) handleAutomergeMirrorDelete(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.renderError(w, r, http.StatusBadRequest, "некорректная форма")
		return
	}
	repo := r.FormValue("repo")
	if !s.mirrorAllowed(r.Context(), repo) {
		s.renderError(w, r, http.StatusNotFound, "зеркало не найдено")
		return
	}
	if err := s.mirrors.Delete(r.Context(), repo); err != nil {
		s.renderError(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	redirectWithFlash(w, r, "/automerge/mirrors", "Зеркало удалено")
}

func (s *Server) handleAutomergeRun(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.renderError(w, r, http.StatusBadRequest, "некорректная форма")
		return
	}
	repo := strings.TrimSpace(r.FormValue("repo"))
	ruleName := strings.TrimSpace(r.FormValue("rule"))
	back := "/automerge?repo=" + url.QueryEscape(repo)
	if s.automergeRunner == nil {
		redirectWithFlash(w, r, back, "Автомердж недоступен")
		return
	}
	if err := s.automergeRunner.SubmitManual(repo, ruleName); err != nil {
		if errors.Is(err, automerge.ErrNoApplicableRules) {
			redirectWithFlash(w, r, back, "Применимых правил нет")
			return
		}
		redirectWithFlash(w, r, back, "Не удалось запустить: "+err.Error())
		return
	}
	redirectWithFlash(w, r, back, "Ручной запуск автомерджа принят")
}
