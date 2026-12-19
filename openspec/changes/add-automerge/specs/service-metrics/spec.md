# Spec Delta

## ADDED Requirements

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
