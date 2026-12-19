# Тестирование

Тесты размещены рядом с кодом в файлах `*_test.go`. Подробные сценарии и правила TDD — в [AGENTS.md](../../AGENTS.md) и спецификациях [openspec/specs](../../openspec/specs).

## Команды

- Быстрый прогон: `go test ./...`.
- Полный прогон с покрытием: `make test` — `go test -race -tags=integration -covermode=atomic -coverprofile=coverage.out ./cmd/... ./internal/... ./pkg/...`, затем отчёт `go tool cover -func` и `coverage.html`.
- Локальный E2E-стенд: `make e2e` — см. [e2e.md](e2e.md).

## Интеграционные тесты

Файлы с build tag `integration`:

- `internal/jenkins/integration_test.go` — проверяет доступность Jenkins; нужны `JENKINS_BASE_URL` и при необходимости `JENKINS_USERNAME`, `JENKINS_API_TOKEN`.
- `internal/gitea/integration_test.go` — проверяет доступность Gitea; нужны `GITEA_BASE_URL` и `GITEA_TOKEN`.
- `internal/storage/*_integration_test.go` — проверяет подключение, миграции, историю, статистику, retention и каталог PostgreSQL; нужна переменная `TEST_DATABASE_DSN` (например `postgres://postgres:postgres@localhost:5432/webhook_test?sslmode=disable`). Тесты изменяют схему `public` тестовой базы, поэтому используйте отдельную БД.

Без переменных окружения тесты пропускаются (`t.Skip`). В CI сервис PostgreSQL 19 и `TEST_DATABASE_DSN` настроены в `.github/workflows/ci.yml`. Запуск только интеграционных тестов:

```bash
go test -tags=integration ./internal/jenkins ./internal/gitea
TEST_DATABASE_DSN='postgres://postgres:postgres@localhost:5432/webhook_test?sslmode=disable' \
  go test -tags=integration ./internal/storage
```
