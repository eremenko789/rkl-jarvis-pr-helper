# Tasks

## 1. Конфигурация авторизации метрик

- [x] 1.1 Добавить тесты в `internal/config/config_test.go`: отсутствие секции `metrics` и пустой `metrics.auth_token` валидны (авторизация отключена), непустой `auth_token` сохраняется как есть, неизвестный ключ в `metrics` отклоняется строгим разбором, `auth_token` с пробелами в начале или конце отклоняется валидацией. Запустить `go test ./internal/config` и убедиться, что новые тесты падают.
- [x] 1.2 В `internal/config/config.go` добавить `MetricsConfig{AuthToken string}` с yaml-ключом `metrics`, поле `Metrics` в `Config` и проверку пробелов по краям в `Validate`. Обновить `config.example.yaml` (секция `metrics.auth_token`) и `docs/configuration.md` (секция `metrics`, пустое значение отключает авторизацию, непустое включает Bearer, пробелы по краям — ошибка). Проверка: `go test ./internal/config` проходит, конфигурация из `config.example.yaml` загружается.

## 2. Зависимость и пакет `internal/metrics`

- [x] 2.1 Добавить в `go.mod` зависимость `github.com/prometheus/client_golang v1.22.0` (плюс прямо используемые `github.com/prometheus/common` и `github.com/prometheus/client_model`) и выполнить `go mod tidy`. Проверка: `go mod tidy` не вносит изменений, `go build ./...` проходит на Go 1.27.5.
- [x] 2.2 Написать тесты экспозиции в `internal/metrics/metrics_test.go`: точный `Content-Type: application/openmetrics-text; version=1.0.0; charset=utf-8`, тело заканчивается `# EOF\n`, нет `\r`, `# HELP` и `# TYPE` для каждого семейства, счётчики с `_total`, гистограммы с `_seconds`/`_bucket`/`_count`/`_sum`, наличие `go_goroutines` и `go_memstats_alloc_bytes`, условная проверка `process_*` по `runtime.GOOS`, независимость от `Accept`, `500` без частичной экспозиции при ошибке сбора или кодирования, неубывание счётчиков при повторном сборе. Запустить `go test ./internal/metrics` и убедиться, что тесты падают до реализации.
- [x] 2.3 Реализовать `internal/metrics`: `New(logger *slog.Logger)` с изолированным `prometheus.NewRegistry()`, `collectors.NewGoCollector()`, `collectors.NewProcessCollector(...)`, коллекторы `webhook_service_*` с фиксированными наборами меток, nil-safe методы записи, `RegisterQueue`, `Handler()` с буферизованным кодированием через `expfmt.NewEncoder` и `Close()`. Проверка: `go test ./internal/metrics` проходит.
- [x] 2.4 Написать тесты middleware `InstrumentHTTP`: инкремент `webhook_service_http_requests_total{method,route,status}`, наблюдение `webhook_service_http_request_duration_seconds{method,route}`, gauge `webhook_service_http_requests_in_flight`, нормализация `route` (`/health`, `/webhook`, `/metrics`, `other` для `/unknown` и `/health/`), `method` (стандартные методы и `other`), статус `200` по умолчанию, возврат `in_flight` к прежнему значению. Убедиться, что тесты падают.
- [x] 2.5 Реализовать middleware `InstrumentHTTP` и нормализацию меток в `internal/metrics`. Проверка: `go test ./internal/metrics` проходит.

## 3. HTTP-сервер: маршрут `/metrics`, авторизация и учёт вебхуков

- [x] 3.1 Добавить тесты `internal/server/server_test.go` на маршрутизацию и HTTP-метрики: `GET /metrics` через `srv.server.Handler` возвращает `200`, точный `Content-Type` и тело с `# EOF`, `POST /metrics` — `405`, неизвестный путь — `404`; запросы через `Handler` учитываются в `webhook_service_http_requests_total` и гистограмме, неизвестный путь даёт `route="other"`. Убедиться, что новые тесты падают.
- [x] 3.2 В `internal/server/server.go` добавить `Option` и `WithMetrics`, регистрацию `GET /metrics` через `handleMetrics`, оборачивание `mux` в `metrics.InstrumentHTTP`, создание `metrics.New(logger)` при отсутствии опции. Проверка: `go test ./internal/server` проходит, прежние тесты маршрутизации не изменили ожиданий.
- [x] 3.3 Добавить тесты авторизации `/metrics` в `internal/server/server_test.go`: при пустом `metrics.auth_token` запрос без заголовка возвращает `200`; при непустом токене валидный `Authorization: Bearer <token>` (включая схему в другом регистре) возвращает `200` с экспозицией; отсутствующий, пустой, с неверной схемой или несовпадающим значением заголовок возвращает `401` с `WWW-Authenticate: Bearer`, телом без метрик и без токена; токен не попадает в лог; `GET /health` и `POST /webhook` без `Authorization` работают как раньше; запрос с `401` учитывается в `webhook_service_http_requests_total` с `route="/metrics"`, `status="401"`. Убедиться, что тесты падают.
- [x] 3.4 Реализовать в `internal/server/server.go` проверку `cfg.Metrics.AuthToken` в `handleMetrics`: сравнение через `crypto/subtle.ConstantTimeCompare`, разбор схемы `Bearer` без учёта регистра, `401` с `WWW-Authenticate: Bearer` и логирование предупреждения без токена, делегирование `metrics.Handler()` при успехе или отключённой авторизации. Проверка: `go test ./internal/server` проходит.
- [x] 3.5 Добавить тесты счётчиков приёма вебхуков в `internal/server/server_test.go`: `accepted` при `202`; `rejected{reason}` для `unsupported_event`, `invalid_body`, `invalid_signature`, `invalid_payload`, `queue_unavailable`; в каждом случае увеличивается только ожидаемая серия. Убедиться, что тесты падают.
- [x] 3.6 Инструментировать `handleWebhook` вызовами `RecordWebhookAccepted` и `RecordWebhookRejected` с константами причин перед каждым ответом. Проверка: `go test ./internal/server` проходит.

## 4. Процессор: события и очередь

- [x] 4.1 Добавить тесты `internal/processor/metrics_test.go`: `processed` для репозитория из конфигурации, `ignored` для пустого и незарегистрированного репозитория без обращений к Gitea и Jenkins, наблюдение `webhook_service_event_processing_duration_seconds{result}`, значения `webhook_service_queue_length`, `webhook_service_queue_capacity` и `webhook_service_workers` через `Metrics.RegisterQueue(proc.QueueLength, ...)` (событие удерживается блокирующим клиентом, затем очередь опустошается), отсутствие паники при `processor.New` без опции метрик. Убедиться, что тесты падают.
- [x] 4.2 В `internal/processor/processor.go` добавить `Option` и `WithMetrics`, возврат результата `processed`/`ignored` из `processEvent`, замер длительности в воркере и вызов `ObserveEventProcessing`, метод `QueueLength() int`. Проверка: `go test ./internal/processor` проходит, существующие тесты не требуют изменений.

## 5. Склейка в `cmd/webhook-service/run.go`

- [x] 5.1 В `cmd/webhook-service/run.go` создать `m := metrics.New(logger)`, передать его в `processor.New` и `server.New` через `WithMetrics` и вызвать `m.RegisterQueue(proc.QueueLength, cfg.Server.QueueSize, cfg.Server.WorkerPoolSize)`. Проверка: `go build ./...`, `go test ./cmd/webhook-service`, при запуске `run` с тестовой конфигурацией `GET /health` и `GET /metrics` отвечают `200` с ожидаемым форматом (при заданном `metrics.auth_token` — только с валидным Bearer-токеном).
- [x] 5.2 Проверить кросс-компиляцию под матрицу CI: `GOOS=linux GOARCH=386`, `amd64`, `arm`, `arm64` для `./cmd/webhook-service` собираются без ошибок.

## 6. E2E и документация

- [x] 6.1 Добавить `metrics.auth_token` в `e2e/config/webhook.template.yaml` (например, `e2e-metrics-token`) и значение по умолчанию для `E2E_METRICS_TOKEN` в `e2e/support_test.go`. В `e2e/e2e_test.go` проверить: `GET WEBHOOK_URL/metrics` без заголовка возвращает `401` с `WWW-Authenticate: Bearer`, с `Authorization: Bearer <E2E_METRICS_TOKEN>` — `200`, OpenMetrics `Content-Type`, `# EOF`, `webhook_service_events_processed_total`, `go_goroutines`; тело не содержит `E2E_WEBHOOK_SECRET` и `E2E_METRICS_TOKEN`. Обновить `docs/test/e2e.md` (доступ к `/metrics`, переменная `E2E_METRICS_TOKEN`, сценарий). Проверка: `make e2e` (требуется Docker).
- [x] 6.2 Обновить `docs/architecture.md` (пакет `internal/metrics` и экспорт метрик), `docs/README.md` (строка спецификации `service-metrics`), `README.md` (краткое упоминание `GET /metrics` и опциональной авторизации со ссылкой на спецификацию). Проверка: ссылки существуют, требования в `docs/` не дублируются.
- [x] 6.3 Выполнить финальную проверку: `go test ./...`, `make lint`, `make ci`; убедиться, что `openspec validate add-metrics-endpoint --strict` проходит и артефакты изменения согласованы.

## Workflow follow-up

- После реализации, проверки и ревью архивировать изменение (`openspec archive add-metrics-endpoint`) и синхронизировать дельты с основными спецификациями.
