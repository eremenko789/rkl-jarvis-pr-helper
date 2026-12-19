# Spec Delta

## MODIFIED Requirements

### Requirement: Комментарий об успешном обнаружении задачи
Если задача найдена, сервис SHALL публиковать в pull request комментарий по `success_comment_template`.

#### Scenario: Формирование успешного комментария
- **WHEN** задача Jenkins найдена
- **THEN** шаблон выполняется с полями `Number`, `Title`, `Repo`, `Sender`, `Timeout`, `JobName` и `JobURL`
- **AND** `JobName` равен `job.name`, а `JobURL` равен `job.url`
- **AND** комментарий публикуется в Gitea через `POST /repos/{owner}/{repo}/issues/{index}/comments`, где `index` — эффективный номер pull request (`pull_request.number`, при нуле — верхнеуровневое `number`), с телом `{"body": "<текст>"}`

#### Scenario: Шаблон успеха по умолчанию
- **WHEN** `success_comment_template` не задан
- **THEN** используется `✅ Jenkins job {{ .JobName }} detected: {{ .JobURL }}`

### Requirement: Комментарий при отсутствии задачи
Если задача не найдена или поиск завершился ошибкой/таймаутом, сервис SHALL публиковать в pull request комментарий по `failure_comment_template`.

#### Scenario: Формирование комментария отказа
- **WHEN** задача Jenkins не найдена
- **THEN** шаблон выполняется с полями `Number`, `Title`, `Repo`, `Sender`, `Timeout`
- **AND** поля `JobName` и `JobURL` не задаются
- **AND** комментарий публикуется в Gitea с эффективным номером pull request (`pull_request.number`, при нуле — верхнеуровневое `number`)

#### Scenario: Шаблон отказа по умолчанию
- **WHEN** `failure_comment_template` не задан
- **THEN** используется `⚠️ Jenkins job not detected for PR {{ .Number }} within timeout ({{ .Timeout }}).`

#### Scenario: Отсутствие повторов и обновлений комментария
- **WHEN** для одного и того же pull request повторно приходит событие `opened`
- **THEN** сервис выполняет поиск заново и публикует новый комментарий
- **AND** ранее опубликованные комментарии не изменяются и не удаляются

#### Scenario: Ожидание ограничено появлением задачи
- **WHEN** задача найдена в списке задач Jenkins
- **THEN** сервис не ожидает запуска или завершения сборки
- **AND** комментарий публикуется сразу после обнаружения задачи
