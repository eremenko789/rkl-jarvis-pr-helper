# Дизайн-система админ-панели

Интерфейс панели администрирования (`internal/admin/templates`, `internal/admin/static`) оформлен по мотивам сайта [redkit-lab.ru](https://redkit-lab.ru/): светлая промышленная тема, тёмный текст, красный акцент, крупные скругления и пилюли-кнопки. Требования к страницам и поведению панели — в [openspec/changes/add-admin-panel](../openspec/changes/add-admin-panel/proposal.md); этот документ описывает только визуальную систему.

## Токены

Все токены объявлены в `:root` файла `internal/admin/static/admin.css` с префиксом `--rk-`:

| Группа | Значения |
|--------|----------|
| Бренд | `--rk-red: #dc2828`, `--rk-red-hover: #b91f1f`, `--rk-red-soft: #fdecec`, `--rk-ink: #232323` |
| Поверхности | `--rk-bg: #f2f2f2`, `--rk-surface: #ffffff`, `--rk-surface-muted: #fafafa`, `--rk-divider: #f1f0f5`, `--rk-border: #e9e9e9`, `--rk-border-strong: #dcdbe1` |
| Текст | `--rk-ink`, `--rk-ink-soft: #3b3a3a`, `--rk-muted: #767676` |
| Статусы | `--rk-success`, `--rk-warning`, `--rk-error`, `--rk-info` и их `-bg`/`-border` пары |
| Скругления | `8px`, `12px`, `18px`, `24px`, `36px`, `999px` |
| Тени | `--rk-shadow-sm`, `--rk-shadow-md`, `--rk-shadow-hover`, фокус `--rk-focus` |
| Типографика | `--rk-font` (Roboto 300–700, локальные woff2 в `static/fonts`), `--rk-mono` |

Палитра, шрифт Roboto и скругления взяты с сайта redkit-lab.ru; внешние запросы не используются, потому что CSP панели запрещает внешние источники.

## Типографика и заголовки

- Базовый текст: 15px, межстрочный интервал 1.55, цвет `--rk-ink`.
- Заголовок страницы: `.page-head h2` (26–34px, вес 600) с красным маркером `//` псевдоэлементом; под ним `.page-lead` (14px, `--rk-muted`).
- Заголовки карточек `h3` 20px с красной вертикальной полосой; `h4`/`h5` — 16px/14px.
- Служебные подписи: `.eyebrow` (11px, uppercase, красный), `.hint`, `.muted`.

## Каркас и навигация

- Авторизованные страницы: `.shell` — сайдбар `.sidebar` (264px, sticky) и `.workspace` с верхней панелью `.topbar` и `.content` (максимум 1440px).
- Сайдбар: бренд `REDKIT LAB` / `Webhook Admin`, пункты `.nav a` с SVG-иконками и активным состоянием `.active`, карточка `.sidebar-card` внизу.
- Верхняя панель: хлебные крошки `.topbar-context`, блок пользователя `.userbox` (аватар, имя, роль, кнопка выхода).
- Экран входа: отдельный `.auth-shell` с фоном-градиентом, `.auth-card` по центру, брендом и формой.
- На экранах до 1024px сайдбар превращается в верхнюю панель с горизонтальной прокруткой навигации; до 720px уменьшаются отступы, карточки и таблицы.

## Компоненты

- **Карточки:** `.card` — белая поверхность, радиус 24px, тонкая граница, мягкая тень; `.rule-card` — увеличенный радиус 36px для правил репозиториев.
- **Кнопки:** `.btn` (красная пилюля), `.btn-secondary` (белая с тёмной рамкой), `.btn-ghost`, `.btn-danger`, `.btn-danger-ghost`, размер `.btn-sm`. Для форм и действий используются классы, а не инлайновые стили.
- **Формы:** `.stack`, `.grid2`, `.grid3`, `.form-actions`, `fieldset` с подписью `legend`, стилизованные `input`/`select`/`textarea`/`checkbox`. Все поля доступны без JavaScript; `app.js` только переключает видимость наборов полей проверки по `data-check-type` и настраивает HTMX.
- **Таблицы:** скруглённая рамка, верхний регистр заголовков, hover строк; широкие таблицы оборачиваются в `.table-wrap` с горизонтальной прокруткой.
- **Статусы:** `.badge` с вариантами `badge-success`, `badge-error`, `badge-warning`, `badge-info`, `badge-neutral`, `badge-accent`.
- **Уведомления и состояния:** `.flash`, `.error`, `.callout` (+ `.warning`), `.empty-state`.
- **Статистика:** `.metric-grid` и `.metric-card` (+ `.accent`) с крупными значениями и подписями.
- **Параметры конфигурации:** `.kv` — сетка «ключ-значение» с чередованием фона и разделителями.
- **Прочее:** `.list-chips`, `.pagination`, `.section-head`, `pre.body`, `code`.

## Ассеты и ограничения

- `internal/admin/static/admin.css` — токены и все компоненты; правило `[hidden] { display: none !important; }` обязательно, потому что `fieldset` имеет авторский `display: flex`.
- `internal/admin/static/fonts/roboto-latin.woff2`, `roboto-cyrillic.woff2` — локальный вариативный Roboto (300–700).
- `internal/admin/static/favicon.svg` — иконка в фирменном красном цвете.
- `internal/admin/static/htmx.min.js`, `app.js` — локальные скрипты; внешние CDN и инлайновые скрипты/стили не используются из-за CSP.
- Шаблоны находятся в `internal/admin/templates`; общий каркас — `layout.html`, страницы определяют блок `content` (каталог дополнительно `catalog_content` для HTMX-обновления).
