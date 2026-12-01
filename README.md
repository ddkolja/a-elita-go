# a-elita-go

Go-backend A-Elita (https://a-elita.dieza.net/): server + worker на PostgreSQL 19.
Перенос из Python по стратегии in-place strangler: неперенесённые маршруты
реверс-проксируются на легаси (`LEGACY_ADDR`, 127.0.0.1:8137).

План и артефакты: `../.hermes/plans/2026-12-01_193857-a-elita-go-migration.md`, `../go-migration/INDEX.md`.

## Разработка
```
make check          # gofmt, vet, staticcheck, golangci-lint, unit, integration, govulncheck
make test           # unit (race)
make test-integration   # нужен TEST_DATABASE_URL (на сервере: crm_test + одноразовая схема)
make generate       # sqlc
make build          # bin/a-elita-{go,worker,migrate}-<sha>
```
Конфиг — только env (`.env.example`). Миграции — goose, `go run ./cmd/migrate up|down|status`.

## Правила
Без ИИ/LLM в коде; SQL только параметры; деньги — decimal/numeric; интерфейсы у потребителя;
ошибки — `%w`, сообщения на английском; коммит — только зелёный `make check`.
