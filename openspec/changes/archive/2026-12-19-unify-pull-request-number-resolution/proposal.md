# Proposal

## Why

Проверки используют fallback: `pull_request.number`, а при нуле — верхнеуровневое `number`. Комментарий Jenkins и поле шаблона `Number` используют только `pull_request.number`. При событии с отсутствующим `pull_request.number` проверки работают с одним PR, а Jenkins пытается комментировать PR `0` и печатает `0` в шаблоне. Нужен единый эффективный номер для всех операций.

## What Changes

- **BREAKING**: в обработке события вычисляется единый эффективный номер pull request: `pull_request.number`, если он не равен нулю, иначе верхнеуровневое `number`.
- Эффективный номер используется для всех запросов проверок к Gitea, комментария о неуспехе `conventional_commits`, комментариев Jenkins и поля шаблона `Number`.
- Если оба поля не равны нулю и различаются, используется `pull_request.number`, а в лог пишется предупреждение о расхождении.
- Обновляются тесты, документация и baseline-спецификации.

## Capabilities

### New Capabilities

_Нет._

### Modified Capabilities

- `event-processing`: поле шаблона `Number` и все обращения к Gitea используют единый эффективный номер pull request; при расхождении полей пишется предупреждение.
- `jenkins-job-notifications`: комментарии Jenkins при успехе и при отсутствии задачи публикуются с эффективным номером pull request.

## Impact

- `internal/processor/processor.go` — вычисление эффективного номера, данные шаблона, запросы проверок и комментарии Jenkins.
- Тесты процессора для действий проверок, Jenkins и шаблонов.
- `docs/api-surface.md` — описание выбора номера pull request.
