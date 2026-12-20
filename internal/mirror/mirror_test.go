package mirror

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
		"GIT_TERMINAL_PROMPT=0",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

type testOrigin struct {
	root      string
	work      string
	repoName  string
	remoteDir string
}

func newTestOrigin(t *testing.T) *testOrigin {
	t.Helper()
	if err := CheckGitSupport(context.Background()); err != nil {
		t.Fatalf("git not supported: %v", err)
	}
	root := t.TempDir()
	work := filepath.Join(root, "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	run(t, work, "init", "-q", "-b", "main")
	run(t, work, "config", "user.name", "Test")
	run(t, work, "config", "user.email", "test@example.com")
	writeFile(t, filepath.Join(work, "base.txt"), "base\n")
	run(t, work, "add", ".")
	run(t, work, "commit", "-q", "-m", "initial")
	run(t, work, "branch", "dev")
	run(t, work, "branch", "rc")
	run(t, work, "branch", "staging")

	remoteRoot := filepath.Join(root, "remotes")
	remoteDir := filepath.Join(remoteRoot, "owner", "repo.git")
	if err := os.MkdirAll(filepath.Dir(remoteDir), 0o755); err != nil {
		t.Fatal(err)
	}
	run(t, root, "init", "--bare", "-q", remoteDir)
	run(t, work, "remote", "add", "origin", remoteDir)
	run(t, work, "push", "-q", "origin", "--all")
	return &testOrigin{root: root, work: work, repoName: "owner/repo", remoteDir: remoteDir}
}

func (o *testOrigin) commitOn(t *testing.T, branch, file, content, msg string) string {
	t.Helper()
	run(t, o.work, "checkout", "-q", branch)
	writeFile(t, filepath.Join(o.work, file), content)
	run(t, o.work, "add", ".")
	run(t, o.work, "commit", "-q", "-m", msg)
	run(t, o.work, "push", "-q", "origin", branch)
	return run(t, o.work, "rev-parse", branch)
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (o *testOrigin) manager(t *testing.T, mirrorDir string) *Manager {
	t.Helper()
	return New(mirrorDir, "file://"+filepath.Join(o.root, "remotes"), "secret-token", false, nil)
}

func TestSyncReuseAndChecks(t *testing.T) {
	o := newTestOrigin(t)
	ctx := context.Background()
	dir := filepath.Join(o.root, "mirrors")
	m := o.manager(t, dir)
	if err := m.SyncRepository(ctx, o.repoName); err != nil {
		t.Fatalf("SyncRepository: %v", err)
	}
	branches, err := m.SyncAndListBranches(ctx, o.repoName)
	if err != nil || len(branches) != 4 {
		t.Fatalf("branches = %+v err=%v", branches, err)
	}
	repoPath, _ := m.RepoPath(o.repoName)
	cfgData, _ := os.ReadFile(filepath.Join(repoPath, "config"))
	if strings.Contains(string(cfgData), "secret-token") || strings.Contains(string(cfgData), "Authorization") {
		t.Fatalf("token stored in git config:\n%s", cfgData)
	}

	// up to date
	res, err := m.CheckMerge(ctx, o.repoName, "rc", "dev")
	if err != nil || !res.UpToDate || res.Conflict {
		t.Fatalf("up-to-date check = %+v err=%v", res, err)
	}
	// clean merge
	o.commitOn(t, "rc", "clean.txt", "clean\n", "clean change")
	res, err = m.CheckMerge(ctx, o.repoName, "rc", "dev")
	if err != nil || res.UpToDate || res.Conflict {
		t.Fatalf("clean check = %+v err=%v", res, err)
	}
	// conflict
	o.commitOn(t, "dev", "conflict.txt", "dev\n", "dev change")
	o.commitOn(t, "rc", "conflict.txt", "rc\n", "rc change")
	res, err = m.CheckMerge(ctx, o.repoName, "rc", "dev")
	if err != nil || !res.Conflict {
		t.Fatalf("conflict check = %+v err=%v", res, err)
	}

	// Reuse existing mirror after "restart".
	m2 := o.manager(t, dir)
	beforeInfo, _ := os.Stat(filepath.Join(repoPath, "HEAD"))
	if err := m2.SyncRepository(ctx, o.repoName); err != nil {
		t.Fatalf("reuse SyncRepository: %v", err)
	}
	afterInfo, _ := os.Stat(filepath.Join(repoPath, "HEAD"))
	if !afterInfo.ModTime().Equal(beforeInfo.ModTime()) {
		// Directory was not recreated; just ensure branches still present.
		branches, err := m2.ListBranches(ctx, o.repoName)
		if err != nil || len(branches) < 4 {
			t.Fatalf("reused branches = %+v err=%v", branches, err)
		}
	}
}

func TestRepoPathValidationAndSizes(t *testing.T) {
	m := New(filepath.Join(t.TempDir(), "mirrors"), "http://gitea/api/v1", "", false, nil)
	for _, valid := range []string{"owner/repo", "o/r.name", "o_1/r-2"} {
		if _, err := m.RepoPath(valid); err != nil {
			t.Fatalf("valid %q rejected: %v", valid, err)
		}
	}
	for _, invalid := range []string{"", "repo", "a/b/c", "../x", "owner/..", "owner//repo", "owner/../escape", "/abs"} {
		if _, err := m.RepoPath(invalid); err == nil {
			t.Fatalf("invalid %q accepted", invalid)
		}
	}
	url, err := m.RemoteURL("owner/repo")
	if err != nil || url != "http://gitea/owner/repo.git" {
		t.Fatalf("RemoteURL = %q, %v", url, err)
	}
	if err := ValidateBranchName("automerge/feature-x-to-dev"); err != nil {
		t.Fatalf("valid branch rejected: %v", err)
	}
	for _, bad := range []string{"", "bad name", "a..b", "x~1", "a:b", "a^b", "a?b", "a*b", "a[b", "a\\b", "-bad", "/abs"} {
		if err := ValidateBranchName(bad); err == nil {
			t.Fatalf("invalid branch %q accepted", bad)
		}
	}
}

func TestListSizePruneDeleteAndMetricsCallback(t *testing.T) {
	o := newTestOrigin(t)
	ctx := context.Background()
	dir := filepath.Join(o.root, "mirrors")
	var lastSize int64
	callbackCalls := 0
	m := New(dir, "file://"+filepath.Join(o.root, "remotes"), "", false, nil, WithDiskUsageCallback(func(b int64) {
		lastSize = b
		callbackCalls++
	}))
	if err := m.SyncRepository(ctx, o.repoName); err != nil {
		t.Fatal(err)
	}
	mirrors, err := m.ListMirrors()
	if err != nil || len(mirrors) != 1 || mirrors[0].Repo != o.repoName || mirrors[0].Size <= 0 {
		t.Fatalf("ListMirrors = %+v err=%v", mirrors, err)
	}
	total, err := m.DiskUsage()
	if err != nil || total != mirrors[0].Size || lastSize != total || callbackCalls == 0 {
		t.Fatalf("DiskUsage = %d last=%d calls=%d err=%v", total, lastSize, callbackCalls, err)
	}
	if err := m.Prune(ctx, o.repoName); err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if err := m.Delete(ctx, o.repoName); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	mirrors, err = m.ListMirrors()
	if err != nil || len(mirrors) != 0 {
		t.Fatalf("after delete = %+v err=%v", mirrors, err)
	}
	// Recreate on next sync.
	if err := m.SyncRepository(ctx, o.repoName); err != nil {
		t.Fatalf("recreate sync: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "owner", "repo.git", "HEAD")); err != nil {
		t.Fatalf("mirror not recreated: %v", err)
	}
}

func TestParallelOperationsSameRepo(t *testing.T) {
	o := newTestOrigin(t)
	ctx := context.Background()
	m := o.manager(t, filepath.Join(o.root, "mirrors"))
	o.commitOn(t, "rc", "parallel.txt", "x\n", "parallel")
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := m.SyncRepository(ctx, o.repoName); err != nil {
				errs <- err
				return
			}
			if _, err := m.CheckMerge(ctx, o.repoName, "rc", "dev"); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("parallel error: %v", err)
	}
}

func TestCheckGitSupportError(t *testing.T) {
	m := New(t.TempDir(), "http://x", "", false, nil, WithGitBinary("/nonexistent/git"))
	if err := m.CheckGitSupport(context.Background()); err == nil {
		t.Fatal("expected git error")
	}
	if err := m.SyncRepository(context.Background(), "owner/repo"); err == nil {
		t.Fatal("expected sync error without git")
	}
	if !errors.Is(m.SyncRepository(context.Background(), "bad"), m.SyncRepository(context.Background(), "bad")) {
		// just ensure invalid names return errors
	}
	if err := m.SyncRepository(context.Background(), "bad"); err == nil {
		t.Fatal("expected invalid repo error")
	}
}

func TestNetworkGitUsesEnvConfigAndHidesTokenFromArgs(t *testing.T) {
	dir := t.TempDir()
	fakeGit := filepath.Join(dir, "fake-git")
	script := `#!/bin/sh
{
  echo "args: $*"
  echo "count: $GIT_CONFIG_COUNT"
  echo "key0: $GIT_CONFIG_KEY_0"
  echo "value0: $GIT_CONFIG_VALUE_0"
  echo "key1: $GIT_CONFIG_KEY_1"
  echo "value1: $GIT_CONFIG_VALUE_1"
  echo "prompt: $GIT_TERMINAL_PROMPT"
} > "$OUT_FILE"
exit 0
`
	if err := os.WriteFile(fakeGit, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	outFile := filepath.Join(dir, "out.txt")
	t.Setenv("OUT_FILE", outFile)
	m := New(dir, "http://gitea/api/v1", "super-secret-token", true, nil, WithGitBinary(fakeGit))
	if err := m.runNetworkGit(context.Background(), "/tmp/repo.git", "fetch", "--prune", "origin"); err != nil {
		t.Fatalf("runNetworkGit: %v", err)
	}
	data, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if strings.Contains(strings.SplitN(text, "value0:", 2)[0], "super-secret-token") {
		t.Fatalf("token leaked in command line arguments:\n%s", text)
	}
	if !strings.Contains(text, "value0: Authorization: token super-secret-token") {
		t.Fatalf("token auth header not passed via env config:\n%s", text)
	}
	if !strings.Contains(text, "key1: http.sslVerify") || !strings.Contains(text, "value1: false") {
		t.Fatalf("sslVerify env config missing:\n%s", text)
	}
	if !strings.Contains(text, "prompt: 0") {
		t.Fatalf("GIT_TERMINAL_PROMPT not set:\n%s", text)
	}
	if !strings.Contains(text, "count: 2") {
		t.Fatalf("GIT_CONFIG_COUNT wrong:\n%s", text)
	}
}

func TestGitCommandRespectsContextCancellationAndTimeout(t *testing.T) {
	dir := t.TempDir()
	fakeGit := filepath.Join(dir, "slow-git")
	if err := os.WriteFile(fakeGit, []byte("#!/bin/sh\nexec sleep 5\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	m := New(dir, "http://x", "", false, nil, WithGitBinary(fakeGit))
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := m.runGitRaw(ctx, "fetch")
	if err == nil {
		t.Fatal("expected context deadline error")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("command ignored context cancellation: %s", time.Since(start))
	}

	m = New(dir, "http://x", "", false, nil, WithGitBinary(fakeGit), WithGitCommandTimeout(50*time.Millisecond))
	start = time.Now()
	if _, err := m.runGitRaw(context.Background(), "fetch"); err == nil {
		t.Fatal("expected configured command timeout error")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("configured command timeout ignored: %s", time.Since(start))
	}
}
