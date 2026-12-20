// Package history хранит модели и асинхронную запись истории вебхуков.
package history

import (
	"context"
	"errors"
	"time"
)

// ErrNotFound возвращается, когда запись истории не найдена.
var ErrNotFound = errors.New("not found")

// IsValidUUID проверяет строковый формат UUID (8-4-4-4-12 hex).
func IsValidUUID(id string) bool {
	if len(id) != 36 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
				return false
			}
		}
	}
	return true
}

const (
	OutcomeAccepted = "accepted"
	OutcomeRejected = "rejected"

	RejectReasonUnsupportedEvent = "unsupported_event"
	RejectReasonInvalidBody      = "invalid_body"
	RejectReasonInvalidSignature = "invalid_signature"
	RejectReasonInvalidPayload   = "invalid_payload"
	RejectReasonQueueUnavailable = "queue_unavailable"

	ProcessingProcessed = "processed"
	ProcessingIgnored   = "ignored"

	IgnoredReasonEmptyRepository        = "empty_repository"
	IgnoredReasonUnconfiguredRepository = "unconfigured_repository"
	IgnoredReasonDisabledRepository     = "disabled_repository"

	ResultSuccess = "success"
	ResultFailure = "failure"
	ResultError   = "error"

	// AutomergeOutcomeMerged — успешное слияние merge-коммитом.
	AutomergeOutcomeMerged = "merged"
	// AutomergeOutcomeUpToDate — в источнике нет новых коммитов.
	AutomergeOutcomeUpToDate = "up_to_date"
	// AutomergeOutcomeConflictPRCreated — создана ветка и ПР-заготовка при конфликте.
	AutomergeOutcomeConflictPRCreated = "conflict_pr_created"
	// AutomergeOutcomeConflictPRReused — переиспользована открытая ПР-заготовка.
	AutomergeOutcomeConflictPRReused = "conflict_pr_reused"
	// AutomergeOutcomeError — ошибка выполнения правила.
	AutomergeOutcomeError = "error"

	// AutomergeTriggerPush — запуск по push-событию.
	AutomergeTriggerPush = "push"
	// AutomergeTriggerManual — ручной запуск из панели.
	AutomergeTriggerManual = "manual"
)

// Delivery — запись о входящем вебхуке и результате его обработки.
type Delivery struct {
	ID               string
	ReceivedAt       time.Time
	CompletedAt      *time.Time
	HTTPStatus       int
	Outcome          string
	RejectReason     string
	EventHeader      string
	RemoteAddr       string
	RequestHeaders   map[string]string
	RequestBody      string
	Repository       string
	Organization     string
	Action           string
	PRNumber         int64
	Sender           string
	ProcessingStatus string
	IgnoredReason    string
	DurationMS       int64
}

// CheckResult — результат применимой проверки репозитория.
type CheckResult struct {
	DeliveryID  string
	Name        string
	Type        string
	Context     string
	Outcome     string
	Description string
	Error       string
	DurationMS  int64
}

// TriggerResult — результат применимого триггера репозитория.
type TriggerResult struct {
	DeliveryID  string
	Name        string
	Type        string
	Outcome     string
	JobName     string
	JobURL      string
	CommentBody string
	Error       string
	DurationMS  int64
}

// AutomergeRun — запись о выполнении правила автомерджа.
type AutomergeRun struct {
	ID                   int64
	StartedAt            time.Time
	FinishedAt           *time.Time
	Repository           string
	RuleName             string
	SourceBranch         string
	DestinationBranch    string
	SourceSHA            string
	DestinationSHABefore string
	DestinationSHAAfter  string
	Outcome              string
	ConflictBranch       string
	PRNumber             int64
	PRURL                string
	Error                string
	TriggerSource        string
	DeliveryID           string
	DurationMS           int64
}

// AutomergeRunFilter задаёт фильтры и пагинацию истории выполнений автомерджа.
type AutomergeRunFilter struct {
	Repository        string
	RuleName          string
	Outcome           string
	SourceBranch      string
	DestinationBranch string
	TriggerSource     string
	From              *time.Time
	To                *time.Time
	Page              int
	PageSize          int
}

// AutomergeRunStore — операции записи/чтения истории автомерджа.
type AutomergeRunStore interface {
	InsertAutomergeRun(ctx context.Context, run AutomergeRun) error
	GetAutomergeRun(ctx context.Context, id int64) (*AutomergeRun, error)
	ListAutomergeRuns(ctx context.Context, filter AutomergeRunFilter) ([]AutomergeRun, int64, error)
}

// Store — операции записи истории, необходимые асинхронному писателю.
type Store interface {
	InsertDelivery(ctx context.Context, d Delivery) error
	UpdateDeliveryOutcome(ctx context.Context, id string, httpStatus int, outcome, rejectReason string) error
	CompleteDelivery(ctx context.Context, id, processingStatus, ignoredReason string, durationMS int64, completedAt time.Time) error
	InsertCheckResult(ctx context.Context, r CheckResult) error
	InsertTriggerResult(ctx context.Context, r TriggerResult) error
}

// DeliveryFilter задаёт фильтры и пагинацию списка истории.
type DeliveryFilter struct {
	Organization     string
	Repository       string
	Action           string
	Outcome          string
	RejectReason     string
	ProcessingStatus string
	IgnoredReason    string
	PRNumber         *int64
	From             *time.Time
	To               *time.Time
	Page             int
	PageSize         int
}

// DeliveryDetail — запись истории с результатами проверок и триггеров.
type DeliveryDetail struct {
	Delivery
	Checks   []CheckResult
	Triggers []TriggerResult
}

// StatusCounts — количества вебхуков и событий по статусам и причинам.
type StatusCounts struct {
	Accepted         int64
	Rejected         int64
	RejectedByReason map[string]int64
	Processed        int64
	Ignored          int64
	IgnoredByReason  map[string]int64
}

// DurationStats — статистика длительности обработки в миллисекундах.
type DurationStats struct {
	HasData bool
	Count   int64
	AvgMS   float64
	P95MS   float64
	MaxMS   float64
}

// ActionCount — количество событий с указанным действием.
type ActionCount struct {
	Action string
	Count  int64
}

// RuleResultCount — количество результатов правила по исходу.
type RuleResultCount struct {
	Kind    string
	Name    string
	Type    string
	Outcome string
	Count   int64
}

// ErrorCause — причина ошибки правила.
type ErrorCause struct {
	Kind  string
	Name  string
	Type  string
	Error string
	Count int64
}

// RepoStatistics — статистика по организации/репозиторию или общие итоги.
type RepoStatistics struct {
	Organization string
	Repository   string
	Status       StatusCounts
	Duration     DurationStats
	Actions      []ActionCount
	RuleResults  []RuleResultCount
	Errors       []ErrorCause
}

// OrganizationStatistics — статистика организации с разбивкой по репозиториям.
type OrganizationStatistics struct {
	RepoStatistics
	Repositories []RepoStatistics
}

// StatisticsReport — полный отчёт статистики за период.
type StatisticsReport struct {
	From          time.Time
	To            time.Time
	Totals        RepoStatistics
	Organizations []OrganizationStatistics
}

// StatsFilter задаёт период и фильтры статистики.
type StatsFilter struct {
	Organization string
	Repository   string
	From         time.Time
	To           time.Time
}
