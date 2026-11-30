# Runbook: выкладка tfwd на хост Traefik

Все конкретные значения (домен, имена, IP хоста, владелец токена) живут в
локальном `.env` — в репозитории их нет. Шаблоны в `deploy/templates`
рендерятся скриптом `scripts/render-deploy.sh`.

```bash
cp .env.example .env      # заполнить TFW_DOMAIN, TFW_HOST, TFW_PUBLIC_IP, TFW_OWNER
set -a; . ./.env; set +a
```

Дальше `$TFW_HOST` — SSH-хост, `$TFW_STACK_DIR` — каталог стека Traefik
(по умолчанию `/srv/traefik`), `$TFW_DOMAIN` — база туннелей.

tfwd ставится **отдельным compose-проектом** в `$TFW_STACK_DIR/tfwd`: стек
Traefik не редактируется, tfwd подключается к существующей внешней сети
`webproxy`, а Traefik читает записанный `dynamic/tunnels.yml` своим file-провайдером.

Порядок важен: сертификат должен выпуститься до первого подключения клиента.

> Выкладку ИИ-агентом выполняйте по контракту [AGENTS.md](../AGENTS.md): там
> те же шаги, но с проверками на каждом этапе и списком типовых сбоев.

## 0. Предусловия

- DNS `*.$TFW_DOMAIN` и `$TFW_DOMAIN` указывают на публичный IP хоста
  (в wildcard-настройке достаточно `*.$TFW_DOMAIN` → `$TFW_DOMAIN`).
- У Traefik есть резолвер `$TFW_ACME_RESOLVER` с DNS-01: wildcard иначе не выпустится.
- Образ опубликован: `$TFW_IMAGE:vX.Y.Z` (CI публикует на каждый тег).
- Доступ по SSH к `$TFW_HOST` и root в `$TFW_STACK_DIR`.

## 1. Бэкап

```bash
ssh root@$TFW_HOST "cp -a $TFW_STACK_DIR $TFW_STACK_DIR.bak-\$(date +%F) && ls -d $TFW_STACK_DIR.bak-*"
```

## 2. Секреты и параметры стенда

`.env` кладётся рядом со стеком (он же используется для рендера):

```bash
scp .env root@$TFW_HOST:$TFW_STACK_DIR/.env
```

## 3. Раскладка одной командой

```bash
scp -r deploy scripts root@$TFW_HOST:/root/tfw-src/
ssh root@$TFW_HOST "/root/tfw-src/scripts/deploy-host.sh $TFW_STACK_DIR"
```

Скрипт идемпотентен и делает:

- `dynamic/tunnel-static.yml` — роутеры `tfw-connect`, `tfw-ui` (за `sec-only-local@file`),
  `tfw-apex` и catch-all для туннелей;
- добавляет в `dynamic/certs.yml` якорь wildcard-сертификата, если его там ещё нет
  (рядом остаётся бэкап `certs.yml.bak-*`);
- создаёт пустой `dynamic/tunnels.yml` (дальше его пишет только tfwd);
- `tfwd/config.yaml` и `tfwd/docker-compose.yml` из шаблонов;
- секреты `secrets/tfwd_tokens` и `secrets/tfwd_ui_users` (если их ещё нет) и печатает
  токен, пароль и TOTP-секрет администратора; файл со старым форматом
  `admin:<пароль>` дополняется секретом автоматически (с бэкапом);
- права: секреты `0600 65532:65532` (админка переписывает токены), каталог
  `dynamic` — `root:65532 2770` (tfwd пишет `tunnels.yml`; Traefik с
  `cap_drop: ALL` не прочитает чужой каталог). В контейнер монтируется
  каталог `secrets/` целиком (`rw`): атомарная замена файлов требует rename внутри него.

Проверить, что получилось, можно локально: `task render` → `deploy/rendered/`.

## 4. Сертификат

Якорь уже добавлен на шаге 3, Traefik перечитывает файл сам (file provider,
`watch: true`), рестарт не нужен. Проверка через 1–3 минуты снаружи:

```bash
openssl s_client -connect "$TFW_PUBLIC_IP:443" -servername "connect.$TFW_DOMAIN" </dev/null 2>/dev/null \
  | openssl x509 -noout -subject -ext subjectAltName
# ожидается DNS:*.$TFW_DOMAIN
```

## 5. Запуск

```bash
ssh root@$TFW_HOST "cd $TFW_STACK_DIR/tfwd && docker compose up -d && docker compose logs --tail 20 tfwd"
docker compose exec tfwd /tfwd -healthcheck
```

Проверки:

```bash
# админ-UI: страница входа 200, API без сессии 401 (Basic auth не принимается)
curl -sS -o /dev/null -w '%{http_code}\n' "https://tunnels.$TFW_DOMAIN/login"
curl -sS -o /dev/null -w '%{http_code}\n' "https://tunnels.$TFW_DOMAIN/api/stats"

# временный роутер туннеля (после подключения клиента)
docker compose exec traefik wget -qO- http://127.0.0.1:8081/api/http/routers | grep tfw-tunnel
```

## 5a. Вход в админ-UI и 2FA

Админка открывается по паролю и одноразовому коду. Секрет TOTP печатает сам tfwd:

```bash
ssh root@$TFW_HOST "cd $TFW_STACK_DIR/tfwd && docker compose exec tfwd /tfwd totp -account admin"
# секрет:        XXXX...   ← добавьте в 1Password/authenticator (TOTP, SHA1, 6 цифр, 30 с)
# otpauth:       otpauth://totp/tfw%20admin:admin?...
# строка для TFW_UI_USERS: admin:<пароль>:XXXX...
```

Секрет уже лежит в `$TFW_STACK_DIR/secrets/tfwd_ui_users` третьим полем — команда выше
нужна, чтобы получить QR/ссылку для телефона. Сменить пароль или секрет:

```bash
ssh root@$TFW_HOST "printf 'admin:<новый-пароль>:<секрет>\n' > $TFW_STACK_DIR/secrets/tfwd_ui_users \
  && chown 65532:65532 $TFW_STACK_DIR/secrets/tfwd_ui_users \
  && chmod 0400 $TFW_STACK_DIR/secrets/tfwd_ui_users \
  && cd $TFW_STACK_DIR/tfwd && docker compose restart tfwd"
```

Проверка без браузера: `curl -s -o /dev/null -w '%{http_code}\n' https://tunnels.$TFW_DOMAIN/api/tunnels`
должен вернуть `401`, а `/login` — `200`.

## 5b. Доступы

Вкладка «Доступы» правит `$TFW_STACK_DIR/secrets/tfwd_tokens`, поэтому контейнеру
нужен каталог `rw` (это уже так в шаблоне compose), а файлам — `0600 65532:65532`.
Смена лимита, ротация токена и удаление клиента сразу закрывают его туннели; новый
токен показывается один раз — сервер хранит только SHA-256.

Учётки админки из панели не меняются: это серверный конфиг. Добавить/сменить
пользователя — правка `secrets/tfwd_ui_users` (формат `логин:пароль:totp-секрет`)
и `docker compose kill -s HUP tfwd`; без рестарта перечитываются и токены.
Секрет TOTP печатает `/tfwd totp -account <логин>`.

## 6. Откат

```bash
cd $TFW_STACK_DIR/tfwd && docker compose down
rm -f $TFW_STACK_DIR/dynamic/tunnel-static.yml $TFW_STACK_DIR/dynamic/tunnels.yml
# якорь можно оставить: сертификат уже выпущен
```

## Замечания

- tfwd — единственный экземпляр: два процесса будут перезаписывать `tunnels.yml`.
- При ошибке записи `tunnels.yml` туннели продолжают работать через catch-all;
  причина видна в `/healthz` и баннером в админ-UI.
- `dynamic/tunnels.yml` генерируется автоматически — не редактировать.
- Имя `tunnels.yml` проверяется кодом tfwd: файл с другим именем не принимается.