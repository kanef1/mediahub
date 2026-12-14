# MediaHub

Личный медиасервер на Go в связке с Jellyfin (управление через Telegram-бота).

## Возможности (Этапы 0–6)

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
- `cmd/mediahub` — точка входа с локальным `/health`, `-healthcheck` и graceful shutdown;
- `Dockerfile`, `deploy/docker-compose.yml`, `deploy/.env.example` — стек из 2 контейнеров (`mediahub` с `mem_limit: 200m`, `GOMEMLIMIT=160MiB` и `jellyfin` с `mem_limit: 800m`, `/media:ro`).

## Локальная проверка (Go)

```bash
go vet ./...
go test -count=1 -race ./...
```

## Деплой на VPS (1–2 vCPU, 2 GB RAM, ~96 GB SSD)

### 1. Подготовка swap (2 GB) на VPS

```bash
sudo fallocate -l 2G /swapfile
sudo chmod 600 /swapfile
sudo mkswap /swapfile
sudo swapon /swapfile
echo '/swapfile none swap sw 0 0' | sudo tee -a /etc/fstab
```

### 2. Конфигурация `.env`

```bash
cp deploy/.env.example deploy/.env
```

Заполните в `deploy/.env`:
- `TG_API_ID` и `TG_API_HASH` (с `https://my.telegram.org`);
- `TG_BOT_TOKEN` (от `@BotFather`);
- `ALLOWED_TELEGRAM_USER_IDS` (ваш Telegram ID, например `123456789`);
- `TG_PROXY_URL` (при необходимости `socks5://...` или `http://...` только для Telegram-трафика);
- `HOST_MEDIA_DIR` (например `/srv/mediahub/media`) и `HOST_DATA_DIR` (`/srv/mediahub/data/mediahub`);
- `JELLYFIN_BIND_ADDR` (оставьте `127.0.0.1` при доступе через SSH-туннель/Tailscale/reverse-proxy).

### 3. Сборка и запуск

```bash
docker compose -f deploy/docker-compose.yml up -d --build
docker compose -f deploy/docker-compose.yml ps
```

### 4. Настройка Jellyfin для Direct Play (без транскодирования)

1. Откройте веб-интерфейс Jellyfin (`http://127.0.0.1:8096`).
2. Создайте 4 библиотеки с соответствующими путями внутри контейнера:
   - Movies -> `/media/movies`
   - Shows -> `/media/series`
   - Cartoons (Movies/Shows) -> `/media/cartoons`
   - Documentaries -> `/media/documentaries`
3. В настройках пользователя Jellyfin отключите перекодирование видео/аудио (`Allow video playback that requires transcoding` -> выкл.) для работы клиентов (Apple TV Swiftfin/Infuse, iPhone, Mac) строго в режиме Direct Play.
4. Выпустите API-ключ в **Dashboard -> API Keys** и пропишите его в `JELLYFIN_API_KEY` в `deploy/.env`, затем перезапустите `mediahub`:

```bash
docker compose -f deploy/docker-compose.yml up -d mediahub
```
