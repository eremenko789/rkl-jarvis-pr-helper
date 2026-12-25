# Tasks

## 1. Конфигурация и пример конфигурации

- [ ] 1.1 Добавить в `internal/config` тесты на тип `submodule_branch`: валидация без вложенного объекта настроек, значения по умолчанию для `success_description` и `failure_description`, отклонение постороннего вложенного объекта, разбор примера из `config.example.yaml`; убедиться, что тесты падают до реализации (`go test ./internal/config`).
- [ ] 1.2 Добавить `CheckTypeSubmoduleBranch = "submodule_branch"`, обработку типа в `validateRepositoryChecks` и подстановку описаний по умолчанию; проверить прохождение `go test ./internal/config`.
- [ ] 1.3 Добавить в `config.example.yaml` пример правила `submodule_branch` с общими полями и расширить тест примера конфигурации; проверить `go test ./internal/config`.

## 2. Клиент Gitea

- [ ] 2.1 Добавить в `internal/gitea` httptest-тесты для `GetContents` (декодирование base64, поля `type`, `sha`, `submodule_git_url`, экранирование пути, 404 и ошибки API) и `CompareCommits` (запрос `compare/{base}..{head}` с `files=false&verification=false`, разбор `total_commits`, ветка со слешами, ошибки API); убедиться, что тесты падают до реализации (`go test ./internal/gitea`).
- [ ] 2.2 Реализовать типы `ContentsResponse`/`CompareResponse` и методы `GetContents` и `CompareCommits` в `internal/gitea`; проверить `go test ./internal/gitea`.

## 3. Разбор `.gitmodules` и оценка проверки

- [ ] 3.1 Добавить unit-тесты `internal/checks` для парсера `.gitmodules` (несколько секций, комментарии, кавычки, отсутствие/пустой `branch`, `branch = .`), разрешения URL (`./`, `../`, абсолютные и ssh/scp URL того же Gitea, внешние и неразбираемые URL), а также формирования `success`/`failure` с обрезкой описания до 255 байт; убедиться, что тесты падают (`go test ./internal/checks`).
- [ ] 3.2 Реализовать в `internal/checks` парсер `.gitmodules`, разрешение URL подмодуля и оценку `submodule_branch`; проверить `go test ./internal/checks`.

## 4. Процессор

- [ ] 4.1 Добавить тесты `internal/processor` с fake `GiteaClient`: данные подмодулей запрашиваются один раз и только при применимом правиле; проверка выполняется на `opened`, `synchronized`, `reopened`; ошибка `.gitmodules`/подмодуля/Compare даёт `error` всем правилам `submodule_branch`; ошибка не мешает другим типам проверок; успех и неуспех; отсутствие комментария; убедиться, что тесты падают (`go test ./internal/processor`).
- [ ] 4.2 Реализовать загрузку и оценку данных подмодулей в `runChecks`, расширить интерфейс `GiteaClient` и обновить fake-клиенты; проверить `go test ./internal/processor`.
- [ ] 4.3 Проверить компиляцию всех пакетов и существующих тестов после расширения интерфейса `GiteaClient`; выполнить `go test ./...`.

## 5. Админ-панель

- [ ] 5.1 Добавить тесты `internal/admin` на наличие типа `submodule_branch` в форме, создание и редактирование такой проверки без вложенных настроек, сохранение в `config.yaml` и отображение в списке; убедиться, что тесты падают (`go test ./internal/admin`).
- [ ] 5.2 Добавить `submodule_branch` в `check_form.html` и обработку формы в `pages_rules.go`; проверить `go test ./internal/admin`.

## 6. E2E и документация

- [ ] 6.1 Расширить E2E-фикстуры созданием репозитория подмодуля и gitlink-коммита и добавить сценарии: коммит достижим (`success`), коммит не достижим (`failure` с путём и веткой), PR без изменения подмодуля всё равно проверяется, внешний URL пропускается, `branch = .` использует `base.ref`; проверить `make e2e` и наличие сценариев в отчёте.
- [ ] 6.2 Кратко обновить `README.md`, `docs/README.md`, `docs/architecture.md` и `docs/configuration.md` для нового типа проверки со ссылками на спецификации, не дублируя требования; проверить актуальность ссылок и формулировок по репозиторию.

## 7. Интеграционная проверка

- [ ] 7.1 Запустить `make test`, `make lint` и `make e2e`; убедиться, что все проверки проходят, а изменение задач соответствует спецификациям.

## Workflow follow-up

- После выполнения и проверки задач заархивировать изменение `add-submodule-branch-check` процедурой OpenSpec и проверить итоговые спецификации.
