# Архитектура a-elita-go

Карта кода для человека и агента: что где лежит, какие правила действуют. Подробный план —
`../.hermes/plans/2026-12-01_193857-a-elita-go-migration.md`, аудиты — `../go-migration/INDEX.md`.
Референс стиля — github.com/MasterErik/translator.

- `internal/documents/pipeline.go` (фаза 4.9, порт pipeline.py 1:1): `ProcessDocument` (запись+фирмы → оригинал (только имя в uploads) → sha256 → `extract.Extract`+`Sanitize` → пусто/ошибка → документ error + факт `error` → транзакция: extraction upsert по (tenant,document,sha256,engine) → `FactsFromText` → `ApplyAnalysis`); `ApplyAnalysis` (период `DecidePeriod`+`SuspiciousDocumentDate`, слабые <0.6 → needs_review, upsert фактов с защитой user/verified, удаление устаревших авто-фактов, kind при conf≥0.7 и kind∈{other,"",тот же}, `period_source='manual'` не трогается, заголовок, `document_line_items` пересборкой, audit `recognition` + `rules_version`). Статусы D9: `done`/`needs_review` (CHECK 00003 допускает и legacy `ready`/`unprocessed` — Python при откате). `Pipeline.Process` — адаптер `jobs.Processor`; `cmd/worker` запускает очередь.
- `internal/library/` (фаза 4.10, порт app/documents/routes.py 1:1 + расширения ТЗ): `Deps{Pool, Uploads}`, `Routes(mux, Guard)` — все `/api/library/*` (список с фильтрами/поиском/пагинацией, `/docflow`, `/recognition/progress`, карточка, `PATCH`, факты `PUT`/`DELETE`, `reanalyze`, `verify`, комментарии, `bulk-classify`, таксономия, `trades`, `months`, `exports`, `source`→303, файл с проверкой size+sha256). Обработчики `func(*http.Request) (any, error)`; wrapper → JSON 200 / 303 / `httpx.APIError`. Доступ — `Principal.TenantID/FirmIDs/Perms` (порт `access`/`require_perm` из admin.py). Транзакция на запрос (`visibleDocumentTx`, `setLinksTx`, `actorIDTx`), аудит как в Python (`update`/`fact_edit`/`bulk_classify` + `verify`/`fact_delete`). `packages.go` — порт `documents/packages.py` (4.11): черновики выбора (`/drafts`), комплекты (`/packages`: манифест sha256 по `id:sha256:archive_path`, 1–1000 док., `group_by_category`), `/late-documents`, `/zip` (`buildZip`: каждый оригинал сверяется с манифестом по size+sha256 до записи и size+mtime после → 503 + status=error; архив во временный файл, RSS не растёт с размером комплекта), `/transfers` (подтверждение передачи). Регистрация в `app.Handler` — фаза 4.13 (сейчас только тесты).
- `web/documents/` (фаза 4.12, D11): статический раздел «Документы» — `index.html` + `app.js` (ванильный JS, без сборки и CDN; embedding через `web/documents.go`). Порт рабочей страницы `app/documents/page.py` с расширениями ТЗ §16: слева год/месяц со счётчиками (`/api/library/months`), таблица с чекбоксами («выбрать все на странице»), выбор хранится в серверном черновике (`/api/library/drafts`) и переживает смену фильтров/страниц, карточка-редактор с позициями (`line_items`) и признаками (PUT/DELETE факта, «Подтвердить» → `/verify`, «Перераспознать»), предпросмотр, массовая классификация, комплекты + «Скачать ZIP», история пакетов и передач (`/api/library/exports`), адаптив <900px — одна колонка. Маршруты `library.Pages`: `/documents`, `/documents/{record}`, `/library`, `/library/{record}` (404 «Карточка не найдена»), `/documents/app.js`.
- Фаза 4.14 — `internal/documents/sync.go`: порт `importer.py` (`Backfill`: проекция легаси-ссылок aelita_tg_inbox / diary / ingestion / trade_file / company_file / platform_file / expense_file в `stored_files`+`document_records`+`document_sources`+`document_trade_links`, `pg_advisory_xact_lock(617930558168363636)` — один backfill на базу, любая ошибка откатывает всё, оригиналы не тронуты) и `sync.py` (`SyncTelegramFile`); `Duplicates` — отчёт по `stored_files.sha256` (в карточке поле `duplicates`, ничего не удаляется). `jobs.ReprocessAll` = `Ensure` (идемпотентно: ON CONFLICT). `cmd/worker`: цикл Backfill каждые 300 с (порт `reconcile.py`) + разовые `-reprocess-all`, `-duplicates`.
- Первая выкладка на прод — 03.12.2026 через GitHub Actions (`DEPLOY_ENABLED=true`, `DEPLOY_MIGRATE=true`): Go на 127.0.0.1:8139, nginx `location /` → 8139 (ручной шаг на сервере: бэкап conf → sed → `nginx -t` → reload; upload-локации `/api/expenses/scan|…` остались напрямую на Python 8137). Юниты `a-elita-go`, `a-elita-worker` (deploy/*.service). HTML-страницы без сессии → 303 `/login` (`Middleware.RequirePage`, parity require_auth), API — 401 JSON.
- Фаза 4.13 — `app.Handler` регистрирует `library.Routes` + `library.Pages` (при `Pool != nil && Store != nil`): `/api/library/*`, `/documents*`, `/library*` обслуживает Go и помечает ответы `X-Handler: go`; на Python 8137 больше не проксируются. Выкладка — только GitHub Actions (`ci-cd.yml`: releases/<sha> → pg_dump → migrate up (DEPLOY_MIGRATE) → restart `a-elita-go a-elita-worker` → `/ready` → откат), включается variable `DEPLOY_ENABLED=true` после «да» владельца.
- `internal/documents/jobs/` (фаза 4.8, порт queue.py 1:1): `Queue.Ensure/EnsureDocument` (job только без extraction для текущего sha256), `Claim` (транзакция + `FOR UPDATE SKIP LOCKED`, stale running >10 мин → queued, свежие первыми), `Complete/Fail` (≤3 попыток → failed + документ error), `Progress`, `Requeue` (reanalyze), `Cancel`; `Worker.Run` (N воркеров, Ensure каждые 300 с, poll 3 с) поверх `Processor` (pipeline 4.9).
- `migrations/00003_documents_v2.sql` (фаза 4.6): статусы D9 (`pending/processing/done/needs_review/error`, data-migration из `unprocessed/ready`+`needs_review`), `operation_date`/`verified_at`, `document_line_items` (D16, FK → document_records CASCADE), FTS `search_vector` + pg_trgm GIN, FK-индексы DB-6, `kv.rules_version`. Down возвращает старые статусы.

- Подготовленные бухгалтерские таблицы отображаются прямо в карточке комплекта: `packageDetail` возвращает `accounting_report` из последнего аудита `accounting_report_generated`, только если таблица и все первичные документы входят в доступный комплект. `web/documents/app.js` показывает товары RU/ET, количество, цены, НДС, итоги по каждому чеку и ссылки на оригиналы. Чтение и навигация не создают бухгалтерских записей; Excel остаётся экспортом.

## Раскладка

```
cmd/server        HTTP: Go-маршруты + реверс-прокси на Python (8137), graceful shutdown
cmd/worker        фоновые процессы (очередь документов, Telegram) — домены с Ф4/Ф5
cmd/migrate       goose up|down|status (миграции встроены в бинарник)
cmd/hashpw        ADMIN_PASSWORD_HASH (pbkdf2-sha256, 600k итераций)
migrations/       *.sql + embed.go; нумерация сквозная с Python-миграциями после Ф10
internal/config   config.yaml (несекретное) + .env (секреты) + env-override по тегам
internal/db       pgxpool, InTx
internal/dbtest   одноразовая схема crm_test_<hex> для интеграционных тестов (tag integration)
internal/httpx    Chain, Recover, RequestID, Logging, JSON-ошибки
internal/legacyproxy  httputil.ReverseProxy → Python, 502 JSON если тот лежит
internal/auth     вход: Telegram Widget, PBKDF2, серверные сессии, middleware, кука-мост
internal/app      сборка mux: Go-маршруты, потом "/" → прокси
internal/rules    Ф4: правила извлечения 1:1 из recognition/rules.py + periods.py (regexp2 — Python-lookaround),
                   LineItems (таблица позиций по pdftotext -layout, только двигатель «text»);
                   golden-тест: testdata/golden/*.json (gitignored, `python3 scripts/export_golden.py`)
web/              HTML из легаси (scripts/extract_pages.py, дословно)
deploy/           systemd-юниты (ставятся GitHub Actions); выкладка — только CI/CD, docs/CICD.md
```

## Правила

- Домен = пакет в `internal/`: `types.go`, `store.go` (интерфейс у потребителя), `<impl>_pgx.go`,
  `stub_*.go` для юнит-тестов, `*_test.go`. Интерфейсы маленькие, зависят от `context` и своих типов.
- Ошибки: sentinel `Err…` + `%w`; тексты на английском, кроме ответов API, которые показывает фронт.
- SQL: только параметры; pgx ↔ shopspring/decimal напрямую (numeric без потерь проверен).
- Конфиг: добавить поле с тегом `yaml:"NAME"` в `config.Config` — env-override подхватится сам.
- Миграции: только вперёд на проде; `-- +goose Down` обязателен (гоняется в тестах).
- Прокси: маршрут регистрируется в Go только когда он перенесён целиком; `"/api/"` префиксом не регистрировать.
- Без ИИ/LLM/ML в функционале (ТЗ §1).

## Сессии (Ф3)

- `ael_session` — Go: 32 случайных байта, в базе sha256(token), 7 сут, sliding <72 ч, отзыв `revoked_at`.
- `session` — кука-мост для Python: HMAC `uid.exp.sig`, секрет `sha256("session:"+TELEGRAM_TOKEN)`,
  180 сут (байт-в-байт admin.py:784). Ставится и снимается вместе с `ael_session`. Убирается в Ф10.
- Вход: `/auth/telegram` → подпись Widget → `users` по tg_id/username (дозапись tg_id) →
  автосоздание менеджера для незнакомца → уведомление владельцам (Bot API) → сессия → 303 `/`.
- `/signup`, `/`, `/{section}` пока отдает Python (кука `signup` в легаси нигде не ставится — маршрут мёртв).
