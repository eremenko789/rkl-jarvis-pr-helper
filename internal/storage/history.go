package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/example/gitea-jenkins-webhook/internal/history"
)

// InsertDelivery сохраняет запись о входящем вебхуке.
func (s *Store) InsertDelivery(ctx context.Context, d history.Delivery) error {
	headersJSON := []byte("{}")
	if len(d.RequestHeaders) > 0 {
		encoded, err := json.Marshal(d.RequestHeaders)
		if err != nil {
			return fmt.Errorf("marshal request headers: %w", err)
		}
		headersJSON = encoded
	}
	receivedAt := d.ReceivedAt
	if receivedAt.IsZero() {
		receivedAt = time.Now().UTC()
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO webhook_deliveries (
			id, received_at, completed_at, http_status, outcome, reject_reason,
			event_header, remote_addr, request_headers, request_body,
			repository, organization, action, pr_number, sender,
			processing_status, ignored_reason, duration_ms
		) VALUES (
			$1, $2, $3, $4, $5, $6,
			$7, $8, $9::jsonb, $10,
			$11, $12, $13, $14, $15,
			$16, $17, $18
		)`,
		d.ID, receivedAt.UTC(), d.CompletedAt, d.HTTPStatus, d.Outcome, d.RejectReason,
		d.EventHeader, d.RemoteAddr, string(headersJSON), d.RequestBody,
		d.Repository, d.Organization, d.Action, d.PRNumber, d.Sender,
		d.ProcessingStatus, d.IgnoredReason, d.DurationMS)
	if err != nil {
		return fmt.Errorf("insert delivery: %w", err)
	}
	return nil
}

// UpdateDeliveryOutcome обновляет исход и причину отказа уже сохранённой доставки.
func (s *Store) UpdateDeliveryOutcome(ctx context.Context, id string, httpStatus int, outcome, rejectReason string) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE webhook_deliveries
		SET http_status = $2, outcome = $3, reject_reason = $4
		WHERE id = $1`, id, httpStatus, outcome, rejectReason)
	if err != nil {
		return fmt.Errorf("update delivery outcome: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("delivery %s not found", id)
	}
	return nil
}

// CompleteDelivery сохраняет статус обработки, причину игнорирования и длительность.
func (s *Store) CompleteDelivery(ctx context.Context, id, processingStatus, ignoredReason string, durationMS int64, completedAt time.Time) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE webhook_deliveries
		SET processing_status = $2, ignored_reason = $3, duration_ms = $4, completed_at = $5
		WHERE id = $1`, id, processingStatus, ignoredReason, durationMS, completedAt.UTC())
	if err != nil {
		return fmt.Errorf("complete delivery: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("delivery %s not found", id)
	}
	return nil
}

// InsertCheckResult сохраняет результат проверки.
func (s *Store) InsertCheckResult(ctx context.Context, r history.CheckResult) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO webhook_check_results (delivery_id, name, type, context, outcome, description, error, duration_ms)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		r.DeliveryID, r.Name, r.Type, r.Context, r.Outcome, r.Description, r.Error, r.DurationMS)
	if err != nil {
		return fmt.Errorf("insert check result: %w", err)
	}
	return nil
}

// InsertTriggerResult сохраняет результат триггера.
func (s *Store) InsertTriggerResult(ctx context.Context, r history.TriggerResult) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO webhook_trigger_results (delivery_id, name, type, outcome, job_name, job_url, comment_body, error, duration_ms)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		r.DeliveryID, r.Name, r.Type, r.Outcome, r.JobName, r.JobURL, r.CommentBody, r.Error, r.DurationMS)
	if err != nil {
		return fmt.Errorf("insert trigger result: %w", err)
	}
	return nil
}

const deliveryColumns = `id, received_at, completed_at, http_status, outcome, reject_reason,
	event_header, remote_addr, request_headers, request_body,
	repository, organization, action, pr_number, sender,
	processing_status, ignored_reason, duration_ms`

func scanDelivery(row interface{ Scan(...any) error }) (history.Delivery, error) {
	var (
		d           history.Delivery
		completedAt *time.Time
		headersRaw  []byte
		receivedAt  time.Time
	)
	if err := row.Scan(
		&d.ID, &receivedAt, &completedAt, &d.HTTPStatus, &d.Outcome, &d.RejectReason,
		&d.EventHeader, &d.RemoteAddr, &headersRaw, &d.RequestBody,
		&d.Repository, &d.Organization, &d.Action, &d.PRNumber, &d.Sender,
		&d.ProcessingStatus, &d.IgnoredReason, &d.DurationMS,
	); err != nil {
		return d, err
	}
	d.ReceivedAt = receivedAt.UTC()
	if completedAt != nil {
		utc := completedAt.UTC()
		d.CompletedAt = &utc
	}
	if len(headersRaw) > 0 {
		if err := json.Unmarshal(headersRaw, &d.RequestHeaders); err != nil {
			d.RequestHeaders = map[string]string{}
		}
	}
	if d.RequestHeaders == nil {
		d.RequestHeaders = map[string]string{}
	}
	return d, nil
}

// ListDeliveries возвращает страницу истории с фильтрами и общее число подходящих записей.
func (s *Store) ListDeliveries(ctx context.Context, filter history.DeliveryFilter) ([]history.Delivery, int64, error) {
	page := filter.Page
	if page <= 0 {
		page = 1
	}
	pageSize := filter.PageSize
	if pageSize <= 0 {
		pageSize = 50
	}

	where := `WHERE ($1 = '' OR organization = $1)
		AND ($2 = '' OR repository = $2)
		AND ($3 = '' OR action = $3)
		AND ($4 = '' OR outcome = $4)
		AND ($5 = '' OR reject_reason = $5)
		AND ($6 = '' OR processing_status = $6)
		AND ($7 = '' OR ignored_reason = $7)
		AND ($8::bigint IS NULL OR pr_number = $8)
		AND ($9::timestamptz IS NULL OR received_at >= $9)
		AND ($10::timestamptz IS NULL OR received_at < $10)`
	args := []any{
		filter.Organization, filter.Repository, filter.Action, filter.Outcome, filter.RejectReason,
		filter.ProcessingStatus, filter.IgnoredReason, filter.PRNumber, filter.From, filter.To,
	}

	var total int64
	if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM webhook_deliveries "+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count deliveries: %w", err)
	}

	query := "SELECT " + deliveryColumns + " FROM webhook_deliveries " + where + " ORDER BY received_at DESC, id DESC LIMIT $11 OFFSET $12"
	rows, err := s.pool.Query(ctx, query, append(args, pageSize, (page-1)*pageSize)...)
	if err != nil {
		return nil, 0, fmt.Errorf("list deliveries: %w", err)
	}
	defer rows.Close()
	deliveries := make([]history.Delivery, 0)
	for rows.Next() {
		d, err := scanDelivery(rows)
		if err != nil {
			return nil, 0, fmt.Errorf("scan delivery: %w", err)
		}
		deliveries = append(deliveries, d)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate deliveries: %w", err)
	}
	return deliveries, total, nil
}

// GetDeliveryDetail возвращает запись истории с результатами проверок и триггеров.
func (s *Store) GetDeliveryDetail(ctx context.Context, id string) (*history.DeliveryDetail, error) {
	if !history.IsValidUUID(id) {
		return nil, history.ErrNotFound
	}
	row := s.pool.QueryRow(ctx, "SELECT "+deliveryColumns+" FROM webhook_deliveries WHERE id = $1", id)
	d, err := scanDelivery(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, history.ErrNotFound
		}
		return nil, fmt.Errorf("get delivery: %w", err)
	}
	detail := &history.DeliveryDetail{Delivery: d}

	checkRows, err := s.pool.Query(ctx, `
		SELECT delivery_id, name, type, context, outcome, description, error, duration_ms
		FROM webhook_check_results WHERE delivery_id = $1 ORDER BY id`, id)
	if err != nil {
		return nil, fmt.Errorf("list check results: %w", err)
	}
	for checkRows.Next() {
		var r history.CheckResult
		if err := checkRows.Scan(&r.DeliveryID, &r.Name, &r.Type, &r.Context, &r.Outcome, &r.Description, &r.Error, &r.DurationMS); err != nil {
			checkRows.Close()
			return nil, fmt.Errorf("scan check result: %w", err)
		}
		detail.Checks = append(detail.Checks, r)
	}
	if err := checkRows.Err(); err != nil {
		checkRows.Close()
		return nil, fmt.Errorf("iterate check results: %w", err)
	}
	checkRows.Close()

	triggerRows, err := s.pool.Query(ctx, `
		SELECT delivery_id, name, type, outcome, job_name, job_url, comment_body, error, duration_ms
		FROM webhook_trigger_results WHERE delivery_id = $1 ORDER BY id`, id)
	if err != nil {
		return nil, fmt.Errorf("list trigger results: %w", err)
	}
	for triggerRows.Next() {
		var r history.TriggerResult
		if err := triggerRows.Scan(&r.DeliveryID, &r.Name, &r.Type, &r.Outcome, &r.JobName, &r.JobURL, &r.CommentBody, &r.Error, &r.DurationMS); err != nil {
			triggerRows.Close()
			return nil, fmt.Errorf("scan trigger result: %w", err)
		}
		detail.Triggers = append(detail.Triggers, r)
	}
	if err := triggerRows.Err(); err != nil {
		triggerRows.Close()
		return nil, fmt.Errorf("iterate trigger results: %w", err)
	}
	triggerRows.Close()
	return detail, nil
}
