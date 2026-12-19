# Конфигурация

Конфигурация задаётся одним YAML-файлом; путь передаётся флагом `-config` (поведение флага — в [openspec/specs/service-cli/spec.md](../openspec/specs/service-cli/spec.md)).

Пример со всеми секциями и комментариями: [config.example.yaml](../config.example.yaml). Загрузка и валидация — [internal/config/config.go](../internal/config/config.go) (`Load`, `Validate`). Правила разбора, валидации и значения по умолчанию — в [openspec/specs/configuration/spec.md](../openspec/specs/configuration/spec.md) и активных изменениях [openspec/changes](../openspec/changes).

## Секции верхнего уровня

| Секция | Содержимое |
|--------|------------|
| `server` | `listen_addr`, `webhook_secret`, `worker_pool_size`, `queue_size` |
| `jenkins` | `base_url`, `username`, `api_token`, `poll_interval`, `timeout`, `insecure_skip_verify` |
| `gitea` | `base_url`, `token`, `insecure_skip_verify` |
| `metrics` | `auth_token` — опциональная авторизация `/metrics`; пустое значение отключает авторизацию, непустое включает `Authorization: Bearer <token>`, пробелы по краям — ошибка валидации |
| `repositories[]` | `name`, `checks[]`, `triggers[]` |

## Правила репозитория

`repositories[].checks[]` — необязательные проверки pull request. Общие поля: `name`, `type`, `context`, `target_branches`, `success_description`, `failure_description`. Настройки типа лежат во вложенном объекте с ключом, равным `type`:

- `file_blacklist` — `patterns`;
- `conventional_commits` — `allowed_types`, `skip_merge_commits`;
- `open_prs` — `title_patterns`, `skip_title_patterns`, `skip_description`.

`repositories[].triggers[]` — необязательные триггеры событий репозитория. Общие поля: `name`, `type`, `events`, `target_branches`. Настройки типа лежат во вложенном объекте с ключом, равным `type`:

- `jenkins_job_link` — `job_root`, `job_pattern`, `initial_delay`, `poll_interval`, `timeout`, `success_comment_template`, `failure_comment_template`.

`poll_interval`, `timeout` и `initial_delay` задаются строками с единицами измерения: `15s`, `5m`, `0s`.
