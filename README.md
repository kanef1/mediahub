# MediaHub

Личный медиасервер на Go в связке с Jellyfin (управление через Telegram-бота).

## Текущий статус (Этап 0–1)

Реализован базовый каркас проекта:
- `internal/config` — загрузка и валидация конфигурации из переменных окружения;
- `internal/storage/sqlite` и `migrations/` — SQLite в режиме WAL (`modernc.org/sqlite`, без CGO) и встроенные SQL-миграции;
- `internal/security` — защита от Path Traversal (`SafePath`) и SSRF-безопасный `http.Client`;
- `cmd/mediahub` — точка входа с локальным `/health` и graceful shutdown;
- `Dockerfile`, `deploy/docker-compose.yml`, `deploy/.env.example` — контейнеризация из 2 сервисов (`mediahub` и `jellyfin`).

## Локальная проверка

```bash
go test ./...
```

## Запуск через Docker Compose

```bash
cp deploy/.env.example deploy/.env
docker compose -f deploy/docker-compose.yml up -d --build
```
