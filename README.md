# MediaHub

Личный медиасервер на Go в связке с Jellyfin (управление через Telegram-бота).

## Текущий статус (Этап 5)

Реализовано:
- `internal/config` — загрузка и валидация конфигурации из переменных окружения;
- `internal/domain` — доменные модели (категории, спецификация медиафайла, задачи загрузки, ошибки);
- `internal/storage/sqlite` и `migrations/` — SQLite в режиме WAL (`modernc.org/sqlite`, без CGO), встроенные SQL-миграции, `JobRepository` и `StateRepository`;
- `internal/security` — защита от Path Traversal (`SafePath`) и SSRF-безопасный `http.Client`;
- `internal/sysmon` — мониторинг CPU, RAM (Linux `/proc`), диска (`Statfs`) и проверка квоты `MIN_FREE_DISK_GB`;
- `internal/jellyfin` — REST-клиент Jellyfin API (`Ping`, `RefreshAll`, `RefreshCategory`);
- `internal/library` — безопасное управление файлами в `/media` и раскладка по структуре Jellyfin;
- `internal/metadata` — парсер цепочкой `имя файла -> caption -> MP4-тег ©nam`;
- `internal/downloader` — очередь загрузок с пулом воркеров, отменой по `context.CancelFunc`, ограничением размера, очисткой `.part` и recovery при рестарте;
- `internal/sources` — провайдеры разрешённых URL (`DirectHTTP`, `InternetArchive`, `Wikimedia`, `Blender Open Movies`) поверх SSRF-безопасного `http.Client`;
- `internal/tgbot` — встроенный MTProto-бот (`gotd/td`) с whitelist `ALLOWED_TELEGRAM_USER_IDS`, опциональным `TG_PROXY_URL`, командами `/status`, `/queue`, `/files`, `/scan`, `/season`, приёмом видео до 4 GB, разрешённых ссылок и «режимом заливки сезона»;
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
