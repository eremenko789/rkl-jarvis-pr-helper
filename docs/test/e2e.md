# Локальный E2E-стенд Gitea + Jenkins + PostgreSQL

Стенд поднимает в Docker Compose настоящие Gitea 28.4.0, Jenkins и PostgreSQL 19, сервис `webhook-service` с `git` и томом зеркал, Prometheus, Grafana и init-контейнер, затем прогоняет end-to-end сценарии и формирует отчёт в Markdown и PDF со скриншотами.

## Запуск

Требования: Docker с Docker Compose, Go, Node.js/npm; Chromium для Playwright устанавливается `make e2e-deps`.

```bash
make e2e
```

Полный цикл: сборка Linux-бинарника (`make e2e-build`), подъём стенда (`make e2e-up`), E2E-тесты (`make e2e-test`), генерация отчёта (`make e2e-report`). Отчёт формируется и при падении тестов.

## Доступы и порты

| Сервис | URL на хосте | Учётные данные |
|--------|--------------|----------------|
| Gitea | http://localhost:3000 | `e2e` / `e2e-password` |
| Jenkins | http://localhost:8080 | `admin` / `admin` |
| Prometheus | http://localhost:9090 | без авторизации |
| Grafana | http://localhost:3001 | `admin` / `admin` |
| webhook-service: основной сервер | http://localhost:18081 | `/health`, `/webhook`, `/metrics` (Bearer-токен) |
| webhook-service: панель администрирования | http://localhost:18082 | `e2e-admin` / `e2e-admin-password` |

Внутри сети Docker: `webhook-service` обращается к `http://gitea:3000/api/v1`, `http://jenkins:8080` и `postgres:5432`; Gitea отправляет вебхуки на `http://webhook-service:8080/webhook`; Prometheus скрейпит `http://webhook-service:8080/metrics` с bearer-токеном; Grafana использует datasource `http://prometheus:9090`.

Том `webhook-config` с `config.yaml` и каталогом `backups` монтируется в контейнер `webhook-service` на запись: панель администрирования редактирует правила и создаёт резервные копии конфигурации. Том `mirror-data` монтируется в `/var/lib/webhook/mirrors` и сохраняет bare-зеркала между перезапусками/пересозданиями контейнера. Gitea настроена на доставку вебхуков на приватный адрес Docker-сети (`GITEA__security__ALLOWED_HOST_LIST`/`GITEA__webhook__ALLOWED_HOST_LIST`), вебхук репозиториев доставляет события Pull Request и Push.

## Артефакты

Каталог `e2e/reports/` добавлен в `.gitignore`:

- `e2e-report.md` — отчёт со сводкой, проверками, статусами, комментариями и скриншотами;
- `e2e-report.pdf` — тот же отчёт в PDF (A4);
- `screenshots/` — скриншоты страниц PR в Gitea, задач Jenkins и загруженного дашборда Grafana;
- `results.json` — результаты сценариев для генератора отчёта.

## Команды Makefile

| Команда | Действие |
|---------|----------|
| `make e2e` | Полный цикл: стенд, тесты, отчёт. |
| `make e2e-up` | Собрать бинарник и поднять/пересоздать контейнеры стенда (тома сохраняются). |
| `make e2e-down` | Остановить контейнеры. |
| `make e2e-clean` | Остановить стенд и удалить тома. |
| `make e2e-test` | Только E2E-тесты против поднятого стенда. |
| `make e2e-report` | Только генерация отчёта по `e2e/reports/results.json`. |
| `make e2e-deps` | Установить npm-зависимости и Chromium для Playwright. |
| `make e2e-build` | Собрать Linux-бинарник `bin/webhook-service-linux`. |

## Переменные окружения

Значения по умолчанию соответствуют `e2e/docker-compose.yml`.

| Переменная | По умолчанию | Назначение |
|------------|--------------|------------|
| `WEBHOOK_URL` | `http://localhost:18081` | Адрес основного webhook-service на хосте. |
| `ADMIN_URL` | `http://localhost:18082` | Адрес панели администрирования на хосте. |
| `E2E_ADMIN_USER` | `e2e-admin` | Логин администратора панели (значение `WEBHOOK_ADMIN_USER` в контейнере). |
| `E2E_ADMIN_PASSWORD` | `e2e-admin-password` | Пароль администратора панели (значение `WEBHOOK_ADMIN_PASSWORD` в контейнере). |
| `GITEA_URL` | `http://localhost:3000` | URL Gitea для API, вебхуков и скриншотов. |
| `GITEA_USER` | `e2e` | Пользователь Gitea. |
| `GITEA_PASSWORD` | `e2e-password` | Пароль Gitea. |
| `JENKINS_URL` | `http://localhost:8080` | URL Jenkins. |
| `JENKINS_USER` | `admin` | Пользователь Jenkins. |
| `JENKINS_PASSWORD` | `admin` | Пароль/токен Jenkins. |
| `E2E_WEBHOOK_TARGET_URL` | `http://webhook-service:8080/webhook` | URL вебхука в сети Docker. |
| `E2E_WEBHOOK_SECRET` | `e2e-webhook-secret` | HMAC-секрет вебхука. |
| `E2E_METRICS_TOKEN` | `e2e-metrics-token` | Bearer-токен для `GET /metrics`; должен совпадать с `metrics.auth_token` в конфигурации стенда. |
| `PROMETHEUS_URL` | `http://localhost:9090` | URL Prometheus на хосте для E2E-проверки скрейпа. |
| `GRAFANA_URL` | `http://localhost:3001` | URL Grafana на хосте для проверки дашборда и скриншота. |
| `GRAFANA_USER` | `admin` | Пользователь Grafana. |
| `GRAFANA_PASSWORD` | `admin` | Пароль Grafana. |
| `E2E_RESULTS` | `reports/results.json` (относительно `e2e/`) | Файл результатов тестов. |
| `E2E_REPORT_DIR` | каталог `results.json` | Каталог отчёта и скриншотов. |

## Примечания

- Сценарии покрывают все типы проверок, событие `synchronized`, выбор события триггерами (`opened`/`reopened`), таймаут Jenkins, доступ к `/metrics` (401 без токена, OpenMetrics с bearer-токеном), загрузку дашборда Grafana с активным скрейпом Prometheus, панель администрирования и автомердж: готовность и сохранность bare-зеркал, успешный merge-коммит в несколько веток-назначений, конфликт с draft/WIP ПР-заготовкой и переиспользование, ручное разрешение конфликта, `up_to_date`, включение правила с фоновой инициализацией зеркала, ручной запуск, граф/историю/зеркала, удаление и пересоздание зеркала, новые метрики; состав и ожидания — в `e2e/automerge_test.go`, `e2e/e2e_test.go` и `e2e/admin_test.go`.
- Ветки и файлы в сценариях имеют уникальный суффикс запуска, поэтому тесты можно повторять на том же стенде без очистки томов.
- Стенд описан в `e2e/docker-compose.yml`; конфигурация сервиса — в `e2e/config/webhook.template.yaml` (секции `storage`, `admin`, `gitea.mirror_dir`, `gitea.sync_interval`, правила `automerge` тестовых репозиториев); токен Gitea создаётся `e2e/init/init.sh` один раз и хранится в томе; init заранее создаёт репозитории с включёнными правилами автомерджа для готовности зеркал при старте; PostgreSQL использует отдельный том `postgres-data`. Токен `/metrics` в стенде задан в `metrics.auth_token` шаблона (`e2e-metrics-token`).
- Провижининг Grafana и конфигурация Prometheus — в `e2e/grafana/provisioning/` и `e2e/prometheus/prometheus.yml`; шаблон дашборда — `grafana/dashboard.json` (правило его синхронизации с метриками — в `AGENTS.md`).
- Для чистого старта: `make e2e-clean`, затем `make e2e-up`.
- `webhook-service` в стенде использует локально собранный бинарник под архитектуру хоста.
