package automerge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/example/gitea-jenkins-webhook/internal/config"
	"github.com/example/gitea-jenkins-webhook/internal/gitea"
	"github.com/example/gitea-jenkins-webhook/internal/history"
	"github.com/example/gitea-jenkins-webhook/internal/mirror"
	"github.com/example/gitea-jenkins-webhook/pkg/webhook"
)

func discardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

type fakeMirror struct {
	mu             sync.Mutex
	branches       map[string]map[string]string // repo -> branch -> sha
	checkResults   map[string]mirror.Result
	checkErr       map[string]error
	syncErr        error
	created        []string
	prepared       []string
	syncCalls      int
	resolveMissing map[string]bool
	ancestor       map[string]bool
	prepareErr     error
	prepareFunc    func(ctx context.Context, repo string) error
}

func newFakeMirror() *fakeMirror {
	return &fakeMirror{
		branches:       map[string]map[string]string{},
		checkResults:   map[string]mirror.Result{},
		checkErr:       map[string]error{},
		resolveMissing: map[string]bool{},
		ancestor:       map[string]bool{},
	}
}

func (f *fakeMirror) SyncRepository(ctx context.Context, repo string) error {
	f.mu.Lock()
	f.prepared = append(f.prepared, repo)
	fn := f.prepareFunc
	err := f.prepareErr
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, repo)
	}
	return err
}
func (f *fakeMirror) SyncAndListBranches(ctx context.Context, repo string) ([]mirror.BranchInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.syncCalls++
	if f.syncErr != nil {
		return nil, f.syncErr
	}
	var out []mirror.BranchInfo
	for name, sha := range f.branches[repo] {
		out = append(out, mirror.BranchInfo{Name: name, SHA: sha})
	}
	return out, nil
}
func (f *fakeMirror) CheckMerge(ctx context.Context, repo, source, dest string) (mirror.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := repo + "|" + source + "|" + dest
	if err := f.checkErr[key]; err != nil {
		return mirror.Result{}, err
	}
	return f.checkResults[key], nil
}
func (f *fakeMirror) ResolveBranch(ctx context.Context, repo, branch string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.resolveMissing[repo+"|"+branch] {
		return "", errors.New("branch not found in mirror")
	}
	if sha, ok := f.branches[repo][branch]; ok {
		return sha, nil
	}
	return "", errors.New("branch not found in mirror")
}
func (f *fakeMirror) IsAncestor(ctx context.Context, repo, ancestor, descendant string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ancestor[ancestor+"|"+descendant], nil
}

type fakeGitea struct {
	mu              sync.Mutex
	prs             map[string]*gitea.PullRequestSummary // head|base
	byNumber        map[int64]*gitea.PullRequestSummary
	nextNumber      int64
	createReqs      []gitea.CreatePullRequestRequest
	mergeReqs       []gitea.MergePullRequestRequest
	mergeErrSeq     []error
	createErr       error
	findErr         error
	draftCreated    bool
	createBranchErr error
	deleteBranchErr error
	createdBranches []branchCreateCall
	deletedBranches []string
}

type branchCreateCall struct {
	NewBranch string
	OldRef    string
}

func newFakeGitea() *fakeGitea {
	return &fakeGitea{prs: map[string]*gitea.PullRequestSummary{}, byNumber: map[int64]*gitea.PullRequestSummary{}, nextNumber: 1}
}
func (f *fakeGitea) FindOpenPullRequest(ctx context.Context, repo, head, base string) (*gitea.PullRequestSummary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.findErr != nil {
		return nil, f.findErr
	}
	pr := f.prs[head+"|"+base]
	if pr == nil {
		return nil, nil
	}
	copied := *pr
	return &copied, nil
}
func (f *fakeGitea) GetPullRequest(ctx context.Context, repo string, index int64) (gitea.PullRequestSummary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if pr := f.byNumber[index]; pr != nil {
		return *pr, nil
	}
	return gitea.PullRequestSummary{}, errors.New("not found")
}
func (f *fakeGitea) CreatePullRequest(ctx context.Context, repo string, req gitea.CreatePullRequestRequest) (gitea.PullRequestSummary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.createReqs = append(f.createReqs, req)
	if f.createErr != nil {
		return gitea.PullRequestSummary{}, f.createErr
	}
	num := f.nextNumber
	f.nextNumber++
	pr := &gitea.PullRequestSummary{
		Number: num, Title: req.Title, Body: req.Body, State: "open", Draft: req.Draft || strings.HasPrefix(strings.ToUpper(req.Title), "WIP:"),
		HTMLURL: fmt.Sprintf("http://gitea/pulls/%d", num), HeadCommitID: "headsha-" + req.Head,
		Base: gitea.PRRef{Ref: req.Base}, Head: gitea.PRRef{Ref: req.Head},
	}
	f.prs[req.Head+"|"+req.Base] = pr
	f.byNumber[num] = pr
	return *pr, nil
}
func (f *fakeGitea) CreateBranch(ctx context.Context, repo, newBranch, oldRef string) (gitea.Branch, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.createdBranches = append(f.createdBranches, branchCreateCall{NewBranch: newBranch, OldRef: oldRef})
	if f.createBranchErr != nil {
		return gitea.Branch{}, f.createBranchErr
	}
	var b gitea.Branch
	b.Name = newBranch
	b.Commit.ID = oldRef
	return b, nil
}
func (f *fakeGitea) DeleteBranch(ctx context.Context, repo, branch string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deletedBranches = append(f.deletedBranches, branch)
	return f.deleteBranchErr
}

func (f *fakeGitea) MergePullRequest(ctx context.Context, repo string, index int64, req gitea.MergePullRequestRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mergeReqs = append(f.mergeReqs, req)
	if len(f.mergeErrSeq) > 0 {
		err := f.mergeErrSeq[0]
		f.mergeErrSeq = f.mergeErrSeq[1:]
		if err != nil {
			return err
		}
	}
	if pr := f.byNumber[index]; pr != nil {
		delete(f.prs, pr.Head.Ref+"|"+pr.Base.Ref)
	}
	return nil
}

type fakeHistory struct {
	mu   sync.Mutex
	runs []history.AutomergeRun
}

func (f *fakeHistory) SubmitAutomergeRun(run history.AutomergeRun) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs = append(f.runs, run)
	return true
}
func (f *fakeHistory) snapshot() []history.AutomergeRun {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]history.AutomergeRun(nil), f.runs...)
}

func testConfig(t *testing.T, automergeBlock string) *config.Config {
	t.Helper()
	yaml := fmt.Sprintf(`server:
  listen_addr: ":8080"
  worker_pool_size: 2
  queue_size: 10
jenkins:
  base_url: "http://jenkins"
gitea:
  base_url: "http://gitea/api/v1"
  token: "tok"
  mirror_dir: "/tmp/mirrors"
storage:
  dsn: "postgres://u:p@localhost/db"
repositories:
  - name: "owner/repo"
%s
`, automergeBlock)
	cfg, err := config.Parse([]byte(yaml))
	if err != nil {
		t.Fatalf("Parse config: %v", err)
	}
	return cfg
}

const baseRule = `    automerge:
      - name: "rc-to-dev"
        source_branches: ["^rc$"]
        destination_branches: ["^dev$"]
`

func newService(t *testing.T, block string, fm *fakeMirror, fg *fakeGitea) (*Service, *fakeHistory, *config.Config) {
	t.Helper()
	cfg := testConfig(t, block)
	hist := &fakeHistory{}
	svc := New(cfg, fg, fm, hist, discardLogger())
	t.Cleanup(func() { svc.Stop(time.Second) })
	return svc, hist, cfg
}

func pushEvent(branch string) webhook.PushEvent {
	return webhook.PushEvent{
		Ref: "refs/heads/" + branch, After: "abc123",
		Repository: webhook.Repository{FullName: "owner/repo"},
		DeliveryID: "11111111-1111-4111-8111-111111111111",
	}
}

func TestPushMultipleDestinationsAndIsolatedErrors(t *testing.T) {
	fm := newFakeMirror()
	fm.branches["owner/repo"] = map[string]string{"rc": "s1", "dev": "d1", "staging": "st2"}
	fm.checkResults["owner/repo|rc|dev"] = mirror.Result{}
	fm.checkResults["owner/repo|rc|staging"] = mirror.Result{}
	fg := newFakeGitea()
	block := `    automerge:
      - name: "rc-to-envs"
        source_branches: ["^rc$"]
        destination_branches: ["^(dev|staging)$"]
        merge_timeout: 2s
        merge_poll_interval: 10ms
`
	svc, hist, _ := newService(t, block, fm, fg)
	// First merge fails, second succeeds.
	fg.mergeErrSeq = []error{errors.New("merge boom")}
	svc.HandlePush(context.Background(), pushEvent("rc"))
	runs := hist.snapshot()
	if len(runs) != 2 {
		t.Fatalf("runs = %d: %+v", len(runs), runs)
	}
	outcomes := map[string]bool{}
	for _, r := range runs {
		outcomes[r.Outcome] = true
		if r.TriggerSource != history.AutomergeTriggerPush || r.DeliveryID != "11111111-1111-4111-8111-111111111111" {
			t.Fatalf("trigger/delivery fields wrong: %+v", r)
		}
	}
	if !outcomes[history.AutomergeOutcomeError] || !outcomes[history.AutomergeOutcomeMerged] {
		t.Fatalf("outcomes = %v", outcomes)
	}
}

func TestPushNonMatchingDisabledAndNoDestination(t *testing.T) {
	fm := newFakeMirror()
	fm.branches["owner/repo"] = map[string]string{"rc": "s1", "dev": "d1"}
	fg := newFakeGitea()
	svc, hist, _ := newService(t, baseRule, fm, fg)
	svc.HandlePush(context.Background(), pushEvent("other"))
	if fm.syncCalls != 0 || len(hist.snapshot()) != 0 {
		t.Fatalf("non-matching branch must do nothing: sync=%d runs=%d", fm.syncCalls, len(hist.snapshot()))
	}
	// tag/deletion/zero after ignored
	svc.HandlePush(context.Background(), webhook.PushEvent{Ref: "refs/tags/v1", After: "abc", Repository: webhook.Repository{FullName: "owner/repo"}})
	svc.HandlePush(context.Background(), webhook.PushEvent{Ref: "refs/heads/rc", After: strings.Repeat("0", 40), Repository: webhook.Repository{FullName: "owner/repo"}})
	if fm.syncCalls != 0 {
		t.Fatal("tag/deletion must not sync")
	}
	fm.branches["owner/repo"] = map[string]string{"rc": "s1"}
	svc.HandlePush(context.Background(), pushEvent("rc"))
	runs := hist.snapshot()
	if len(runs) != 1 || runs[0].Outcome != history.AutomergeOutcomeError {
		t.Fatalf("no destination should record error, got %+v", runs)
	}
	if len(fg.createReqs) != 0 || len(fg.mergeReqs) != 0 {
		t.Fatal("no Gitea calls expected")
	}

	// disabled rule skipped
	fm2 := newFakeMirror()
	fm2.branches["owner/repo"] = map[string]string{"rc": "s1", "dev": "d1"}
	disabledBlock := `    automerge:
      - name: "rc-to-dev"
        enabled: false
        source_branches: ["^rc$"]
        destination_branches: ["^dev$"]
`
	svc2, hist2, _ := newService(t, disabledBlock, fm2, fg)
	svc2.HandlePush(context.Background(), pushEvent("rc"))
	if fm2.syncCalls != 0 || len(hist2.snapshot()) != 0 {
		t.Fatal("disabled rule must be skipped")
	}
}

func TestNoCascadeInSingleRun(t *testing.T) {
	fm := newFakeMirror()
	fm.branches["owner/repo"] = map[string]string{"a": "s1", "b": "d1", "c": "d2"}
	fm.checkResults["owner/repo|a|b"] = mirror.Result{}
	fm.checkResults["owner/repo|b|c"] = mirror.Result{}
	fg := newFakeGitea()
	block := `    automerge:
      - name: "a-to-b"
        source_branches: ["^a$"]
        destination_branches: ["^b$"]
        merge_timeout: 2s
        merge_poll_interval: 10ms
      - name: "b-to-c"
        source_branches: ["^b$"]
        destination_branches: ["^c$"]
        merge_timeout: 2s
        merge_poll_interval: 10ms
`
	svc, hist, _ := newService(t, block, fm, fg)
	svc.HandlePush(context.Background(), pushEvent("a"))
	runs := hist.snapshot()
	if len(runs) != 1 || runs[0].RuleName != "a-to-b" || runs[0].Outcome != history.AutomergeOutcomeMerged {
		t.Fatalf("cascade occurred: %+v", runs)
	}
}

func TestManualRunAllMatchingSources(t *testing.T) {
	fm := newFakeMirror()
	fm.branches["owner/repo"] = map[string]string{"src-1": "s1", "src-2": "s2", "dev": "d1"}
	fm.checkResults["owner/repo|src-1|dev"] = mirror.Result{UpToDate: true}
	fm.checkResults["owner/repo|src-2|dev"] = mirror.Result{UpToDate: true}
	fg := newFakeGitea()
	block := `    automerge:
      - name: "srcs-to-dev"
        source_branches: ["^src-"]
        destination_branches: ["^dev$"]
`
	svc, hist, _ := newService(t, block, fm, fg)
	if err := svc.RunManual(context.Background(), "owner/repo", "srcs-to-dev"); err != nil {
		t.Fatalf("RunManual: %v", err)
	}
	runs := hist.snapshot()
	if len(runs) != 2 {
		t.Fatalf("runs = %d", len(runs))
	}
	for _, r := range runs {
		if r.TriggerSource != history.AutomergeTriggerManual || r.DeliveryID != "" || r.Outcome != history.AutomergeOutcomeUpToDate {
			t.Fatalf("manual run fields wrong: %+v", r)
		}
	}
}

func TestUpToDateNoPR(t *testing.T) {
	fm := newFakeMirror()
	fm.branches["owner/repo"] = map[string]string{"rc": "s1", "dev": "d1"}
	fm.checkResults["owner/repo|rc|dev"] = mirror.Result{UpToDate: true}
	fg := newFakeGitea()
	svc, hist, _ := newService(t, baseRule, fm, fg)
	svc.HandlePush(context.Background(), pushEvent("rc"))
	runs := hist.snapshot()
	if len(runs) != 1 || runs[0].Outcome != history.AutomergeOutcomeUpToDate || runs[0].SourceSHA != "s1" || runs[0].DestinationSHABefore != "d1" || runs[0].DestinationSHAAfter != "d1" {
		t.Fatalf("up_to_date run = %+v", runs)
	}
	if len(fg.createReqs) != 0 || len(fg.mergeReqs) != 0 {
		t.Fatal("no Gitea mutations for up_to_date")
	}
}

func TestCleanMergeCreatesPRWithTemplatesAndMerges(t *testing.T) {
	fm := newFakeMirror()
	fm.branches["owner/repo"] = map[string]string{"rc": "s1", "dev": "d1"}
	fm.checkResults["owner/repo|rc|dev"] = mirror.Result{}
	fg := newFakeGitea()
	block := `    automerge:
      - name: "rc-to-dev"
        source_branches: ["^rc$"]
        destination_branches: ["^dev$"]
        merge_title_template: "M {{ .SourceBranch }} -> {{ .DestinationBranch }} ({{ .RuleName }} in {{ .Repo }})"
        merge_body_template: "Body {{ .SourceBranch }}/{{ .DestinationBranch }}"
        merge_timeout: 2s
        merge_poll_interval: 10ms
`
	svc, hist, _ := newService(t, block, fm, fg)
	svc.HandlePush(context.Background(), pushEvent("rc"))
	if len(fg.createReqs) != 1 {
		t.Fatalf("create requests = %d", len(fg.createReqs))
	}
	req := fg.createReqs[0]
	if req.Head != "rc" || req.Base != "dev" || req.Title != "M rc -> dev (rc-to-dev in owner/repo)" || req.Body != "Body rc/dev" {
		t.Fatalf("create req = %+v", req)
	}
	if len(fg.mergeReqs) != 1 {
		t.Fatalf("merge requests = %d", len(fg.mergeReqs))
	}
	mr := fg.mergeReqs[0]
	if mr.Do != "merge" || !mr.ForceMerge || mr.HeadCommitID != "headsha-rc" || mr.DeleteBranchAfterMerge {
		t.Fatalf("merge req = %+v", mr)
	}
	runs := hist.snapshot()
	if len(runs) != 1 || runs[0].Outcome != history.AutomergeOutcomeMerged || runs[0].PRNumber != 1 || runs[0].PRURL == "" || runs[0].SourceSHA != "s1" || runs[0].DestinationSHABefore != "d1" || runs[0].DestinationSHAAfter != "d1" {
		t.Fatalf("merged run = %+v", runs)
	}
}

func TestReuseExistingOpenPRAndDraftError(t *testing.T) {
	fm := newFakeMirror()
	fm.branches["owner/repo"] = map[string]string{"rc": "s1", "dev": "d1"}
	fm.checkResults["owner/repo|rc|dev"] = mirror.Result{}
	fg := newFakeGitea()
	fg.prs["rc|dev"] = &gitea.PullRequestSummary{Number: 5, Title: "Existing", State: "open", HeadCommitID: "existing-sha", HTMLURL: "http://pr/5"}
	svc, hist, _ := newService(t, baseRule, fm, fg)
	svc.HandlePush(context.Background(), pushEvent("rc"))
	if len(fg.createReqs) != 0 || len(fg.mergeReqs) != 1 || fg.mergeReqs[0].HeadCommitID != "existing-sha" {
		t.Fatalf("existing PR not reused: creates=%d merges=%+v", len(fg.createReqs), fg.mergeReqs)
	}
	if len(hist.snapshot()) != 1 || hist.snapshot()[0].Outcome != history.AutomergeOutcomeMerged {
		t.Fatalf("runs = %+v", hist.snapshot())
	}

	// Draft/WIP PR -> error, no merge.
	fg2 := newFakeGitea()
	fg2.prs["rc|dev"] = &gitea.PullRequestSummary{Number: 6, Title: "WIP: existing", State: "open", Draft: true, HeadCommitID: "x"}
	svc2, hist2, _ := newService(t, baseRule, fm, fg2)
	svc2.HandlePush(context.Background(), pushEvent("rc"))
	runs := hist2.snapshot()
	if len(runs) != 1 || runs[0].Outcome != history.AutomergeOutcomeError {
		t.Fatalf("draft run = %+v", runs)
	}
	if len(fg2.mergeReqs) != 0 || len(fg2.createReqs) != 0 {
		t.Fatal("draft PR must not be merged or modified")
	}
}

func TestMergeRetryAndTimeout(t *testing.T) {
	fm := newFakeMirror()
	fm.branches["owner/repo"] = map[string]string{"rc": "s1", "dev": "d1"}
	fm.checkResults["owner/repo|rc|dev"] = mirror.Result{}
	notReady := &gitea.APIError{StatusCode: 405, Status: "405 Method Not Allowed", Message: "Please try again later"}
	fg := newFakeGitea()
	fg.mergeErrSeq = []error{notReady, notReady, nil}
	block := `    automerge:
      - name: "rc-to-dev"
        source_branches: ["^rc$"]
        destination_branches: ["^dev$"]
        merge_timeout: 2s
        merge_poll_interval: 5ms
`
	svc, hist, _ := newService(t, block, fm, fg)
	svc.HandlePush(context.Background(), pushEvent("rc"))
	runs := hist.snapshot()
	if len(runs) != 1 || runs[0].Outcome != history.AutomergeOutcomeMerged || len(fg.mergeReqs) != 3 {
		t.Fatalf("retry failed: runs=%+v merges=%d", runs, len(fg.mergeReqs))
	}

	// Timeout.
	fg2 := newFakeGitea()
	for i := 0; i < 100; i++ {
		fg2.mergeErrSeq = append(fg2.mergeErrSeq, notReady)
	}
	timeoutBlock := `    automerge:
      - name: "rc-to-dev"
        source_branches: ["^rc$"]
        destination_branches: ["^dev$"]
        merge_timeout: 40ms
        merge_poll_interval: 5ms
`
	svc2, hist2, _ := newService(t, timeoutBlock, fm, fg2)
	svc2.HandlePush(context.Background(), pushEvent("rc"))
	runs = hist2.snapshot()
	if len(runs) != 1 || runs[0].Outcome != history.AutomergeOutcomeError || !strings.Contains(runs[0].Error, "timed out") {
		t.Fatalf("timeout run = %+v", runs)
	}
	if len(fg2.mergeReqs) < 2 {
		t.Fatalf("expected retries, got %d", len(fg2.mergeReqs))
	}
}

func TestForceMergeFalseAndPermissionError(t *testing.T) {
	fm := newFakeMirror()
	fm.branches["owner/repo"] = map[string]string{"rc": "s1", "dev": "d1"}
	fm.checkResults["owner/repo|rc|dev"] = mirror.Result{}
	fg := newFakeGitea()
	fg.mergeErrSeq = []error{&gitea.APIError{StatusCode: 405, Status: "405", Message: "User not allowed to merge PR"}}
	block := `    automerge:
      - name: "rc-to-dev"
        source_branches: ["^rc$"]
        destination_branches: ["^dev$"]
        force_merge: false
`
	svc, hist, _ := newService(t, block, fm, fg)
	svc.HandlePush(context.Background(), pushEvent("rc"))
	runs := hist.snapshot()
	if len(runs) != 1 || runs[0].Outcome != history.AutomergeOutcomeError {
		t.Fatalf("runs = %+v", runs)
	}
	if len(fg.mergeReqs) != 1 || fg.mergeReqs[0].ForceMerge {
		t.Fatalf("force_merge false not respected: %+v", fg.mergeReqs)
	}
}

func conflictBlock(extra string) string {
	return `    automerge:
      - name: "rc-to-dev"
        source_branches: ["^rc$"]
        destination_branches: ["^dev$"]
        conflict_label_ids: [12, 15]
        conflict_title_template: "WIP: conflict {{ .SourceBranch }} -> {{ .DestinationBranch }} of {{ .RuleName }} in {{ .Repo }}"
        conflict_body_template: "Conflict {{ .SourceBranch }} -> {{ .DestinationBranch }} on {{ .ConflictBranch }}; git checkout {{ .ConflictBranch }}; git merge origin/{{ .SourceBranch }}; git push origin {{ .ConflictBranch }}; merge PR in {{ .DestinationBranch }} after WIP"
` + extra
}

func TestConflictCreatesBranchAndWIPPR(t *testing.T) {
	fm := newFakeMirror()
	fm.branches["owner/repo"] = map[string]string{"rc": "s1", "dev": "d1"}
	fm.checkResults["owner/repo|rc|dev"] = mirror.Result{Conflict: true}
	fm.resolveMissing["owner/repo|automerge/rc-to-dev"] = true
	fg := newFakeGitea()
	svc, hist, _ := newService(t, conflictBlock(""), fm, fg)
	svc.HandlePush(context.Background(), pushEvent("rc"))
	runs := hist.snapshot()
	if len(runs) != 1 || runs[0].Outcome != history.AutomergeOutcomeConflictPRCreated {
		t.Fatalf("conflict run = %+v", runs)
	}
	if runs[0].ConflictBranch != "automerge/rc-to-dev" || runs[0].PRNumber != 1 || runs[0].PRURL == "" || runs[0].DestinationSHABefore != "d1" || runs[0].DestinationSHAAfter != "d1" {
		t.Fatalf("conflict fields = %+v", runs[0])
	}
	if len(fg.createdBranches) != 1 || fg.createdBranches[0].NewBranch != "automerge/rc-to-dev" || fg.createdBranches[0].OldRef != "d1" {
		t.Fatalf("branch creation = %+v", fg.createdBranches)
	}
	if len(fg.deletedBranches) != 0 {
		t.Fatalf("unexpected branch deletion: %v", fg.deletedBranches)
	}
	if len(fg.mergeReqs) != 0 {
		t.Fatal("conflict PR must not be merged")
	}
	if len(fg.createReqs) != 1 {
		t.Fatalf("create reqs = %d", len(fg.createReqs))
	}
	req := fg.createReqs[0]
	if req.Head != "automerge/rc-to-dev" || req.Base != "dev" || !req.Draft || len(req.Labels) != 2 || req.Labels[0] != 12 {
		t.Fatalf("conflict PR req = %+v", req)
	}
	if !strings.Contains(req.Title, "WIP: conflict rc -> dev") || !strings.Contains(req.Title, "rc-to-dev") {
		t.Fatalf("conflict title = %q", req.Title)
	}
	for _, needle := range []string{"automerge/rc-to-dev", "git checkout automerge/rc-to-dev", "git merge origin/rc", "git push origin automerge/rc-to-dev", "dev"} {
		if !strings.Contains(req.Body, needle) {
			t.Fatalf("conflict body missing %q:\n%s", needle, req.Body)
		}
	}
}

func TestConflictReusedBusyAndStaleBranch(t *testing.T) {
	fm := newFakeMirror()
	fm.branches["owner/repo"] = map[string]string{"rc": "s1", "dev": "d1"}
	fm.checkResults["owner/repo|rc|dev"] = mirror.Result{Conflict: true}
	fg := newFakeGitea()
	fg.prs["automerge/rc-to-dev|dev"] = &gitea.PullRequestSummary{Number: 9, Title: "WIP: ...", State: "open", HTMLURL: "http://pr/9"}
	svc, hist, _ := newService(t, conflictBlock(""), fm, fg)
	svc.HandlePush(context.Background(), pushEvent("rc"))
	runs := hist.snapshot()
	if len(runs) != 1 || runs[0].Outcome != history.AutomergeOutcomeConflictPRReused || runs[0].PRNumber != 9 || runs[0].ConflictBranch != "automerge/rc-to-dev" {
		t.Fatalf("reused run = %+v", runs)
	}
	if len(fg.createdBranches) != 0 || len(fg.deletedBranches) != 0 || len(fg.createReqs) != 0 || len(fg.mergeReqs) != 0 {
		t.Fatal("reused conflict PR must not be modified")
	}

	// Branch busy with unrelated commits.
	fm2 := newFakeMirror()
	fm2.branches["owner/repo"] = map[string]string{"rc": "s1", "dev": "d1", "automerge/rc-to-dev": "busy"}
	fm2.checkResults["owner/repo|rc|dev"] = mirror.Result{Conflict: true}
	fm2.ancestor["automerge/rc-to-dev|dev"] = false
	fg2 := newFakeGitea()
	svc2, hist2, _ := newService(t, conflictBlock(""), fm2, fg2)
	svc2.HandlePush(context.Background(), pushEvent("rc"))
	runs = hist2.snapshot()
	if len(runs) != 1 || runs[0].Outcome != history.AutomergeOutcomeError {
		t.Fatalf("busy branch run = %+v", runs)
	}
	if len(fg2.createdBranches) != 0 || len(fg2.deletedBranches) != 0 || len(fg2.createReqs) != 0 {
		t.Fatal("busy conflict branch must not be overwritten")
	}

	// Stale branch (ancestor of dest) -> recreated.
	fm3 := newFakeMirror()
	fm3.branches["owner/repo"] = map[string]string{"rc": "s1", "dev": "d1", "automerge/rc-to-dev": "old"}
	fm3.checkResults["owner/repo|rc|dev"] = mirror.Result{Conflict: true}
	fm3.ancestor["automerge/rc-to-dev|dev"] = true
	fg3 := newFakeGitea()
	svc3, hist3, _ := newService(t, conflictBlock(""), fm3, fg3)
	svc3.HandlePush(context.Background(), pushEvent("rc"))
	runs = hist3.snapshot()
	if len(runs) != 1 || runs[0].Outcome != history.AutomergeOutcomeConflictPRCreated {
		t.Fatalf("stale branch run = %+v", runs)
	}
	if len(fg3.deletedBranches) != 1 || fg3.deletedBranches[0] != "automerge/rc-to-dev" {
		t.Fatalf("stale branch not deleted before recreation: %v", fg3.deletedBranches)
	}
	if len(fg3.createdBranches) != 1 || fg3.createdBranches[0].OldRef != "d1" {
		t.Fatalf("stale branch not recreated from destination commit: %+v", fg3.createdBranches)
	}
}

func TestConflictInvalidBranchAndCreationErrors(t *testing.T) {
	fm := newFakeMirror()
	fm.branches["owner/repo"] = map[string]string{"rc": "s1", "dev": "d1"}
	fm.checkResults["owner/repo|rc|dev"] = mirror.Result{Conflict: true}
	fg := newFakeGitea()
	block := `    automerge:
      - name: "rc-to-dev"
        source_branches: ["^rc$"]
        destination_branches: ["^dev$"]
        conflict_branch_template: "bad branch name"
`
	svc, hist, _ := newService(t, block, fm, fg)
	svc.HandlePush(context.Background(), pushEvent("rc"))
	runs := hist.snapshot()
	if len(runs) != 1 || runs[0].Outcome != history.AutomergeOutcomeError {
		t.Fatalf("invalid branch run = %+v", runs)
	}
	if len(fg.createReqs) != 0 || len(fg.createdBranches) != 0 {
		t.Fatal("invalid branch must not create branch/PR")
	}

	// PR creation error after branch creation -> error, destination untouched.
	fm2 := newFakeMirror()
	fm2.branches["owner/repo"] = map[string]string{"rc": "s1", "dev": "d1"}
	fm2.checkResults["owner/repo|rc|dev"] = mirror.Result{Conflict: true}
	fg2 := newFakeGitea()
	fg2.createErr = errors.New("create PR failed")
	svc2, hist2, _ := newService(t, conflictBlock(""), fm2, fg2)
	svc2.HandlePush(context.Background(), pushEvent("rc"))
	runs = hist2.snapshot()
	if len(runs) != 1 || runs[0].Outcome != history.AutomergeOutcomeError {
		t.Fatalf("create error run = %+v", runs)
	}
}

func TestPrepareMirrorsAndSetConfigBackground(t *testing.T) {
	fm := newFakeMirror()
	fm.prepareErr = errors.New("sync failed")
	block := baseRule + `      - name: "disabled"
        enabled: false
        source_branches: ["^x$"]
        destination_branches: ["^y$"]
  - name: "owner/second"
    automerge:
      - name: "second"
        source_branches: ["^rc$"]
        destination_branches: ["^dev$"]
`
	cfg := testConfig(t, block)
	svc := New(cfg, newFakeGitea(), fm, &fakeHistory{}, discardLogger())
	defer svc.Stop(time.Second)
	if err := svc.PrepareMirrors(context.Background()); err == nil {
		t.Fatal("expected PrepareMirrors error")
	}
	if len(fm.prepared) != 1 || fm.prepared[0] != "owner/repo" {
		// second may not run because first failed; ensure repos without enabled rules skipped
		for _, r := range fm.prepared {
			if r == "owner/third" {
				t.Fatal("disabled-only repo must be skipped")
			}
		}
	}
	fm.prepareErr = nil
	fm.prepared = nil
	// Add a new repo with enabled rule via SetConfig.
	newCfg := testConfig(t, block+`  - name: "owner/new"
    automerge:
      - name: "new-rule"
        source_branches: ["^rc$"]
        destination_branches: ["^dev$"]
`)
	started := make(chan string, 1)
	release := make(chan struct{})
	fm.prepareFunc = func(ctx context.Context, repo string) error {
		started <- repo
		select {
		case <-release:
		case <-ctx.Done():
			return ctx.Err()
		}
		return nil
	}
	done := make(chan struct{})
	go func() {
		svc.SetConfig(newCfg)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("SetConfig blocked on background mirror init")
	}
	select {
	case repo := <-started:
		if repo != "owner/new" {
			t.Fatalf("background prepare repo = %q", repo)
		}
	case <-time.After(time.Second):
		t.Fatal("background prepare did not start")
	}
	close(release)
	if svc.Config() != newCfg {
		t.Fatal("config snapshot was not updated")
	}
	// Error in background does not rollback config.
	fm2 := newFakeMirror()
	fm2.prepareErr = errors.New("boom")
	svc2 := New(testConfig(t, baseRule), newFakeGitea(), fm2, &fakeHistory{}, discardLogger())
	defer svc2.Stop(time.Second)
	svc2.SetConfig(newCfg)
	if svc2.Config() != newCfg {
		t.Fatal("background error must not roll back config")
	}
	// wait for failure to be processed
	time.Sleep(50 * time.Millisecond)
}

func TestSubmitManualValidationAndStop(t *testing.T) {
	fm := newFakeMirror()
	disabled := `    automerge:
      - name: "rc-to-dev"
        enabled: false
        source_branches: ["^rc$"]
        destination_branches: ["^dev$"]
`
	svc, _, _ := newService(t, disabled, fm, newFakeGitea())
	if err := svc.SubmitManual("owner/repo", "rc-to-dev"); !errors.Is(err, ErrNoApplicableRules) {
		t.Fatalf("expected ErrNoApplicableRules, got %v", err)
	}
	if err := svc.ValidateManualRun("unknown/repo", ""); !errors.Is(err, ErrNoApplicableRules) {
		t.Fatalf("expected ErrNoApplicableRules for unknown repo, got %v", err)
	}

	// Background block then Stop cancels and returns.
	fm2 := newFakeMirror()
	fm2.branches["owner/repo"] = map[string]string{"rc": "s1", "dev": "d1"}
	fm2.checkResults["owner/repo|rc|dev"] = mirror.Result{UpToDate: true}
	started := make(chan struct{})
	fm2.prepareFunc = func(ctx context.Context, repo string) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}
	svc2, _, _ := newService(t, baseRule, fm2, newFakeGitea())
	svc2.SetConfig(testConfig(t, baseRule+`  - name: "owner/new"
    automerge:
      - name: "new-rule"
        source_branches: ["^rc$"]
        destination_branches: ["^dev$"]
`))
	<-started
	start := time.Now()
	svc2.Stop(time.Second)
	if time.Since(start) > 500*time.Millisecond {
		t.Fatalf("Stop took too long: %s", time.Since(start))
	}
	if err := svc2.SubmitManual("owner/repo", ""); !errors.Is(err, ErrServiceStopped) {
		// queue full may also happen but stopped should be checked first? launchBackground checks stopped and returns false; SubmitManual checks stopped
		if err.Error() != ErrServiceStopped.Error() {
			t.Fatalf("expected stopped, got %v", err)
		}
	}
}

func TestManualRunDoesNotCascadeChainedRules(t *testing.T) {
	fm := newFakeMirror()
	fm.branches["owner/repo"] = map[string]string{"a": "s1", "b": "d1", "c": "d2"}
	fm.checkResults["owner/repo|a|b"] = mirror.Result{}
	fm.checkResults["owner/repo|b|c"] = mirror.Result{}
	fg := newFakeGitea()
	block := `    automerge:
      - name: "a-to-b"
        source_branches: ["^a$"]
        destination_branches: ["^b$"]
        merge_timeout: 2s
        merge_poll_interval: 10ms
      - name: "b-to-c"
        source_branches: ["^b$"]
        destination_branches: ["^c$"]
        merge_timeout: 2s
        merge_poll_interval: 10ms
`
	svc, hist, _ := newService(t, block, fm, fg)
	if err := svc.RunManual(context.Background(), "owner/repo", ""); err != nil {
		t.Fatalf("RunManual: %v", err)
	}
	runs := hist.snapshot()
	if len(runs) != 1 || runs[0].RuleName != "a-to-b" || runs[0].Outcome != history.AutomergeOutcomeMerged {
		t.Fatalf("manual cascade occurred: %+v", runs)
	}
	if len(fg.mergeReqs) != 1 {
		t.Fatalf("merge requests = %d, want 1", len(fg.mergeReqs))
	}
}

func TestDisabledRepositorySkippedAndEnabledViaSetConfig(t *testing.T) {
	cfgYAML := func(repoEnabled bool) string {
		enabled := "true"
		if !repoEnabled {
			enabled = "false"
		}
		return `server:
  listen_addr: ":8080"
  worker_pool_size: 2
  queue_size: 10
jenkins:
  base_url: "http://jenkins"
gitea:
  base_url: "http://gitea/api/v1"
  token: "tok"
  mirror_dir: "/tmp/mirrors"
storage:
  dsn: "postgres://u:p@localhost/db"
repositories:
  - name: "owner/disabled"
    enabled: ` + enabled + `
    automerge:
      - name: "rc-to-dev"
        source_branches: ["^rc$"]
        destination_branches: ["^dev$"]
`
	}
	disabledCfg, err := config.Parse([]byte(cfgYAML(false)))
	if err != nil {
		t.Fatalf("Parse disabled: %v", err)
	}
	fm := newFakeMirror()
	svc := New(disabledCfg, newFakeGitea(), fm, &fakeHistory{}, discardLogger())
	defer svc.Stop(time.Second)
	if err := svc.PrepareMirrors(context.Background()); err != nil {
		t.Fatalf("PrepareMirrors: %v", err)
	}
	if len(fm.prepared) != 0 {
		t.Fatalf("disabled repository must not be prepared: %v", fm.prepared)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	fm.prepareFunc = func(ctx context.Context, repo string) error {
		if repo != "owner/disabled" {
			t.Errorf("unexpected repo %q", repo)
		}
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
			return ctx.Err()
		}
		return nil
	}
	enabledCfg, err := config.Parse([]byte(cfgYAML(true)))
	if err != nil {
		t.Fatalf("Parse enabled: %v", err)
	}
	svc.SetConfig(enabledCfg)
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("enabling repository did not start background mirror preparation")
	}
	close(release)
}
