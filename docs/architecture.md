# Архитектура

Сервис принимает вебхуки Gitea о pull request, ставит события в очередь и обрабатывает их воркерами: выполняет проверки, затем применимые триггеры. История обращений, результаты обработки, статистические агрегаты и каталог организаций/репозиториев Gitea хранятся в PostgreSQL. Веб-панель администрирования работает на отдельном HTTP-слушателе и редактирует только правила репозиториев в `config.yaml`. Требования к поведению и форматы запросов описаны в [openspec/specs](../openspec/specs) и активных изменениях [openspec/changes](../openspec/changes).

## Компоненты и пакеты

| Путь | Назначение |
|------|------------|
| `cmd/webhook-service` | Точка входа: команды `run` и `check`, флаги `-config`, `-debug`; инициализация PostgreSQL, истории, синхронизации каталога, панели и корректная остановка. |
| `internal/config` | Загрузка YAML (`Load`), разбор из байтов (`Parse`), валидация (`Validate`), индекс репозиториев, настройки по умолчанию, флаги `enabled`, HTTP-клиент. |
| `internal/server` | Основной HTTP-сервер: `GET /health`, `POST /webhook`, `GET /metrics` (с опциональной bearer-авторизацией), проверка подписи, постановка события в очередь, передача входящих вебхуков в историю. |
| `internal/processor` | Очередь и пул воркеров, выполнение проверок и триггеров, вызовы Gitea и Jenkins, шаблоны комментариев, атомарная замена снапшота правил без перезапуска, запись результатов в историю. |
| `internal/history` | Модели истории и статистики, маскирование секретов, асинхронный писатель истории с ограниченной очередью. |
| `internal/storage` | PostgreSQL: подключение `pgxpool`, встроенные SQL-миграции, операции истории, статистики, каталога и очистка по `history_retention`. |
| `internal/admin` | Отдельный HTTP-слушатель панели: сессии, CSRF, лимит попыток входа, шаблоны страниц, безопасный редактор `config.yaml` с бэкапами и откатом. |
| `internal/catalog` | Кэш и синхронизация организаций и репозиториев Gitea: фоновая по `gitea.sync_interval`, ручной запуск и первичная загрузка. |
| `internal/metrics` | Реестр метрик, HTTP-middleware и экспорт метрик в формате OpenMetrics 1.0.0 для `GET /metrics`. |
| `internal/checks` | Выбор правил по целевой ветке, оценка `file_blacklist`, `conventional_commits`, `open_prs`. |
| `internal/conventional` | Проверка заголовков коммитов по Conventional Commits 1.0.0. |
| `internal/triggers` | Выбор применимых триггеров по событиям и целевым веткам. |
| `internal/jobpattern` | Разбор, рендер и проверочный рендер Go-шаблона `job_pattern`. |
| `internal/jenkins` | Клиент Jenkins REST API: список задач, ожидание задачи, проверки доступности. |
| `internal/gitea` | Клиент Gitea API: комментарии, файлы и коммиты PR, открытые PR, статусы коммитов, перечисление организаций и репозиториев для каталога. |
| `pkg/webhook` | Типы события вебхука Gitea. |
| `grafana/dashboard.json` | Шаблон дашборда Grafana для визуализации метрик сервиса. |
| `e2e` | Локальный Docker Compose стенд (Gitea, Jenkins, PostgreSQL, Prometheus, Grafana, webhook-service), E2E-тесты и генератор отчёта. |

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
    Server -->|запись вебхука| History[internal/history]
    Processor -->|результаты| History
    History -->|асинхронная запись| Storage[(PostgreSQL 19)]
    Admin[internal/admin] -->|session/CSRF| Operator[Администратор]
    Admin -->|бэкап, атомарная запись| ConfigFile[(config.yaml)]
    Admin -->|загрузка правил| Processor
    Admin -->|чтение истории и статистики| Storage
    Catalog[internal/catalog] -->|кэш и синхронизация| Storage
    Catalog -->|REST API| GiteaAPI
    GiteaAPI -->|организации и репозитории| Catalog
```

1. Gitea отправляет событие `pull_request` на `POST /webhook`; сервер проверяет тип события и подпись (если задан `server.webhook_secret`), фиксирует входящий запрос в истории и ставит событие в очередь. Запись истории выполняется асинхронно и не меняет HTTP-ответы.
2. Воркер находит правило репозитория по `repository.full_name`, пропускает отключённые правила и выполняет применимые проверки, публикуя статусы коммита; результаты и длительности передаются в историю.
3. Затем выполняются применимые триггеры в порядке объявления; триггер `jenkins_job_link` ищет задачу Jenkins и публикует комментарий в PR; результаты также сохраняются в истории.
4. Ошибка отдельной проверки, триггера, записи истории или приложения при работающем PostgreSQL не останавливает обработку остальных шагов; без доступного PostgreSQL при старте сервис не запускается.
5. Панель администрирования на отдельном `admin.listen_addr` показывает конфигурацию, правила, историю, статистику, каталог Gitea и бэкапы. Изменения правил валидируются, сохраняются в `config.yaml` с бэкапом и заменяют снапшот правил процессора без перезапуска.
6. Каталог Gitea синхронизируется в фоне с интервалом `gitea.sync_interval`, вручную из панели и первично после запуска; ошибки синхронизации сохраняют предыдущий кэш.

Детали поведения:

- проверки и статусы — [pull-request-checks](../openspec/specs/pull-request-checks/spec.md), [file-blacklist-check](../openspec/specs/file-blacklist-check/spec.md), [conventional-commits-check](../openspec/specs/conventional-commits-check/spec.md), [open-prs-check](../openspec/specs/open-prs-check/spec.md);
- обработка событий — [event-processing](../openspec/specs/event-processing/spec.md);
- Jenkins и комментарии — [jenkins-job-notifications](../openspec/specs/jenkins-job-notifications/spec.md);
- триггеры репозитория — [repository-triggers](../openspec/specs/repository-triggers/spec.md);
- метрики и `/metrics` — [service-metrics](../openspec/specs/service-metrics/spec.md);
- команды — [service-cli](../openspec/specs/service-cli/spec.md);
- панель, редактирование правил, PostgreSQL, история, статистика и каталог — спецификации активного изменения [openspec/changes/add-admin-panel](../openspec/changes/add-admin-panel/proposal.md) (`admin-panel`, `repository-rule-management`, `postgres-storage`, `webhook-history`, `statistics`, `gitea-repository-catalog`).
