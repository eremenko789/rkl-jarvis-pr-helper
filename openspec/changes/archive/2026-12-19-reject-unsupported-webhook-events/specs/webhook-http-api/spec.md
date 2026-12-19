# Spec Delta

## MODIFIED Requirements

### Requirement: Фильтрация типа события вебхука
Обработчик `POST /webhook` SHALL обрабатывать только события с заголовком `X-Gitea-Event: pull_request`.

#### Scenario: Неподдерживаемое событие
- **WHEN** значение `X-Gitea-Event` отсутствует или отличается от `pull_request`
- **THEN** возвращается `400 Bad Request`
- **AND** тело ответа содержит `unsupported event`
- **AND** тело запроса не читается и в очередь ничего не ставится
- **AND** проверка подписи не выполняется
