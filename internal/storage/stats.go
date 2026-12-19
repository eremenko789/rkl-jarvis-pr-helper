package storage

import (
	"context"
	"fmt"
	"sort"

	"github.com/example/gitea-jenkins-webhook/internal/history"
)

func ensureStatus(s *history.StatusCounts) {
	if s.RejectedByReason == nil {
		s.RejectedByReason = map[string]int64{}
	}
	if s.IgnoredByReason == nil {
		s.IgnoredByReason = map[string]int64{}
	}
}

func addStatus(s *history.StatusCounts, outcome, rejectReason, processingStatus, ignoredReason string, count int64) {
	ensureStatus(s)
	switch outcome {
	case history.OutcomeAccepted:
		s.Accepted += count
	case history.OutcomeRejected:
		s.Rejected += count
		s.RejectedByReason[rejectReason] += count
	}
	switch processingStatus {
	case history.ProcessingProcessed:
		s.Processed += count
	case history.ProcessingIgnored:
		s.Ignored += count
		s.IgnoredByReason[ignoredReason] += count
	}
}

type ruleKey struct {
	kind, name, typ, outcome string
}

type errorKey struct {
	kind, name, typ, message string
}

type repoKey struct {
	org, repo string
}

// Statistics строит агрегированный отчёт по истории вебхуков за период.
func (s *Store) Statistics(ctx context.Context, filter history.StatsFilter) (*history.StatisticsReport, error) {
	from := filter.From.UTC()
	to := filter.To.UTC()
	report := &history.StatisticsReport{From: from, To: to}
	ensureStatus(&report.Totals.Status)

	repos := map[repoKey]*history.RepoStatistics{}
	orgs := map[string]*history.RepoStatistics{}
	orgRuleCounts := map[string]map[ruleKey]int64{}
	orgErrorCounts := map[string]map[errorKey]int64{}
	orgActionCounts := map[string]map[string]int64{}
	totalRuleCounts := map[ruleKey]int64{}
	totalErrorCounts := map[errorKey]int64{}

	getRepo := func(org, repo string) *history.RepoStatistics {
		key := repoKey{org, repo}
		if st, ok := repos[key]; ok {
			return st
		}
		st := &history.RepoStatistics{Organization: org, Repository: repo}
		ensureStatus(&st.Status)
		repos[key] = st
		return st
	}
	getOrg := func(org string) *history.RepoStatistics {
		if st, ok := orgs[org]; ok {
			return st
		}
		st := &history.RepoStatistics{Organization: org}
		ensureStatus(&st.Status)
		orgs[org] = st
		return st
	}

	baseScope := `WHERE received_at >= $1 AND received_at < $2
		AND ($3 = '' OR organization = $3)
		AND ($4 = '' OR repository = $4)`
	args := []any{from, to, filter.Organization, filter.Repository}
	ruleArgs := []any{from, to, filter.Organization, filter.Repository}

	// Status counts by repository/organization.
	rows, err := s.pool.Query(ctx, `
		SELECT organization, repository, outcome, reject_reason, processing_status, ignored_reason, count(*)
		FROM webhook_deliveries `+baseScope+` AND repository <> ''
		GROUP BY 1, 2, 3, 4, 5, 6`, args...)
	if err != nil {
		return nil, fmt.Errorf("query status statistics: %w", err)
	}
	for rows.Next() {
		var org, repo, outcome, rejectReason, processingStatus, ignoredReason string
		var count int64
		if err := rows.Scan(&org, &repo, &outcome, &rejectReason, &processingStatus, &ignoredReason, &count); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan status statistics: %w", err)
		}
		repoStats := getRepo(org, repo)
		orgStats := getOrg(org)
		addStatus(&repoStats.Status, outcome, rejectReason, processingStatus, ignoredReason, count)
		addStatus(&orgStats.Status, outcome, rejectReason, processingStatus, ignoredReason, count)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("iterate status statistics: %w", err)
	}
	rows.Close()

	// Overall status counts include records without repository.
	overallRows, err := s.pool.Query(ctx, `
		SELECT outcome, reject_reason, processing_status, ignored_reason, count(*)
		FROM webhook_deliveries `+baseScope+`
		GROUP BY 1, 2, 3, 4`, args...)
	if err != nil {
		return nil, fmt.Errorf("query overall status statistics: %w", err)
	}
	for overallRows.Next() {
		var outcome, rejectReason, processingStatus, ignoredReason string
		var count int64
		if err := overallRows.Scan(&outcome, &rejectReason, &processingStatus, &ignoredReason, &count); err != nil {
			overallRows.Close()
			return nil, fmt.Errorf("scan overall status statistics: %w", err)
		}
		addStatus(&report.Totals.Status, outcome, rejectReason, processingStatus, ignoredReason, count)
	}
	if err := overallRows.Err(); err != nil {
		overallRows.Close()
		return nil, fmt.Errorf("iterate overall status statistics: %w", err)
	}
	overallRows.Close()

	// Duration statistics by repository.
	durationWhere := baseScope + ` AND processing_status = 'processed' AND completed_at IS NOT NULL`
	durationRows, err := s.pool.Query(ctx, `
		SELECT organization, repository, count(*),
			COALESCE(AVG(duration_ms), 0)::float8,
			COALESCE(percentile_cont(0.95) WITHIN GROUP (ORDER BY duration_ms), 0)::float8,
			COALESCE(MAX(duration_ms), 0)::float8
		FROM webhook_deliveries `+durationWhere+` AND repository <> ''
		GROUP BY 1, 2`, args...)
	if err != nil {
		return nil, fmt.Errorf("query duration statistics: %w", err)
	}
	for durationRows.Next() {
		var org, repo string
		var count int64
		var avg, p95, max float64
		if err := durationRows.Scan(&org, &repo, &count, &avg, &p95, &max); err != nil {
			durationRows.Close()
			return nil, fmt.Errorf("scan duration statistics: %w", err)
		}
		repoStats := getRepo(org, repo)
		getOrg(org)
		repoStats.Duration = history.DurationStats{HasData: count > 0, Count: count, AvgMS: avg, P95MS: p95, MaxMS: max}
	}
	if err := durationRows.Err(); err != nil {
		durationRows.Close()
		return nil, fmt.Errorf("iterate duration statistics: %w", err)
	}
	durationRows.Close()

	// Duration statistics by organization.
	orgDurationRows, err := s.pool.Query(ctx, `
		SELECT organization, count(*),
			COALESCE(AVG(duration_ms), 0)::float8,
			COALESCE(percentile_cont(0.95) WITHIN GROUP (ORDER BY duration_ms), 0)::float8,
			COALESCE(MAX(duration_ms), 0)::float8
		FROM webhook_deliveries `+durationWhere+`
		GROUP BY 1`, args...)
	if err != nil {
		return nil, fmt.Errorf("query organization duration statistics: %w", err)
	}
	for orgDurationRows.Next() {
		var org string
		var count int64
		var avg, p95, max float64
		if err := orgDurationRows.Scan(&org, &count, &avg, &p95, &max); err != nil {
			orgDurationRows.Close()
			return nil, fmt.Errorf("scan organization duration statistics: %w", err)
		}
		st := getOrg(org)
		st.Duration = history.DurationStats{HasData: count > 0, Count: count, AvgMS: avg, P95MS: p95, MaxMS: max}
	}
	if err := orgDurationRows.Err(); err != nil {
		orgDurationRows.Close()
		return nil, fmt.Errorf("iterate organization duration statistics: %w", err)
	}
	orgDurationRows.Close()

	// Overall duration statistics.
	var overallCount int64
	var overallAvg, overallP95, overallMax float64
	if err := s.pool.QueryRow(ctx, `
		SELECT count(*),
			COALESCE(AVG(duration_ms), 0)::float8,
			COALESCE(percentile_cont(0.95) WITHIN GROUP (ORDER BY duration_ms), 0)::float8,
			COALESCE(MAX(duration_ms), 0)::float8
		FROM webhook_deliveries `+durationWhere, args...).Scan(&overallCount, &overallAvg, &overallP95, &overallMax); err != nil {
		return nil, fmt.Errorf("query overall duration statistics: %w", err)
	}
	report.Totals.Duration = history.DurationStats{
		HasData: overallCount > 0,
		Count:   overallCount,
		AvgMS:   overallAvg,
		P95MS:   overallP95,
		MaxMS:   overallMax,
	}

	// Actions by repository.
	actionRows, err := s.pool.Query(ctx, `
		SELECT organization, repository, action, count(*)
		FROM webhook_deliveries `+baseScope+` AND repository <> '' AND action <> ''
		GROUP BY 1, 2, 3
		ORDER BY 1, 2, count(*) DESC, action`, args...)
	if err != nil {
		return nil, fmt.Errorf("query action statistics: %w", err)
	}
	for actionRows.Next() {
		var org, repo, action string
		var count int64
		if err := actionRows.Scan(&org, &repo, &action, &count); err != nil {
			actionRows.Close()
			return nil, fmt.Errorf("scan action statistics: %w", err)
		}
		repoStats := getRepo(org, repo)
		getOrg(org)
		repoStats.Actions = append(repoStats.Actions, history.ActionCount{Action: action, Count: count})
		if orgActionCounts[org] == nil {
			orgActionCounts[org] = map[string]int64{}
		}
		orgActionCounts[org][action] += count
	}
	if err := actionRows.Err(); err != nil {
		actionRows.Close()
		return nil, fmt.Errorf("iterate action statistics: %w", err)
	}
	actionRows.Close()

	// Overall actions (including events without repository).
	overallActionRows, err := s.pool.Query(ctx, `
		SELECT action, count(*) FROM webhook_deliveries `+baseScope+` AND action <> ''
		GROUP BY 1 ORDER BY count(*) DESC, action`, args...)
	if err != nil {
		return nil, fmt.Errorf("query overall action statistics: %w", err)
	}
	for overallActionRows.Next() {
		var action string
		var count int64
		if err := overallActionRows.Scan(&action, &count); err != nil {
			overallActionRows.Close()
			return nil, fmt.Errorf("scan overall action statistics: %w", err)
		}
		report.Totals.Actions = append(report.Totals.Actions, history.ActionCount{Action: action, Count: count})
	}
	if err := overallActionRows.Err(); err != nil {
		overallActionRows.Close()
		return nil, fmt.Errorf("iterate overall action statistics: %w", err)
	}
	overallActionRows.Close()

	// Rule results by repository.
	ruleRows, err := s.pool.Query(ctx, `
		SELECT organization, repository, kind, name, type, outcome, count(*) FROM (
			SELECT d.organization, d.repository, 'check'::text AS kind, c.name, c.type, c.outcome
			FROM webhook_check_results c
			JOIN webhook_deliveries d ON d.id = c.delivery_id
			WHERE d.received_at >= $1 AND d.received_at < $2
				AND ($3 = '' OR d.organization = $3)
				AND ($4 = '' OR d.repository = $4)
			UNION ALL
			SELECT d.organization, d.repository, 'trigger'::text, t.name, t.type, t.outcome
			FROM webhook_trigger_results t
			JOIN webhook_deliveries d ON d.id = t.delivery_id
			WHERE d.received_at >= $1 AND d.received_at < $2
				AND ($3 = '' OR d.organization = $3)
				AND ($4 = '' OR d.repository = $4)
		) r
		GROUP BY 1, 2, 3, 4, 5, 6
		ORDER BY 1, 2, 3, 4, 5, 6`, ruleArgs...)
	if err != nil {
		return nil, fmt.Errorf("query rule statistics: %w", err)
	}
	for ruleRows.Next() {
		var org, repo string
		var kind, name, typ, outcome string
		var count int64
		if err := ruleRows.Scan(&org, &repo, &kind, &name, &typ, &outcome, &count); err != nil {
			ruleRows.Close()
			return nil, fmt.Errorf("scan rule statistics: %w", err)
		}
		repoStats := getRepo(org, repo)
		getOrg(org)
		repoStats.RuleResults = append(repoStats.RuleResults, history.RuleResultCount{Kind: kind, Name: name, Type: typ, Outcome: outcome, Count: count})
		key := ruleKey{kind: kind, name: name, typ: typ, outcome: outcome}
		if orgRuleCounts[org] == nil {
			orgRuleCounts[org] = map[ruleKey]int64{}
		}
		orgRuleCounts[org][key] += count
		totalRuleCounts[key] += count
	}
	if err := ruleRows.Err(); err != nil {
		ruleRows.Close()
		return nil, fmt.Errorf("iterate rule statistics: %w", err)
	}
	ruleRows.Close()

	// Error causes by repository.
	errorRows, err := s.pool.Query(ctx, `
		SELECT organization, repository, kind, name, type, error, count(*) FROM (
			SELECT d.organization, d.repository, 'check'::text AS kind, c.name, c.type, c.error
			FROM webhook_check_results c
			JOIN webhook_deliveries d ON d.id = c.delivery_id
			WHERE d.received_at >= $1 AND d.received_at < $2
				AND ($3 = '' OR d.organization = $3)
				AND ($4 = '' OR d.repository = $4)
				AND c.outcome = 'error' AND c.error <> ''
			UNION ALL
			SELECT d.organization, d.repository, 'trigger'::text, t.name, t.type, t.error
			FROM webhook_trigger_results t
			JOIN webhook_deliveries d ON d.id = t.delivery_id
			WHERE d.received_at >= $1 AND d.received_at < $2
				AND ($3 = '' OR d.organization = $3)
				AND ($4 = '' OR d.repository = $4)
				AND t.outcome = 'error' AND t.error <> ''
		) e
		GROUP BY 1, 2, 3, 4, 5, 6
		ORDER BY 1, 2, count(*) DESC, 4, 6`, ruleArgs...)
	if err != nil {
		return nil, fmt.Errorf("query error statistics: %w", err)
	}
	for errorRows.Next() {
		var org, repo string
		var kind, name, typ, message string
		var count int64
		if err := errorRows.Scan(&org, &repo, &kind, &name, &typ, &message, &count); err != nil {
			errorRows.Close()
			return nil, fmt.Errorf("scan error statistics: %w", err)
		}
		repoStats := getRepo(org, repo)
		getOrg(org)
		repoStats.Errors = append(repoStats.Errors, history.ErrorCause{Kind: kind, Name: name, Type: typ, Error: message, Count: count})
		key := errorKey{kind: kind, name: name, typ: typ, message: message}
		if orgErrorCounts[org] == nil {
			orgErrorCounts[org] = map[errorKey]int64{}
		}
		orgErrorCounts[org][key] += count
		totalErrorCounts[key] += count
	}
	if err := errorRows.Err(); err != nil {
		errorRows.Close()
		return nil, fmt.Errorf("iterate error statistics: %w", err)
	}
	errorRows.Close()

	// Finalize org aggregates.
	for org, orgStats := range orgs {
		orgStats.Actions = actionsFromMap(orgActionCounts[org])
		orgStats.RuleResults = ruleResultsFromMap(orgRuleCounts[org])
		orgStats.Errors = errorCausesFromMap(orgErrorCounts[org], 20)
		orgReport := history.OrganizationStatistics{RepoStatistics: *orgStats}
		// Attach repository rows sorted by full name.
		for key, repoStats := range repos {
			if key.org != org {
				continue
			}
			repoStats.Errors = sortAndLimitErrors(repoStats.Errors, 20)
			sortRuleResults(repoStats.RuleResults)
			sortActions(repoStats.Actions)
			orgReport.Repositories = append(orgReport.Repositories, *repoStats)
		}
		sort.Slice(orgReport.Repositories, func(i, j int) bool {
			return orgReport.Repositories[i].Repository < orgReport.Repositories[j].Repository
		})
		report.Organizations = append(report.Organizations, orgReport)
	}
	sort.Slice(report.Organizations, func(i, j int) bool {
		return report.Organizations[i].Organization < report.Organizations[j].Organization
	})

	report.Totals.RuleResults = ruleResultsFromMap(totalRuleCounts)
	report.Totals.Errors = errorCausesFromMap(totalErrorCounts, 20)

	// If there are no organizations but errors/rules maps were not used, slices stay empty.
	return report, nil
}

func actionsFromMap(counts map[string]int64) []history.ActionCount {
	if len(counts) == 0 {
		return nil
	}
	result := make([]history.ActionCount, 0, len(counts))
	for action, count := range counts {
		result = append(result, history.ActionCount{Action: action, Count: count})
	}
	sortActions(result)
	return result
}

func sortActions(actions []history.ActionCount) {
	sort.Slice(actions, func(i, j int) bool {
		if actions[i].Count == actions[j].Count {
			return actions[i].Action < actions[j].Action
		}
		return actions[i].Count > actions[j].Count
	})
}

func ruleResultsFromMap(counts map[ruleKey]int64) []history.RuleResultCount {
	if len(counts) == 0 {
		return nil
	}
	result := make([]history.RuleResultCount, 0, len(counts))
	for key, count := range counts {
		result = append(result, history.RuleResultCount{Kind: key.kind, Name: key.name, Type: key.typ, Outcome: key.outcome, Count: count})
	}
	sortRuleResults(result)
	return result
}

func sortRuleResults(results []history.RuleResultCount) {
	sort.Slice(results, func(i, j int) bool {
		a, b := results[i], results[j]
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		if a.Type != b.Type {
			return a.Type < b.Type
		}
		return a.Outcome < b.Outcome
	})
}

func errorCausesFromMap(counts map[errorKey]int64, limit int) []history.ErrorCause {
	if len(counts) == 0 {
		return nil
	}
	result := make([]history.ErrorCause, 0, len(counts))
	for key, count := range counts {
		result = append(result, history.ErrorCause{Kind: key.kind, Name: key.name, Type: key.typ, Error: key.message, Count: count})
	}
	return sortAndLimitErrors(result, limit)
}

func sortAndLimitErrors(causes []history.ErrorCause, limit int) []history.ErrorCause {
	sort.Slice(causes, func(i, j int) bool {
		if causes[i].Count != causes[j].Count {
			return causes[i].Count > causes[j].Count
		}
		if causes[i].Name != causes[j].Name {
			return causes[i].Name < causes[j].Name
		}
		if causes[i].Error != causes[j].Error {
			return causes[i].Error < causes[j].Error
		}
		if causes[i].Kind != causes[j].Kind {
			return causes[i].Kind < causes[j].Kind
		}
		return causes[i].Type < causes[j].Type
	})
	if limit > 0 && len(causes) > limit {
		return causes[:limit]
	}
	return causes
}
