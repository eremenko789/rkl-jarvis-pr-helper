package admin

import (
	"fmt"

	"github.com/example/gitea-jenkins-webhook/internal/config"
)

// SaveAutomergeRule добавляет или изменяет правило автомерджа репозитория.
func (s *ConfigStore) SaveAutomergeRule(baseHash, repoName, originalName string, rule config.AutomergeRule) (*config.Config, error) {
	rules, _, err := s.RulesWithHash()
	if err != nil {
		return nil, err
	}
	repoIdx := findRepositoryIndex(rules, repoName)
	if repoIdx == -1 {
		return nil, fmt.Errorf("%w: repository %q not found", ErrValidation, repoName)
	}
	if originalName != "" {
		idx := findAutomergeIndex(rules[repoIdx].Automerge, originalName)
		if idx == -1 {
			return nil, fmt.Errorf("%w: automerge rule %q not found", ErrValidation, originalName)
		}
		rules[repoIdx].Automerge[idx] = rule
	} else {
		rules[repoIdx].Automerge = append(rules[repoIdx].Automerge, rule)
	}
	return s.SaveRepositories(baseHash, rules)
}

// DeleteAutomergeRule удаляет правило автомерджа из репозитория.
func (s *ConfigStore) DeleteAutomergeRule(baseHash, repoName, ruleName string) (*config.Config, error) {
	rules, _, err := s.RulesWithHash()
	if err != nil {
		return nil, err
	}
	repoIdx := findRepositoryIndex(rules, repoName)
	if repoIdx == -1 {
		return nil, fmt.Errorf("%w: repository %q not found", ErrValidation, repoName)
	}
	idx := findAutomergeIndex(rules[repoIdx].Automerge, ruleName)
	if idx == -1 {
		return nil, fmt.Errorf("%w: automerge rule %q not found", ErrValidation, ruleName)
	}
	rules[repoIdx].Automerge = append(rules[repoIdx].Automerge[:idx], rules[repoIdx].Automerge[idx+1:]...)
	return s.SaveRepositories(baseHash, rules)
}

// ToggleAutomergeRule переключает enabled правила автомерджа.
func (s *ConfigStore) ToggleAutomergeRule(baseHash, repoName, ruleName string) (*config.Config, error) {
	rules, _, err := s.RulesWithHash()
	if err != nil {
		return nil, err
	}
	repoIdx := findRepositoryIndex(rules, repoName)
	if repoIdx == -1 {
		return nil, fmt.Errorf("%w: repository %q not found", ErrValidation, repoName)
	}
	idx := findAutomergeIndex(rules[repoIdx].Automerge, ruleName)
	if idx == -1 {
		return nil, fmt.Errorf("%w: automerge rule %q not found", ErrValidation, ruleName)
	}
	v := !rules[repoIdx].Automerge[idx].IsEnabled()
	rules[repoIdx].Automerge[idx].Enabled = &v
	return s.SaveRepositories(baseHash, rules)
}
