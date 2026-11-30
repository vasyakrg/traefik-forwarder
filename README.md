# traefik-forwarder

Свои туннели вместо ngrok/tuna: локальный HTTP(S)-порт разработчика публикуется как
`https://<name>.dev.egorovanet.ru`, а трафик идёт через уже существующий Traefik
на хосте `/srv/traefik`. В комплекте — админ-UI со статистикой всех туннелей и
клиент с локальным UI, TUI и режимом демона.

## Как это работает

`<`>
браузер ──TLS──▶ Traefik :443 ──HTTP──▶ tfwd :8080 ──yamux-стрим──▶ WSS-сессия ──▶ tfw ──TCP/TLS──▶ localhost:3000
 (demo.dev...)   (wildcard *.dev)        (контейнер)               (connect.dev...)   (ваш ноутбук)
`<`

- **Traefik** терминирует TLS (wildcard `*.dev.egorovanet.ru`) и по `Host`
  отправляет запрос в `tfwd`. На каждый туннель генерируется временный роутер
  `tfw-tunnel-<name><` в `dynamic/tunnels.yml`.
- **tfwd** — сервер: проверяет токен, ведёт реестр туннелей, проксирует HTTP в yamux-стрим,
  пишет логи/статистику, отдаёт админ-UI.
- **tfw** — клиент: держит WSS+yamux-сессию к серверу и перекладывает байты в локальный сервис.
  Клиент не парсит HTTP, поэтому одинаково работают обычные запросы, SSE и WebSocket.

## Компоненты

| | |
|---|---|
| `tfwd` | сервер в контейнере на хосте Traefik |
| `tfw` | клиент для linux/macOS (amd64/arm64) |
| `tunnels.dev.egorovanet.ru` | админ-UI (Basic auth + `sec-only-local`) |
| `127.0.0.1:4040` | локальный UI клиента (только свои туннели) |

## Быстрый старт (клиент)

Скачать бинарь из [Releases](https://github.com/vasyakrg/traefik-forwarder/releases):

`<`bash
gh release download v0.1.0 -R vasyakrg/traefik-forwarder -p 'tfw_0.1.0_darwin_arm64.tar.gz'
tar -xzf tfw_0.1.0_darwin_arm64.tar.gz
sudo mv tfw /usr/local/bin/

export TFW_TOKEN="<токен>"
tfw 3000                      # → https://<random>.dev.egorovanet.ru
`<`

В терминале откроется TUI: таблица туннелей, живой лог запросов, клавиши `d`/`e`
(отключить/включить), `o` (открыть URL), `q` (выход).

### Несколько туннелей

`<`bash
tfw --tunnel app=http://localhost:3000 --tunnel api=http://localhost:8080
`<`

или конфиг `~/.config/tfw/config.yaml` (режим `0600`):

`<`yaml
server: https://connect.dev.egorovanet.ru
token: "<токен>"
ui: { listen: "127.0.0.1:4040" }
tunnels:
  - { name: app, local: "http://localhost:3000" }
  - { name: api, local: "http://localhost:8080", auth: "u:p", allowIPs: ["203.0.113.0/24"] }
`<`

### Демон

`<`bash
tfw daemon --detach           # уйти в фон, локальный UI на 127.0.0.1:4040
tfw status                    # таблица туннелей
tfw ui                        # открыть локальный UI
tfw stop                      # остановить
`<`

Юниты: `deploy/systemd/tfw.service`, `deploy/launchd/ru.realmanual.tfw.plist`.

## Сервер

Конфиг: `deploy/config.example.yaml`. Полная выкладка на хост Traefik —
`deploy/runbook.md`. Коротко:

`<`bash
# на хосте
install -m 0644 deploy/dynamic/tunnel-static.yml /srv/traefik/dynamic/
# + якорь сертификата из deploy/dynamic/certs-anchor.yml в dynamic/certs.yml
# + сервис tfwd и секреты из deploy/compose-fragment.yml в docker-compose.yml
chown 65532:65532 /srv/traefik/dynamic
docker compose up -d tfwd
`<`

Секреты (0600, docker secrets):

`<`yaml
# /srv/traefik/secrets/tfwd_tokens
tokens:
  - owner: vasyansk
    token: "<openssl rand -hex 32>"
`<`
`<`
# /srv/traefik/secrets/tfwd_ui_users — одна строка, ':' и ',' в паролях запрещены
admin:<пароль>,vasya:<пароль>
`<`

Env-переопределения: `TFW_DOMAIN`, `TFW_CONNECT_HOST`, `TFW_UI_HOST`,
`TFW_LISTEN`, `TFW_ROUTERS_FILE`, `TFW_TOKENS_FILE`, `TFW_UI_USERS(_FILE)`,
`TFW_RELEASE_GRACE`, `TFW_MAX_PER_OWNER`, `TFW_LOG_LEVEL`, `TFW_LOG_FORMAT`.
`SIGHUP` перечитывает файл токенов без рестарта.

## Протокол

Один WSS на туннель (`GET /_tunnel` + `Authorization: Bearer`), внутри — yamux.
Control-стрим — NDJSON:

`<`jsonc
{"v":1,"type":"register","name":"demo","local":"http://localhost:3000","hostHeader":"local"}
{"v":1,"type":"registered","name":"demo","url":"https://demo.dev.egorovanet.ru","owner":"vasyansk"}
{"v":1,"type":"stats","requests":42,"bytesOut":20480,"rps":0.3}
{"v":1,"type":"request","seq":123,"method":"GET","path":"/","status":200,"durMs":12}
`<`

Data-стримы открывает сервер (по одному на HTTP-запрос); внутри — обычный HTTP/1.1,
`http.Transport` пишет его сам. Клиент только перекладывает байты.

## Безопасность

- Публичны только `connect.dev…` (WS с токеном) и сами туннели.
- Админ-UI закрыт двумя контурами: Traefik-middleware `sec-only-local@file` (сети хоста/офиса)
  и Basic auth по списку из `TFW_UI_USERS`.
- Токены сравниваются по SHA-256, в логи не попадают; 401 на `/_tunnel` лимитируется per-IP.
- Basic auth публичного URL туннеля и `--allow-ip` проверяет сам tfwd (constant-time).
- Контейнер non-root, `read_only`, `cap_drop: ALL`; из записи — только `tunnels.yml`
  (имя файла проверяется кодом).

## Разработка

`<`bash
task test        # go test -race ./...
task lint        # vet + gofmt + shellcheck
task build       # bin/tfwd, bin/tfw
task e2e         # локальный сквозной тест без Traefik
task image       # локальный docker build
task release -- patch   # bump VERSION + commit + tag + push; релиз публикует CI
`<`

Локально кэш Go кладётся внутрь репозитория (`.gomodcache/`, `.gopath/`, `.cache/`) —
в некоторых песочницах `~/go/pkg/mod` недоступен на запись.

## Ограничения

- Только HTTP/HTTPS-туннели (raw TCP/UDP — нет).
- Один экземпляр tfwd; имя туннеля глобально.
- Логи и статистика живут в памяти и обнуляются при рестарте.
- `tunnels.yml` генерируется автоматически; ручные правки будут перезаписаны.
