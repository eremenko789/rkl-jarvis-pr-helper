# Spec Delta

## MODIFIED Requirements

### Requirement: Маршрутизация HTTP-запросов
Сервис SHALL принимать только запросы, соответствующие зарегистрированным маршрутам и методам.

#### Scenario: Неизвестный маршрут
- **WHEN** запрос направлен на путь, отличный от `/health`, `/webhook` и `/metrics`
- **THEN** возвращается `404 Not Found`

#### Scenario: Неподдерживаемый метод
- **WHEN** на `/health` или `/metrics` отправлен метод, отличный от `GET`, или на `/webhook` — метод, отличный от `POST`
- **THEN** возвращается `405 Method Not Allowed`
