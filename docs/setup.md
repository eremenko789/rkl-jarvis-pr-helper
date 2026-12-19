# Установка и запуск

## Быстрый старт

1. Скопируйте пример конфигурации и заполните значения:

```bash
cp config.example.yaml config.yaml
```

2. Запустите сервис локально:

```bash
go run ./cmd/webhook-service run -config config.yaml
```

или через Docker Compose:

```bash
docker compose up --build
```

Перед запуском конфигурацию и доступность Gitea/Jenkins можно проверить командой `check`:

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

## Docker и Docker Compose

- `Dockerfile`: многоэтапная сборка на `golang:1.27.5`, образ на `ubuntu:noble`; бинарник запускается с `/etc/webhook/config.yaml` и флагом `--debug`.
- Сборка образа: `make docker-build` или `docker build -t gitea-jenkins-webhook .`.
- `docker-compose.yml` монтирует `./config.yaml` в `/etc/webhook/config.yaml` и публикует порт `8081:8081`; в конфиге при этом должно быть `server.listen_addr: ":8081"`.
- `make docker-run` собирает образ и запускает контейнер с `config.example.yaml` (подробности — в `makefiles/docker.mk`).

## Настройка Gitea

1. Создайте webhook для события Pull Request: URL `http(s)://<host>:<port>/webhook`, секрет — значение `server.webhook_secret`; проверка подписи описана в [webhook-http-api](../openspec/specs/webhook-http-api/spec.md).
2. Создайте персональный access token с доступом на чтение репозитория, файлов и коммитов PR, открытых PR, а также на публикацию комментариев и статусов коммита. Укажите его в `gitea.token`; API должен быть доступен по `gitea.base_url` (обычно `https://<host>/api/v1`).

## Настройка Jenkins

1. Укажите `jenkins.base_url` и при необходимости `jenkins.username` / `jenkins.api_token` (Basic Auth).
2. Имена задач должны соответствовать `job_pattern` триггера `jenkins_job_link`; паттерн может содержать Go-шаблон (например `{{ .Number }}`). Папка задач задаётся в `jenkins_job_link.job_root`.
3. Внешний адрес API: `GET <jenkins.base_url>/api/json`; для папки — `/job/<job_root>/api/json?tree=jobs[name,url,fullName]`.

## E2E-стенд

Для локальной проверки с настоящими Gitea и Jenkins используется Docker Compose стенд из каталога `e2e/`:

```bash
make e2e
```

Запуск, доступы, переменные окружения и артефакты описаны в [test/e2e.md](test/e2e.md).
