# Конфигурация

Конфигурация задаётся одним YAML-файлом; путь передаётся флагом `-config` (поведение флага — в [openspec/specs/service-cli/spec.md](../openspec/specs/service-cli/spec.md)).

Пример со всеми секциями и комментариями: [config.example.yaml](../config.example.yaml). Загрузка и валидация — [internal/config/config.go](../internal/config/config.go) (`Load`, `Validate`). Правила разбора, валидации и значения по умолчанию — в [openspec/specs/configuration/spec.md](../openspec/specs/configuration/spec.md) и активных изменениях [openspec/changes](../openspec/changes).

## Секции верхнего уровня

| Секция | Содержимое |
|--------|------------|
| `server` | `listen_addr`, `webhook_secret`, `worker_pool_size`, `queue_size` |
| `admin` | `listen_addr` — необязательный адрес веб-панели; пустое значение или отсутствие секции отключает панель |
| `jenkins` | `base_url`, `username`, `api_token`, `poll_interval`, `timeout`, `insecure_skip_verify` |
| `gitea` | `base_url`, `token`, `mirror_dir`, `git_binary`, `git_command_timeout`, `sync_interval`, `insecure_skip_verify` |
| `metrics` | `auth_token` — опциональная авторизация `/metrics`; пустое значение отключает авторизацию, непустое включает `Authorization: Bearer <token>`, пробелы по краям — ошибка валидации |
| `storage` | обязательная секция PostgreSQL: `dsn`, `history_retention` (по умолчанию `720h`) |
| `repositories[]` | `name`, `enabled`, `checks[]`, `triggers[]`, `automerge[]` |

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

`repositories[].automerge[]` — необязательные правила автоматического переноса изменений между ветками. Поля: `name`, `enabled`, `source_branches`, `destination_branches`, `force_merge`, `merge_timeout` (по умолчанию `5s`), `merge_poll_interval` (по умолчанию `2s`), шаблоны `merge_*` и `conflict_*`, `conflict_label_ids`. Значения по умолчанию, шаблоны и правила валидации — в [дельта-спецификации configuration](../openspec/changes/add-automerge/specs/configuration/spec.md). Каталог `gitea.mirror_dir` обязателен при наличии правил `automerge` и не редактируется из панели. `gitea.git_binary` задаёт путь к git (по умолчанию `git`), `gitea.git_command_timeout` — таймаут одной git-команды (по умолчанию `2m`). Пошаговое руководство — в [automerge.md](automerge.md).

`poll_interval`, `timeout`, `initial_delay`, `merge_timeout`, `merge_poll_interval` задаются строками с единицами измерения: `15s`, `5m`, `300ms`.

Поле `enabled` доступно у репозитория, каждой проверки, каждого триггера и каждого правила автомерджа; отключённые правила сохраняются в файле, но не выполняются.
