# Правила для разработчиков

Правила TDD, проверки и синхронизации документации закреплены в [AGENTS.md](../AGENTS.md).

## Makefile

Корневой [Makefile](../Makefile) подключает через `include` файлы из `makefiles/`:

| Файл | Цели |
|------|------|
| [variables.mk](../makefiles/variables.mk) | Общие переменные: `BINARY`, `BUILD_DIR`, `IMAGE`, `GO_FILES`. |
| [build.mk](../makefiles/build.mk) | `all`, `build`, `fmt`, `tidy`, `lint`, `ci`, `clean`. |
| [test.mk](../makefiles/test.mk) | `test` — тесты с `-race`, тегом `integration` и покрытием. |
| [run.mk](../makefiles/run.mk) | `run-server`, `run-check`, `run-check-debug`, `run-build`. |
| [docker.mk](../makefiles/docker.mk) | `docker-build`, `docker-run`, `docker-compose`. |
| [e2e.mk](../makefiles/e2e.mk) | `e2e-deps`, `e2e-build`, `e2e-up`, `e2e-down`, `e2e-clean`, `e2e-test`, `e2e-report`, `e2e`. |

Основные цели:

| Команда | Действие |
|---------|----------|
| `make build` | Сборка бинарника `bin/webhook-service`. |
| `make test` | Тесты по `./cmd/...`, `./internal/...`, `./pkg/...` с `-race`, `-tags=integration` и покрытием; вывод по функциям, `coverage.out`, `coverage.html`. |
| `make lint` | `go vet ./...` и `go vet -tags=e2e ./e2e/...`. |
| `make fmt` | `gofmt -w` по Go-файлам. |
| `make tidy` | `go mod tidy`. |
| `make ci` | Последовательно `tidy`, `lint`, `test`, `build`. |
| `make clean` | Удаление `bin/`, `coverage.out`, `coverage.html`. |
| `make docker-build` / `make docker-run` | Сборка образа / запуск стека Docker Compose (PostgreSQL 19 + webhook-service). |
| `make docker-compose` | `docker compose up -d --build`. |
| `make e2e` | Полный цикл локальных E2E: стенд, тесты, отчёт. |

Перед коммитом рекомендуется `make ci`.

## CI

Workflow: [.github/workflows/ci.yml](../.github/workflows/ci.yml).

- **Триггеры:** pull request, push в `main`, push тегов `v*.*.*`.
- **test:** `make tidy`, `make lint`, `make test`; артефакты `coverage.out` и `coverage.html`.
- **build:** после `test`; матрица `linux/386`, `linux/amd64`, `linux/arm`, `linux/arm64`; бинарники `webhook-service-linux-*`.
- **release:** при push тега; скачивает бинарники и создаёт GitHub Release.

## Форматирование и линт

- Форматирование — `gofmt` (`make fmt`).
- Линт — `go vet ./...` и `go vet -tags=e2e ./e2e/...` (`make lint`).

## Тесты

- Быстрый прогон: `go test ./...`.
- Полный набор с покрытием: `make test` или `make ci`.
- Интеграционные тесты используют build tag `integration` и без переменных окружения пропускаются; переменные и запуск — в [test/README.md](test/README.md).
- Локальный E2E-стенд: `make e2e`, подробности — в [test/e2e.md](test/e2e.md).

## Релизы

- Релиз создаётся при пуше тега вида `v*.*.*`.
- В релиз попадают бинарники `webhook-service-linux-386`, `webhook-service-linux-amd64`, `webhook-service-linux-arm`, `webhook-service-linux-arm64`.
