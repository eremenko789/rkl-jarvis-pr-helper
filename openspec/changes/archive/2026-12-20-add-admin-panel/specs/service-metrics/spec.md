# Spec Delta

## ADDED Requirements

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
