# Proposal

## Why

Сейчас поиск джобы Jenkins жёстко зашит в правило репозитория и выполняется только при `opened`: его нельзя запустить на других событиях pull request, а поля `job_pattern`, `job_root` и шаблоны комментариев смешаны с настройками репозитория и проверок. Нужен расширяемый механизм активностей репозитория, который, как и `checks`, привязывается к репозиторию, но сам выбирает, на какие события pull request и целевые ветки запускаться.

## What Changes

- **BREAKING**: из элемента `repositories` удаляются поля `job_root`, `job_pattern`, `poll_interval`, `timeout`, `success_comment_template` и `failure_comment_template`. Они переносятся в настройки триггера типа `jenkins_job_link`. Конфигурация разбирается строго: неизвестные ключи, включая старые поля Jenkins на уровне репозитория, отклоняются ошибкой разбора.
- Вводится новый список `repositories[].triggers` — активности репозитория наряду с `checks`. Каждый триггер задаёт `name` (уникальное в пределах репозитория), `type`, непустой список событий `events` из фиксированного набора действий pull request Gitea и непустой список `target_branches` (регулярные выражения Go для `pull_request.base.ref`, как у `checks`). Настройки типа лежат во вложенном объекте с ключом, равным `type`.
- Первый тип триггера — `jenkins_job_link`. Он переносит существующую логику проверки появления джобы Jenkins: рендер `job_pattern`, ожидание джобы в `job_root` с опросом `poll_interval` до `timeout` и публикацию в PR одного комментария по `success_comment_template` или `failure_comment_template`. Триггер `jenkins_job_link` не публикует статус коммита.
- В настройках `jenkins_job_link` добавляется `initial_delay` — ожидание перед первым опросом Jenkins. Значение по умолчанию — `10s`; явное `0s` отключает ожидание, отрицательное значение отклоняется валидацией. Отсчёт `timeout` начинается после истечения `initial_delay`.
- Процессор выполняет для события применимые проверки как раньше, затем применимые триггеры в порядке их объявления в конфигурации. Триггер применяется, если `action` входит в его `events` и `pull_request.base.ref` совпадает хотя бы с одним выражением из `target_branches`; набор допустимых действий не ограничивается действиями проверок. Ошибка или таймаут одного триггера не отменяют выполнение остальных триггеров и проверок.
- Валидация конфигурации проверяет триггеры и их настройки; команда `check` проверяет настройки Jenkins для каждого триггера `jenkins_job_link` репозитория.
- Обновляются пример конфигурации, E2E-стенд, тесты и документация.

## Capabilities

### New Capabilities

- `repository-triggers`: общая модель и исполнение триггеров репозитория — привязка к событиям pull request и целевым веткам, порядок выполнения, изоляция ошибок и контракт триггера типа `jenkins_job_link`.

### Modified Capabilities

- `configuration`: меняется схема `repositories[]` (удаление полей Jenkins, добавление `triggers[]`) и добавляется валидация триггеров, их событий, веток и настроек `jenkins_job_link`.
- `event-processing`: обработка события разделяется на проверки и триггеры; триггеры запускаются по выбранным событиям и веткам после проверок, а жёсткая ветка Jenkins для `opened` удаляется.
- `jenkins-job-notifications`: ожидание джобы и комментарии Jenkins привязываются к применимому триггеру `jenkins_job_link`, а не к действию `opened` безусловно.
- `pull-request-checks`: уточняется, что продолжение обработки события при пустом SHA относится к применимым триггерам, а не к поиску Jenkins только при `opened`.
- `service-cli`: команда `check` проверяет `job_root`, задачи Jenkins и `job_pattern` для всех триггеров `jenkins_job_link` репозитория вместо полей уровня репозитория.

## Impact

- `internal/config/config.go` — удаление полей Jenkins из `RepositoryRule`, новые типы `TriggerRule` и `JenkinsJobLinkTrigger`, валидация триггеров и отклонение устаревших полей.
- `internal/processor/processor.go` — удаление жёсткой обработки Jenkins для `opened`, запуск применимых триггеров после проверок, вынесение исполнения `jenkins_job_link` в отдельный путь активности; передача `initial_delay` в ожидание Jenkins.
- `internal/jenkins/client.go` — ожидание перед первым опросом с учётом `initial_delay` и отмены контекста, затем обычный опрос до `timeout`.
- `internal/triggers` (новый пакет) — выбор применимых триггеров по событию и целевой ветке.
- `cmd/webhook-service/check.go` — проверка Jenkins-настроек триггеров `jenkins_job_link`.
- `config.example.yaml`, `e2e/config/webhook.template.yaml`, E2E-тесты и документация (`README.md`, `docs/configuration.md`, `docs/architecture.md`, `docs/commands/check.md`, `docs/common-tasks.md`, `docs/glossary.md`, `docs/test/test-plans.md`).
