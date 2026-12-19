# Архитектура

Сервис принимает вебхуки Gitea о pull request, ставит события в очередь и обрабатывает их воркерами: выполняет проверки, затем применимые триггеры. Требования к обработке и форматы запросов описаны в [openspec/specs](../openspec/specs).

## Компоненты и пакеты

| Путь | Назначение |
|------|------------|
| `cmd/webhook-service` | Точка входа: команды `run` и `check`, флаги `-config`, `-debug`. |
| `internal/config` | Загрузка YAML (`Load`), валидация (`Validate`), индекс репозиториев, настройки по умолчанию, HTTP-клиент. |
| `internal/server` | HTTP-сервер: `GET /health`, `POST /webhook`, `GET /metrics` (с опциональной bearer-авторизацией), проверка подписи, постановка события в очередь. |
| `internal/processor` | Очередь и пул воркеров, выполнение проверок и триггеров, вызовы Gitea и Jenkins, шаблоны комментариев. |
| `internal/metrics` | Реестр метрик, HTTP-middleware и экспорт метрик в формате OpenMetrics 1.0.0 для `GET /metrics`. |
| `internal/checks` | Выбор правил по целевой ветке, оценка `file_blacklist`, `conventional_commits`, `open_prs`. |
| `internal/conventional` | Проверка заголовков коммитов по Conventional Commits 1.0.0. |
| `internal/triggers` | Выбор применимых триггеров по событиям и целевым веткам. |
| `internal/jobpattern` | Разбор, рендер и проверочный рендер Go-шаблона `job_pattern`. |
| `internal/jenkins` | Клиент Jenkins REST API: список задач, ожидание задачи, проверки доступности. |
| `internal/gitea` | Клиент Gitea API: комментарии, файлы и коммиты PR, открытые PR, статусы коммитов. |
| `pkg/webhook` | Типы события вебхука Gitea. |
| `grafana/dashboard.json` | Шаблон дашборда Grafana для визуализации метрик сервиса. |
| `e2e` | Локальный Docker Compose стенд (Gitea, Jenkins, Prometheus, Grafana, webhook-service), E2E-тесты и генератор отчёта. |

## Поток обработки

```mermaid
flowchart LR
    Gitea[Gitea] -->|POST /webhook| Server[internal/server]
    Scraper[Prometheus] -->|GET /metrics| Server
    Server --> Metrics[internal/metrics]
    Server --> Queue[Очередь событий]
    Queue --> Processor[internal/processor]
    Processor --> Checks[internal/checks]
    Processor --> Triggers[internal/triggers]
    Processor -->|REST API| Jenkins[Jenkins API]
    Processor -->|REST API| GiteaAPI[Gitea API]
```

1. Gitea отправляет событие `pull_request` на `POST /webhook`; сервер проверяет тип события и подпись (если задан `server.webhook_secret`) и ставит событие в очередь.
2. Воркер находит правило репозитория по `repository.full_name`, выполняет проверки для подходящих действий и целевых веток и публикует статусы коммита.
3. После проверок выполняются применимые триггеры в порядке объявления; триггер `jenkins_job_link` ищет задачу Jenkins и публикует комментарий в PR.
4. Ошибка отдельной проверки или триггера не останавливает остальные.

Детали поведения:

- проверки и статусы — [pull-request-checks](../openspec/specs/pull-request-checks/spec.md), [file-blacklist-check](../openspec/specs/file-blacklist-check/spec.md), [conventional-commits-check](../openspec/specs/conventional-commits-check/spec.md), [open-prs-check](../openspec/specs/open-prs-check/spec.md);
- обработка событий — [event-processing](../openspec/specs/event-processing/spec.md);
- Jenkins и комментарии — [jenkins-job-notifications](../openspec/specs/jenkins-job-notifications/spec.md);
- триггеры репозитория — [repository-triggers](../openspec/specs/repository-triggers/spec.md);
- метрики и `/metrics` — [service-metrics](../openspec/specs/service-metrics/spec.md);
- команды — [service-cli](../openspec/specs/service-cli/spec.md).
