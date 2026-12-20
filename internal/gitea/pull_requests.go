package gitea

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// APIError — типизированная ошибка HTTP API Gitea.
type APIError struct {
	StatusCode int
	Status     string
	Message    string
	IssueID    int64
}

func (e *APIError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("gitea API error: status %s: %s", e.Status, e.Message)
	}
	return fmt.Sprintf("gitea API error: status %s", e.Status)
}

// IsAPIStatus проверяет статус ошибки API.
func IsAPIStatus(err error, status int) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == status
}

// IsMergeNotReady сообщает, что Gitea ещё не завершила проверку mergeability PR.
func IsMergeNotReady(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusMethodNotAllowed {
		return false
	}
	return strings.Contains(strings.ToLower(apiErr.Message), "please try again later")
}

// IsAlreadyExists сообщает о конфликте 409 при создании PR.
func IsAlreadyExists(err error) bool {
	return IsAPIStatus(err, http.StatusConflict)
}

// IsWIP сообщает, что слияние отклонено из-за WIP/draft статуса.
func IsWIP(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	msg := strings.ToLower(apiErr.Message)
	return strings.Contains(msg, "work in progress") || strings.Contains(msg, "draft") || strings.Contains(msg, "wip")
}

// IsUserNotAllowedToMerge сообщает об отказе по правам при слиянии.
func IsUserNotAllowedToMerge(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	return strings.Contains(strings.ToLower(apiErr.Message), "not allowed to merge")
}

// IsRequiredChecksFailed сообщает об отказе из-за обязательных проверок.
func IsRequiredChecksFailed(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	msg := strings.ToLower(apiErr.Message)
	return strings.Contains(msg, "required status checks") || strings.Contains(msg, "branch protection")
}

// IsNotFound сообщает, что ресурс Gitea не найден.
func IsNotFound(err error) bool {
	return IsAPIStatus(err, http.StatusNotFound)
}

func (c *Client) doJSON(ctx context.Context, method, endpoint string, body any, out any) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("marshal request: %w", err)
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Authorization", "token "+c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	c.log.Info("Gitea API request", "method", method, "url", endpoint)
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("gitea API request: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read gitea API response: %w", err)
	}
	c.log.Info("Gitea API response", "url", endpoint, "status_code", resp.StatusCode, "response_body_length", len(data))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		apiErr := parseAPIError(resp.StatusCode, resp.Status, data)
		if c.token != "" {
			apiErr.Message = strings.ReplaceAll(apiErr.Message, c.token, "[REDACTED]")
		}
		return apiErr
	}
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("decode gitea API response: %w", err)
		}
	}
	return nil
}

func parseAPIError(statusCode int, status string, data []byte) *APIError {
	var body struct {
		Message string `json:"message"`
		IssueID int64  `json:"issue_id"`
		Errors  []any  `json:"errors"`
	}
	_ = json.Unmarshal(data, &body)
	message := body.Message
	if message == "" {
		message = strings.TrimSpace(string(data))
		if len(message) > 512 {
			message = message[:512]
		}
	}
	return &APIError{StatusCode: statusCode, Status: status, Message: message, IssueID: body.IssueID}
}

// CreatePullRequestRequest — параметры создания PR.
type CreatePullRequestRequest struct {
	Head   string
	Base   string
	Title  string
	Body   string
	Labels []int64
	Draft  bool
}

// UpdatePullRequestRequest — параметры обновления PR. Labels == nil не меняет метки.
type UpdatePullRequestRequest struct {
	Title  string
	Body   string
	Labels []int64
}

// MergePullRequestRequest — параметры слияния PR.
type MergePullRequestRequest struct {
	Do                     string
	ForceMerge             bool
	HeadCommitID           string
	DeleteBranchAfterMerge bool
	MergeTitleField        string
	MergeMessageField      string
}

// Branch — ветка репозитория Gitea.
type Branch struct {
	Name   string `json:"name"`
	Commit struct {
		ID string `json:"id"`
	} `json:"commit"`
}

// GetPullRequest возвращает pull request по номеру.
func (c *Client) GetPullRequest(ctx context.Context, repoFullName string, index int64) (PullRequestSummary, error) {
	owner, repo, err := splitRepoFullName(repoFullName)
	if err != nil {
		return PullRequestSummary{}, err
	}
	var pr PullRequestSummary
	endpoint := fmt.Sprintf("%s/repos/%s/%s/pulls/%d", c.baseURL, owner, repo, index)
	if err := c.doJSON(ctx, http.MethodGet, endpoint, nil, &pr); err != nil {
		return PullRequestSummary{}, err
	}
	if pr.HeadCommitID == "" {
		pr.HeadCommitID = pr.Head.SHA
	}
	return pr, nil
}

// CreatePullRequest создаёт pull request.
func (c *Client) CreatePullRequest(ctx context.Context, repoFullName string, req CreatePullRequestRequest) (PullRequestSummary, error) {
	owner, repo, err := splitRepoFullName(repoFullName)
	if err != nil {
		return PullRequestSummary{}, err
	}
	payload := map[string]any{
		"base":  req.Base,
		"head":  req.Head,
		"title": req.Title,
		"body":  req.Body,
	}
	if len(req.Labels) > 0 {
		payload["labels"] = req.Labels
	}
	if req.Draft {
		payload["draft"] = true
	}
	var pr PullRequestSummary
	endpoint := fmt.Sprintf("%s/repos/%s/%s/pulls", c.baseURL, owner, repo)
	if err := c.doJSON(ctx, http.MethodPost, endpoint, payload, &pr); err != nil {
		return PullRequestSummary{}, err
	}
	if pr.HeadCommitID == "" {
		pr.HeadCommitID = pr.Head.SHA
	}
	return pr, nil
}

// UpdatePullRequest изменяет заголовок, описание и метки pull request.
func (c *Client) UpdatePullRequest(ctx context.Context, repoFullName string, index int64, req UpdatePullRequestRequest) error {
	owner, repo, err := splitRepoFullName(repoFullName)
	if err != nil {
		return err
	}
	payload := map[string]any{
		"title": req.Title,
		"body":  req.Body,
	}
	if req.Labels != nil {
		payload["labels"] = req.Labels
	}
	endpoint := fmt.Sprintf("%s/repos/%s/%s/pulls/%d", c.baseURL, owner, repo, index)
	return c.doJSON(ctx, http.MethodPatch, endpoint, payload, nil)
}

// MergePullRequest сливает pull request merge-коммитом.
func (c *Client) MergePullRequest(ctx context.Context, repoFullName string, index int64, req MergePullRequestRequest) error {
	owner, repo, err := splitRepoFullName(repoFullName)
	if err != nil {
		return err
	}
	style := req.Do
	if style == "" {
		style = "merge"
	}
	payload := map[string]any{
		"do":                        style,
		"force_merge":               req.ForceMerge,
		"delete_branch_after_merge": req.DeleteBranchAfterMerge,
	}
	if req.HeadCommitID != "" {
		payload["head_commit_id"] = req.HeadCommitID
	}
	if req.MergeTitleField != "" {
		payload["merge_title_field"] = req.MergeTitleField
	}
	if req.MergeMessageField != "" {
		payload["merge_message_field"] = req.MergeMessageField
	}
	endpoint := fmt.Sprintf("%s/repos/%s/%s/pulls/%d/merge", c.baseURL, owner, repo, index)
	return c.doJSON(ctx, http.MethodPost, endpoint, payload, nil)
}

// FindOpenPullRequest ищет открытый PR по head и base с фильтрацией head.ref и пагинацией.
func (c *Client) FindOpenPullRequest(ctx context.Context, repoFullName, head, base string) (*PullRequestSummary, error) {
	owner, repo, err := splitRepoFullName(repoFullName)
	if err != nil {
		return nil, err
	}
	for page := 1; page <= maxPullRequestPages; page++ {
		q := url.Values{}
		q.Set("state", "open")
		q.Set("page", fmt.Sprintf("%d", page))
		q.Set("limit", fmt.Sprintf("%d", pullRequestsPageSize))
		if base != "" {
			q.Set("base_branch", base)
		}
		endpoint := fmt.Sprintf("%s/repos/%s/%s/pulls?%s", c.baseURL, owner, repo, q.Encode())
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, fmt.Errorf("create request: %w", err)
		}
		req.Header.Set("Authorization", "token "+c.token)
		req.Header.Set("Accept", "application/json")
		resp, err := c.client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("find open pull request: %w", err)
		}
		data, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if readErr != nil {
			return nil, fmt.Errorf("read pull requests: %w", readErr)
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, parseAPIError(resp.StatusCode, resp.Status, data)
		}
		var batch []PullRequestSummary
		if err := json.Unmarshal(data, &batch); err != nil {
			return nil, fmt.Errorf("decode pull requests: %w", err)
		}
		for i := range batch {
			pr := batch[i]
			if pr.State != "" && pr.State != "open" {
				continue
			}
			if pr.Head.Ref != head {
				continue
			}
			if base != "" && pr.Base.Ref != "" && pr.Base.Ref != base {
				continue
			}
			if pr.HeadCommitID == "" {
				pr.HeadCommitID = pr.Head.SHA
			}
			return &pr, nil
		}
		if len(batch) < pullRequestsPageSize {
			break
		}
	}
	return nil, nil
}

// ListBranches возвращает все ветки репозитория с пагинацией.
func (c *Client) ListBranches(ctx context.Context, repoFullName string) ([]Branch, error) {
	owner, repo, err := splitRepoFullName(repoFullName)
	if err != nil {
		return nil, err
	}
	var all []Branch
	for page := 1; page <= maxPullRequestPages; page++ {
		endpoint := fmt.Sprintf("%s/repos/%s/%s/branches?page=%d&limit=%d", c.baseURL, owner, repo, page, pullRequestsPageSize)
		var batch []Branch
		if err := c.doJSON(ctx, http.MethodGet, endpoint, nil, &batch); err != nil {
			return nil, err
		}
		all = append(all, batch...)
		if len(batch) < pullRequestsPageSize {
			break
		}
	}
	return all, nil
}

// GetBranch возвращает ветку репозитория.
func (c *Client) GetBranch(ctx context.Context, repoFullName, branch string) (Branch, error) {
	owner, repo, err := splitRepoFullName(repoFullName)
	if err != nil {
		return Branch{}, err
	}
	var b Branch
	endpoint := fmt.Sprintf("%s/repos/%s/%s/branches/%s", c.baseURL, owner, repo, url.PathEscape(branch))
	if err := c.doJSON(ctx, http.MethodGet, endpoint, nil, &b); err != nil {
		return Branch{}, err
	}
	return b, nil
}

// CreateBranch создаёт ветку от указанной ветки, тега или коммита (oldRef).
func (c *Client) CreateBranch(ctx context.Context, repoFullName, newBranch, oldRef string) (Branch, error) {
	owner, repo, err := splitRepoFullName(repoFullName)
	if err != nil {
		return Branch{}, err
	}
	payload := map[string]any{
		"new_branch_name": newBranch,
		"old_ref_name":    oldRef,
	}
	var b Branch
	endpoint := fmt.Sprintf("%s/repos/%s/%s/branches", c.baseURL, owner, repo)
	if err := c.doJSON(ctx, http.MethodPost, endpoint, payload, &b); err != nil {
		return Branch{}, err
	}
	return b, nil
}

// DeleteBranch удаляет ветку репозитория.
func (c *Client) DeleteBranch(ctx context.Context, repoFullName, branch string) error {
	owner, repo, err := splitRepoFullName(repoFullName)
	if err != nil {
		return err
	}
	endpoint := fmt.Sprintf("%s/repos/%s/%s/branches/%s", c.baseURL, owner, repo, url.PathEscape(branch))
	return c.doJSON(ctx, http.MethodDelete, endpoint, nil, nil)
}
