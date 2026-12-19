package gitea

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	catalogPageSize = 50
	maxCatalogPages = 1000
)

// RepositoryInfo — краткие сведения о репозитории Gitea для каталога.
type RepositoryInfo struct {
	FullName string
	Owner    string
	Name     string
	HTMLURL  string
	Archived bool
}

type repoSearchResponse struct {
	OK   bool `json:"ok"`
	Data []struct {
		Name     string `json:"name"`
		FullName string `json:"full_name"`
		HTMLURL  string `json:"html_url"`
		Archived bool   `json:"archived"`
		Owner    struct {
			Login    string `json:"login"`
			Username string `json:"username"`
		} `json:"owner"`
	} `json:"data"`
}

type orgResponse struct {
	Name     string `json:"name"`
	Username string `json:"username"`
}

func (c *Client) catalogGet(ctx context.Context, endpoint string) ([]byte, http.Header, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Authorization", fmt.Sprintf("token %s", c.token))
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("gitea api request: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, nil, fmt.Errorf("read gitea response: %w", err)
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return nil, nil, fmt.Errorf("authentication failed: status %s", resp.Status)
	case resp.StatusCode == http.StatusForbidden:
		return nil, nil, fmt.Errorf("access denied: status %s", resp.Status)
	case resp.StatusCode == http.StatusNotFound:
		return nil, nil, fmt.Errorf("gitea api not found: status %s", resp.Status)
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		return nil, nil, fmt.Errorf("gitea api error: status %s", resp.Status)
	}
	c.log.Debug("Gitea catalog response",
		"url", endpoint,
		"status_code", resp.StatusCode,
		"body_length", len(body))
	return body, resp.Header, nil
}

// ListOrganizations возвращает все организации, доступные токену Gitea.
func (c *Client) ListOrganizations(ctx context.Context) ([]string, error) {
	organizations := make([]string, 0)
	seen := map[string]struct{}{}
	for page := 1; page <= maxCatalogPages; page++ {
		endpoint := fmt.Sprintf("%s/orgs?page=%d&limit=%d", c.baseURL, page, catalogPageSize)
		body, headers, err := c.catalogGet(ctx, endpoint)
		if err != nil {
			return nil, err
		}
		var orgs []orgResponse
		if err := json.Unmarshal(body, &orgs); err != nil {
			return nil, fmt.Errorf("decode organizations: %w", err)
		}
		for _, org := range orgs {
			name := strings.TrimSpace(org.Username)
			if name == "" {
				name = strings.TrimSpace(org.Name)
			}
			if name == "" {
				continue
			}
			if _, ok := seen[name]; !ok {
				seen[name] = struct{}{}
				organizations = append(organizations, name)
			}
		}
		if catalogLastPage(len(orgs), headers) {
			break
		}
	}
	return organizations, nil
}

// ListAllRepositories возвращает все репозитории, доступные токену Gitea, с пагинацией.
func (c *Client) ListAllRepositories(ctx context.Context) ([]RepositoryInfo, error) {
	repositories := make([]RepositoryInfo, 0)
	seen := map[string]struct{}{}
	for page := 1; page <= maxCatalogPages; page++ {
		endpoint := fmt.Sprintf("%s/repos/search?page=%d&limit=%d", c.baseURL, page, catalogPageSize)
		body, headers, err := c.catalogGet(ctx, endpoint)
		if err != nil {
			return nil, err
		}
		var payload repoSearchResponse
		if err := json.Unmarshal(body, &payload); err != nil {
			return nil, fmt.Errorf("decode repositories: %w", err)
		}
		for _, repo := range payload.Data {
			fullName := strings.TrimSpace(repo.FullName)
			if fullName == "" {
				continue
			}
			owner := strings.TrimSpace(repo.Owner.Login)
			if owner == "" {
				owner = strings.TrimSpace(repo.Owner.Username)
			}
			if owner == "" {
				owner, _, _ = strings.Cut(fullName, "/")
			}
			name := strings.TrimSpace(repo.Name)
			if name == "" {
				_, name, _ = strings.Cut(fullName, "/")
			}
			if _, ok := seen[fullName]; ok {
				continue
			}
			seen[fullName] = struct{}{}
			repositories = append(repositories, RepositoryInfo{
				FullName: fullName,
				Owner:    owner,
				Name:     name,
				HTMLURL:  repo.HTMLURL,
				Archived: repo.Archived,
			})
		}
		if catalogLastPage(len(payload.Data), headers) {
			break
		}
	}
	return repositories, nil
}

func catalogLastPage(count int, headers http.Header) bool {
	if count == 0 {
		return true
	}
	if headers != nil {
		if hasMore := strings.TrimSpace(headers.Get("X-HasMore")); hasMore != "" {
			if b, err := strconv.ParseBool(hasMore); err == nil {
				return !b
			}
		}
	}
	return count < catalogPageSize
}
