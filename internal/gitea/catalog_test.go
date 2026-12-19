package gitea

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestListOrganizationsAndRepositoriesPagination(t *testing.T) {
	var orgPages, repoPages int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "token secret-token" {
			t.Errorf("unexpected auth header %q", r.Header.Get("Authorization"))
		}
		switch r.URL.Path {
		case "/orgs":
			orgPages++
			page := r.URL.Query().Get("page")
			if page == "1" {
				w.Header().Set("X-HasMore", "true")
				fmt.Fprint(w, `[{"username":"org-a","name":"Org A"},{"name":"org-b"}]`)
			} else {
				fmt.Fprint(w, `[]`)
			}
		case "/repos/search":
			repoPages++
			page := r.URL.Query().Get("page")
			if page == "1" {
				w.Header().Set("X-HasMore", "true")
				fmt.Fprint(w, `{"ok":true,"data":[
					{"name":"repo-1","full_name":"org-a/repo-1","html_url":"https://g/org-a/repo-1","owner":{"login":"org-a"}},
					{"name":"repo-2","full_name":"user/repo-2","html_url":"https://g/user/repo-2","owner":{"username":"user"},"archived":true}
				]}`)
			} else {
				fmt.Fprint(w, `{"ok":true,"data":[]}`)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "secret-token", &http.Client{Timeout: time.Second}, nil)
	orgs, err := client.ListOrganizations(context.Background())
	if err != nil {
		t.Fatalf("ListOrganizations: %v", err)
	}
	if len(orgs) != 2 || orgs[0] != "org-a" || orgs[1] != "org-b" {
		t.Fatalf("unexpected orgs: %v", orgs)
	}
	if orgPages < 2 {
		t.Fatalf("expected pagination for orgs, pages=%d", orgPages)
	}

	repos, err := client.ListAllRepositories(context.Background())
	if err != nil {
		t.Fatalf("ListAllRepositories: %v", err)
	}
	if len(repos) != 2 {
		t.Fatalf("unexpected repos: %+v", repos)
	}
	if repos[0].FullName != "org-a/repo-1" || repos[0].Owner != "org-a" || repos[0].Name != "repo-1" || repos[0].HTMLURL != "https://g/org-a/repo-1" {
		t.Fatalf("unexpected first repo: %+v", repos[0])
	}
	if repos[1].FullName != "user/repo-2" || repos[1].Owner != "user" || !repos[1].Archived {
		t.Fatalf("unexpected second repo: %+v", repos[1])
	}
	if repoPages < 2 {
		t.Fatalf("expected pagination for repos, pages=%d", repoPages)
	}
}

func TestCatalogListingErrorsDoNotLeakToken(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusInternalServerError} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
		}))
		token := "super-secret-token"
		client := NewClient(srv.URL, token, &http.Client{Timeout: time.Second}, nil)
		if _, err := client.ListOrganizations(context.Background()); err == nil {
			t.Fatalf("status %d: expected orgs error", status)
		} else if strings.Contains(err.Error(), token) {
			t.Fatalf("token leaked: %v", err)
		}
		if _, err := client.ListAllRepositories(context.Background()); err == nil {
			t.Fatalf("status %d: expected repos error", status)
		} else if strings.Contains(err.Error(), token) {
			t.Fatalf("token leaked: %v", err)
		}
		srv.Close()
	}

	// Network error path.
	client := NewClient("http://127.0.0.1:1", "super-secret-token", &http.Client{Timeout: 100 * time.Millisecond}, nil)
	if _, err := client.ListAllRepositories(context.Background()); err == nil || strings.Contains(err.Error(), "super-secret-token") {
		t.Fatalf("expected network error without token leak, got %v", err)
	}
}
