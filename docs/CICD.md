# CI/CD: GitHub Actions → VPS (A-Elita Go)

> `.env` прода не source-ится в bash: `DATABASE_URL` содержит незаквоченный `&` (bash обрывает значение → миграции ушли бы в `public`). Значение читается `sed`-ом буквально, migrate запускается только при `search_path%3Dprod_` в URL.

> concurrency-группа `a-elita-production-deploy` объявлена один раз на уровне workflow. Job-level `concurrency` с тем же именем в deployment-job даёт мгновенный failure без runner/шагов/логов (GitHub: "deadlock was detected for concurrency group") — не дублировать.

Единственный способ выкладки — GitHub Actions (указание владельца от 02.12.2026).
Ручные `release.sh`, `ci-deploy.sh`, rsync с ноутбука — **не актуальны и запрещены**.

## Схема

```
push в main ──► lint ──► test (PG19 + poppler + tesseract) ──► build (linux/amd64, артефакт)
                                                              │
                        variable DEPLOY_ENABLED=true ◄────────┘
                                    │
                                    ▼
              SSH на VPS: releases/<sha12>/ → MANIFEST → бэкап pg_dump → юниты → current
                          → migrate (если DEPLOY_MIGRATE=true) → restart → /ready:8139
                          → провал: current ← предыдущий релиз, restart, job красный
                                    │
                                    ▼
                              Telegram (если заданы TELEGRAM_*)
```

`rollback.yml` (вкладка Actions → Run workflow) — ручной откат `current` на предыдущий релиз.
Схема БД не откатывается: миграции обязаны быть обратно совместимыми (D14 плана).

## Что где лежит (VPS)

| Путь | Что |
|---|---|
| `/home/ubuntu/crm-go/releases/<sha12>/` | распакованный артефакт: `bin/`, `config.yaml`, `migrations/`, `web/`, `deploy/*.service`, `MANIFEST.sha256`, `VERSION` |
| `/home/ubuntu/crm-go/current` | симлинк на рабочий релиз (юниты запускают `current/bin/...`) |
| `/home/ubuntu/crm-go/backups/crm-<sha>-<ts>.sql.gz` | `pg_dump -p 5433 crm` перед каждым переключением; хранятся последние 30 |
| `/home/ubuntu/crm-go/DEPLOYED_COMMIT` | полный SHA выложенного релиза (для сверки с `git rev-parse`) |
| `/home/ubuntu/crm/.env` | секреты (`EnvironmentFile` юнитов; `DATABASE_URL` для миграций) — на сервере, не в репо |
| `/etc/systemd/system/a-elita-{go,worker}.service` | ставится из `deploy/` workflow при изменении |

Python-легаси (`/home/ubuntu/crm`, `avito-bot.service`, :8137) CI не трогает до фазы переключения nginx (шаг 3.8 плана).

## Секреты и переменные (Settings → Secrets and variables → Actions)

| Имя | Тип | Что |
|---|---|---|
| `DEPLOY_HOST` | secret | адрес VPS |
| `DEPLOY_USER` | secret | пользователь SSH на VPS (`ubuntu`) |
| `DEPLOY_SSH_KEY` | secret | приватный ключ ed25519 (публичный — в `authorized_keys` `DEPLOY_USER`) |
| `DEPLOY_KNOWN_HOSTS` | secret | строка `<host> ssh-ed25519 AAAA…` (`StrictHostKeyChecking=yes`) |
| `TELEGRAM_BOT_TOKEN`, `TELEGRAM_CHAT_ID` | secret | уведомления; не заданы — шаг пропускается |
| `DEPLOY_ENABLED` | variable | `true` — включает job `deploy` на push в main (по умолчанию выключен) |
| `DEPLOY_MIGRATE` | variable | `true` — выполнять `a-elita-migrate up` перед рестартом (включать с фазы 4.6) |
| `DEPLOY_UNITS` | variable | по умолчанию `a-elita-go a-elita-worker` |
| `DEPLOY_PORT` | variable | по умолчанию `8139` |

Ротация ключа: новая пара → публичный на сервер в `authorized_keys` → приватный в `DEPLOY_SSH_KEY`.

## Первичная настройка сервера (один раз)

```bash
# на ноутбуке
ssh-keygen -t ed25519 -f aelita-deploy -N '' -C aelita-github-deploy
# на VPS
install -d -m 755 -o ubuntu -g ubuntu /home/ubuntu/crm-go/{releases,shared,backups}
echo "$(cat aelita-deploy.pub)" | sudo tee -a /home/ubuntu/.ssh/authorized_keys
# в секреты репозитория: DEPLOY_HOST, DEPLOY_USER=ubuntu, DEPLOY_SSH_KEY=<aelita-deploy>, DEPLOY_KNOWN_HOSTS=$(ssh-keyscan <host>)
```

`DEPLOY_USER` нужен `sudo` без пароля на `systemctl`/`install` для юнитов `a-elita-*` (у `ubuntu` на VPS уже есть).

## Ручные операции

- Откат: Actions → `rollback` → Run workflow (опционально короткий SHA).
- Какой релиз работает: `readlink /home/ubuntu/crm-go/current`; сверить с `cat DEPLOYED_COMMIT`.
- Деплой вручную из ветки: Actions → `ci-cd` → Run workflow (deploy сработает только на `main` и при `DEPLOY_ENABLED=true`).

## Ограничения

- Один инстанс: во время рестарта (≈2 с) Go-часть недоступна; Python-легаси продолжает работать через nginx.
- Откат не трогает схему БД — только бинарники и конфиг.
