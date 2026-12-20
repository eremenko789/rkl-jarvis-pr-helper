package processor_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/example/gitea-jenkins-webhook/internal/config"
	"github.com/example/gitea-jenkins-webhook/internal/gitea"
	"github.com/example/gitea-jenkins-webhook/internal/jenkins"
	"github.com/example/gitea-jenkins-webhook/internal/processor"
	"github.com/example/gitea-jenkins-webhook/pkg/webhook"
)

func openPRsRule(name, contextName string, branches, patterns []string) config.CheckRule {
	return openPRsRuleWithSkip(name, contextName, branches, patterns, nil, "")
}

func openPRsRuleWithSkip(name, contextName string, branches, patterns, skipPatterns []string, skipDescription string) config.CheckRule {
	return config.CheckRule{
		Name:               name,
		Type:               config.CheckTypeOpenPRs,
		Context:            contextName,
		TargetBranches:     branches,
		SuccessDescription: "open prs ok",
		FailureDescription: "open prs bad",
		OpenPRs: &config.OpenPRsCheck{
			TitlePatterns:     patterns,
			SkipTitlePatterns: skipPatterns,
			SkipDescription:   skipDescription,
		},
	}
}

func openPR(number int64, title string) gitea.PullRequestSummary {
	return gitea.PullRequestSummary{Number: number, Title: title, State: "open"}
}

func TestProcessor_OpenPRsSuccess(t *testing.T) {
	cfg := blacklistConfig(t, nil, openPRsRule("open-prs", "checks/open-prs", []string{"^main$"}, []string{`^WIP: Automerge failure to dev$`}))
	gc := &recordingGitea{openPRs: []gitea.PullRequestSummary{
		openPR(1, "feat: add feature"),
		openPR(2, "fix: handle bug"),
	}}
	gc.wg.Add(1)
	proc := processor.New(cfg, unexpectedJenkins{t: t}, gc, nil)
	proc.Start()
	defer proc.Stop()

	if err := proc.Enqueue(webhook.NewPullRequestEvent(prEvent("synchronized", "main", "headsha"))); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	waitWithTimeout(t, &gc.wg, 2*time.Second)

	gc.mu.Lock()
	defer gc.mu.Unlock()
	if len(gc.statuses) != 1 {
		t.Fatalf("statuses = %+v", gc.statuses)
	}
	got := gc.statuses[0]
	if got.sha != "headsha" || got.status.State != "success" || got.status.Context != "checks/open-prs" || got.status.Description != "open prs ok" {
		t.Fatalf("status = %+v", got)
	}
	if gc.openPRCalls != 1 || gc.listCalls != 0 || gc.commitCalls != 0 {
		t.Fatalf("openPRCalls = %d, listCalls = %d, commitCalls = %d", gc.openPRCalls, gc.listCalls, gc.commitCalls)
	}
	if len(gc.comments) != 0 {
		t.Fatalf("comments = %+v, want none", gc.comments)
	}
}

func TestProcessor_OpenPRsFailure(t *testing.T) {
	cfg := blacklistConfig(t, nil, openPRsRule("open-prs", "checks/open-prs", []string{"^main$"}, []string{`^WIP: Automerge failure to dev`}))
	gc := &recordingGitea{openPRs: []gitea.PullRequestSummary{
		openPR(1, "feat: regular pull request"),
		openPR(7, "WIP: Automerge failure to dev"),
	}}
	gc.wg.Add(1)
	proc := processor.New(cfg, stubJenkins{}, gc, nil)
	proc.Start()
	defer proc.Stop()

	if err := proc.Enqueue(webhook.NewPullRequestEvent(prEvent("reopened", "main", "headsha"))); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	waitWithTimeout(t, &gc.wg, 2*time.Second)

	gc.mu.Lock()
	defer gc.mu.Unlock()
	if len(gc.statuses) != 1 {
		t.Fatalf("statuses = %+v", gc.statuses)
	}
	got := gc.statuses[0].status
	if got.State != "failure" || got.Context != "checks/open-prs" {
		t.Fatalf("status = %+v", got)
	}
	want := "open prs bad: #7: WIP: Automerge failure to dev"
	if got.Description != want {
		t.Fatalf("description = %q, want %q", got.Description, want)
	}
	if len(gc.comments) != 0 {
		t.Fatalf("open_prs must publish only commit status, got comments %+v", gc.comments)
	}
}

func TestProcessor_OpenPRsFailureOnlyStatusWithJenkinsComment(t *testing.T) {
	cfg := blacklistConfig(t,
		[]config.RepositoryRule{jenkinsRepo("org/repo", &config.JenkinsJobLinkTrigger{JobPattern: "^job-{{ .Number }}$", SuccessCommentTemplate: "job ok"})},
		openPRsRule("open-prs", "checks/open-prs", []string{"^main$"}, []string{`^WIP: `}),
	)
	gc := &recordingGitea{openPRs: []gitea.PullRequestSummary{
		openPR(12, "WIP: Automerge failure to dev"),
	}}
	gc.wg.Add(2) // статус проверки + Jenkins-комментарий
	proc := processor.New(cfg, stubJenkins{job: &jenkins.Job{Name: "job-12", URL: "https://j/job-12"}}, gc, nil)
	proc.Start()
	defer proc.Stop()

	if err := proc.Enqueue(webhook.NewPullRequestEvent(prEvent("opened", "main", "headsha"))); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	waitWithTimeout(t, &gc.wg, 2*time.Second)

	gc.mu.Lock()
	defer gc.mu.Unlock()
	if len(gc.statuses) != 1 || gc.statuses[0].status.State != "failure" {
		t.Fatalf("statuses = %+v", gc.statuses)
	}
	if len(gc.comments) != 1 || gc.comments[0] != "job ok" {
		t.Fatalf("comments = %+v, want only Jenkins comment", gc.comments)
	}
}

func TestProcessor_OpenPRsListError(t *testing.T) {
	cfg := blacklistConfig(t, nil, openPRsRule("open-prs", "checks/open-prs", []string{"^main$"}, []string{`^WIP`}))
	gc := &recordingGitea{openPRsErr: errors.New("gitea down")}
	gc.wg.Add(1)
	proc := processor.New(cfg, unexpectedJenkins{t: t}, gc, nil)
	proc.Start()
	defer proc.Stop()

	if err := proc.Enqueue(webhook.NewPullRequestEvent(prEvent("synchronized", "main", "headsha"))); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	waitWithTimeout(t, &gc.wg, 2*time.Second)

	gc.mu.Lock()
	defer gc.mu.Unlock()
	if len(gc.statuses) != 1 || gc.statuses[0].status.State != "error" {
		t.Fatalf("statuses = %+v", gc.statuses)
	}
	if got := gc.statuses[0].status.Description; got != "Не удалось получить список открытых pull request" {
		t.Fatalf("description = %q", got)
	}
	if len(gc.comments) != 0 {
		t.Fatalf("infrastructure error must not post comment, got %+v", gc.comments)
	}
}

func TestProcessor_OpenPRsSkipsUnmatchedBranch(t *testing.T) {
	cfg := blacklistConfig(t,
		[]config.RepositoryRule{jenkinsRepo("org/repo", jenkinsSpec("^job-{{ .Number }}$"))},
		openPRsRule("open-prs", "checks/open-prs", []string{"^main$"}, []string{`^WIP`}),
	)
	gc := &recordingGitea{openPRs: []gitea.PullRequestSummary{openPR(1, "WIP: blocked")}}
	gc.wg.Add(1)
	proc := processor.New(cfg, stubJenkins{job: &jenkins.Job{Name: "job-12", URL: "https://j/job-12"}}, gc, nil)
	proc.Start()
	defer proc.Stop()

	if err := proc.Enqueue(webhook.NewPullRequestEvent(prEvent("opened", "develop", "headsha"))); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	waitWithTimeout(t, &gc.wg, 2*time.Second)

	gc.mu.Lock()
	defer gc.mu.Unlock()
	if gc.openPRCalls != 0 || len(gc.statuses) != 0 {
		t.Fatalf("unmatched branch must skip open_prs, openPRCalls = %d, statuses = %+v", gc.openPRCalls, gc.statuses)
	}
	if len(gc.comments) != 1 {
		t.Fatalf("Jenkins comment must still be posted, got %+v", gc.comments)
	}
}

func TestProcessor_OpenPRsMissingSHA(t *testing.T) {
	cfg := blacklistConfig(t, nil, openPRsRule("open-prs", "checks/open-prs", []string{".*"}, []string{`^WIP`}))
	gc := &recordingGitea{openPRs: []gitea.PullRequestSummary{openPR(1, "WIP: blocked")}}
	proc := processor.New(cfg, stubJenkins{}, gc, nil)
	proc.Start()
	defer proc.Stop()

	if err := proc.Enqueue(webhook.NewPullRequestEvent(prEvent("synchronized", "main", ""))); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	time.Sleep(200 * time.Millisecond)

	gc.mu.Lock()
	defer gc.mu.Unlock()
	if gc.openPRCalls != 0 || len(gc.statuses) != 0 {
		t.Fatalf("missing sha must skip check, openPRCalls = %d, statuses = %+v", gc.openPRCalls, gc.statuses)
	}
}

func TestProcessor_OpenPRsIgnoresClosed(t *testing.T) {
	cfg := blacklistConfig(t, nil, openPRsRule("open-prs", "checks/open-prs", []string{".*"}, []string{`^WIP`}))
	gc := &recordingGitea{openPRs: []gitea.PullRequestSummary{openPR(1, "WIP: blocked")}}
	proc := processor.New(cfg, stubJenkins{}, gc, nil)
	proc.Start()
	defer proc.Stop()

	if err := proc.Enqueue(webhook.NewPullRequestEvent(prEvent("closed", "main", "headsha"))); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	time.Sleep(200 * time.Millisecond)

	gc.mu.Lock()
	defer gc.mu.Unlock()
	if gc.openPRCalls != 0 || len(gc.statuses) != 0 {
		t.Fatalf("closed action must skip check, openPRCalls = %d, statuses = %+v", gc.openPRCalls, gc.statuses)
	}
}

func TestProcessor_OpenPRsStatusPostError(t *testing.T) {
	cfg := blacklistConfig(t, nil, openPRsRule("open-prs", "checks/open-prs", []string{"^main$"}, []string{`^WIP`}))
	gc := &recordingGitea{
		openPRs:   []gitea.PullRequestSummary{openPR(1, "WIP: blocked")},
		statusErr: errors.New("status api down"),
	}
	gc.wg.Add(1)
	proc := processor.New(cfg, stubJenkins{}, gc, nil)
	proc.Start()
	defer proc.Stop()

	if err := proc.Enqueue(webhook.NewPullRequestEvent(prEvent("synchronized", "main", "headsha"))); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	waitWithTimeout(t, &gc.wg, 2*time.Second)

	gc.mu.Lock()
	defer gc.mu.Unlock()
	if len(gc.statuses) != 1 {
		t.Fatalf("status attempts = %+v", gc.statuses)
	}
}

func TestProcessor_OpenPRsTwoRulesFetchOnce(t *testing.T) {
	cfg := blacklistConfig(t, nil,
		openPRsRule("wip", "checks/wip", []string{"^main$"}, []string{`^WIP: `}),
		openPRsRule("dnm", "checks/dnm", []string{"^main$"}, []string{`^DNM: `}),
	)
	gc := &recordingGitea{openPRs: []gitea.PullRequestSummary{
		openPR(1, "WIP: blocked"),
		openPR(2, "feat: fine"),
	}}
	gc.wg.Add(2)
	proc := processor.New(cfg, stubJenkins{}, gc, nil)
	proc.Start()
	defer proc.Stop()

	if err := proc.Enqueue(webhook.NewPullRequestEvent(prEvent("synchronized", "main", "headsha"))); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	waitWithTimeout(t, &gc.wg, 2*time.Second)

	gc.mu.Lock()
	defer gc.mu.Unlock()
	if gc.openPRCalls != 1 {
		t.Fatalf("openPRCalls = %d, want 1", gc.openPRCalls)
	}
	states := map[string]string{}
	descriptions := map[string]string{}
	for _, st := range gc.statuses {
		states[st.status.Context] = st.status.State
		descriptions[st.status.Context] = st.status.Description
	}
	if states["checks/wip"] != "failure" || states["checks/dnm"] != "success" {
		t.Fatalf("states = %+v", states)
	}
	if descriptions["checks/wip"] != "open prs bad: #1: WIP: blocked" {
		t.Fatalf("descriptions = %+v", descriptions)
	}
}

func TestProcessor_MixedChecksIncludingOpenPRs(t *testing.T) {
	cfg := blacklistConfig(t, nil,
		fileRule("forbidden", "checks/forbidden", []string{"^main$"}, []string{"go.sum"}),
		conventionalRule("commits", "checks/commits", []string{"^main$"}, nil, nil),
		openPRsRule("open-prs", "checks/open-prs", []string{"^main$"}, []string{`^WIP: `}),
	)
	gc := &recordingGitea{
		files:   []gitea.PullRequestFile{{Filename: "main.go", Status: "modified"}},
		commits: []gitea.PullRequestCommit{prCommit("1111111", "feat: add thing")},
		openPRs: []gitea.PullRequestSummary{openPR(1, "feat: other")},
	}
	gc.wg.Add(3)
	proc := processor.New(cfg, unexpectedJenkins{t: t}, gc, nil)
	proc.Start()
	defer proc.Stop()

	if err := proc.Enqueue(webhook.NewPullRequestEvent(prEvent("synchronized", "main", "headsha"))); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	waitWithTimeout(t, &gc.wg, 2*time.Second)

	gc.mu.Lock()
	defer gc.mu.Unlock()
	if len(gc.statuses) != 3 {
		t.Fatalf("statuses = %+v", gc.statuses)
	}
	states := map[string]string{}
	for _, status := range gc.statuses {
		states[status.status.Context] = status.status.State
	}
	for _, ctx := range []string{"checks/forbidden", "checks/commits", "checks/open-prs"} {
		if states[ctx] != "success" {
			t.Fatalf("states = %+v", states)
		}
	}
	if gc.listCalls != 1 || gc.commitCalls != 1 || gc.openPRCalls != 1 {
		t.Fatalf("listCalls = %d, commitCalls = %d, openPRCalls = %d", gc.listCalls, gc.commitCalls, gc.openPRCalls)
	}
}

func TestProcessor_OpenPRsSkippedByTitle(t *testing.T) {
	cfg := blacklistConfig(t, nil, openPRsRuleWithSkip(
		"open-prs", "checks/open-prs", []string{"^main$"},
		[]string{`^WIP: Automerge failure to dev$`},
		[]string{`^\[FIX_AUTOMERGE\] .*$`}, "",
	))
	gc := &recordingGitea{openPRs: []gitea.PullRequestSummary{
		openPR(7, "WIP: Automerge failure to dev"),
	}}
	gc.wg.Add(1)
	proc := processor.New(cfg, unexpectedJenkins{t: t}, gc, nil)
	proc.Start()
	defer proc.Stop()

	evt := prEvent("synchronized", "main", "headsha")
	evt.PullRequest.Title = "[FIX_AUTOMERGE] fix automerge"
	if err := proc.Enqueue(webhook.NewPullRequestEvent(evt)); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	waitWithTimeout(t, &gc.wg, 2*time.Second)

	gc.mu.Lock()
	defer gc.mu.Unlock()
	if len(gc.statuses) != 1 {
		t.Fatalf("statuses = %+v", gc.statuses)
	}
	got := gc.statuses[0]
	if got.status.State != "success" || got.status.Context != "checks/open-prs" {
		t.Fatalf("status = %+v", got.status)
	}
	if got.status.Description != config.DefaultOpenPRsSkipDescription {
		t.Fatalf("description = %q, want %q", got.status.Description, config.DefaultOpenPRsSkipDescription)
	}
	if gc.openPRCalls != 0 {
		t.Fatalf("skipped open_prs must not request open pull requests, openPRCalls = %d", gc.openPRCalls)
	}
	if len(gc.comments) != 0 {
		t.Fatalf("comments = %+v, want none", gc.comments)
	}
}

func TestProcessor_OpenPRsSkippedCustomDescriptionEvenOnAPIError(t *testing.T) {
	cfg := blacklistConfig(t, nil, openPRsRuleWithSkip(
		"open-prs", "checks/open-prs", []string{"^main$"},
		[]string{`^WIP: `},
		[]string{`^\[FIX_AUTOMERGE\] `}, "ПР пропущен: исправление automerge",
	))
	gc := &recordingGitea{openPRsErr: errors.New("gitea down")}
	gc.wg.Add(1)
	proc := processor.New(cfg, unexpectedJenkins{t: t}, gc, nil)
	proc.Start()
	defer proc.Stop()

	evt := prEvent("synchronized", "main", "headsha")
	evt.PullRequest.Title = "[FIX_AUTOMERGE] fix automerge"
	if err := proc.Enqueue(webhook.NewPullRequestEvent(evt)); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	waitWithTimeout(t, &gc.wg, 2*time.Second)

	gc.mu.Lock()
	defer gc.mu.Unlock()
	if len(gc.statuses) != 1 || gc.statuses[0].status.State != "success" {
		t.Fatalf("statuses = %+v", gc.statuses)
	}
	if got := gc.statuses[0].status.Description; got != "ПР пропущен: исправление automerge" {
		t.Fatalf("description = %q", got)
	}
	if gc.openPRCalls != 0 {
		t.Fatalf("openPRCalls = %d, want 0", gc.openPRCalls)
	}
	if len(gc.comments) != 0 {
		t.Fatalf("comments = %+v, want none", gc.comments)
	}
}

func TestProcessor_OpenPRsSkipDoesNotApplyToOtherTitle(t *testing.T) {
	cfg := blacklistConfig(t, nil, openPRsRuleWithSkip(
		"open-prs", "checks/open-prs", []string{"^main$"},
		[]string{`^WIP: Automerge failure to dev$`},
		[]string{`^\[FIX_AUTOMERGE\] `}, "",
	))
	gc := &recordingGitea{openPRs: []gitea.PullRequestSummary{
		openPR(7, "WIP: Automerge failure to dev"),
	}}
	gc.wg.Add(1)
	proc := processor.New(cfg, stubJenkins{}, gc, nil)
	proc.Start()
	defer proc.Stop()

	evt := prEvent("synchronized", "main", "headsha")
	evt.PullRequest.Title = "feat: regular pull request"
	if err := proc.Enqueue(webhook.NewPullRequestEvent(evt)); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	waitWithTimeout(t, &gc.wg, 2*time.Second)

	gc.mu.Lock()
	defer gc.mu.Unlock()
	if len(gc.statuses) != 1 || gc.statuses[0].status.State != "failure" {
		t.Fatalf("statuses = %+v", gc.statuses)
	}
	if gc.openPRCalls != 1 {
		t.Fatalf("openPRCalls = %d, want 1", gc.openPRCalls)
	}
}

func TestProcessor_MixedOpenPRsRulesSkippedAndChecked(t *testing.T) {
	cfg := blacklistConfig(t, nil,
		openPRsRuleWithSkip("fix", "checks/fix", []string{"^main$"},
			[]string{`^WIP: `}, []string{`^\[FIX_AUTOMERGE\] `}, "fix skipped"),
		openPRsRule("wip", "checks/wip", []string{"^main$"}, []string{`^WIP: `}),
	)
	gc := &recordingGitea{openPRs: []gitea.PullRequestSummary{openPR(7, "WIP: blocked")}}
	gc.wg.Add(2)
	proc := processor.New(cfg, stubJenkins{}, gc, nil)
	proc.Start()
	defer proc.Stop()

	evt := prEvent("synchronized", "main", "headsha")
	evt.PullRequest.Title = "[FIX_AUTOMERGE] fix automerge"
	if err := proc.Enqueue(webhook.NewPullRequestEvent(evt)); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	waitWithTimeout(t, &gc.wg, 2*time.Second)

	gc.mu.Lock()
	defer gc.mu.Unlock()
	if gc.openPRCalls != 1 {
		t.Fatalf("openPRCalls = %d, want 1", gc.openPRCalls)
	}
	byContext := map[string]gitea.CommitStatus{}
	for _, st := range gc.statuses {
		byContext[st.status.Context] = st.status
	}
	if got := byContext["checks/fix"]; got.State != "success" || got.Description != "fix skipped" {
		t.Fatalf("skipped rule status = %+v", got)
	}
	if got := byContext["checks/wip"]; got.State != "failure" || got.Description != "open prs bad: #7: WIP: blocked" {
		t.Fatalf("checked rule status = %+v", got)
	}
	if len(gc.comments) != 0 {
		t.Fatalf("comments = %+v, want none", gc.comments)
	}
}

func TestProcessor_MixedOpenPRsSkippedRuleIgnoresAPIError(t *testing.T) {
	cfg := blacklistConfig(t, nil,
		openPRsRuleWithSkip("fix", "checks/fix", []string{"^main$"},
			[]string{`^WIP: `}, []string{`^\[FIX_AUTOMERGE\] `}, "fix skipped"),
		openPRsRule("wip", "checks/wip", []string{"^main$"}, []string{`^WIP: `}),
	)
	gc := &recordingGitea{openPRsErr: errors.New("open prs down")}
	gc.wg.Add(2)
	proc := processor.New(cfg, stubJenkins{}, gc, nil)
	proc.Start()
	defer proc.Stop()

	evt := prEvent("synchronized", "main", "headsha")
	evt.PullRequest.Title = "[FIX_AUTOMERGE] fix automerge"
	if err := proc.Enqueue(webhook.NewPullRequestEvent(evt)); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	waitWithTimeout(t, &gc.wg, 2*time.Second)

	gc.mu.Lock()
	defer gc.mu.Unlock()
	states := map[string]string{}
	descriptions := map[string]string{}
	for _, st := range gc.statuses {
		states[st.status.Context] = st.status.State
		descriptions[st.status.Context] = st.status.Description
	}
	if states["checks/fix"] != "success" || descriptions["checks/fix"] != "fix skipped" {
		t.Fatalf("skipped rule = %s / %q", states["checks/fix"], descriptions["checks/fix"])
	}
	if states["checks/wip"] != "error" || descriptions["checks/wip"] != "Не удалось получить список открытых pull request" {
		t.Fatalf("checked rule = %s / %q", states["checks/wip"], descriptions["checks/wip"])
	}
	if len(gc.comments) != 0 {
		t.Fatalf("comments = %+v, want none", gc.comments)
	}
}

func TestProcessor_MixedChecksOpenPRsListErrorDoesNotBlockOthers(t *testing.T) {
	cfg := blacklistConfig(t, nil,
		fileRule("forbidden", "checks/forbidden", []string{"^main$"}, []string{"go.sum"}),
		conventionalRule("commits", "checks/commits", []string{"^main$"}, nil, nil),
		openPRsRule("open-prs", "checks/open-prs", []string{"^main$"}, []string{`^WIP: `}),
	)
	gc := &recordingGitea{
		files:      []gitea.PullRequestFile{{Filename: "main.go", Status: "modified"}},
		commits:    []gitea.PullRequestCommit{prCommit("1111111", "feat: add thing")},
		openPRsErr: errors.New("open prs down"),
	}
	gc.wg.Add(3)
	proc := processor.New(cfg, stubJenkins{}, gc, nil)
	proc.Start()
	defer proc.Stop()

	if err := proc.Enqueue(webhook.NewPullRequestEvent(prEvent("synchronized", "main", "headsha"))); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	waitWithTimeout(t, &gc.wg, 2*time.Second)

	gc.mu.Lock()
	defer gc.mu.Unlock()
	states := map[string]string{}
	descriptions := map[string]string{}
	for _, status := range gc.statuses {
		states[status.status.Context] = status.status.State
		descriptions[status.status.Context] = status.status.Description
	}
	if states["checks/forbidden"] != "success" || states["checks/commits"] != "success" || states["checks/open-prs"] != "error" {
		t.Fatalf("states = %+v", states)
	}
	if !strings.Contains(descriptions["checks/open-prs"], "открытых pull request") {
		t.Fatalf("descriptions = %+v", descriptions)
	}
}
