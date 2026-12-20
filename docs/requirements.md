# Требования

## Язык и версия

- Go 1.27.5 (указано в [go.mod](../go.mod) и CI).

## Окружение

- Сборка и запуск: Linux, macOS, Windows со стандартным Go toolchain.
- CI: `ubuntu-latest`; для интеграционных тестов хранилища поднимается сервис PostgreSQL 19.
- Docker-образ: Linux (`GOOS=linux`), целевая платформа `amd64`.

## Зависимости

- Go-зависимости перечислены в [go.mod](../go.mod); обновление — `make tidy`. Драйвер PostgreSQL — `github.com/jackc/pgx/v5`, сборка без CGO.
- Для автомерджа: исполняемый файл `git` с поддержкой `git merge-tree --write-tree` (путь настраивается `gitea.git_binary`), опционально `git-lfs` для репозиториев с LFS и доступный на запись каталог `gitea.mirror_dir` (при наличии правил `automerge`). Образы содержат `git`, `git-lfs` и `ca-certificates`; таймаут git-команд настраивается `gitea.git_command_timeout`.
- Внешние сервисы: Gitea (вебхуки и REST API), Jenkins (REST API, Basic Auth) и PostgreSQL 19 (история вебхуков, статистика, каталог Gitea и история выполнений автомерджа). Конкретные версии Gitea и Jenkins не фиксируются; требуемая совместимость API описана в спецификациях [openspec/specs](../openspec/specs), версия PostgreSQL — в [configuration](../openspec/specs/configuration/spec.md) и изменении `add-admin-panel`.
- Конфигурация загружается из файла, путь передаётся флагом `-config`. При включённой панели администрирования (`admin.listen_addr`) нужны переменные окружения `WEBHOOK_ADMIN_USER` и `WEBHOOK_ADMIN_PASSWORD`; при отключённой панели переменные не требуются.

## Тесты и E2E

- Для интеграционных тестов хранилища нужен PostgreSQL и `TEST_DATABASE_DSN`; для тестов Jenkins/Gitea — доступ к этим сервисам и их переменные окружения (см. [test/README.md](test/README.md)).
- Для локального E2E-стенда нужны Docker с Docker Compose, Go, Node.js/npm и Chromium для Playwright (см. [test/e2e.md](test/e2e.md)).
