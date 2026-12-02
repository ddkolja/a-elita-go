# AGENTS.md — как работать в этом репозитории

Единственный файл правил для агентов; остальные — `docs/ARCHITECTURE.md` (карта кода) и
`../.hermes/plans/` (план миграции). Новые файлы-инструкции не заводить.

- Читать сначала `docs/ARCHITECTURE.md`, потом план в `../.hermes/plans/`.
- Референс стиля — `../go-migration/evidence/ref-translator` (исходники, не README); сверяться при каждом новом пакете.
- Легаси — `../prod-source` (только чтение). Каждый перенесённый кусок ссылается на строки Python в комментарии.
- TDD: тест сначала (`stub_*.go` для юнит, `//go:build integration` + `internal/dbtest` для PG).
- Перед коммитом `make check` зелёный. Интеграционные тесты — на сервере `sniper` в `crm_test`
  (кросс-компиляция `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go test -c -tags integration`).
- Прод не трогать без явного «да» владельца; на проде бэкап → health → переключение.
- HTML из легаси не редактировать руками — только `python3 scripts/extract_pages.py ../prod-source/app/web_ui.py`.
