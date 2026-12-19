# Требования

## Язык и версия

- Go 1.27.5 (указано в [go.mod](../go.mod) и CI).

## Окружение

- Сборка и запуск: Linux, macOS, Windows со стандартным Go toolchain.
- CI: `ubuntu-latest`.
- Docker-образ: Linux (`GOOS=linux`), целевая платформа `amd64`.

## Зависимости

- Go-зависимости перечислены в [go.mod](../go.mod); обновление — `make tidy`.
- Внешние сервисы: Gitea (вебхуки и REST API) и Jenkins (REST API, Basic Auth). Конкретные версии не фиксируются; требуемая совместимость API описана в спецификациях [openspec/specs](../openspec/specs).
- Переменные окружения для работы сервиса не требуются: конфигурация загружается из файла, путь передаётся флагом `-config`.

## Тесты и E2E

- Для интеграционных тестов нужны доступ к Jenkins/Gitea и переменные окружения (см. [test/README.md](test/README.md)).
- Для локального E2E-стенда нужны Docker с Docker Compose, Go, Node.js/npm и Chromium для Playwright (см. [test/e2e.md](test/e2e.md)).
