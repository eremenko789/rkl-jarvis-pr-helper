# Документация проекта Gitea–Jenkins Webhook Bridge

Сервис принимает вебхуки Gitea о pull request, выполняет проверки из `repositories[].checks` и применимые триггеры из `repositories[].triggers`, сохраняет историю и статистику в PostgreSQL и предоставляет веб-панель администрирования.

## Источники истины

- **Поведение, требования и сценарии** — спецификации в [openspec/specs](../openspec/specs) и активные изменения в [openspec/changes](../openspec/changes). В `docs/` эти требования не дублируются.
- **Пример конфигурации** — [config.example.yaml](../config.example.yaml), схема и загрузка — [internal/config/config.go](../internal/config/config.go).
- **Сборка, тесты и запуск** — [Makefile](../Makefile), [makefiles](../makefiles), CI — [.github/workflows/ci.yml](../.github/workflows/ci.yml).

## Документы

| Документ | Назначение |
|----------|------------|
| [architecture.md](architecture.md) | Компоненты, пакеты и поток обработки события |
| [configuration.md](configuration.md) | Структура конфигурации и ссылки на её описание |
| [admin-ui.md](admin-ui.md) | Дизайн-система админ-панели: токены, компоненты, каркас и локальные ассеты |
| [setup.md](setup.md) | Быстрый старт, PostgreSQL, панель, локальный запуск, Docker, настройка Gitea и Jenkins |
| [requirements.md](requirements.md) | Версия Go, окружение и внешние зависимости |
| [developer-rules.md](developer-rules.md) | Команды Makefile, CI, тесты и релизы |
| [conventions.md](conventions.md) | Именование, обработка ошибок, логирование и стиль кода |
| [test/README.md](test/README.md) | Запуск тестов и переменные окружения интеграционных тестов |
| [test/e2e.md](test/e2e.md) | Локальный E2E-стенд Gitea + Jenkins + PostgreSQL |

## Спецификации OpenSpec

| Спецификация | О чём |
|--------------|-------|
| [configuration](../openspec/specs/configuration/spec.md) | Загрузка и валидация конфигурации, правила проверок и триггеров |
| [service-cli](../openspec/specs/service-cli/spec.md) | Команды `run` и `check`, флаги, вывод и коды возврата |
| [webhook-http-api](../openspec/specs/webhook-http-api/spec.md) | HTTP-эндпоинты, подпись вебхука, формат события |
| [service-metrics](../openspec/specs/service-metrics/spec.md) | Эндпоинт `/metrics`: OpenMetrics, опциональная bearer-авторизация, состав метрик |
| [event-processing](../openspec/specs/event-processing/spec.md) | Очередь, воркеры, порядок обработки события и номера PR |
| [repository-triggers](../openspec/specs/repository-triggers/spec.md) | Применимость, типы и изоляция ошибок триггеров репозитория |
| [pull-request-checks](../openspec/specs/pull-request-checks/spec.md) | Выбор правил, публикация статусов и запросы к Gitea |
| [jenkins-job-notifications](../openspec/specs/jenkins-job-notifications/spec.md) | Поиск задачи Jenkins и комментарии в PR |
| [file-blacklist-check](../openspec/specs/file-blacklist-check/spec.md) | Проверка `file_blacklist` |
| [conventional-commits-check](../openspec/specs/conventional-commits-check/spec.md) | Проверка `conventional_commits` |
| [open-prs-check](../openspec/specs/open-prs-check/spec.md) | Проверка `open_prs` |

### Активное изменение `add-admin-panel`

Требования к панели администрирования, истории, статистике, PostgreSQL и каталогу Gitea находятся в дельта-спецификациях активного изменения:

- [admin-panel](../openspec/changes/add-admin-panel/specs/admin-panel/spec.md)
- [repository-rule-management](../openspec/changes/add-admin-panel/specs/repository-rule-management/spec.md)
- [postgres-storage](../openspec/changes/add-admin-panel/specs/postgres-storage/spec.md)
- [webhook-history](../openspec/changes/add-admin-panel/specs/webhook-history/spec.md)
- [statistics](../openspec/changes/add-admin-panel/specs/statistics/spec.md)
- [gitea-repository-catalog](../openspec/changes/add-admin-panel/specs/gitea-repository-catalog/spec.md)

После архивации изменения спецификации переносятся в `openspec/specs/`.
