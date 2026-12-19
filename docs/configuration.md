# Конфигурация

Конфигурация задаётся одним YAML-файлом; путь передаётся флагом `-config` (поведение флага — в [openspec/specs/service-cli/spec.md](../openspec/specs/service-cli/spec.md)).

Пример со всеми секциями и комментариями: [config.example.yaml](../config.example.yaml). Загрузка и валидация — [internal/config/config.go](../internal/config/config.go) (`Load`, `Validate`). Правила разбора, валидации и значения по умолчанию — в [openspec/specs/configuration/spec.md](../openspec/specs/configuration/spec.md) и активных изменениях [openspec/changes](../openspec/changes).

## Секции верхнего уровня

| Секция | Содержимое |
|--------|------------|
| `server` | `listen_addr`, `webhook_secret`, `worker_pool_size`, `queue_size` |
| `admin` | `listen_addr` — необязательный адрес веб-панели; пустое значение или отсутствие секции отключает панель |
| `jenkins` | `base_url`, `username`, `api_token`, `poll_interval`, `timeout`, `insecure_skip_verify` |
| `gitea` | `base_url`, `token`, `sync_interval`, `insecure_skip_verify` |
| `metrics` | `auth_token` — опциональная авторизация `/metrics`; пустое значение отключает авторизацию, непустое включает `Authorization: Bearer <token>`, пробелы по краям — ошибка валидации |
| `storage` | обязательная секция PostgreSQL: `dsn`, `history_retention` (по умолчанию `720h`) |
| `repositories[]` | `name`, `enabled`, `checks[]`, `triggers[]` |

## Панель администрирования и PostgreSQL

- При включённой панели (`admin.listen_addr` задан) сервису нужны переменные окружения `WEBHOOK_ADMIN_USER` и `WEBHOOK_ADMIN_PASSWORD`; в `config.yaml` они не хранятся.
- `storage.dsn` — строка подключения PostgreSQL 19. Миграции применяются при запуске `run`; без доступной БД сервис не стартует.
- Для редактирования правил через панель и создания бэкапов каталог `config.yaml` и каталог `backups` рядом с ним должны быть доступны процессу на запись. Бэкапы и откат описаны в [openspec/changes/add-admin-panel/specs/repository-rule-management/spec.md](../openspec/changes/add-admin-panel/specs/repository-rule-management/spec.md).
- Требования к секциям, значениям по умолчанию и валидации — в [openspec/specs/configuration/spec.md](../openspec/specs/configuration/spec.md) и дельта-спецификациях активного изменения.

## Правила репозитория

`repositories[].checks[]` — необязательные проверки pull request. Общие поля: `name`, `type`, `context`, `target_branches`, `success_description`, `failure_description`. Настройки типа лежат во вложенном объекте с ключом, равным `type`:

- `file_blacklist` — `patterns`;
- `conventional_commits` — `allowed_types`, `skip_merge_commits`;
- `open_prs` — `title_patterns`, `skip_title_patterns`, `skip_description`.

`repositories[].triggers[]` — необязательные триггеры событий репозитория. Общие поля: `name`, `type`, `events`, `target_branches`. Настройки типа лежат во вложенном объекте с ключом, равным `type`:

- `jenkins_job_link` — `job_root`, `job_pattern`, `initial_delay`, `poll_interval`, `timeout`, `success_comment_template`, `failure_comment_template`.

`poll_interval`, `timeout` и `initial_delay` задаются строками с единицами измерения: `15s`, `5m`, `0s`.

Поле `enabled` доступно у репозитория, каждой проверки и каждого триггера; отключённые правила сохраняются в файле, но не выполняются.
