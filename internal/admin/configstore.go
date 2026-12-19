package admin

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/example/gitea-jenkins-webhook/internal/config"
	"github.com/example/gitea-jenkins-webhook/internal/metrics"
)

const maxBackups = 20

var (
	// ErrConflict возвращается, когда файл конфигурации изменён извне после загрузки формы.
	ErrConflict = errors.New("configuration file changed since it was loaded")
	// ErrValidation возвращается, когда изменённая конфигурация не проходит валидацию.
	ErrValidation = errors.New("configuration validation failed")
)

// BackupInfo — сведения о резервной копии конфигурации.
type BackupInfo struct {
	Name      string
	CreatedAt time.Time
}

// ConfigStoreOptions изменяет настройки редактора конфигурации.
type ConfigStoreOptions func(*ConfigStore)

// WithConfigStoreMetrics передаёт редактору метрики перезагрузки правил.
func WithConfigStoreMetrics(m *metrics.Metrics) ConfigStoreOptions {
	return func(s *ConfigStore) {
		s.metrics = m
	}
}

// ConfigStore безопасно редактирует repositories в config.yaml с бэкапами и откатом.
type ConfigStore struct {
	path      string
	backupDir string
	logger    *slog.Logger
	reload    func(*config.Config)
	metrics   *metrics.Metrics
	mu        sync.Mutex
}

// NewConfigStore создаёт редактор для файла конфигурации по пути path.
func NewConfigStore(path string, logger *slog.Logger, reload func(*config.Config), opts ...ConfigStoreOptions) *ConfigStore {
	if logger == nil {
		logger = slog.Default()
	}
	s := &ConfigStore{
		path:      path,
		backupDir: filepath.Join(filepath.Dir(path), "backups"),
		logger:    logger,
		reload:    reload,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

// Path возвращает путь к редактируемому файлу конфигурации.
func (s *ConfigStore) Path() string { return s.path }

// BackupDir возвращает каталог резервных копий.
func (s *ConfigStore) BackupDir() string { return s.backupDir }

func (s *ConfigStore) recordReload(success bool) {
	if s.metrics == nil {
		return
	}
	if success {
		s.metrics.RecordConfigReload(metrics.ReloadSuccess)
	} else {
		s.metrics.RecordConfigReload(metrics.ReloadFailure)
	}
}

func hashBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// RulesWithHash возвращает необработанные правила репозиториев из файла и хеш его содержимого.
func (s *ConfigStore) RulesWithHash() ([]config.RepositoryRule, string, error) {
	data, err := os.ReadFile(s.path)
	if err != nil {
		return nil, "", fmt.Errorf("read config: %w", err)
	}
	rules, err := extractRepositories(data)
	if err != nil {
		return nil, "", err
	}
	return rules, hashBytes(data), nil
}

func extractRepositories(data []byte) ([]config.RepositoryRule, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("parse config yaml: %w", err)
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return []config.RepositoryRule{}, nil
	}
	root := doc.Content[0]
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == "repositories" {
			rules := []config.RepositoryRule{}
			if err := root.Content[i+1].Decode(&rules); err != nil {
				return nil, fmt.Errorf("decode repositories: %w", err)
			}
			return rules, nil
		}
	}
	return []config.RepositoryRule{}, nil
}

func buildCandidateConfig(current []byte, rules []config.RepositoryRule) ([]byte, *config.Config, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(current, &doc); err != nil {
		return nil, nil, fmt.Errorf("parse config yaml: %w", err)
	}
	if len(doc.Content) == 0 {
		doc.Kind = yaml.DocumentNode
		root := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		doc.Content = []*yaml.Node{root}
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, nil, fmt.Errorf("%w: root of config is not a mapping", ErrValidation)
	}
	if rules == nil {
		rules = []config.RepositoryRule{}
	}
	var rulesNode yaml.Node
	if err := rulesNode.Encode(rules); err != nil {
		return nil, nil, fmt.Errorf("encode repositories: %w", err)
	}
	replaced := false
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == "repositories" {
			root.Content[i+1] = &rulesNode
			replaced = true
			break
		}
	}
	if !replaced {
		key := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "repositories"}
		root.Content = append(root.Content, key, &rulesNode)
	}
	var buf bytes.Buffer
	encoder := yaml.NewEncoder(&buf)
	encoder.SetIndent(2)
	if err := encoder.Encode(&doc); err != nil {
		return nil, nil, fmt.Errorf("encode config: %w", err)
	}
	if err := encoder.Close(); err != nil {
		return nil, nil, fmt.Errorf("close yaml encoder: %w", err)
	}
	candidateBytes := buf.Bytes()
	cfg, err := config.Parse(candidateBytes)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %v", ErrValidation, err)
	}
	return candidateBytes, cfg, nil
}

// SaveRepositories валидирует, бэкапит и атомарно записывает новые правила репозиториев.
func (s *ConfigStore) SaveRepositories(baseHash string, rules []config.RepositoryRule) (result *config.Config, err error) {
	defer func() { s.recordReload(err == nil) }()
	s.mu.Lock()
	defer s.mu.Unlock()

	current, info, err := readConfigWithInfo(s.path)
	if err != nil {
		return nil, err
	}
	if baseHash == "" || hashBytes(current) != baseHash {
		return nil, ErrConflict
	}
	candidateBytes, candidate, err := buildCandidateConfig(current, rules)
	if err != nil {
		return nil, err
	}
	if err := s.createBackupLocked(current); err != nil {
		return nil, err
	}
	if err := atomicWriteFile(s.path, candidateBytes, info.Mode().Perm()); err != nil {
		return nil, err
	}
	if s.reload != nil {
		s.reload(candidate)
	}
	return candidate, nil
}

func readConfigWithInfo(path string) ([]byte, os.FileInfo, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("read config: %w", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, nil, fmt.Errorf("stat config: %w", err)
	}
	return data, info, nil
}

func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".config-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp config: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp config: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp config: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp config: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("replace config: %w", err)
	}
	cleanup = false
	if dirHandle, err := os.Open(dir); err == nil {
		_ = dirHandle.Sync()
		_ = dirHandle.Close()
	}
	return nil
}

func (s *ConfigStore) createBackupLocked(current []byte) error {
	if err := os.MkdirAll(s.backupDir, 0o755); err != nil {
		return fmt.Errorf("create backup dir: %w", err)
	}
	now := time.Now().UTC()
	base := "config-" + now.Format("2006-01-02T15-04-05.000000000Z")
	name := base + ".yaml"
	for i := 1; ; i++ {
		if _, err := os.Stat(filepath.Join(s.backupDir, name)); errors.Is(err, os.ErrNotExist) {
			break
		}
		name = fmt.Sprintf("%s-%d.yaml", base, i)
	}
	path := filepath.Join(s.backupDir, name)
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create backup: %w", err)
	}
	if _, err := file.Write(current); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return fmt.Errorf("write backup: %w", err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return fmt.Errorf("sync backup: %w", err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return fmt.Errorf("close backup: %w", err)
	}
	if err := s.pruneBackupsLocked(); err != nil {
		s.logger.Warn("failed to prune old config backups", "err", err)
	}
	return nil
}

func (s *ConfigStore) pruneBackupsLocked() error {
	entries, err := s.listBackups()
	if err != nil {
		return err
	}
	if len(entries) <= maxBackups {
		return nil
	}
	for _, backup := range entries[maxBackups:] {
		if err := os.Remove(filepath.Join(s.backupDir, backup.Name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// ListBackups возвращает резервные копии, отсортированные от новых к старым.
func (s *ConfigStore) ListBackups() ([]BackupInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listBackups()
}

func (s *ConfigStore) listBackups() ([]BackupInfo, error) {
	entries, err := os.ReadDir(s.backupDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []BackupInfo{}, nil
		}
		return nil, fmt.Errorf("read backup dir: %w", err)
	}
	backups := make([]BackupInfo, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, "config-") || !strings.HasSuffix(name, ".yaml") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		backups = append(backups, BackupInfo{Name: name, CreatedAt: info.ModTime().UTC()})
	}
	sort.Slice(backups, func(i, j int) bool {
		if backups[i].CreatedAt.Equal(backups[j].CreatedAt) {
			return backups[i].Name > backups[j].Name
		}
		return backups[i].CreatedAt.After(backups[j].CreatedAt)
	})
	return backups, nil
}

func validBackupName(name string) bool {
	if name == "" || filepath.Base(name) != name {
		return false
	}
	if strings.ContainsAny(name, `/\`) {
		return false
	}
	return strings.HasPrefix(name, "config-") && strings.HasSuffix(name, ".yaml")
}

// RestoreBackup проверяет бэкап, сохраняет текущий файл и атомарно восстанавливает выбранный.
func (s *ConfigStore) RestoreBackup(baseHash, name string) (result *config.Config, err error) {
	defer func() { s.recordReload(err == nil) }()
	if !validBackupName(name) {
		return nil, fmt.Errorf("%w: invalid backup name %q", ErrValidation, name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	backupPath := filepath.Join(s.backupDir, name)
	backupBytes, err := os.ReadFile(backupPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: backup %q not found", ErrValidation, name)
		}
		return nil, fmt.Errorf("read backup: %w", err)
	}
	restored, err := config.Parse(backupBytes)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrValidation, err)
	}
	current, info, err := readConfigWithInfo(s.path)
	if err != nil {
		return nil, err
	}
	if baseHash == "" || hashBytes(current) != baseHash {
		return nil, ErrConflict
	}
	if err := s.createBackupLocked(current); err != nil {
		return nil, err
	}
	if err := atomicWriteFile(s.path, backupBytes, info.Mode().Perm()); err != nil {
		return nil, err
	}
	if s.reload != nil {
		s.reload(restored)
	}
	return restored, nil
}
