# Установка и запуск

## Быстрый старт

1. Разверните PostgreSQL 19 и создайте базу с пользователем, которому разрешено создание таблиц (миграции применяются автоматически при запуске `run`).
2. Скопируйте пример конфигурации и заполните значения, включая `storage.dsn`, при необходимости `admin.listen_addr`:

```bash
cp config.example.yaml config.yaml
```

3. При включённой панели администрирования задайте переменные окружения администратора:

```bash
export WEBHOOK_ADMIN_USER=admin
export WEBHOOK_ADMIN_PASSWORD=change-me
```

4. Запустите сервис локально:

```bash
go run ./cmd/webhook-service run -config config.yaml
```

или через Docker Compose (см. раздел ниже; задайте `WEBHOOK_ADMIN_USER`, `WEBHOOK_ADMIN_PASSWORD` и параметры PostgreSQL при необходимости).

Перед запуском конфигурацию, доступность PostgreSQL, учётные данные панели и доступность Gitea/Jenkins можно проверить командой `check`:

```bash
go run ./cmd/webhook-service check -config config.yaml
```

Подробности по ключам — в [configuration.md](configuration.md), по командам и кодам возврата — в [openspec/specs/service-cli/spec.md](../openspec/specs/service-cli/spec.md).

## Локальный запуск

- Сборка: `make build` → бинарник `bin/webhook-service`.
- Запуск: `./bin/webhook-service run -config config.yaml` или `make run-server` (использует `./config.yaml` и `--debug`).
- Проверка: `./bin/webhook-service check -config config.yaml` или `make run-check`.
- Подробное логирование: флаг `-debug`.
- Адрес прослушивания задаётся `server.listen_addr`; health check — `GET /health` (см. [webhook-http-api](../openspec/specs/webhook-http-api/spec.md)).
- Каталог с `config.yaml` и создаваемый рядом каталог `backups` должны быть доступны процессу на запись, иначе панель не сможет сохранить правила и создать бэкап.

## Веб-панель администрирования

- Включается непустым `admin.listen_addr` (например, `:8081`); при пустом значении или отсутствии секции панель отключена и переменные `WEBHOOK_ADMIN_USER`/`WEBHOOK_ADMIN_PASSWORD` не требуются.
- Вход выполняется по логину и паролю из `WEBHOOK_ADMIN_USER` и `WEBHOOK_ADMIN_PASSWORD`; значения в `config.yaml` не хранятся. Сессия действует 12 часов.
- Страницы: текущая конфигурация, репозитории и правила (создание, изменение, удаление, включение/отключение, добавление репозитория из каталога Gitea), каталог Gitea, история вебхуков, статистика и бэкапы конфигурации.
- Глобальные настройки в панели доступны только для просмотра; секреты маскируются.
- Подробные требования и сценарии — в спецификациях активного изменения [openspec/changes/add-admin-panel](../openspec/changes/add-admin-panel/proposal.md).

## Docker и Docker Compose

- `Dockerfile`: многоэтапная сборка на `golang:1.27.5`, образ на `ubuntu:noble`; бинарник запускается с `/etc/webhook/config.yaml` и флагом `--debug`, каталог `/etc/webhook/backups` создаётся в образе.
- Сборка образа: `make docker-build` или `docker build -t gitea-jenkins-webhook .`.
- `docker-compose.yml` поднимает PostgreSQL 19 и webhook-service, монтирует каталог проекта в `/etc/webhook` (writable), поэтому `./config.yaml` доступен как `/etc/webhook/config.yaml`, а бэкапы создаются в `./backups`; публикует порты `8080` (основной сервер) и `8081` (панель). В конфиге при этом должно быть `server.listen_addr: ":8080"` и `admin.listen_addr: ":8081"`, а `storage.dsn` указывать на хост `postgres`.
- Переменные Compose: `POSTGRES_USER`, `POSTGRES_PASSWORD`, `POSTGRES_DB` (по умолчанию `webhook`), `WEBHOOK_ADMIN_USER`, `WEBHOOK_ADMIN_PASSWORD` (задайте свои значения, значения по умолчанию предназначены только для примера).
- `make docker-run` запускает тот же стек Docker Compose (`docker compose up -d --build`) с PostgreSQL 19 и webhook-service; перед запуском нужен `./config.yaml` и при необходимости — переменные окружения администратора и PostgreSQL (подробности — в `makefiles/docker.mk`).

## Настройка Gitea

1. Создайте webhook для события Pull Request: URL `http(s)://<host>:<port>/webhook`, секрет — значение `server.webhook_secret`; проверка подписи описана в [webhook-http-api](../openspec/specs/webhook-http-api/spec.md).
2. Создайте персональный access token с доступом на чтение репозитория, файлов и коммитов PR, открытых PR, а также на публикацию комментариев и статусов коммита. Укажите его в `gitea.token`; API должен быть доступен по `gitea.base_url` (обычно `https://<host>/api/v1`).
3. Для каталога организаций и репозиториев токену нужен доступ к их перечислению в пределах инстанса (для полного списка — права администратора инстанса). Если прав недостаточно, синхронизация завершится ошибкой, предыдущий кэш сохранится, а текст ошибки будет показан в панели; обработка вебхуков продолжит работать.

## Настройка Jenkins

1. Укажите `jenkins.base_url` и при необходимости `jenkins.username` / `jenkins.api_token` (Basic Auth).
2. Имена задач должны соответствовать `job_pattern` триггера `jenkins_job_link`; паттерн может содержать Go-шаблон (например `{{ .Number }}`). Папка задач задаётся в `jenkins_job_link.job_root`.
3. Внешний адрес API: `GET <jenkins.base_url>/api/json`; для папки — `/job/<job_root>/api/json?tree=jobs[name,url,fullName]`.

## E2E-стенд

Для локальной проверки с настоящими Gitea, Jenkins и PostgreSQL используется Docker Compose стенд из каталога `e2e/`:

```bash
make e2e
```

Запуск, доступы, переменные окружения и артефакты описаны в [test/e2e.md](test/e2e.md).
