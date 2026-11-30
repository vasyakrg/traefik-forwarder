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

Порядок важен: сертификат должен выпуститься до первого подключения клиента.

## 0. Предусловия

- DNS `*.$TFW_DOMAIN` и `$TFW_DOMAIN` указывают на публичный IP хоста.
- Зона `$TFW_DOMAIN` обслуживается DNS-провайдером, у Traefik есть резолвер
  `$TFW_ACME_RESOLVER` с DNS-01 (иначе wildcard не выпустится).
- Образ опубликован: `$TFW_IMAGE:vX.Y.Z` (CI публикует на каждый тег).
- Доступ по SSH к `$TFW_HOST` и к `$TFW_STACK_DIR` (docker compose, `dynamic/`, секреты).

## 1. Бэкап

```bash
ssh root@$TFW_HOST "cp -a $TFW_STACK_DIR $TFW_STACK_DIR.bak-\$(date +%F) && ls -d $TFW_STACK_DIR.bak-*"
```

## 2. Отрендерить файлы

Локально (или на хосте) из корня репозитория:

```bash
task render            # → deploy/rendered/{tunnel-static,certs-anchor,config,compose-fragment}.yml
ls deploy/rendered
```

Если `.env` лежит прямо в каталоге стека, тот же скрипт возьмёт его:
`TFW_ENV_FILE=$TFW_STACK_DIR/.env ./scripts/render-deploy.sh`.

## 3. Якорь сертификата

Добавить содержимое `deploy/rendered/certs-anchor.yml` в существующий блок
`http.routers` файла `dynamic/certs.yml`. Traefik перечитает файл сам
(file provider, `watch: true`), рестарт не нужен.

Проверка через 1–3 минуты (снаружи, без VPN):

```bash
openssl s_client -connect "$TFW_PUBLIC_IP:443" -servername "connect.$TFW_DOMAIN" </dev/null 2>/dev/null \
  | openssl x509 -noout -subject -ext subjectAltName
# ожидается DNS:*.$TFW_DOMAIN
```

## 4. Статические роутеры, конфиг и секреты

Проще всего — идемпотентным скриптом на хосте (нужен root: он делает `chown`):

```bash
scp .env root@$TFW_HOST:$TFW_STACK_DIR/.env
scp -r deploy scripts root@$TFW_HOST:/root/tfw-src/
ssh root@$TFW_HOST "/root/tfw-src/scripts/deploy-host.sh $TFW_STACK_DIR"
```

Скрипт кладёт `dynamic/tunnel-static.yml`, создаёт пустой `dynamic/tunnels.yml`,
`tfwd/config.yaml` и секреты `tfwd_tokens`/`tfwd_ui_users` (если их ещё нет),
делает `chown 65532:65532 dynamic` и печатает токен и пароль администратора.

Вручную то же самое:

```bash
install -m 0644 deploy/rendered/tunnel-static.yml $TFW_STACK_DIR/dynamic/tunnel-static.yml
[ -f $TFW_STACK_DIR/dynamic/tunnels.yml ] || printf 'http:\n  routers: {}\n' > $TFW_STACK_DIR/dynamic/tunnels.yml
install -m 0644 deploy/rendered/config.yaml $TFW_STACK_DIR/tfwd/config.yaml

umask 077
mkdir -p $TFW_STACK_DIR/secrets
cat > $TFW_STACK_DIR/secrets/tfwd_tokens <<EOF
tokens:
  - owner: $TFW_OWNER
    token: "\$(openssl rand -hex 32)"
EOF
printf '%s' 'admin:<пароль>,<логин>:<пароль>' > $TFW_STACK_DIR/secrets/tfwd_ui_users
```

В `tfwd_ui_users` одна строка, пары `логин:пароль` через запятую; `:` и `,`
внутри пароля запрещены.

## 5. Права на dynamic

Non-root контейнер (uid 65532) должен уметь писать `tunnels.yml`:

```bash
chown 65532:65532 $TFW_STACK_DIR/dynamic
```

Traefik и traefik-manager работают от root, поэтому смена владельца каталога им не мешает.

## 6. Образ и compose

```bash
docker pull $TFW_IMAGE:vX.Y.Z
docker inspect --format '{{index .RepoDigests 0}}' $TFW_IMAGE:vX.Y.Z
```

Если пакет приватный:

```bash
docker login ghcr.io -u <github-логин> --password-stdin   # PAT с read:packages
```

Добавить в `$TFW_STACK_DIR/docker-compose.yml` сервис `tfwd` и оба секрета из
`deploy/rendered/compose-fragment.yml`, подставив digest.

## 7. Запуск и проверка

```bash
ssh root@$TFW_HOST "cd $TFW_STACK_DIR && docker compose up -d tfwd && docker compose logs -f tfwd"
docker compose exec tfwd /tfwd -healthcheck
```

Проверки:

```bash
# админ-UI: без пароля 401, с паролем 200 (только из сетей sec-only-local)
curl -sS -o /dev/null -w '%{http_code}\n' "https://tunnels.$TFW_DOMAIN/"
curl -sS -u admin:<пароль> "https://tunnels.$TFW_DOMAIN/api/stats"

# временный роутер туннеля (после подключения клиента)
docker compose exec traefik wget -qO- http://127.0.0.1:8081/api/http/routers | grep tfw-tunnel
```

## 8. Откат

```bash
docker compose stop tfwd
rm -f $TFW_STACK_DIR/dynamic/tunnel-static.yml $TFW_STACK_DIR/dynamic/tunnels.yml
# якорь можно оставить: сертификат уже выпущен
```

## Замечания

- tfwd — единственный экземпляр: два процесса будут перезаписывать `tunnels.yml`.
- При ошибке записи `tunnels.yml` туннели продолжают работать через catch-all;
  причина видна в `/healthz` и баннером в админ-UI.
- `dynamic/tunnels.yml` генерируется автоматически — не редактировать.
- `dynamic/` читает file provider Traefik; имя `tunnels.yml` проверяется кодом tfwd.
