// Package triggers выбирает применимые триггеры репозитория по событию и целевой ветке.
package triggers

import "github.com/example/gitea-jenkins-webhook/internal/config"

// Applicable возвращает триггеры, у которых действие входит в events,
// а целевая ветка совпадает хотя бы с одним выражением target_branches.
// Порядок объявления триггеров сохраняется.
func Applicable(rules []config.TriggerRule, action, baseBranch string) []config.TriggerRule {
	matched := make([]config.TriggerRule, 0, len(rules))
	for _, rule := range rules {
		if !rule.IsEnabled() {
			continue
		}
		if rule.MatchesAction(action) && rule.MatchesTargetBranch(baseBranch) {
			matched = append(matched, rule)
		}
	}
	return matched
}
