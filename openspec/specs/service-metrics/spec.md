# service-metrics Specification

## Purpose

Контракт HTTP-эндпоинта `/metrics`: экспозиция метрик работы сервиса в текстовом формате OpenMetrics 1.0.0, опциональная bearer-авторизация, состав и семантика метрик базового уровня, ограничения меток и защита чувствительных данных.

## Requirements

### Requirement: Эндпоинт экспорта метрик
Сервис SHALL предоставлять эндпоинт `GET /metrics`, возвращающий `200 OK` с телом в текстовом формате OpenMetrics 1.0.0 и заголовком `Content-Type: application/openmetrics-text; version=1.0.0; charset=utf-8`. Формат ответа SHALL NOT зависеть от заголовка `Accept` и SHALL NOT требовать секрета вебхука или обращения к Gitea и Jenkins.

#### Scenario: Успешный запрос
- **WHEN** выполнен `GET /metrics` с валидным токеном, если задан `metrics.auth_token`, или без заголовка `Authorization`, если токен не задан
- **THEN** возвращается `200 OK`
- **AND** заголовок `Content-Type` равен `application/openmetrics-text; version=1.0.0; charset=utf-8`
- **AND** тело является корректной экспозицией OpenMetrics с переводами строк LF без символов CR
- **AND** тело заканчивается строкой `# EOF\n`

#### Scenario: Игнорирование заголовка Accept
- **WHEN** `GET /metrics` выполнен без заголовка `Accept` или с `Accept`, не содержащим `application/openmetrics-text` (например, `text/plain`)
- **THEN** возвращается тот же `Content-Type` и формат OpenMetrics 1.0.0

#### Scenario: Независимость от внешних систем
- **WHEN** Jenkins или Gitea недоступны или не отвечают
- **THEN** `GET /metrics` всё равно возвращает `200 OK` с метриками
- **AND** запрос не инициирует обращений к Jenkins и Gitea
### Requirement: Опциональная авторизация эндпоинта метрик
При непустом `metrics.auth_token` запрос `GET /metrics` SHALL требовать заголовок `Authorization: Bearer <token>`; при пустом или отсутствующем `metrics.auth_token` авторизация SHALL быть отключена. Токен SHALL сравниваться за постоянное время, SHALL NOT логироваться и SHALL NOT попадать в ответ. Авторизация SHALL распространяться только на `/metrics`.

#### Scenario: Авторизация отключена
- **WHEN** `metrics.auth_token` отсутствует или пуст и выполнен `GET /metrics` без заголовка `Authorization`
- **THEN** возвращается `200 OK` с экспозицией OpenMetrics

#### Scenario: Валидный токен
- **WHEN** `metrics.auth_token` непуст и запрос содержит `Authorization: Bearer <token>` с совпадающим значением токена
- **THEN** возвращается `200 OK` с экспозицией OpenMetrics

#### Scenario: Отсутствующий или неверный токен
- **WHEN** `metrics.auth_token` непуст, а заголовок `Authorization` отсутствует, пуст, не содержит схему `Bearer` или значение токена не совпадает
- **THEN** возвращается `401 Unauthorized`
- **AND** заголовок ответа `WWW-Authenticate` содержит `Bearer`
- **AND** тело ответа не содержит метрик и значения токена
- **AND** значение токена не записывается в лог

#### Scenario: Другие маршруты без авторизации
- **WHEN** `metrics.auth_token` непуст и выполняются запросы `GET /health` и `POST /webhook` без заголовка `Authorization`
- **THEN** они обрабатываются как обычно и не требуют токена
### Requirement: Ошибка сбора метрик
При ошибке сбора или кодирования метрик сервис SHALL возвращать `500 Internal Server Error` и SHALL NOT отдавать частичную или невалидную экспозицию.

#### Scenario: Ошибка сбора или кодирования
- **WHEN** сбор или кодирование метрик завершился ошибкой
- **THEN** возвращается `500 Internal Server Error`
- **AND** тело ответа не содержит частичной экспозиции OpenMetrics
- **AND** ошибка записывается в лог
### Requirement: Метаданные и именование метрик
Каждое семейство метрик SHALL иметь строку `# HELP` с непустым описанием и строку `# TYPE` с типом. Имена семейств SHALL быть в snake_case; метрики сервиса SHALL иметь префикс `webhook_service_`; счётчики метрик сервиса — суффикс `_total`, гистограммы — суффикс `_seconds` и серии `_bucket`, `_count` и `_sum`.

#### Scenario: Дескрипторы семейств
- **WHEN** получена экспозиция `/metrics`
- **THEN** для каждого семейства метрик присутствуют строки `# HELP` с непустым описанием и `# TYPE` с типом
- **AND** метрики сервиса имеют типы `counter` для счётчиков, `histogram` для гистограмм и `gauge` для gauge-метрик

#### Scenario: Имена счётчиков и гистограмм
- **WHEN** в экспозиции присутствует счётчик метрик сервиса
- **THEN** его серии заканчиваются на `_total`
- **AND** гистограмма метрик сервиса имеет имя с суффиксом `_seconds` и серии с суффиксами `_bucket`, `_count` и `_sum`
### Requirement: Монотонность и сброс счётчиков
Значения счётчиков SHALL быть неотрицательными, начинаться с нуля при запуске процесса и монотонно не убывать до его завершения. Сбор метрик SHALL NOT сбрасывать счётчики и SHALL возвращать снимок значений на момент запроса.

#### Scenario: Повторный сбор
- **WHEN** выполняются два последовательных запроса `GET /metrics`
- **THEN** значения каждого счётчика во втором ответе не меньше значений в первом
- **AND** сбор не сбрасывает накопленные значения

#### Scenario: Перезапуск процесса
- **WHEN** процесс сервиса перезапущен
- **THEN** счётчики снова начинаются с нуля и не восстанавливаются из сохранённого состояния
### Requirement: Метрики HTTP-запросов
Сервис SHALL экспортировать `webhook_service_http_requests_total{method,route,status}`, `webhook_service_http_request_duration_seconds{method,route}` и `webhook_service_http_requests_in_flight` для HTTP-запросов. Метка `route` SHALL принимать только значения `/health`, `/webhook`, `/metrics`, `other`; `method` — стандартный HTTP-метод или `other`; `status` — код ответа.

#### Scenario: Учёт завершённого запроса
- **WHEN** обработан HTTP-запрос, например `GET /health`
- **THEN** счётчик `webhook_service_http_requests_total` увеличивается на 1 с метками `method="GET"`, `route="/health"`, `status="200"`
- **AND** длительность запроса учитывается в `webhook_service_http_request_duration_seconds` с метками `method="GET"`, `route="/health"`

#### Scenario: Запросы в обработке
- **WHEN** HTTP-запрос обрабатывается в момент сбора метрик
- **THEN** `webhook_service_http_requests_in_flight` отражает число обрабатываемых запросов
- **AND** после завершения запроса значение возвращается к прежнему

#### Scenario: Неизвестный путь или нестандартный метод
- **WHEN** запрос направлен на незарегистрированный путь или использует нестандартный HTTP-метод
- **THEN** метка `route` равна `other` или метка `method` равна `other`
- **AND** число серий метрик не растёт с разнообразием путей и методов
### Requirement: Метрики приёма вебхуков
Сервис SHALL экспортировать счётчики `webhook_service_webhook_requests_accepted_total` и `webhook_service_webhook_requests_rejected_total{reason}`. Значение `reason` SHALL быть одним из `unsupported_event`, `invalid_body`, `invalid_signature`, `invalid_payload`, `queue_unavailable`.

#### Scenario: Успешный приём
- **WHEN** `POST /webhook` завершился ответом `202 Accepted` и событие поставлено в очередь
- **THEN** `webhook_service_webhook_requests_accepted_total` увеличивается на 1

#### Scenario: Отказ в приёме
- **WHEN** `POST /webhook` завершился ошибкой: неподдерживаемое событие, ошибка чтения тела, неверная подпись, некорректный JSON или недоступная очередь
- **THEN** `webhook_service_webhook_requests_rejected_total` увеличивается на 1 с соответствующим `reason`: `unsupported_event`, `invalid_body`, `invalid_signature`, `invalid_payload` или `queue_unavailable`
- **AND** счётчик принятых и счётчики других причин не увеличиваются
### Requirement: Метрики обработки событий
Сервис SHALL экспортировать счётчик `webhook_service_events_processed_total{result}` и гистограмму `webhook_service_event_processing_duration_seconds{result}`. Значение `result` SHALL быть `processed` для события репозитория из конфигурации и `ignored` для события с пустым или незарегистрированным репозиторием.

#### Scenario: Обработанное событие
- **WHEN** воркер завершил обработку события репозитория из конфигурации
- **THEN** `webhook_service_events_processed_total` с `result="processed"` увеличивается на 1
- **AND** длительность обработки учитывается в `webhook_service_event_processing_duration_seconds` с `result="processed"`

#### Scenario: Проигнорированное событие
- **WHEN** событие не содержит имя репозитория или репозиторий отсутствует в конфигурации
- **THEN** счётчик и гистограмма увеличиваются с `result="ignored"`
- **AND** обращения к Gitea и Jenkins не выполняются
### Requirement: Метрики очереди и пула воркеров
Сервис SHALL экспортировать gauge `webhook_service_queue_length` (текущее число событий в очереди), `webhook_service_queue_capacity` (значение `server.queue_size`) и `webhook_service_workers` (значение `server.worker_pool_size`).

#### Scenario: Состояние очереди
- **WHEN** события находятся в очереди в момент сбора метрик
- **THEN** `webhook_service_queue_length` равен их числу
- **AND** после обработки всех событий значение равно 0

#### Scenario: Настройки пула и очереди
- **WHEN** сервис запущен с `server.worker_pool_size` и `server.queue_size`
- **THEN** `webhook_service_workers` равен `server.worker_pool_size`
- **AND** `webhook_service_queue_capacity` равен `server.queue_size`
### Requirement: Метрики среды выполнения и процесса
Сервис SHALL экспортировать стандартные метрики среды выполнения Go (`go_*`), включая число горутин, статистику памяти и GC. На операционных системах с поддержкой метрик процесса (Linux, Windows) сервис SHALL также экспортировать метрики процесса (`process_*`): CPU, память, открытые дескрипторы и время запуска.

#### Scenario: Наличие стандартных метрик
- **WHEN** получена экспозиция `/metrics`
- **THEN** в ней присутствуют семейства `go_goroutines` и `go_memstats_alloc_bytes`
- **AND** на Linux и Windows присутствует хотя бы одно семейство с префиксом `process_`
### Requirement: Ограничение кардинальности и защита данных
Метки метрик SHALL NOT содержать значения вне фиксированных наборов: имена репозиториев, номера и названия pull request, URL, имена задач Jenkins, значения заголовков и параметров запроса. Экспозиция SHALL NOT содержать секрет вебхука, токены Gitea и Jenkins и иные учётные данные.

#### Scenario: Произвольные данные запроса
- **WHEN** запрос содержит произвольный путь, метод, заголовок или тело с чувствительными данными
- **THEN** они не появляются в именах и значениях меток экспозиции

#### Scenario: Секреты конфигурации
- **WHEN** в конфигурации заданы `server.webhook_secret`, `gitea.token`, `jenkins.api_token` и `metrics.auth_token`
- **THEN** ни одно из этих значений не встречается в теле ответа `GET /metrics`
- **AND** значения секретов не записываются в лог при обработке запросов к `/metrics`
### Requirement: Метрики истории, перезагрузки правил и синхронизации каталога
Сервис SHALL экспортировать счётчик `webhook_service_history_writes_total{stage,result}` (`stage`: `webhook`, `processing`; `result`: `recorded`, `failed`, `dropped`), счётчик `webhook_service_config_reloads_total{result}` (`result`: `success`, `failure`), счётчик `webhook_service_gitea_sync_total{result}` (`result`: `success`, `failure`) и гистограмму `webhook_service_gitea_sync_duration_seconds` длительности синхронизации каталога. Значения меток SHALL быть только из перечисленных наборов.

#### Scenario: Запись истории
- **WHEN** запись истории вебхука или результата обработки успешно сохранена, отклонена из-за ошибки БД или отброшена при переполнении очереди
- **THEN** `webhook_service_history_writes_total` увеличивается с соответствующими `stage` и `result` — `recorded`, `failed` или `dropped`

#### Scenario: Перезагрузка правил
- **WHEN** применение или откат правил репозиториев завершились успехом либо отклонены ошибкой валидации, конфликта или записи
- **THEN** `webhook_service_config_reloads_total` увеличивается с `result="success"` или `result="failure"`

#### Scenario: Синхронизация каталога
- **WHEN** синхронизация каталога Gitea завершилась успехом или ошибкой
- **THEN** `webhook_service_gitea_sync_total` увеличивается с `result="success"` или `result="failure"`
- **AND** длительность попытки наблюдается в `webhook_service_gitea_sync_duration_seconds`

#### Scenario: Отсутствие произвольных значений в метках
- **WHEN** в истории, конфигурации или синхронизации участвуют имена репозиториев, организаций, правила, тексты ошибок, токены и секреты
- **THEN** они не появляются в именах и значениях меток новых метрик и в экспозиции `/metrics`
### Requirement: Исключение запросов панели из HTTP-метрик вебхуков
Запросы к слушателю панели администрирования SHALL NOT учитываться в `webhook_service_http_requests_total`, `webhook_service_http_request_duration_seconds` и `webhook_service_http_requests_in_flight`; эти метрики SHALL отражать только запросы основного HTTP-сервера.

#### Scenario: Запрос к странице панели
- **WHEN** выполнен запрос к любому маршруту слушателя панели, успешный или отклонённый
- **THEN** значения `webhook_service_http_requests_total`, `webhook_service_http_request_duration_seconds` и `webhook_service_http_requests_in_flight` не изменяются из-за этого запроса
### Requirement: Метрики автомерджа и bare-зеркал
Сервис SHALL экспортировать счётчик `webhook_service_automerge_runs_total{result}`, гистограмму `webhook_service_automerge_run_duration_seconds{result}` и gauge `webhook_service_mirror_disk_usage_bytes` (суммарный размер bare-зеркал). `result` SHALL быть одним из `merged`, `up_to_date`, `conflict_pr_created`, `conflict_pr_reused`, `error`. Метки SHALL NOT содержать имена репозиториев, веток, правил, ПР, ошибки, токены и иные переменные данные.

#### Scenario: Успешное слияние
- **WHEN** выполнение правила автомерджа завершилось слиянием веток
- **THEN** счётчик `webhook_service_automerge_runs_total` с `result="merged"` увеличивается на 1
- **AND** длительность выполнения учитывается в `webhook_service_automerge_run_duration_seconds` с `result="merged"`

#### Scenario: Конфликт и ошибка
- **WHEN** выполнение правила создало или переиспользовало ПР-заготовку либо завершилось ошибкой
- **THEN** счётчик и гистограмма учитывают выполнение с соответствующим значением `result`: `conflict_pr_created`, `conflict_pr_reused` или `error`
- **AND** метки не содержат имён репозиториев, веток, правил и текста ошибки

#### Scenario: Актуальное состояние веток
- **WHEN** выполнение правила не нашло изменений для переноса
- **THEN** учитывается значение `result="up_to_date"`

#### Scenario: Размер зеркал
- **WHEN** получена экспозиция `/metrics` после обновления данных о размере bare-зеркал
- **THEN** gauge `webhook_service_mirror_disk_usage_bytes` содержит суммарный размер файлов зеркал в байтах
- **AND** ошибка расчёта размера не прерывает экспозицию и не раскрывает пути и содержимое файлов

#### Scenario: Отсутствие правил автомерджа
- **WHEN** правила автомерджа не настроены
- **THEN** метрики присутствуют в экспозиции с нулевыми значениями счётчиков и гистограмм
- **AND** gauge размера зеркал равен нулю или последнему рассчитанному значению

#### Scenario: Защита секретов
- **WHEN** в конфигурации заданы токены и секреты
- **THEN** значения секретов не встречаются в именах и значениях меток автомерджа и зеркал
