package gitea

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func newTestGiteaServer(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "token ") {
			t.Errorf("missing auth header on %s", r.URL.Path)
		}
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestCreatePullRequestFieldsAndWIP(t *testing.T) {
	var got map[string]any
	srv := newTestGiteaServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/repos/o/r/pulls" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"number":7,"title":"WIP: x","head":{"ref":"src","sha":"abc"},"base":{"ref":"dst"},"html_url":"http://pr/7"}`))
	})
	c := NewClient(srv.URL+"/api/v1", "secret-token", srv.Client(), nil)
	pr, err := c.CreatePullRequest(context.Background(), "o/r", CreatePullRequestRequest{
		Head: "src", Base: "dst", Title: "WIP: x", Body: "body", Labels: []int64{1, 2}, Draft: true,
	})
	if err != nil {
		t.Fatalf("CreatePullRequest: %v", err)
	}
	if got["head"] != "src" || got["base"] != "dst" || got["title"] != "WIP: x" || got["body"] != "body" {
		t.Fatalf("request = %#v", got)
	}
	if got["draft"] != true {
		t.Fatalf("draft missing: %#v", got)
	}
	labels, _ := got["labels"].([]any)
	if len(labels) != 2 {
		t.Fatalf("labels = %#v", got["labels"])
	}
	if pr.Number != 7 || pr.HeadCommitID != "abc" || pr.HTMLURL != "http://pr/7" {
		t.Fatalf("response pr = %+v", pr)
	}
}

func TestGetPullRequestAndFindOpenWithPagination(t *testing.T) {
	srv := newTestGiteaServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/repos/o/r/pulls/5" {
			_, _ = w.Write([]byte(`{"number":5,"title":"t","state":"open","draft":true,"mergeable":false,"head_commit_id":"deadbeef","head":{"ref":"src","sha":"x"},"base":{"ref":"dst"}}`))
			return
		}
		if r.URL.Path == "/api/v1/repos/o/r/pulls" {
			if r.URL.Query().Get("page") == "1" {
				// full page of 50 non-matching entries to force next page
				var list []map[string]any
				for i := 0; i < 50; i++ {
					list = append(list, map[string]any{"number": i + 1, "state": "open", "head": map[string]any{"ref": "other"}, "base": map[string]any{"ref": "dst"}})
				}
				_ = json.NewEncoder(w).Encode(list)
				return
			}
			_, _ = w.Write([]byte(`[{"number":99,"title":"match","state":"open","head":{"ref":"src","sha":"sha99"},"base":{"ref":"dst"}}]`))
			return
		}
		http.NotFound(w, r)
	})
	c := NewClient(srv.URL+"/api/v1", "tok", srv.Client(), nil)
	pr, err := c.GetPullRequest(context.Background(), "o/r", 5)
	if err != nil || !pr.Draft || pr.Mergeable || pr.HeadCommitID != "deadbeef" || pr.Head.Ref != "src" {
		t.Fatalf("GetPullRequest = %+v err=%v", pr, err)
	}
	found, err := c.FindOpenPullRequest(context.Background(), "o/r", "src", "dst")
	if err != nil || found == nil || found.Number != 99 || found.HeadCommitID != "sha99" {
		t.Fatalf("FindOpenPullRequest = %+v err=%v", found, err)
	}
	none, err := c.FindOpenPullRequest(context.Background(), "o/r", "missing", "dst")
	if err != nil {
		t.Fatalf("FindOpen missing: %v", err)
	}
	if none != nil {
		t.Fatalf("expected nil, got %+v", none)
	}
}

func TestMergePullRequestPayloadAndErrors(t *testing.T) {
	var got map[string]any
	status := http.StatusOK
	body := `{}`
	srv := newTestGiteaServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/repos/o/r/pulls/3/merge" {
			_ = json.NewDecoder(r.Body).Decode(&got)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	})
	c := NewClient(srv.URL+"/api/v1", "secret-token", srv.Client(), nil)
	err := c.MergePullRequest(context.Background(), "o/r", 3, MergePullRequestRequest{
		Do: "merge", ForceMerge: true, HeadCommitID: "abc", DeleteBranchAfterMerge: false,
	})
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	if got["do"] != "merge" || got["force_merge"] != true || got["head_commit_id"] != "abc" {
		t.Fatalf("payload = %#v", got)
	}
	if v, ok := got["delete_branch_after_merge"]; !ok || v != false {
		t.Fatalf("delete_branch_after_merge must be explicit false: %#v", got)
	}

	status = http.StatusMethodNotAllowed
	body = `{"message":"Please try again later"}`
	err = c.MergePullRequest(context.Background(), "o/r", 3, MergePullRequestRequest{})
	if !IsMergeNotReady(err) {
		t.Fatalf("expected IsMergeNotReady, got %v", err)
	}
	body = `{"message":"User not allowed to merge PR"}`
	err = c.MergePullRequest(context.Background(), "o/r", 3, MergePullRequestRequest{})
	if !IsUserNotAllowedToMerge(err) || IsMergeNotReady(err) {
		t.Fatalf("expected user not allowed, got %v", err)
	}
	body = `{"message":"Work in progress PRs cannot be merged"}`
	err = c.MergePullRequest(context.Background(), "o/r", 3, MergePullRequestRequest{})
	if !IsWIP(err) {
		t.Fatalf("expected WIP, got %v", err)
	}
	body = `{"message":"Not all required status checks successful"}`
	err = c.MergePullRequest(context.Background(), "o/r", 3, MergePullRequestRequest{})
	if !IsRequiredChecksFailed(err) {
		t.Fatalf("expected checks failed, got %v", err)
	}
	status = http.StatusConflict
	body = `{"message":"pull request already exists","issue_id":42}`
	_, err = c.CreatePullRequest(context.Background(), "o/r", CreatePullRequestRequest{})
	if !IsAlreadyExists(err) {
		t.Fatalf("expected 409, got %v", err)
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.IssueID != 42 {
		t.Fatalf("issue id not parsed: %#v", apiErr)
	}
}

func TestErrorsDoNotLeakToken(t *testing.T) {
	const token = "super-secret-token"
	srv := newTestGiteaServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"message":"echo super-secret-token"}`))
	})
	c := NewClient(srv.URL+"/api/v1", token, srv.Client(), nil)
	_, err := c.CreatePullRequest(context.Background(), "o/r", CreatePullRequestRequest{})
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), token) {
		t.Fatalf("token leaked: %v", err)
	}
}

func TestBranchesAPI(t *testing.T) {
	var created map[string]any
	srv := newTestGiteaServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/o/r/branches":
			if r.URL.Query().Get("page") == "1" {
				_, _ = w.Write([]byte(`[{"name":"main","commit":{"id":"sha1"}}]`))
			} else {
				_, _ = w.Write([]byte(`[]`))
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/o/r/branches/main":
			_, _ = w.Write([]byte(`{"name":"main","commit":{"id":"sha1"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/o/r/branches":
			_ = json.NewDecoder(r.Body).Decode(&created)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"name":"new","commit":{"id":"sha1"}}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/repos/o/r/branches/new":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	})
	c := NewClient(srv.URL+"/api/v1", "tok", srv.Client(), nil)
	branches, err := c.ListBranches(context.Background(), "o/r")
	if err != nil || len(branches) != 1 || branches[0].Name != "main" || branches[0].Commit.ID != "sha1" {
		t.Fatalf("ListBranches = %+v err=%v", branches, err)
	}
	b, err := c.GetBranch(context.Background(), "o/r", "main")
	if err != nil || b.Commit.ID != "sha1" {
		t.Fatalf("GetBranch = %+v err=%v", b, err)
	}
	createdBranch, err := c.CreateBranch(context.Background(), "o/r", "new", "sha-from-commit")
	if err != nil || createdBranch.Name != "new" || created["new_branch_name"] != "new" || created["old_ref_name"] != "sha-from-commit" || created["old_branch_name"] != nil {
		t.Fatalf("CreateBranch = %+v req=%#v err=%v", createdBranch, created, err)
	}
	if err := c.DeleteBranch(context.Background(), "o/r", "new"); err != nil {
		t.Fatalf("DeleteBranch: %v", err)
	}
}
