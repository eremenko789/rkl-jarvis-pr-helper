# Proposal

## Why

У сервиса нет эксплуатационных метрик: состояние очереди, число обработанных событий, длительность обработки и исходы HTTP-запросов видны только в логах, поэтому нельзя построить базовый мониторинг и алерты. Нужен стандартный эндпоинт `/metrics` в формате OpenMetrics с метриками базового уровня.

## What Changes

- Добавляется `GET /metrics`, возвращающий метрики в текстовом формате OpenMetrics 1.0.0: `Content-Type: application/openmetrics-text; version=1.0.0; charset=utf-8`, тело завершается строкой `# EOF`. Формат отдаётся всегда, независимо от заголовка `Accept`.
- Добавляется опциональная авторизация `/metrics` по bearer-токену через необязательную секцию конфигурации `metrics.auth_token`: пустое или отсутствующее значение оставляет эндпоинт открытым, непустое требует `Authorization: Bearer <token>` и при отсутствии или несовпадении возвращает `401 Unauthorized` с `WWW-Authenticate: Bearer`. Токен сравнивается за постоянное время, не логируется и не попадает в ответ; на `/health` и `/webhook` авторизация не распространяется.
- Экспортируются базовые метрики:
  - HTTP-запросы: `webhook_service_http_requests_total{method,route,status}`, `webhook_service_http_request_duration_seconds{method,route}`, `webhook_service_http_requests_in_flight`.
  - Приём вебхуков: `webhook_service_webhook_requests_accepted_total`, `webhook_service_webhook_requests_rejected_total{reason}` с фиксированным набором причин отказа.
  - Обработка событий и очередь: `webhook_service_events_processed_total{result}`, `webhook_service_event_processing_duration_seconds{result}`, `webhook_service_queue_length`, `webhook_service_queue_capacity`, `webhook_service_workers`.
  - Стандартные метрики среды выполнения Go и процесса (`go_*`, `process_*`).
- Значения меток ограничены фиксированными наборами: `route` — `/health`, `/webhook`, `/metrics`, `other`; `method` — стандартные HTTP-методы, `other`; `reason` и `result` — перечисленные в спецификации значения. Произвольные пути и методы, имена репозиториев, номера PR, URL, имена задач и секреты в метки и экспозицию не попадают.
- Маршрутизация HTTP-сервера расширяется: `GET /metrics` добавляется к `/health` и `/webhook`; для остальных путей сохраняется `404`, для неподдерживаемого метода — `405`.
- Обновляются тесты, E2E-сценарий и документация; в `go.mod` добавляется зависимость `github.com/prometheus/client_golang` версии, совместимой с Go 1.27.5.

Вне области: инструментирование отдельных проверок, триггеров и внешних вызовов Gitea и Jenkins, остальные настройки `/metrics` через конфигурацию (отдельный порт, TLS, переключатель доступности, несколько токенов или Basic Auth), content negotiation и protobuf-формат OpenMetrics, сохранение метрик между перезапусками.

## Capabilities

### New Capabilities

- `service-metrics`: контракт эндпоинта `/metrics` (метод, тип содержимого, формат OpenMetrics 1.0.0 и завершающая строка `# EOF`), опциональная bearer-авторизация, состав метрик базового уровня, их типы, метки, семантика, ограничения кардинальности и отсутствие секретов в экспозиции.

### Modified Capabilities

- `webhook-http-api`: маршрутизация HTTP-запросов — в перечень зарегистрированных маршрутов и методов добавляется `GET /metrics`.
- `configuration`: новая необязательная секция `metrics` с полем `auth_token` и её валидация.

## Impact

- `internal/metrics` (новый пакет) — реестр метрик, коллекторы, HTTP-middleware и обработчик экспозиции OpenMetrics.
- `internal/config/config.go` — структура `MetricsConfig` и поле `Config.Metrics`, валидация `metrics.auth_token`; `internal/config/config_test.go`.
- `internal/server/server.go` — маршрут `GET /metrics`, проверка опционального bearer-токена, оборачивание HTTP-обработчиков middleware метрик, учёт исходов приёма вебхуков; `internal/server/server_test.go`.
- `internal/processor/processor.go` — учёт результатов и длительности обработки событий, регистрация метрик очереди и пула воркеров; тесты процессора.
- `cmd/webhook-service/run.go` — создание общего экземпляра метрик и передача его в процессор и сервер.
- `go.mod`, `go.sum` — зависимость `github.com/prometheus/client_golang` (и используемые из неё `github.com/prometheus/common`, `github.com/prometheus/client_model`).
- `config.example.yaml`, `docs/configuration.md` — пример и описание необязательной секции `metrics.auth_token`.
- `e2e/e2e_test.go`, `e2e/config/webhook.template.yaml`, `e2e/support_test.go`, `docs/test/e2e.md`, `docs/architecture.md`, `docs/README.md`, `README.md` — проверка эндпоинта и авторизации в E2E, навигация и описание пакета без дублирования требований из `openspec/`.
- Конфигурация меняется только добавлением необязательной секции `metrics.auth_token`; существующие конфигурации без неё остаются валидными, существующие маршруты и их ответы не меняются.
