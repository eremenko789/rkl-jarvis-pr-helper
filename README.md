# Gitea ↔ Jenkins Webhook Bridge

Микросервис на Go, принимающий вебхуки Gitea о pull request. Для каждого события он выполняет проверки из `repositories[].checks` и публикует статусы коммита, затем выполняет применимые триггеры из `repositories[].triggers` в порядке объявления. Триггер `jenkins_job_link` ожидает появления задачи Jenkins и оставляет комментарий в PR. История вебхуков, статистика и каталог Gitea хранятся в PostgreSQL 19; на отдельном слушателе доступна веб-панель администрирования.

## Возможности

- Асинхронная обработка событий: очередь и пул воркеров.
- Проверки PR с публикацией статусов коммита: `file_blacklist`, `conventional_commits`, `open_prs`.
- Триггеры репозитория по событиям и целевым веткам; `jenkins_job_link` ищет задачу Jenkins по шаблону и публикует комментарий.
- Флаг `enabled` у репозиториев, проверок и триггеров; горячая перезагрузка правил.
- Веб-панель администрирования: конфигурация (секреты замаскированы), управление правилами, каталог Gitea, история вебхуков, статистика по организациям/репозиториям и бэкапы конфигурации с откатом.
- История в PostgreSQL с маскированием секретов, retention и статистикой; обязательные миграции при старте.
- Строгий разбор YAML-конфигурации и диагностическая команда `check`.
- Локальный E2E-стенд Gitea + Jenkins + PostgreSQL (`make e2e`) с отчётом Markdown/PDF.
- CI: тесты (включая интеграционные с PostgreSQL), линт, сборка под Linux (386/amd64/arm/arm64) и релиз по тегам `v*.*.*`.

## Быстрый старт

1. Подготовьте PostgreSQL 19 и заполните конфигурацию (включая `storage.dsn`):

```bash
cp config.example.yaml config.yaml
```

2. При включённой панели (`admin.listen_addr`) задайте учётные данные администратора:

```bash
export WEBHOOK_ADMIN_USER=admin
export WEBHOOK_ADMIN_PASSWORD=change-me
```

3. Запустите сервис:

```bash
go run ./cmd/webhook-service run -config config.yaml
```

или через Docker Compose (он поднимает PostgreSQL 19; учётные данные панели и PostgreSQL задаются переменными окружения):

```bash
docker compose up --build
```

4. Проверьте конфигурацию, PostgreSQL, доступность Gitea/Jenkins:

```bash
go run ./cmd/webhook-service check -config config.yaml
```

## Документация

- [docs/README.md](docs/README.md) — оглавление документации и ссылки на спецификации.
- [openspec/specs](openspec/specs) и активное изменение [add-admin-panel](openspec/changes/add-admin-panel/proposal.md) — требования и сценарии поведения.
- [config.example.yaml](config.example.yaml) — пример конфигурации со всеми ключами.

Кратко о конфигурации: секции `server`, `admin`, `jenkins`, `gitea`, `metrics`, `storage` и `repositories[]`; у репозитория задаются `enabled` и необязательные списки `checks` и `triggers`, настройки типа лежат во вложенном объекте с ключом, равным `type`. Подробности — в [docs/configuration.md](docs/configuration.md).

## Команды Makefile

```bash
make build    # сборка bin/webhook-service
make test     # тесты с покрытием (coverage.out, coverage.html)
make lint     # go vet
make ci       # tidy, lint, test, build
make e2e      # E2E-стенд Gitea + Jenkins + PostgreSQL и отчёт
```

Полный список целей — в [docs/developer-rules.md](docs/developer-rules.md).

## Тестирование

```bash
make test
make e2e
```

Для интеграционных тестов хранилища локально нужен PostgreSQL и переменная `TEST_DATABASE_DSN` (в CI сервис PostgreSQL 19 настроен). Стенд поднимается из `e2e/docker-compose.yml` и формирует отчёт `e2e/reports/e2e-report.md` и `e2e/reports/e2e-report.pdf`. Подробности — в [docs/test/README.md](docs/test/README.md) и [docs/test/e2e.md](docs/test/e2e.md).

## Настройка Gitea и Jenkins

- **Gitea:** webhook на событие Pull Request с URL `http(s)://<host>:<port>/webhook` и секретом `server.webhook_secret`; персональный access token с доступом к PR, комментариям и статусам коммитов — в `gitea.token`.
- **Jenkins:** адрес и учётные данные в `jenkins`, имя задачи должно соответствовать `job_pattern` триггера.
- Подробнее — в [docs/setup.md](docs/setup.md).

## Здоровье и управление

- `GET /health` возвращает `200 OK` и тело `ok`.
- `GET /metrics` отдаёт метрики в формате OpenMetrics 1.0.0; доступ опционально защищается bearer-токеном `metrics.auth_token` — контракт в [service-metrics](openspec/specs/service-metrics/spec.md).
- Веб-панель администрирования слушает `admin.listen_addr` (если задан) и не меняет маршруты основного сервера; требования — в [admin-panel](openspec/changes/add-admin-panel/specs/admin-panel/spec.md).
- Сервис обрабатывает `SIGINT`/`SIGTERM` и корректно завершает работу, останавливая оба HTTP-сервера, процессор, синхронизацию каталога и записывая оставшуюся историю.
