# Design

## Context

См. `proposal.md` — Why и `specs/service-metrics/spec.md` — требования. Текущее состояние, влияющее на решение:

- `go.mod`: `go 1.22.2`, единственная зависимость — `gopkg.in/yaml.v3`; CI (`.github/workflows/ci.yml`) использует Go 1.22 и собирает бинарник под `linux/386`, `linux/amd64`, `linux/arm`, `linux/arm64`.
- `internal/server/server.go`: `http.NewServeMux()` с маршрутами `GET /health` и `POST /webhook`; `handleWebhook` завершает запрос в шести точках: `400 unsupported event`, `400 failed to read body`, `401 invalid signature`, `400 invalid payload`, `503 service unavailable` и `202 Accepted`. Метрик нет, различать причины `400` по HTTP-статусу нельзя.
- `internal/processor/processor.go`: буферизованный канал `queue` ёмкостью `server.queue_size`, пул из `server.worker_pool_size` воркеров; `processEvent` либо сразу выходит при пустом или незарегистрированном репозитории, либо выполняет проверки и триггеры (их ошибки логируются внутри и не возвращаются). Длительность обработки и её исход нигде не агрегируются.
- `cmd/webhook-service/run.go`: создаёт `processor.New(cfg, jClient, gClient, logger)` и `server.New(cfg, proc, logger)`.
- В тестах `processor.New` вызывается 81 раз (включая 10 вызовов в `internal/server/server_test.go`), а внутренний `New(...)` сервера — 10 раз в `internal/server/server_test.go`; менять сигнатуры ломающим образом нежелательно.
- `internal/config/config.go`: конфигурация разбирается с `KnownFields(true)` (`config.go:240-244`), поэтому новый ключ требует добавления поля в структуру, а неизвестные ключи отклоняются автоматически. Секции верхнего уровня: `server`, `jenkins`, `gitea`, `repositories`; настроек метрик нет.
- `github.com/prometheus/client_golang` — официальная библиотека Prometheus для Go. Последняя версия с требованием `go 1.22` в `go.mod` — `v1.22.0` (`v1.23.0` требует `go 1.23.0`, `main` — `go 1.26.0`).

## Goals / Non-Goals

**Goals:**

- Всегда отдавать `GET /metrics` как OpenMetrics 1.0.0 с точным `Content-Type` из спецификации, без content negotiation и без зависимости от `Accept`.
- Один реестр метрик на процесс, общий для HTTP-сервера и процессора; изоляция от глобального реестра Prometheus (`prometheus.DefaultRegisterer`).
- Минимальный объём изменений в конструкторах за счёт variadic-опций; существующие тесты и вызовы продолжают компилироваться.
- Опциональная bearer-авторизация `/metrics` через `metrics.auth_token`: пустой токен сохраняет открытый доступ, непустой защищает эндпоинт; другие маршруты не затрагиваются.
- Ограниченная кардинальность меток и отсутствие секретов/пользовательских данных в экспозиции.
- Тестируемость формата и значений без запуска внешних сервисов.

**Non-Goals:**

- Отдельный порт или TLS для метрик, переключатель доступности `/metrics`, несколько токенов или Basic Auth, ротация токенов.
- Content negotiation, protobuf-представление OpenMetrics, exemplars, серии `_created`.
- Метрики отдельных проверок, триггеров, вызовов Gitea/Jenkins, метки с именами репозиториев или номерами PR.
- Сохранение метрик между перезапусками, сброс метрик при остановке.

## Decisions

### 1. Библиотека и способ экспозиции

Добавляется `github.com/prometheus/client_golang v1.22.0` (совместима с `go 1.22.2` проекта). Используются:
- `prometheus.NewRegistry()` — собственный реестр процесса;
- `prometheus.NewCounterVec`, `NewHistogramVec`, `NewGauge`, `NewGaugeFunc` — метрики сервиса;
- `collectors.NewGoCollector()` и `collectors.NewProcessCollector(collectors.ProcessCollectorOpts{})` — стандартные метрики;
- `github.com/prometheus/common/expfmt` — кодирование в OpenMetrics.

Обработчик `/metrics` собирает `registry.Gather()`, кодирует все семейства в `bytes.Buffer` через `expfmt.NewEncoder(&buf, expfmt.NewFormat(expfmt.TypeOpenMetrics))` и вызывает `Close()` (добавляет `# EOF\n`). Только после успешного кодирования выставляется точный `Content-Type: application/openmetrics-text; version=1.0.0; charset=utf-8` и `200 OK`. При ошибке сбора или кодирования буфер отбрасывается, пишется `500 Internal Server Error` без частичной экспозиции и ошибка логируется.

Рассмотренные альтернативы:
- **Ручная генерация текста OpenMetrics на stdlib.** Отклонена: нужно самостоятельно реализовать экранирование строк, форматирование чисел и `le`/`quantile`, гистограммы, порядок дескрипторов и правила суффиксов — высокий риск несоответствия формату при отсутствии выгоды.
- **`promhttp.HandlerFor(reg, promhttp.HandlerOpts{EnableOpenMetrics: true})`.** Отклонён по проверенным причинам: в `client_golang v1.22.0` без `Accept: application/openmetrics-text` обработчик возвращает формат Prometheus `text/plain; version=0.0.4` (`expfmt.NegotiateIncludingOpenMetrics` иначе откатывается на `FmtText`), а при выборе OpenMetrics добавляет к `Content-Type` параметр `; escaping=underscores` (`prometheus/common v0.62.0`), что расходится с точным `Content-Type` из спецификации. Реализация собственного negotiation в этап не входит.
- **Глобальный `prometheus.DefaultRegisterer`.** Отклонён: усложняет изоляцию тестов и создаёт неявное глобальное состояние; реестр создаётся в `internal/metrics.New(logger)` и передаётся явно.

Следствия официального энкодера, которые принимаются как есть:
- для счётчиков метаданные `# HELP`/`# TYPE` печатаются с именем семейства без суффикса `_total`, а сэмплы — с `_total` (требование OpenMetrics к счётчикам);
- `# HELP` печатается перед `# TYPE` (в OpenMetrics 1.0.0 порядок `TYPE, UNIT, HELP` — `SHOULD`, не `MUST`);
- строки `# UNIT` не печатаются, так как коллекторы `client_golang v1.22.0` не заполняют метаданные единицы измерения; единицы закодированы суффиксом `_seconds` в имени;
- серии `_created` не добавляются (опция `WithCreatedLines` не используется и не обязательна).

### 2. Пакет `internal/metrics` и его API

Новый пакет не импортирует `internal/server` и `internal/processor`, чтобы не создавать циклов; оба пакета импортируют `internal/metrics`.

- `New(logger *slog.Logger) *Metrics` — создаёт реестр, регистрирует Go/process коллекторы и коллекторы сервиса; при `logger == nil` используется `slog.Default()` (как в остальных конструкторах проекта).
- `Handler() http.Handler` — экспозиция OpenMetrics по решениям раздела 1; внутри используется конструктор, принимающий `prometheus.Gatherer` и логгер, что позволяет тестам подменить источник метрик и проверить обработку ошибки сбора.
- `InstrumentHTTP(next http.Handler) http.Handler` — middleware учёта HTTP-запросов.
- Методы записи метрик реализованы на указателе с проверкой `if m == nil { return }`, поэтому необязательная зависимость от метрик не требует ветвлений в вызывающем коде и не ломает существующие тесты.
- `RegisterQueue(length func() int, capacity, workers int)` — регистрирует `prometheus.NewGaugeFunc` для `webhook_service_queue_length` (читает `len(queue)` в момент сбора), а также `queue_capacity` и `workers` из конфигурации. `len` канала в Go безопасен при конкурентной записи/чтении и даёт снимок очереди без отдельного счётчика и гонок; регистрация выполняется один раз из `run.go` (или теста) после создания процессора.

Фиксированные наборы значений меток задаются экспортируемыми константами пакета (маршруты, методы, причины отказа, результаты обработки); вызывающий код не передаёт произвольные строки в метки.

### 3. Метрики HTTP-запросов

Middleware оборачивает весь `http.ServeMux`, поэтому учитываются все ответы, включая `404` и `405` от маршрутизатора, а также сами запросы `GET /metrics`.

- `route` определяется точным сопоставлением пути: `/health`, `/webhook`, `/metrics`; всё остальное — `other` (включая `/health/`, неизвестные и вложенные пути). Путь из URL не попадает в метку, что исключает неограниченный рост кардинальности.
- `method` сохраняется для `GET`, `HEAD`, `POST`, `PUT`, `PATCH`, `DELETE`, `CONNECT`, `OPTIONS`, `TRACE`; остальные значения сводятся к `other`.
- `status` — код ответа строкой; для обработчиков, не вызвавших `WriteHeader`, фиксируется `200`.
- `webhook_service_http_requests_total{method,route,status}` инкрементируется после завершения обработки запроса; `webhook_service_http_request_duration_seconds{method,route}` наблюдает `time.Since(start).Seconds()`; `webhook_service_http_requests_in_flight` увеличивается до вызова обработчика и уменьшается после. Гистограмма использует `prometheus.DefBuckets` (5 мс — 10 с): HTTP-обработчики не выполняют обработку события синхронно и отвечают быстро.
- Скрейп сам учитывается в HTTP-метриках (стандартное поведение); это отражено в сценарии монотонности и принимается.

### 4. Метрики приёма вебхуков

В `handleWebhook` перед каждым ответом фиксируется исход:

| Ветка `handleWebhook` | Ответ | Метрика |
|---|---|---|
| `X-Gitea-Event` не `pull_request` | `400 unsupported event` | `webhook_service_webhook_requests_rejected_total{reason="unsupported_event"}` |
| ошибка чтения тела | `400 failed to read body` | `...{reason="invalid_body"}` |
| неверная или отсутствующая подпись при заданном секрете | `401 invalid signature` | `...{reason="invalid_signature"}` |
| ошибка декодирования JSON | `400 invalid payload` | `...{reason="invalid_payload"}` |
| ошибка `Enqueue` (не запущен или очередь полна) | `503 service unavailable` | `...{reason="queue_unavailable"}` |
| успешная постановка в очередь | `202 Accepted` | `webhook_service_webhook_requests_accepted_total` |

Метка `reason` ограничена перечисленными константами; HTTP-статус не используется как замена, потому что три разные причины отказа имеют код `400`.

### 5. Метрики обработки событий и очереди

Обработка события выполняется в `Processor.worker` -> `processEvent`. Измерение охватывает время от момента, когда воркер взял событие, до завершения его обработки, и не включает ожидание в очереди (для ожидания есть `queue_length`).

- `processEvent` возвращает результат: `ignored` — пустое имя репозитория или репозиторий не найден в конфигурации; `processed` — событие репозитория из конфигурации дошло до выполнения проверок и триггеров (ошибки отдельных проверок/триггеров логируются, как и раньше, и не меняют результат).
- Воркер замеряет `time.Since(start)` и вызывает `ObserveEventProcessing(result, duration)`: инкремент `webhook_service_events_processed_total{result}` и наблюдение в `webhook_service_event_processing_duration_seconds{result}`.
- Для гистограммы длительности берутся buckets `0.01, 0.05, 0.1, 0.5, 1, 5, 10, 30, 60, 120, 300, 600, 1800` секунд, так как обработка может включать ожидание задачи Jenkins (`initial_delay` и `timeout` настраиваются и по умолчанию достигают минут); стандартные buckets до 10 с сложили бы почти всё в `+Inf`.
- Процессор предоставляет метод `QueueLength() int`, возвращающий `len(p.queue)`; `run.go` передаёт его в `m.RegisterQueue(proc.QueueLength, cfg.Server.QueueSize, cfg.Server.WorkerPoolSize)`, откуда регистрируются `webhook_service_queue_length`, `webhook_service_queue_capacity` и `webhook_service_workers`.

### 6. Склейка компонентов и обратная совместимость конструкторов

Сигнатуры расширяются variadic-опциями, чтобы не менять существующие вызовы и тесты:

```go
m := metrics.New(logger)
proc := processor.New(cfg, jClient, gClient, logger, processor.WithMetrics(m))
m.RegisterQueue(proc.QueueLength, cfg.Server.QueueSize, cfg.Server.WorkerPoolSize)
srv := server.New(cfg, proc, logger, server.WithMetrics(m))
```

- `processor.WithMetrics(m)` сохраняет ссылку в процессоре. Без опции метрик нет, вызовы методов записи безопасны благодаря nil-safe приёмнику.
- `server.WithMetrics(m)` передаёт реестр серверу; если опция не указана или передан `nil`, `server.New` создаёт собственный `metrics.New(logger)`, поэтому `GET /metrics` работает и в изолированных тестах сервера без дополнительной настройки.
- `server.New` регистрирует `GET /metrics` на том же `ServeMux` (через `s.handleMetrics` с проверкой опционального токена, см. раздел 8) и оборачивает `mux` в `m.InstrumentHTTP(mux)`. Отдельные вызовы обработчиков в старых тестах (`srv.handleHealth`, `srv.handleWebhook`) продолжают работать как раньше; новые тесты вызывают обработчик через `srv.server.Handler` (или `ServeMux`), чтобы проверить middleware и маршрутизацию.

### 7. Тестирование формата и метрик

- Модульные тесты `internal/metrics` проверяют точный `Content-Type`, наличие `# EOF\n`, отсутствие `\r`, наличие `# HELP`/`# TYPE` и серий ожидаемых семейств, независимость от `Accept`, нормализацию `route`/`method`, инкременты и гистограммы через публичные методы записи, поведение при ошибке сбора/кодирования (в тестах используется подменяемый gatherer/энкодер), а также отсутствие секретов в экспозиции.
- Тесты `internal/config` проверяют отсутствие секции `metrics`, пустой и непустой `metrics.auth_token`, отклонение пробелов по краям токена и неизвестного ключа в секции `metrics`.
- Тесты `internal/server` проверяют `GET /metrics` (`200`, заголовок, тело), `405` для других методов, сохранение `404` для неизвестных путей, учёт HTTP-запросов через middleware и все исходы `handleWebhook` в счётчиках accepted/rejected, а также опциональную авторизацию: отключённую и включённую, валидный `Bearer` (включая схему в другом регистре), отсутствующий/пустой/неверный токен (`401`, `WWW-Authenticate: Bearer`, тело без метрик и токена, лог без токена), независимость `/health` и `/webhook` от токена, учёт `401` в HTTP-метриках с `route="/metrics"`.
- Тесты `internal/processor` проверяют `processed`/`ignored`, наблюдение длительности и значения `queue_length`/`queue_capacity`/`workers` на реальном канале очереди (событие удерживается блокирующим клиентом, затем очередь опустошается).
- E2E-сценарий после существующих проверок запрашивает `WEBHOOK_URL/metrics`: без заголовка `Authorization` ожидается `401` с `WWW-Authenticate: Bearer`, с `Authorization: Bearer <E2E-токен>` — `200`, OpenMetrics `Content-Type`, `# EOF`, наличие `webhook_service_events_processed_total` и `go_goroutines`; отдельно проверяется, что секрет вебхука и токен метрик не встречаются в теле успешного ответа.

### 8. Опциональная авторизация `/metrics`

**Конфигурация.** Добавляется необязательная секция верхнего уровня `metrics` с одним полем `auth_token`:

```yaml
metrics:
  auth_token: ""  # пусто — /metrics доступен без авторизации
```

- Структура `MetricsConfig{AuthToken string}` и поле `Config.Metrics MetricsConfig`; неизвестные ключи в `metrics` отклоняются существующим строгим разбором (`KnownFields(true)`).
- Отсутствие секции или пустой `auth_token` — авторизация отключена, существующие конфигурации валидны без изменений.
- Непустой `auth_token` включается как есть, без нормализации; значение с пробелами в начале или конце отклоняется валидацией (`metrics.auth_token must not contain leading or trailing whitespace`), чтобы исключить молчаливую ошибку со «скрытыми» пробелами.
- Выбран bearer-токен (`Authorization: Bearer <token>`), потому что это одна строка секрета и Prometheus поддерживает её штатно в `scrape_config` (`authorization: {type: Bearer, credentials: <token>}`). Альтернативы: `server.metrics_token` внутри `server` — отклонена, так как настройки метрик образуют самостоятельную секцию и могут расширяться; Basic Auth с парой логин/пароль — избыточен для одного сервисного токена; отдельный порт/TLS — вне области.

**Проверка запроса.** Авторизация выполняется в `internal/server` в `handleMetrics` до делегирования `metrics.Handler()`, поэтому пакет `internal/metrics` отвечает только за формат:

- токен не задан — запрос сразу передаётся обработчику метрик;
- токен задан — разбирается заголовок `Authorization`: схема `Bearer` сравнивается без учёта регистра (RFC 7235), после схемы допускается один пробел, значение токена непустое; сравнение с ожидаемым значением через `crypto/subtle.ConstantTimeCompare` (защита от timing-атак);
- при отсутствии заголовка, неверной схеме или несовпадении — `401 Unauthorized`, заголовок `WWW-Authenticate: Bearer`, тело `unauthorized` без метрик; предупреждение пишется в лог без значения заголовка и токена;
- при успехе — делегирование `metrics.Handler()`; заголовок `Authorization` в логах не фигурирует (в `handleWebhook` логируются заголовки только для `POST /webhook`, обработчик `/metrics` их не логирует);
- проверка применяется только к `/metrics`; `/health` и `/webhook` работают как раньше (у вебхука своя HMAC-подпись);
- middleware оборачивает `ServeMux`, поэтому отклонённые запросы учитываются в HTTP-метриках как `route="/metrics", status="401"`.

## Risks / Trade-offs

- [Новая транзитивная зависимость: `client_golang` тянет `prometheus/common`, `client_model`, `procfs`, `protobuf`, `x/sys` и др.] → версия зафиксирована `v1.22.0` под Go 1.22; сборка под все цели CI (`linux/386`, `amd64`, `arm`, `arm64`) проверяется в задачах; при обновлении Go-версии зависимость можно поднять.
- [`/metrics` по умолчанию доступен без авторизации на том же `listen_addr`, что и вебхуки (по умолчанию `:8080`)] → оператор включает `metrics.auth_token` для защиты; метки и тело не содержат секретов, токенов и пользовательских данных; доступ также рекомендуется ограничивать сетевой политикой/обратным прокси.
- [Bearer-токен передаётся по HTTP, если сервис не за TLS; токен хранится в YAML-файле конфигурации] → использовать TLS на обратном прокси и ограничить права на файл конфигурации; один токен без ротации — сознательное упрощение этапа; при компрометации токен меняется правкой конфигурации и перезапуском.
- [Разный ответ при отключённой и включённой авторизации (200 против 401) позволяет определить, включена ли защита] → это неизбежное свойство опциональной авторизации и не раскрывает секретов; при необходимости защиты от перебора добавить rate limiting и несколько токенов отдельным изменением.
- [Скрейп влияет на собственные HTTP-метрики: каждый `GET /metrics` увеличивает `http_requests_total` и наблюдается в гистограмме] → принято и отражено в спецификации; при необходимости позже можно исключить маршрут `/metrics` из middleware.
- [Строки `# UNIT` и `_created` не выводятся] → формат остаётся валидным OpenMetrics 1.0.0 (это `SHOULD`, а не `MUST`); единицы видны в именах (`_seconds`). При требовании строгого `UNIT` можно добавить кастомную обёртку DTO или перейти на версию библиотеки с поддержкой unit.
- [Метрики процесса (`process_*`) отсутствуют на macOS/других ОС без procfs] → это документированное поведение `ProcessCollector`; спецификация требует `process_*` только на Linux и Windows, тесты проверяют их условно по `runtime.GOOS`, а E2E выполняется в Linux-контейнере.
- [Значение `webhook_service_queue_length` через `len(chan)` — приблизительный снимок при конкурентной обработке] → для мониторинга достаточно; гонок нет, точность на уровне момента сбора.
- [Гистограмма длительности обработки смешивает быстрые `ignored` и долгие `processed` события] → разделена меткой `result`; buckets покрывают от 10 мс до 30 минут, более долгие значения попадают в `+Inf`.

## Migration Plan

1. Выпустить новую версию бинарника; существующие конфигурации без секции `metrics` остаются валидными, `/metrics` доступен без авторизации сразу. Чтобы включить авторизацию, задать `metrics.auth_token` и перезапустить сервис.
2. Настроить скрейп Prometheus/совместимого сборщика на `GET http://<host>:<port>/metrics` (ожидается `Content-Type: application/openmetrics-text; version=1.0.0; charset=utf-8`); при заданном токене добавить в задание скрейпа `authorization: {type: Bearer, credentials: <token>}`.
3. Откат — вернуть предыдущую версию бинарника и при необходимости удалить секцию `metrics`; внешние контракты `/health`, `/webhook` не затронуты, данные для миграции отсутствуют.
