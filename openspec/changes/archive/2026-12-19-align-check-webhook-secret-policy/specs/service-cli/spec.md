# Spec Delta

## MODIFIED Requirements

### Requirement: Диагностика конфигурации командой `check`
Команда `check` SHALL последовательно проверять существование файла, загрузку и валидацию конфигурации, настройки сервера, доступность Jenkins и Gitea, доступ к репозиториям и соответствие задач Jenkins.

#### Scenario: Файл не найден
- **WHEN** файл по пути `-config` не существует
- **THEN** выводится `ERROR: Configuration file not found: <путь>`
- **AND** процесс завершается с кодом `1` без выполнения остальных этапов

#### Scenario: Ошибка загрузки или валидации
- **WHEN** конфигурация не читается, не разбирается или не проходит валидацию
- **THEN** выводится `ERROR: Failed to load configuration: <ошибка>`
- **AND** процесс завершается с кодом `1`

#### Scenario: Проверка настроек сервера
- **WHEN** `server.listen_addr` пуст, `server.worker_pool_size <= 0` или `server.queue_size <= 0`
- **THEN** выводится `ERROR: Server configuration invalid: <ошибка>`
- **AND** процесс завершается с кодом `1`
- **AND** при корректных настройках сервера выводится `✓ Server configuration is valid`

#### Scenario: Пустой секрет вебхука
- **WHEN** `server.webhook_secret` пуст, а остальные настройки сервера корректны
- **THEN** выводится предупреждение `⚠ Warning: server.webhook_secret is not set; webhook signature verification is disabled`
- **AND** увеличивается счётчик предупреждений, а команда продолжает проверку Jenkins, Gitea и репозиториев
- **AND** предупреждение учитывается в итоговой строке `Summary`

#### Scenario: Jenkins недоступен
- **WHEN** запрос доступности к Jenkins (`GET <jenkins.base_url>/api/json` с Basic Auth при заданных учётных данных) завершается ошибкой или не возвращает 2xx
- **THEN** выводится сообщение `✗ Jenkins is not accessible at <url>: <ошибка>`
- **AND** процесс завершается с кодом `1`

#### Scenario: Gitea недоступен
- **WHEN** запрос доступности к Gitea (`GET <gitea.base_url>/user` с заголовком `Authorization: token <token>`) завершается ошибкой или не возвращает 2xx
- **THEN** выводится сообщение `✗ Gitea is not accessible at <url>: <ошибка>`
- **AND** процесс завершается с кодом `1`

#### Scenario: Проверка доступа к первому репозиторию
- **WHEN** список репозиториев не пуст
- **THEN** для первого репозитория выполняется запрос `GET /repos/{owner}/{repo}` к Gitea
- **AND** успех учитывается как пройденная проверка с выводом `✓ Gitea repository access verified`
- **AND** ошибка или некорректный формат имени репозитория учитываются как предупреждение и не прерывают команду

#### Scenario: Репозитории не настроены
- **WHEN** список `repositories` пуст
- **THEN** выводится предупреждение `⚠ Warning: No repositories configured, skipping repository access check`
- **AND** проверка продолжается
