// Package mirror управляет локальными bare-зеркалами репозиториев Gitea
// и проверяет возможность слияния веток без checkout.
package mirror

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Result — результат проверки слияния source в destination.
type Result struct {
	UpToDate bool
	Conflict bool
}

// BranchInfo — ветка в bare-зеркале и её SHA.
type BranchInfo struct {
	Name string
	SHA  string
}

// MirrorInfo — сведения о bare-зеркале для панели.
type MirrorInfo struct {
	Repo string
	Path string
	Size int64
}

// DiskUsageFunc вызывается при обновлении суммарного размера зеркал.
type DiskUsageFunc func(bytes int64)

const defaultGitCommandTimeout = 2 * time.Minute

// Manager хранит bare-зеркала в директории и проверяет merge через git merge-tree.
type Manager struct {
	dir          string
	gitBaseURL   string
	token        string
	insecureSkip bool
	gitBinary    string
	gitTimeout   time.Duration
	log          *slog.Logger

	onDiskUsage DiskUsageFunc

	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

// Option изменяет настройки менеджера зеркал.
type Option func(*Manager)

// WithDiskUsageCallback задаёт обработчик обновления суммарного размера зеркал.
func WithDiskUsageCallback(fn DiskUsageFunc) Option {
	return func(m *Manager) { m.onDiskUsage = fn }
}

// WithGitBinary задаёт путь к исполняемому файлу git.
func WithGitBinary(binary string) Option {
	return func(m *Manager) {
		if binary != "" {
			m.gitBinary = binary
		}
	}
}

// WithGitCommandTimeout задаёт таймаут выполнения одной git-команды.
func WithGitCommandTimeout(timeout time.Duration) Option {
	return func(m *Manager) {
		if timeout > 0 {
			m.gitTimeout = timeout
		}
	}
}

// New создаёт менеджер зеркал. giteaBaseURL — URL API Gitea (может оканчиваться на /api/v1).
func New(dir, giteaBaseURL, token string, insecureSkipVerify bool, logger *slog.Logger, opts ...Option) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	base := strings.TrimRight(giteaBaseURL, "/")
	base = strings.TrimSuffix(base, "/api/v1")
	m := &Manager{
		dir:          dir,
		gitBaseURL:   strings.TrimRight(base, "/"),
		token:        token,
		insecureSkip: insecureSkipVerify,
		gitBinary:    "git",
		gitTimeout:   defaultGitCommandTimeout,
		log:          logger,
		locks:        make(map[string]*sync.Mutex),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(m)
		}
	}
	return m
}

// Dir возвращает каталог хранения зеркал.
func (m *Manager) Dir() string { return m.dir }

// RepoPath возвращает нормализованный путь bare-зеркала для репозитория owner/repo.
func (m *Manager) RepoPath(repoFullName string) (string, error) {
	if m.dir == "" {
		return "", errors.New("mirror directory is empty")
	}
	owner, repo, err := splitRepo(repoFullName)
	if err != nil {
		return "", err
	}
	root, err := filepath.Abs(filepath.Clean(m.dir))
	if err != nil {
		return "", fmt.Errorf("resolve mirror directory: %w", err)
	}
	target := filepath.Join(root, owner, repo+".git")
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("mirror path for %q escapes mirror directory", repoFullName)
	}
	return target, nil
}

func splitRepo(repoFullName string) (string, string, error) {
	parts := strings.Split(repoFullName, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", fmt.Errorf("invalid repository full name %q", repoFullName)
	}
	owner, repo := parts[0], parts[1]
	for _, part := range []string{owner, repo} {
		if part == "." || part == ".." || strings.ContainsAny(part, `/\`) || strings.ContainsRune(part, 0) {
			return "", "", fmt.Errorf("invalid repository full name %q", repoFullName)
		}
	}
	return owner, repo, nil
}

func (m *Manager) repoLock(repoFullName string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	lock := m.locks[repoFullName]
	if lock == nil {
		lock = &sync.Mutex{}
		m.locks[repoFullName] = lock
	}
	return lock
}

// CheckGitSupport проверяет доступность git и поддержку merge-tree --write-tree.
func (m *Manager) CheckGitSupport(ctx context.Context) error {
	if _, err := exec.LookPath(m.gitBinaryName()); err != nil {
		return fmt.Errorf("git executable not found: %w", err)
	}
	res, err := m.runGitRaw(ctx, "merge-tree", "-h")
	if err != nil {
		return fmt.Errorf("git merge-tree check failed: %w", err)
	}
	out := res.stdout + res.stderr
	if !strings.Contains(out, "--write-tree") {
		return errors.New("git does not support merge-tree --write-tree")
	}
	return nil
}

// CheckGitSupport проверяет доступность git и поддержку merge-tree --write-tree без менеджера.
func CheckGitSupport(ctx context.Context) error {
	return New(".", "", "", false, nil).CheckGitSupport(ctx)
}

func (m *Manager) gitBinaryName() string {
	if m.gitBinary == "" {
		return "git"
	}
	return m.gitBinary
}

// SyncRepository создаёт bare-зеркало при необходимости и синхронизирует его через fetch --prune.
func (m *Manager) SyncRepository(ctx context.Context, repoFullName string) error {
	lock := m.repoLock(repoFullName)
	lock.Lock()
	defer lock.Unlock()
	_, err := m.syncLocked(ctx, repoFullName)
	if err == nil {
		m.refreshDiskUsageLocked()
	}
	return err
}

// checkLayout проверяет, что зеркало выглядит как инициализированный bare-репозиторий.
func mirrorInitialized(repoPath string) bool {
	_, err := os.Stat(filepath.Join(repoPath, "HEAD"))
	return err == nil
}

func (m *Manager) syncLocked(ctx context.Context, repoFullName string) (string, error) {
	repoPath, err := m.RepoPath(repoFullName)
	if err != nil {
		return "", err
	}
	if !mirrorInitialized(repoPath) {
		if err := os.MkdirAll(filepath.Dir(repoPath), 0o755); err != nil {
			return "", fmt.Errorf("create mirror directory: %w", err)
		}
		if _, err := m.runGit(ctx, "", "init", "--bare", "--quiet", repoPath); err != nil {
			return "", fmt.Errorf("init bare mirror: %w", err)
		}
	}
	owner, repo, _ := splitRepo(repoFullName)
	remoteURL := m.gitBaseURL + "/" + owner + "/" + repo + ".git"
	m.log.Debug("syncing bare mirror", "repo", repoFullName, "path", repoPath, "remote", remoteURL)

	getRes, err := m.runGitExit(ctx, repoPath, "remote", "get-url", "origin")
	if err != nil {
		return "", fmt.Errorf("check mirror remote: %w", err)
	}
	if getRes.exitCode != 0 {
		if _, err := m.runGit(ctx, repoPath, "remote", "add", "origin", remoteURL); err != nil {
			return "", fmt.Errorf("add mirror remote: %w", err)
		}
	} else if strings.TrimSpace(getRes.stdout) != remoteURL {
		if _, err := m.runGit(ctx, repoPath, "remote", "set-url", "origin", remoteURL); err != nil {
			return "", fmt.Errorf("update mirror remote: %w", err)
		}
	}
	if err := m.runNetworkGit(ctx, repoPath, "fetch", "--prune", "--quiet", "origin", "+refs/heads/*:refs/heads/*"); err != nil {
		return "", fmt.Errorf("fetch mirror: %w", err)
	}
	return repoPath, nil
}

// SyncAndListBranches синхронизирует зеркало и возвращает все ветки репозитория.
func (m *Manager) SyncAndListBranches(ctx context.Context, repoFullName string) ([]BranchInfo, error) {
	lock := m.repoLock(repoFullName)
	lock.Lock()
	defer lock.Unlock()
	repoPath, err := m.syncLocked(ctx, repoFullName)
	if err != nil {
		return nil, err
	}
	branches, err := m.listBranchesLocked(ctx, repoPath)
	if err == nil {
		m.refreshDiskUsageLocked()
	}
	return branches, err
}

// ListBranches возвращает ветки локального зеркала без обновления.
func (m *Manager) ListBranches(ctx context.Context, repoFullName string) ([]BranchInfo, error) {
	lock := m.repoLock(repoFullName)
	lock.Lock()
	defer lock.Unlock()
	repoPath, err := m.RepoPath(repoFullName)
	if err != nil {
		return nil, err
	}
	if !mirrorInitialized(repoPath) {
		return nil, fmt.Errorf("mirror for %s is not initialized", repoFullName)
	}
	return m.listBranchesLocked(ctx, repoPath)
}

func (m *Manager) listBranchesLocked(ctx context.Context, repoPath string) ([]BranchInfo, error) {
	res, err := m.runGit(ctx, repoPath, "for-each-ref", "--format=%(refname:short)%00%(objectname)", "refs/heads")
	if err != nil {
		return nil, fmt.Errorf("list mirror branches: %w", err)
	}
	var branches []BranchInfo
	for _, line := range strings.Split(strings.TrimSpace(res.stdout), "\n") {
		if line == "" {
			continue
		}
		name, sha, ok := strings.Cut(line, "\x00")
		if !ok {
			continue
		}
		branches = append(branches, BranchInfo{Name: name, SHA: sha})
	}
	sort.Slice(branches, func(i, j int) bool { return branches[i].Name < branches[j].Name })
	return branches, nil
}

// CheckMerge обновляет bare-зеркало и проверяет, можно ли слить sourceBranch в destinationBranch.
func (m *Manager) CheckMerge(ctx context.Context, repoFullName, sourceBranch, destinationBranch string) (Result, error) {
	lock := m.repoLock(repoFullName)
	lock.Lock()
	defer lock.Unlock()
	if _, err := m.syncLocked(ctx, repoFullName); err != nil {
		return Result{}, err
	}
	return m.checkMergeLocked(ctx, repoFullName, sourceBranch, destinationBranch)
}

// CheckMergeLocal проверяет слияние по уже синхронизированному зеркалу.
func (m *Manager) CheckMergeLocal(ctx context.Context, repoFullName, sourceBranch, destinationBranch string) (Result, error) {
	lock := m.repoLock(repoFullName)
	lock.Lock()
	defer lock.Unlock()
	return m.checkMergeLocked(ctx, repoFullName, sourceBranch, destinationBranch)
}

func (m *Manager) checkMergeLocked(ctx context.Context, repoFullName, sourceBranch, destinationBranch string) (Result, error) {
	repoPath, err := m.RepoPath(repoFullName)
	if err != nil {
		return Result{}, err
	}
	sourceRef := "refs/heads/" + sourceBranch
	destRef := "refs/heads/" + destinationBranch
	if _, err := m.resolveRefLocked(ctx, repoPath, sourceRef); err != nil {
		return Result{}, fmt.Errorf("source branch %q: %w", sourceBranch, err)
	}
	if _, err := m.resolveRefLocked(ctx, repoPath, destRef); err != nil {
		return Result{}, fmt.Errorf("destination branch %q: %w", destinationBranch, err)
	}
	countRes, err := m.runGit(ctx, repoPath, "rev-list", "--count", destRef+".."+sourceRef)
	if err != nil {
		return Result{}, fmt.Errorf("compare branches: %w", err)
	}
	count, err := strconv.Atoi(strings.TrimSpace(countRes.stdout))
	if err != nil {
		return Result{}, fmt.Errorf("parse ahead commits count %q: %w", countRes.stdout, err)
	}
	if count == 0 {
		return Result{UpToDate: true}, nil
	}
	res, err := m.runGitExit(ctx, repoPath, "merge-tree", "--write-tree", destRef, sourceRef)
	if err != nil {
		return Result{}, fmt.Errorf("merge-tree: %w", err)
	}
	switch res.exitCode {
	case 0:
		return Result{}, nil
	case 1:
		m.log.Info("merge conflict detected", "repo", repoFullName, "source", sourceBranch, "destination", destinationBranch)
		return Result{Conflict: true}, nil
	default:
		return Result{}, fmt.Errorf("merge-tree failed with exit code %d", res.exitCode)
	}
}

// ResolveBranch возвращает SHA ветки в локальном зеркале.
func (m *Manager) ResolveBranch(ctx context.Context, repoFullName, branch string) (string, error) {
	lock := m.repoLock(repoFullName)
	lock.Lock()
	defer lock.Unlock()
	repoPath, err := m.RepoPath(repoFullName)
	if err != nil {
		return "", err
	}
	return m.resolveRefLocked(ctx, repoPath, "refs/heads/"+branch)
}

func (m *Manager) resolveRefLocked(ctx context.Context, repoPath, ref string) (string, error) {
	res, err := m.runGitExit(ctx, repoPath, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil {
		return "", err
	}
	if res.exitCode != 0 {
		return "", errors.New("branch not found in mirror")
	}
	return strings.TrimSpace(res.stdout), nil
}

// IsAncestor сообщает, является ли ancestor предком descendant в зеркале.
func (m *Manager) IsAncestor(ctx context.Context, repoFullName, ancestor, descendant string) (bool, error) {
	lock := m.repoLock(repoFullName)
	lock.Lock()
	defer lock.Unlock()
	repoPath, err := m.RepoPath(repoFullName)
	if err != nil {
		return false, err
	}
	ancestorSHA, err := m.resolveRefLocked(ctx, repoPath, "refs/heads/"+ancestor)
	if err != nil {
		return false, err
	}
	descendantSHA, err := m.resolveRefLocked(ctx, repoPath, "refs/heads/"+descendant)
	if err != nil {
		return false, err
	}
	res, err := m.runGitExit(ctx, repoPath, "merge-base", "--is-ancestor", ancestorSHA, descendantSHA)
	if err != nil {
		return false, err
	}
	switch res.exitCode {
	case 0:
		return true, nil
	case 1:
		return false, nil
	default:
		return false, fmt.Errorf("merge-base --is-ancestor failed with exit code %d", res.exitCode)
	}
}

// ValidateBranchName проверяет имя ветки через git check-ref-format.
func ValidateBranchName(name string) error {
	if name == "" || strings.HasPrefix(name, "-") || strings.ContainsAny(name, " ~^:?*[\\") || strings.Contains(name, "..") || strings.Contains(name, "@{") || strings.HasSuffix(name, ".") || strings.HasSuffix(name, "/") || strings.HasPrefix(name, "/") {
		return fmt.Errorf("invalid branch name %q", name)
	}
	res, err := New(".", "", "", false, nil).runGitRaw(context.Background(), "check-ref-format", "--branch", name)
	if err != nil {
		return fmt.Errorf("invalid branch name %q: %w", name, err)
	}
	if res.exitCode != 0 {
		return fmt.Errorf("invalid branch name %q", name)
	}
	return nil
}

// Prune выполняет git gc --prune=now для зеркала под мьютексом репозитория.
func (m *Manager) Prune(ctx context.Context, repoFullName string) error {
	lock := m.repoLock(repoFullName)
	lock.Lock()
	defer lock.Unlock()
	repoPath, err := m.RepoPath(repoFullName)
	if err != nil {
		return err
	}
	if !mirrorInitialized(repoPath) {
		return fmt.Errorf("mirror for %s is not initialized", repoFullName)
	}
	if _, err := m.runGit(ctx, repoPath, "gc", "--prune=now"); err != nil {
		return fmt.Errorf("prune mirror: %w", err)
	}
	m.refreshDiskUsageLocked()
	return nil
}

// Delete удаляет каталог зеркала под мьютексом репозитория.
func (m *Manager) Delete(ctx context.Context, repoFullName string) error {
	lock := m.repoLock(repoFullName)
	lock.Lock()
	defer lock.Unlock()
	repoPath, err := m.RepoPath(repoFullName)
	if err != nil {
		return err
	}
	if err := os.RemoveAll(repoPath); err != nil {
		return fmt.Errorf("delete mirror: %w", err)
	}
	// Удаляем пустой каталог владельца, если он остался.
	_ = os.Remove(filepath.Dir(repoPath))
	m.refreshDiskUsageLocked()
	return nil
}

// ListMirrors возвращает список зеркал с размерами.
func (m *Manager) ListMirrors() ([]MirrorInfo, error) {
	if m.dir == "" {
		return nil, errors.New("mirror directory is empty")
	}
	entries, err := os.ReadDir(m.dir)
	if err != nil {
		return nil, fmt.Errorf("read mirror directory: %w", err)
	}
	var result []MirrorInfo
	for _, ownerEntry := range entries {
		if !ownerEntry.IsDir() {
			continue
		}
		ownerPath := filepath.Join(m.dir, ownerEntry.Name())
		repoEntries, err := os.ReadDir(ownerPath)
		if err != nil {
			return nil, fmt.Errorf("read mirror owner directory: %w", err)
		}
		for _, repoEntry := range repoEntries {
			if !repoEntry.IsDir() || !strings.HasSuffix(repoEntry.Name(), ".git") {
				continue
			}
			repoName := ownerEntry.Name() + "/" + strings.TrimSuffix(repoEntry.Name(), ".git")
			repoPath := filepath.Join(ownerPath, repoEntry.Name())
			size, err := dirSize(repoPath)
			if err != nil {
				return nil, err
			}
			result = append(result, MirrorInfo{Repo: repoName, Path: repoPath, Size: size})
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Repo < result[j].Repo })
	return result, nil
}

// DiskUsage возвращает суммарный размер всех зеркал.
func (m *Manager) DiskUsage() (int64, error) {
	mirrors, err := m.ListMirrors()
	if err != nil {
		return 0, err
	}
	var total int64
	for _, mirror := range mirrors {
		total += mirror.Size
	}
	return total, nil
}

func plusSize(size *int64, info fs.FileInfo) {
	if info.Mode().IsRegular() {
		*size += info.Size()
	}
}

func dirSize(root string) (int64, error) {
	var total int64
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		plusSize(&total, info)
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("calculate mirror size: %w", err)
	}
	return total, nil
}

func (m *Manager) refreshDiskUsageLocked() {
	if m.onDiskUsage == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if total, err := m.DiskUsage(); err == nil {
		m.onDiskUsage(total)
	}
}

type gitResult struct {
	stdout   string
	stderr   string
	exitCode int
}

func (m *Manager) runGit(ctx context.Context, repoPath string, args ...string) (gitResult, error) {
	res, err := m.runGitExit(ctx, repoPath, args...)
	if err != nil {
		return res, err
	}
	if res.exitCode != 0 {
		return res, fmt.Errorf("git %s failed (exit %d)", strings.Join(args, " "), res.exitCode)
	}
	return res, nil
}

func (m *Manager) runGitExit(ctx context.Context, repoPath string, args ...string) (gitResult, error) {
	if repoPath != "" {
		args = append([]string{"--git-dir=" + repoPath}, args...)
	}
	return m.runGitRaw(ctx, args...)
}

func (m *Manager) runNetworkGit(ctx context.Context, repoPath string, args ...string) error {
	full := make([]string, 0, 1+len(args))
	full = append(full, "--git-dir="+repoPath)
	full = append(full, args...)
	env := make([]string, 0, len(os.Environ())+8)
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "GIT_CONFIG_COUNT=") || strings.HasPrefix(entry, "GIT_CONFIG_KEY_") || strings.HasPrefix(entry, "GIT_CONFIG_VALUE_") || strings.HasPrefix(entry, "GIT_TERMINAL_PROMPT=") {
			continue
		}
		env = append(env, entry)
	}
	configCount := 0
	addConfig := func(key, value string) {
		env = append(env,
			fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", configCount, key),
			fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", configCount, value),
		)
		configCount++
	}
	if m.token != "" {
		addConfig("http.extraHeader", "Authorization: token "+m.token)
	}
	if m.insecureSkip {
		addConfig("http.sslVerify", "false")
	}
	if configCount > 0 {
		env = append(env, fmt.Sprintf("GIT_CONFIG_COUNT=%d", configCount))
	}
	res, err := m.runGitRawWithEnv(ctx, env, full...)
	if err != nil {
		return err
	}
	if res.exitCode != 0 {
		message := sanitizeOutput(res.stderr, m.token)
		if message == "" {
			message = sanitizeOutput(res.stdout, m.token)
		}
		return fmt.Errorf("git %s failed (exit %d): %s", args[0], res.exitCode, message)
	}
	return nil
}

func sanitizeOutput(out, token string) string {
	out = strings.TrimSpace(out)
	if token != "" {
		out = strings.ReplaceAll(out, token, "[REDACTED]")
	}
	if len(out) > 512 {
		out = out[:512]
	}
	return out
}

func (m *Manager) runGitRaw(ctx context.Context, args ...string) (gitResult, error) {
	return m.runGitRawWithEnv(ctx, append(os.Environ(), "GIT_TERMINAL_PROMPT=0"), args...)
}

func (m *Manager) runGitRawWithEnv(ctx context.Context, env []string, args ...string) (gitResult, error) {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		timeout := m.gitTimeout
		if timeout <= 0 {
			timeout = defaultGitCommandTimeout
		}
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, m.gitBinaryName(), args...)
	filtered := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if strings.HasPrefix(entry, "GIT_TERMINAL_PROMPT=") {
			continue
		}
		filtered = append(filtered, entry)
	}
	filtered = append(filtered, "GIT_TERMINAL_PROMPT=0")
	cmd.Env = filtered
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	res := gitResult{stdout: stdout.String(), stderr: stderr.String()}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return res, ctxErr
	}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			res.exitCode = exitErr.ExitCode()
			return res, nil
		}
		return res, err
	}
	return res, nil
}

// RemoteURL возвращает URL remote origin для репозитория (без токена).
func (m *Manager) RemoteURL(repoFullName string) (string, error) {
	owner, repo, err := splitRepo(repoFullName)
	if err != nil {
		return "", err
	}
	return m.gitBaseURL + "/" + owner + "/" + repo + ".git", nil
}
