# AGENTS.md — как ИИ-агент ставит и сопровождает traefik-forwarder

Этот файл — рабочий контракт для ИИ-агентов (Codex, Claude Code, Cursor и др.).
Человеческая документация: [README.md](README.md) и [deploy/runbook.md](deploy/runbook.md).
Если этот файл и README расходятся — прав README, а об ошибке сообщите человеку.

Проект: клиент `tfw` публикует локальный HTTP(S)-порт как `https://<имя>.<домен>`
через WSS-туннель до сервера `tfwd`, который живёт рядом с Traefik и генерирует
для каждого туннеля роутер в `dynamic/tunnels.yml`.

---

## 0. Жёсткие правила

1. **Секреты не печатать и не коммитить.** Не выводить содержимое `.env`,
   `secrets/tfwd_tokens`, `secrets/tfwd_ui_users`, пароли, TOTP-секреты и токены.
   В отчёте — только путь к файлу и факт наличия: «токен в secrets/tfwd_tokens».
2. **Не выдумывать входные данные.** Нужны домен, SSH-хост, root-доступ и
   ACME-резолвер — спросите человека. Догадка про домен/зону ломает TLS и роутеры.
3. **Не трогать стек Traefik.** Разрешено менять только:
   - `dynamic/tunnel-static.yml` (перезаписывает `scripts/deploy-host.sh`),
   - `dynamic/certs.yml` — только дописать якорь сертификата (это делает скрипт),
   - `dynamic/tunnels.yml` — пишет **только** tfwd, руками не редактировать.
   Traefik не перезапускать и не пересоздавать.
4. **`scripts/deploy-host.sh` запускается на хосте Traefik от root**, не локально.
   Он идемпотентен, но пишет в `/srv/traefik` (или `$TFW_STACK_DIR`).
5. **Не ослаблять безопасность ради «чтобы заработало»**: не выключать 2FA
   (`TFW_UI_REQUIRE_2FA=false`), не ставить `chmod 777`, не убирать
   `sec-only-local@file`, не отключать проверку TLS у клиента без нужды.
6. **Не менять сгенерированные файлы** (`dynamic/tunnels.yml`, `deploy/rendered/`).
7. **Релизы** — только `scripts/release.sh` с ветки `main` и чистым деревом.
   Версия живёт в `VERSION`, тег — `vX.Y.Z`; CI собирает бинари и образ.
8. **Проверяйте каждый шаг** командами из раздела 4.5. Не «продолжайте на глаз».

---

## 1. Карта репозитория

| Путь | Что это |
|---|---|
| `cmd/tfw`, `internal/client*`, `internal/tui`, `internal/daemon` | клиент |
| `cmd/tfwd`, `internal/server`, `internal/registry`, `internal/ui` | сервер и админка |
| `internal/config`, `internal/auth`, `internal/uiusers`, `internal/totp` | конфиг, токены, учётки, 2FA |
| `internal/traefikcfg` | генерация `tunnels.yml` |
| `deploy/templates` | шаблоны (compose, config, static-роутеры, certs-якорь, systemd/launchd) |
| `scripts/deploy-host.sh` | идемпотентная выкладка tfwd на хост Traefik |
| `scripts/render-deploy.sh` | рендер шаблонов из `.env` |
| `scripts/e2e.sh` | локальный сквозной тест без Traefik |
| `scripts/release.sh` | bump + commit + tag + push (+ `--watch`, `--tap`) |
| `scripts/brew-tap.sh` | обновление формулы в `vasyakrg/homebrew-tap` |
| `scripts/favicon.py` | фавикон админки из `docs/img/icon.webp` (Pillow + numpy) |
| `scripts/ui-shots.sh` | скриншоты админки в `docs/img/` (стенд + headless Chrome по CDP) |
| `deploy/runbook.md` | подробный runbook (TLS, секреты, откат) |
| `docs/architecture.*` | схема работы |

---

## 2. Локальная работа с кодом

Нужен Go из `go.mod` (1.27), CGO не нужен. Все задачи — через `Taskfile.yml`,
он же выставляет кэши внутрь репозитория:

```bash
task test        # go test -race ./...
task vet         # go vet ./...
task lint        # vet + gofmt + shellcheck
task build       # bin/tfwd, bin/tfw
task e2e         # сквозной тест: tfwd + tfw + фейковый upstream
task render      # отрендерить deploy-шаблоны из .env в deploy/rendered
```

Если запускаете Go напрямую, повторите окружение из Taskfile:
`GOPATH=$PWD/.gopath GOMODCACHE=$PWD/.gomodcache GOCACHE=$PWD/.cache/go-build CGO_ENABLED=0`.
`task e2e` требует свободные порты 18080, 18081, 18090.

---

## 3. Установка клиента (не меняет сервер)

### 3.1 Homebrew (macOS, Linuxbrew)

```bash
brew install vasyakrg/tap/tfw
tfw --version
```

### 3.2 Бинарь из GitHub Releases

```bash
ver=$(curl -fsSL https://api.github.com/repos/vasyakrg/traefik-forwarder/releases/latest | sed -n 's/.*"tag_name": "v\([^"]*\)".*/\1/p')
os=$(uname -s | tr '[:upper:]' '[:lower:]'); arch=$(uname -m)
[ "$arch" = x86_64 ] && arch=amd64; [ "$arch" = aarch64 ] && arch=arm64
curl -fL -o /tmp/tfw.tgz "https://github.com/vasyakrg/traefik-forwarder/releases/download/v${ver}/tfw_${ver}_${os}_${arch}.tar.gz"
tar -xzf /tmp/tfw.tgz -C /tmp && sudo install -m 0755 "/tmp/tfw_${ver}_${os}_${arch}" /usr/local/bin/tfw
```

### 3.3 Конфиг и запуск

Конфиг по умолчанию — `~/.tfw/config.yaml` (0600), ищется как
`--config` → `TFW_CONFIG` → этот путь; отсутствие файла — нормально.

```yaml
server: https://connect.<домен>
token: "<токен из админки или secrets/tfwd_tokens>"
ui: { listen: "127.0.0.1:4040" }
tunnels:
  - { name: app, local: "http://localhost:3000" }
  - { name: api, local: "http://localhost:8080", auth: "u:p", allowIPs: ["203.0.113.0/24"] }
```

Разовые переменные: `TFW_SERVER`, `TFW_TOKEN`, `TFW_UI_LISTEN`.
Команды: `tfw 3000`, `tfw --tunnel app=http://localhost:3000`,
`tfw daemon --detach`, `tfw status`, `tfw ui`, `tfw stop`, `tfw config`.

В конфиге достаточно `server` и `token` — остальное по умолчанию; без
`tunnels:` клиент стартует пустым, а туннели поднимаются на лету из локального
UI (`POST /api/tunnels`) или командой `tfw 3000`. Флаги можно писать после
порта. Диагностика «конфиг не подхватывается» — `tfw config`: печатает путь,
признак «найден» и подсказку (нет каталога, `config.yaml.txt` от блокнота,
конфиг в текущем каталоге).

Автозапуск: `deploy/systemd/tfw.service` (user unit; поправьте `ExecStart` и
`TFW_CONFIG`) или launchd-шаблон из `deploy/templates/launchd.plist.tmpl`
(рендерится `task render` по `TFW_CONFIG_PATH` и `TFW_PLIST_LABEL`).

Проверка: `tfw --version`; затем `tfw 3000` и `curl -f https://<имя>.<домен>/`
должен отдать ваш локальный сервис.

Windows: в релизе лежит `tfw_X.Y.Z_windows_amd64.zip` (внутри `tfw.exe`) —
распакуйте в `$env:USERPROFILE\bin` и один раз выполните
`[Environment]::SetEnvironmentVariable("Path", "$env:Path;$env:USERPROFILE\bin", "User")`,
чтобы `tfw` был виден в любой новой консоли и после перезагрузки (в текущем окне —
ещё и `$env:Path += ";$env:USERPROFILE\bin"`). Конфиг — `%USERPROFILE%\.tfw\config.yaml`,
состояние и лог демона — `%LOCALAPPDATA%\tfw`, переопределяется `TFW_STATE_DIR`.
`tfw stop` там завершает процесс через `TerminateProcess`, автозапуск — Планировщик
заданий. Готовые команды (PowerShell и cmd) для установки и создания конфига
с сервером и токеном — в README, раздел «Windows»; токен кладём в файл, а не
во флаг `--token` (командная строка Windows остаётся в истории).
В PowerShell `%USERPROFILE%` — обычный текст, а не переменная: `notepad
"%USERPROFILE%\.tfw\config.yaml"` создаёт файл рядом с текущим каталогом, и клиент
его не находит. Пишите `$env:USERPROFILE`, полный путь или работайте в `cmd.exe`.
Кросс-сборка: `task build:all` (linux/darwin/windows) и `GOOS=windows`
проверяется в CI, но вживую на Windows клиент пока не прогоняли.

---

## 4. Выкладка сервера tfwd (нужен root на хосте Traefik)

### 4.1 Что спросить у человека

- `TFW_DOMAIN` — база туннелей (например `dev.example.com`);
- SSH-доступ root до `TFW_HOST`;
- `TFW_STACK_DIR` — каталог стека Traefik (по умолчанию `/srv/traefik`);
- `TFW_ACME_RESOLVER` — имя резолвера Traefik с DNS-01 (wildcard иначе не выпустится);
- `TFW_OWNER` — имя владельца первого токена;
- подтверждение, что DNS `*.<домен>` и `<домен>` указывают на хост.

### 4.2 Предусловия (проверить, а не предполагать)

```bash
ssh root@$TFW_HOST 'docker version >/dev/null && echo docker-ok'
ssh root@$TFW_HOST 'docker network ls --format "{{.Name}}" | grep -qx webproxy && echo network-ok'
ssh root@$TFW_HOST 'test -f /srv/traefik/traefik.yml && echo traefik-ok'
# wildcard DNS наружу:
dig +short "connect.$TFW_DOMAIN" | head -1
```

Если нет сети `webproxy`, Traefik в другом месте или нет DNS — **остановитесь**
и опишите человеку, чего не хватает.

### 4.3 Код на хосте

```bash
# вариант А: архив тега (весь репозиторий, Go на хосте не нужен)
VER=0.4.0   # актуальную версию см. в https://github.com/vasyakrg/traefik-forwarder/releases
curl -fL "https://github.com/vasyakrg/traefik-forwarder/archive/refs/tags/v${VER}.tar.gz" \
  | tar xz -C /root
rm -rf /root/tfw-src && mv "/root/traefik-forwarder-${VER}" /root/tfw-src

# вариант Б: git clone тега
rm -rf /root/tfw-src
git clone --depth 1 --branch "v${VER}" https://github.com/vasyakrg/traefik-forwarder /root/tfw-src
```

Важно: `deploy.tar.gz` из релиза содержит только `deploy/` — для сервера нужны
ещё `scripts/` и `VERSION`, поэтому берите архив тега или клон.

### 4.4 `.env` и выкладка

```bash
ssh root@$TFW_HOST "install -d -m 0755 $TFW_STACK_DIR"
# локально:
cat > /tmp/tfw.env <<EOF
TFW_DOMAIN=$TFW_DOMAIN
TFW_ACME_RESOLVER=$TFW_ACME_RESOLVER
TFW_HOST=$TFW_HOST
TFW_STACK_DIR=$TFW_STACK_DIR
TFW_PUBLIC_IP=$TFW_PUBLIC_IP
TFW_OWNER=$TFW_OWNER
TFW_IMAGE=ghcr.io/vasyakrg/traefik-forwarder
EOF
scp /tmp/tfw.env root@$TFW_HOST:$TFW_STACK_DIR/.env
ssh root@$TFW_HOST "chmod 0600 $TFW_STACK_DIR/.env"

# если код уже на хосте (шаг 4.3) — scp не нужен, запускайте скрипт там:
scp -r deploy scripts VERSION root@$TFW_HOST:/root/tfw-src/
ssh root@$TFW_HOST "/root/tfw-src/scripts/deploy-host.sh $TFW_STACK_DIR"
ssh root@$TFW_HOST "cd $TFW_STACK_DIR/tfwd && docker compose pull && docker compose up -d"
```

Скрипт идемпотентен: дописывает якорь сертификата в `dynamic/certs.yml` (с
бэкапом), создаёт `dynamic/tunnels.yml`, `tfwd/config.yaml`, `tfwd/docker-compose.yml`,
секреты (если их нет) и права. Существующие секреты не перезаписывает;
со старого формата `admin:password` дописывает TOTP-секрет и печатает его.

### 4.5 Обязательная проверка после выкладки

```bash
ssh root@$TFW_HOST 'docker inspect -f "{{.State.Health.Status}}" tfwd'          # healthy
curl -s -o /dev/null -w 'login=%{http_code}\n' https://tunnels.$TFW_DOMAIN/login  # 200
curl -s -o /dev/null -w 'api=%{http_code}\n' https://tunnels.$TFW_DOMAIN/api/tunnels # 401
curl -s -o /dev/null -w 'connect=%{http_code}\n' https://connect.$TFW_DOMAIN/_tunnel # 401
openssl s_client -connect connect.$TFW_DOMAIN:443 -servername connect.$TFW_DOMAIN </dev/null 2>/dev/null \
  | openssl x509 -noout -ext subjectAltName | grep -F "*.$TFW_DOMAIN"                 # wildcard
```

> Проверки `curl` к `tunnels.<домен>` выполняйте из разрешённой сети или с самого
> хоста: админка закрыта `sec-only-local@file`, поэтому снаружи вместо `200`
> вернётся `403` от Traefik — это не ошибка установки.

Сквозной тест (проверяет всю цепочку Traefik → tfwd → tfw → upstream):

```bash
# 1) upstream на хосте
ssh root@$TFW_HOST 'cd /tmp && (python3 -m http.server 18099 >/dev/null 2>&1 &) ; sleep 1'

# 2) клиент — обычный бинарь: в образе tfwd клиента нет
VER=0.4.0; os=linux; arch=amd64   # подставьте свою платформу (uname -sm)
asset="tfw_${VER}_${os}_${arch}"
curl -fL -o /tmp/tfw.tgz "https://github.com/vasyakrg/traefik-forwarder/releases/download/v${VER}/${asset}.tar.gz"
tar -xzf /tmp/tfw.tgz -C /tmp
# токен читаем из файла и в вывод не печатаем:
TOKEN="$(ssh root@$TFW_HOST 'sed -n "s/.*token: *\"\(.*\)\"/\1/p" /srv/traefik/secrets/tfwd_tokens')"
"/tmp/${asset}" --server "https://connect.$TFW_DOMAIN" --token "$TOKEN" \
  --tunnel "probe=http://$TFW_HOST:18099" --no-tui --no-ui &
CLIENT_PID=$!
sleep 4
curl -s -o /dev/null -w 'probe=%{http_code}\n' "https://probe.$TFW_DOMAIN/"   # 200
kill "$CLIENT_PID"
```
Затем убедитесь, что имя исчезло из `dynamic/tunnels.yml` (grace 30s).

### 4.6 Откат

```bash
ssh root@$TFW_HOST "cd $TFW_STACK_DIR/tfwd && docker compose down"
# вернуть сертификат при необходимости:
ssh root@$TFW_HOST "ls $TFW_STACK_DIR/dynamic/certs.yml.bak-* | tail -1"
```
`dynamic/tunnels.yml` при остановке очищается самим tfwd — руками не восстанавливать.

---

## 5. Доступы: токены и админ-учётки

Админка: `https://tunnels.<домен>` — логин, пароль и TOTP. Новый токен
показывается **один раз**: сервер хранит только SHA-256.

Если агенту нужно управлять доступами без браузера — правьте файлы и шлите SIGHUP:

```bash
# tokens.yaml
tokens:
  - owner: dev
    token: "<openssl rand -hex 32>"
    maxTunnels: 0

# secrets/tfwd_ui_users — одна строка
# admin:<пароль>:<base32-секрет>,user2:<пароль>:<base32-секрет>
ssh root@$TFW_HOST 'docker compose -f /srv/traefik/tfwd/docker-compose.yml kill -s HUP tfwd'
```

Секрет TOTP: `docker compose exec tfwd /tfwd totp -account <логин>` (печатает
секрет, `otpauth://`-ссылку и QR). Не выводите его в общий лог.

Ротация или удаление токена немедленно закрывает туннели владельца. Учётки
админки из панели не меняются — это серверный конфиг: правьте
`secrets/tfwd_ui_users` (или `config.yaml`) и шлите SIGHUP.

---

## 6. Переменные окружения

| Сервер `tfwd` | Смысл |
|---|---|
| `TFWD_CONFIG` / `TFW_CONFIG` | путь к config.yaml |
| `TFW_DOMAIN`, `TFW_CONNECT_HOST`, `TFW_UI_HOST`, `TFW_LISTEN` | публичные имена и адрес |
| `TFW_ROUTERS_FILE`, `TFW_DEBOUNCE`, `TFW_RELEASE_GRACE` | генерация tunnels.yml |
| `TFW_TOKENS_FILE`, `TFW_MAX_TUNNELS`, `TFW_MAX_PER_OWNER` | доступы и лимиты |
| `TFW_UI_USERS` / `TFW_UI_USERS_FILE` | учётки админки (`user:pass:totp`) |
| `TFW_UI_REQUIRE_2FA`, `TFW_UI_SESSION_TTL`, `TFW_UI_REALM` | вход |
| `TFW_LOG_LEVEL`, `TFW_LOG_FORMAT` | логи |

| Клиент `tfw` | Смысл |
|---|---|
| `--config` / `TFW_CONFIG` | путь к конфигу (по умолчанию `~/.tfw/config.yaml`) |
| `TFW_SERVER`, `TFW_TOKEN`, `TFW_UI_LISTEN` | сервер, токен, локальный UI |

---

## 7. Типовые сбои

| Симптом | Причина | Что делать |
|---|---|---|
| tfwd не стартует: «пользователь … без 2FA» | в `tfwd_ui_users` нет третьего поля | дописать TOTP-секрет (`tfwd totp`), рестарт |
| Traefik: `cannot be a standalone element`, пропали роутеры | пустой `tunnels.yml` (`routers: {}`) | нужен tfwd ≥ 0.2.1; файл при нуле туннелей — только шапка-комментарий |
| `https://<имя>.<домен>` → 404 | роутер не записан / неверный Host / имя в reserved | смотреть `dynamic/tunnels.yml`, события tfwd, `registry.reservedNames` |
| 502/504 от Traefik | tfwd не в сети `webproxy` или не тот порт | проверить compose-сеть и `tfwd:8080` |
| туннель поднят, но всё отдаёт 502 «порт … никто не слушает» | локальный сервис не запущен или слушает другой порт | запустить сервис либо поправить `--local`; клиент перепроверяет порт каждые 15 с и снимает предупреждение сам |
| админка 401 при верном пароле | неверный/просроченный код 2FA | окно ±1 шаг; проверить часы и секрет |
| админка 403 от Traefik | middleware `sec-only-local` не пускает вашу сеть | подключаться из разрешённой сети/VPN |
| `permission denied` при создании токена | каталог `secrets` без группы 65532 | `chown root:65532 secrets && chmod 2770 secrets` |
| Traefik не читает `dynamic` | каталог `65532:65532 0700` | `chown root:65532 && chmod 2770` |
| TLS не выпускается | нет DNS-01/wildcard | проверить резолвер и DNS |
| токен не работает после правки файла | tfwd не перечитал | `docker compose kill -s HUP tfwd` |

---

## 8. Definition of done

- [ ] `task test`, `task lint` зелёные (если менялся код).
- [ ] tfwd `healthy`, `/login` 200, `/api/tunnels` 401, `/_tunnel` 401.
- [ ] wildcard в SAN сертификата.
- [ ] сквозной туннель отдаёт 200 и исчезает из `tunnels.yml` после остановки.
- [ ] в отчёте человеку: домен, URL админки, пути к секретам (без значений),
      что сделать руками (добавить TOTP в 1Password, сохранить токен).
- [ ] секреты не попали в логи, коммиты и вывод.

---

## 9. Полезные ссылки

- [README.md](README.md) — обзор, быстрый старт, протокол.
- [deploy/runbook.md](deploy/runbook.md) — пошаговая выкладка, TLS, откат.
- [Releases](https://github.com/vasyakrg/traefik-forwarder/releases) — бинари, `deploy.tar.gz`.
- Homebrew-тап: https://github.com/vasyakrg/homebrew-tap (`Formula/tfw.rb`).