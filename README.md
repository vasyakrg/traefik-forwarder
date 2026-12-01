# traefik-forwarder

[![ci](https://github.com/vasyakrg/traefik-forwarder/actions/workflows/ci.yml/badge.svg)](https://github.com/vasyakrg/traefik-forwarder/actions/workflows/ci.yml)

Свои туннели вместо ngrok и tuna: локальный HTTP(S)-порт разработчика публикуется
как `https://<имя>.<ваш-домен>`, а трафик идёт через уже существующий Traefik
на вашем хосте. Никаких звонков, досок и прочего обвеса — WSS-туннель, реестр
туннелей, админ-UI со статистикой и клиент с локальным UI, TUI и демоном.

![Схема работы: путь запроса к локальному порту](docs/architecture.png)

Схема кликабельна: [интерактивная версия](https://vasyakrg.github.io/traefik-forwarder/architecture.html)
(поиск, подсветка связей, тёмная/светлая тема) или [файл в репозитории](docs/architecture.html)
— он самодостаточный, открывается локально и ничего не отправляет наружу.

## Как это работает

1. **Клиент** `tfw` на ноутбуке поднимает WSS-соединение к `tfwd` на хосте с
   Traefik и регистрирует имя туннеля и локальный адрес.
2. **`tfwd`** проверяет токен, держит реестр туннелей и генерирует для каждого
   туннеля роутер Traefik в `dynamic/tunnels.yml`.
3. **Traefik** терминирует TLS на wildcard-сертификате и по заголовку `Host`
   отправляет запрос в `tfwd` (`http://tfwd:8080`).
4. **`tfwd`** находит туннель и открывает поверх WSS новый yamux-стрим.
5. **`tfw`** перекладывает байты стрима в локальный сервис (`localhost:3000`).

Клиент не парсит HTTP: он перекладывает байты, поэтому одинаково работают
обычные запросы, SSE и WebSocket. Один WSS на туннель, внутри — yamux,
data-стримы открывает сервер.

## Компоненты

| | |
|---|---|
| `tfwd` | сервер в контейнере на хосте Traefik |
| `tfw` | клиент для linux/macOS/Windows (amd64/arm64) |
| `tunnels.<домен>` | админ-UI (форма входа + TOTP, `sec-only-local@file`) |
| `127.0.0.1:4040` | локальный UI клиента (только свои туннели) |

## Быстрый старт (клиент)

Homebrew (macOS и Linuxbrew) — формула обновляется вместе с релизом:

```bash
brew install vasyakrg/tap/tfw

export TFW_SERVER="https://connect.<ваш-домен>"
export TFW_TOKEN="<токен>"
tfw 3000                      # → https://<случайное-имя>.<ваш-домен>
```

Обновление: `brew upgrade tfw`. Без Homebrew — бинарь из
[Releases](https://github.com/vasyakrg/traefik-forwarder/releases):

```bash
gh release download vX.Y.Z -R vasyakrg/traefik-forwarder -p 'tfw_X.Y.Z_darwin_arm64.tar.gz'
tar -xzf tfw_X.Y.Z_darwin_arm64.tar.gz
sudo mv tfw /usr/local/bin/
```

В терминале откроется TUI: таблица туннелей, живой лог запросов, клавиши `d`/`e`
(отключить/включить), `o` (открыть URL), `q` (выход).

Туннель можно поднять и без перезапуска клиента: в локальном UI
(`http://127.0.0.1:4040`) есть форма «поднять туннель» — имя, порт или URL и,
если нужно, Basic auth. Там же кнопки «отключить»/«включить»/«удалить».

Если локальный порт никем не слушается, клиент говорит об этом сразу, не дожидаясь
первого запроса: предупреждение в TUI, строка в логе и в локальном UI.

```
⚠ app: порт 3000 на localhost никто не слушает — проверьте, что сервис запущен,
  или укажите другой --local
```

Проверка повторяется каждые 15 секунд: поднимете сервис — предупреждение исчезнет
само, а браузер вместо пустого 502 получит текст с причиной.

### Windows

Клиент собирается и для Windows: `tfw_X.Y.Z_windows_amd64.zip` (или `arm64`)
из [Releases](https://github.com/vasyakrg/traefik-forwarder/releases), внутри —
`tfw.exe`. Сервер `tfwd` остаётся linux-контейнером, менять его не нужно.

Команды ниже — для PowerShell (в Windows 10/11 он есть из коробки). Где поведение
`cmd.exe` отличается, это отмечено отдельно.

#### 1. Распаковать и прописать в Path

```powershell
# каталог для бинаря
New-Item -ItemType Directory -Force "$env:USERPROFILE\bin" | Out-Null

# из каталога, куда скачался архив
Expand-Archive tfw_X.Y.Z_windows_amd64.zip -DestinationPath $env:USERPROFILE\bin -Force

# добавить в Path пользователя навсегда: tfw будет виден в любом новом окне,
# в том числе после перезагрузки и в другой оболочке
[Environment]::SetEnvironmentVariable("Path", "$env:Path;$env:USERPROFILE\bin", "User")

# текущее окно прочитало Path при старте — продлеваем его сами
$env:Path += ";$env:USERPROFILE\bin"
tfw --version
```

Строку с `SetEnvironmentVariable` достаточно выполнить один раз. Откройте новое
окно (или добавьте `$env:Path += ...`, как выше) — иначе оболочка продолжит
искать `tfw` по старому `Path`.

#### 2. Конфиг с сервером и токеном

```powershell
New-Item -ItemType Directory -Force "$env:USERPROFILE\.tfw" | Out-Null
@"
server: https://connect.<ваш-домен>
token: "<токен>"
ui: { listen: "127.0.0.1:4040" }
tunnels:
  - { name: app, local: "http://localhost:3000" }
"@ | Set-Content -Encoding utf8 "$env:USERPROFILE\.tfw\config.yaml"
```

Блокнотом тоже можно — но путь пишите через `$env:` или явно:

```powershell
notepad "$env:USERPROFILE\.tfw\config.yaml"
notepad C:\Users\<имя-пользователя>\.tfw\config.yaml   # то же самое, без переменной
```

> ⚠ В PowerShell `%USERPROFILE%` — не переменная, а обычный текст. Команда
> `notepad "%USERPROFILE%\.tfw\config.yaml"` откроет не тот файл: путь считается
> относительным, и блокнот создаст каталог с буквальным именем `%USERPROFILE%`
> рядом с текущим — например `Downloads\%USERPROFILE%\.tfw\config.yaml`. Клиент
> при этом ищет `C:\Users\<вы>\.tfw\config.yaml`, ничего не находит и стартует
> без сервера. Работает `%USERPROFILE%` только в `cmd.exe`:

```bat
mkdir "%USERPROFILE%\.tfw" 2>nul
notepad "%USERPROFILE%\.tfw\config.yaml"
```

В блокноте сохраняйте в UTF-8 (в Windows 11 это значение по умолчанию). UTF-16
клиент распознает и попросит пересохранить, а «ANSI» с русскими буквами даст
ошибку разбора YAML.

#### 3. Проверить, что конфиг найден, и запустить

```powershell
tfw config             # путь, «найден», сервер, маскированный токен, туннели
tfw                    # TUI в терминале
tfw daemon --detach    # в фоне, без окна консоли
```

`tfw config` — первое, что стоит запускать при любых сомнениях: если файл не
найден, команда подскажет причину (нет каталога `.tfw`, рядом лежит
`config.yaml.txt` от блокнота, конфиг лежит в текущем каталоге — тогда нужен
`--config`).

Что куда: конфиг — `%USERPROFILE%\.tfw\config.yaml`, состояние демона и его лог —
`%LOCALAPPDATA%\tfw` (`TFW_STATE_DIR` переопределяет). `tfw daemon --detach` запускает
процесс без окна консоли, `tfw status` / `tfw stop` работают как обычно; для автозапуска —
Планировщик заданий (аналог systemd/launchd).

Совсем без конфига — адрес и токен на один запуск задаются переменными окружения:

```powershell
$env:TFW_SERVER = "https://connect.<ваш-домен>"
$env:TFW_TOKEN  = "<токен>"
tfw 3000
```

> Токен — секрет: он лежит в `%USERPROFILE%\.tfw\config.yaml` и не должен попадать
> в репозитории и общие каталоги. Всё, что набрано в командной строке PowerShell,
> остаётся в истории, поэтому токен надёжнее записать в файл (шаг 2), а не
> передавать флагом `--token`.

### Несколько туннелей

```bash
tfw --tunnel app=http://localhost:3000 --tunnel api=http://localhost:8080
```

Или конфиг `~/.tfw/config.yaml` (режим `0600`) — путь по умолчанию,
если не задан `--config` и не выставлен `TFW_CONFIG`. Минимум, который
нужен клиенту, — адрес сервера и токен:

```yaml
server: https://connect.<ваш-домен>
token: "<токен>"
```

С таким файлом `tfw` стартует без туннелей, печатает, куда смотрит, и ждёт:
туннели добавляются на лету из локального UI. Остальные поля — по умолчанию
(`ui.listen: 127.0.0.1:4040`). Полный пример:

```yaml
server: https://connect.<ваш-домен>
token: "<токен>"
ui: { listen: "127.0.0.1:4040" }
tunnels:
  - { name: app, local: "http://localhost:3000" }
  - { name: api, local: "http://localhost:8080", auth: "u:p", allowIPs: ["203.0.113.0/24"] }
```

### Демон

```bash
tfw daemon --detach           # уйти в фон, локальный UI на 127.0.0.1:4040
tfw status                    # таблица туннелей
tfw ui                        # открыть локальный UI
tfw stop                      # остановить
```

Юниты для автозапуска рендерятся из шаблонов:
`deploy/templates/launchd.plist.tmpl` → `deploy/rendered/`, и `deploy/systemd/tfw.service`.

## Сервер на хосте Traefik

В репозитории нет ни доменов, ни IP, ни логинов: все значения стенда берутся
из локального `.env` (в `.gitignore`) и подставляются в шаблоны
`deploy/templates/*.tmpl` скриптом `scripts/render-deploy.sh`.

```bash
cp .env.example .env       # TFW_DOMAIN, TFW_HOST, TFW_PUBLIC_IP, TFW_OWNER
task render                # → deploy/rendered/
```

Основные переменные `.env`:

| Переменная | Смысл |
|---|---|
| `TFW_DOMAIN` | база туннелей: публичный URL = `<имя>.<TFW_DOMAIN>` |
| `TFW_CONNECT_HOST` | публичный WS-эндпоинт (по умолчанию `connect.<TFW_DOMAIN>`) |
| `TFW_UI_HOST` | админ-UI (по умолчанию `tunnels.<TFW_DOMAIN>`) |
| `TFW_APEX_HOST` | apex-редирект (по умолчанию сам `TFW_DOMAIN`) |
| `TFW_ACME_RESOLVER` | резолвер Traefik с DNS-01 для wildcard |
| `TFW_HOST`, `TFW_STACK_DIR`, `TFW_PUBLIC_IP` | хост, каталог стека, внешний IP |
| `TFW_OWNER` | владелец первого токена |
| `TFW_IMAGE` | образ (по умолчанию GHCR этого репозитория) |

Полная выкладка — [deploy/runbook.md](deploy/runbook.md). Коротко, на хосте:

```bash
scp .env root@$TFW_HOST:$TFW_STACK_DIR/.env
scp -r deploy scripts root@$TFW_HOST:/root/tfw-src/
ssh root@$TFW_HOST "/root/tfw-src/scripts/deploy-host.sh $TFW_STACK_DIR"
ssh root@$TFW_HOST "cd $TFW_STACK_DIR/tfwd && docker compose up -d"
```

`deploy-host.sh` идемпотентен: кладёт статические роутеры, при отсутствии
дописывает якорь wildcard-сертификата в `dynamic/certs.yml`, создаёт
`tfwd/` (config + отдельный compose-проект), секреты и права. Стек Traefik
не редактируется, tfwd подключается к его внешней сети `webproxy`.

Секреты (0600, docker secrets):

```yaml
# secrets/tfwd_tokens
tokens:
  - owner: <логин>
    token: "<openssl rand -hex 32>"
```

```
# secrets/tfwd_ui_users — одна строка на пользователя; ':' и ',' в паролях запрещены.
# Третье поле — секрет TOTP (base32, 20 байт). Выпускает сам tfwd:
#   docker compose exec tfwd /tfwd totp -account admin
admin:<пароль>:<totp-секрет>,<логин>:<пароль>:<totp-секрет>
```

Секрет добавляется в 1Password/authenticator один раз: `tfwd totp` печатает
и QR для терминала, и `otpauth://`-ссылку. При `ui.requireTwoFactor: true` (по
умолчанию) tfwd не стартует, если у пользователя нет секрета.

Файл токенов — **рабочий**: админка создаёт и отзывает токены, меняет лимиты и
ротирует их, записывая изменения атомарной заменой файла. Учётки админки из панели
не меняются — только правкой `secrets/tfwd_ui_users` (или `config.yaml`).
Поэтому `secrets/` монтируется в контейнер как каталог `rw`, а сами файлы —
`0600 65532:65532`. Ручные правки подхватываются по `SIGHUP`.

Env-переопределения `tfwd`: `TFWD_CONFIG` (или `TFW_CONFIG`) — путь к конфигу,
`TFW_DOMAIN`, `TFW_CONNECT_HOST`, `TFW_UI_HOST`, `TFW_LISTEN`, `TFW_ROUTERS_FILE`,
`TFW_TOKENS_FILE`, `TFW_UI_USERS(_FILE)`, `TFW_UI_REQUIRE_2FA`, `TFW_UI_SESSION_TTL`,
`TFW_RELEASE_GRACE`, `TFW_MAX_PER_OWNER`, `TFW_LOG_LEVEL`, `TFW_LOG_FORMAT`.
`SIGHUP` перечитывает файл токенов без рестарта.

Клиент `tfw` ищет конфиг так: `--config` → `TFW_CONFIG` → `~/.tfw/config.yaml`
(если рядом лежит `config.yml` — возьмётся он; отсутствие файла — нормально:
работают значения по умолчанию и env).

Проверить, что клиент реально видит: `tfw config` — печатает путь, признак
«найден», адрес сервера, маскированный токен и список туннелей. Если файла нет,
команда объясняет причину: нет каталога `~/.tfw`, рядом лежит `config.yaml.txt`
(блокнот дописал расширение) или конфиг сохранён в текущий каталог. Флаги можно
писать и после порта: `tfw 3000 --token <токен>` — разбор не обрывается.

## Админка

`https://tunnels.<домен>` — вход по паролю и TOTP. Разделы вынесены во вкладки
(`#tunnels`, `#access`, `#requests`, `#events` — адрес можно сохранить в закладку):

- **Туннели** — таблица с колонкой «Клиент» (владелец токена), URL, состоянием,
  запросами/ошибками и байтами.
- **Доступы** — создание клиента (случайный токен показывается один раз), смена
  лимита туннелей, ротация токена и удаление; в таблице видно, какие туннели
  держит каждый клиент. Ротация и удаление сразу закрывают туннели клиента.
- **Запросы** — живая лента запросов с фильтром по туннелю.
- **События** — регистрация, ротация токенов, входы в панель.
- Учётки админки в панели не редактируются: это часть серверного конфига
  (`secrets/tfwd_ui_users` или `config.yaml`), новые пароли/TOTP — через файл
  и SIGHUP (см. `deploy/runbook.md`).
- Все изменяющие запросы требуют CSRF-токен из `/api/session`.

### Как это выглядит

Тёмная тема, в шапке — uptime, число туннелей, админов, запросов и ошибок, трафик.

![Вкладка «Туннели»: клиент-владелец, публичный URL, состояние и статистика](docs/img/ui-tunnels.webp)

![Вкладка «Доступы»: создание клиента, лимиты, ротация и удаление токенов](docs/img/ui-access.webp)

![Вкладка «Запросы»: живая лента с фильтром по туннелю, статусами и размером ответа](docs/img/ui-requests.webp)

![Вкладка «События»: подключения туннелей, ротации токенов, входы в панель](docs/img/ui-events.webp)

Снимки сделаны не на проде, а на локальном стенде (tfwd + три клиента `tfw`
+ фейковые апстримы) и воспроизводятся скриптом `scripts/ui-shots.sh`.

## Протокол

Один WSS на туннель (`GET /_tunnel` + `Authorization: Bearer`), внутри — yamux.
Control-стрим — NDJSON:

```jsonc
{"v":1,"type":"register","name":"demo","local":"http://localhost:3000","hostHeader":"local"}
{"v":1,"type":"registered","name":"demo","url":"https://demo.<домен>","owner":"<логин>"}
{"v":1,"type":"stats","requests":42,"bytesOut":20480,"rps":0.3}
{"v":1,"type":"request","seq":123,"method":"GET","path":"/","status":200,"durMs":12}
```

Data-стримы открывает сервер (по одному на HTTP-запрос); внутри — обычный HTTP/1.1,
`http.Transport` пишет его сам. Клиент только перекладывает байты.

## Безопасность

- Публичны только `connect.<домен>` (WS с токеном) и сами туннели.
- Админ-UI закрыт двумя контурами: Traefik-middleware `sec-only-local@file` (сети
  хоста/офиса) и вход по паролю + TOTP (RFC 6238) из `TFW_UI_USERS(_FILE)`.
- Сессия — HttpOnly/SameSite-cookie на 12 часов (настраивается `ui.sessionTtl`).
  Basic auth не принимается: иначе второй фактор обходится одним заголовком.
  Неудачные попытки входа лимитируются per-IP (`auth.failuresPerMinute`).
- Форма входа отдаёт CSP, `X-Frame-Options: DENY` и `Referrer-Policy: no-referrer`;
  редирект после входа — только на локальный путь.
- Правки доступов из админки защищены CSRF-токеном; токены клиентов хранятся
  только как SHA-256 (показать старый нельзя — только перевыпустить).
- Токены сравниваются по SHA-256, в логи не попадают; 401 на `/_tunnel` лимитируется per-IP.
- Basic auth публичного URL туннеля и `--allow-ip` проверяет сам tfwd (constant-time).
- Контейнер non-root, `read_only`, `cap_drop: ALL`; из записи — только `tunnels.yml`
  (имя файла проверяется кодом).

## Для ИИ-агентов

[AGENTS.md](AGENTS.md) — пошаговый контракт для ИИ-агентов: что спросить у
человека, как проверить предусловия, как выложить `tfwd` (одна
последовательность команд), как проверить TLS, админку и сквозной туннель,
какие сбои типовые и что делать при откате. `CLAUDE.md` и
`.github/copilot-instructions.md` ссылаются на него как на канонический.

Готовый запрос для агента:

> Установи traefik-forwarder по инструкции из
> https://github.com/vasyakrg/traefik-forwarder/blob/main/AGENTS.md.
> Сначала прочитай файл целиком, задай мне вопросы из §4.1 (домен, SSH-хост,
> ACME-резолвер, каталог стека), затем выполни выкладку и проверки §4.5.
> Секреты в чат не выводи.

## Разработка

```bash
task test              # go test -race ./...
task lint              # vet + gofmt + shellcheck
task build             # bin/tfwd, bin/tfw
task e2e               # локальный сквозной тест без Traefik
task render            # deploy-шаблоны из .env
task image             # локальный docker build
task release -- patch  # bump VERSION + commit + tag + push; релиз публикует CI
                       #   + --watch --tap: дождаться CI и обновить Homebrew-тап
task tap               # обновить только формулу tfw в тапе
```

Кэш Go и `deploy/rendered/` кладутся внутрь репозитория и не коммитятся: в
некоторых песочницах `~/go/pkg/mod` недоступен на запись.

Схема нарисована в [Archify](https://github.com/tt-a1i/archify); исходник —
`docs/architecture.archify.json`, пересобрать:
`node bin/archify.mjs deliver architecture docs/architecture.archify.json docs/architecture.html`.

## Ограничения

- Только HTTP/HTTPS-туннели (raw TCP/UDP — нет).
- Один экземпляр tfwd; имя туннеля глобально.
- Логи и статистика живут в памяти и обнуляются при рестарте.
- `tunnels.yml` генерируется автоматически; ручные правки будут перезаписаны.
- На Windows `tfw stop` завершает процесс принудительно (`TerminateProcess` —
  SIGTERM там нет); автозапуск — Планировщик заданий, а не systemd/launchd.