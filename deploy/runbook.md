# Runbook: tfwd на хосте Traefik (192.168.8.5, /srv/traefik)

Все шаги выполняются по SSH из VPN. Порядок важен: сертификат должен выпуститься
до первого подключения клиента.

## 0. Предусловия

- DNS `*.dev.egorovanet.ru` уже указывает на публичный IP (проверено).
- Зона `egorovanet.ru` есть в Selectel (DNS-01 для le).
- Образ опубликован: `ghcr.io/vasyakrg/traefik-forwarder:vX.Y.Z`.
- Доступ к `/srv/traefik` (docker compose, файлы dynamic/, секреты).

## 1. Бэкап

`<`bash
cp -a /srv/traefik /root/traefik-backup-$(date +%F)
cd /srv/traefik
`<`

## 2. Якорь сертификата

Добавить в существующий `http.routers` файла `dynamic/certs.yml` содержимое
`deploy/dynamic/certs-anchor.yml` (ключ `acme-anchor-dev-egorovanet-ru`).
Traefik перечитает файл сам.

Проверка через 1–3 минуты:

`<`bash
openssl s_client -connect 90.189.172.23:443 -servername connect.dev.egorovanet.ru </dev/null 2>/dev/null \
  | openssl x509 -noout -subject -ext subjectAltName
# ожидается DNS:*.dev.egorovanet.ru
`<`

## 3. Статические роутеры и пустой tunnels.yml

`<`bash
install -m 0644 deploy/dynamic/tunnel-static.yml /srv/traefik/dynamic/tunnel-static.yml
[ -f /srv/traefik/dynamic/tunnels.yml ] || printf 'http:\n  routers: {}\n' > /srv/traefik/dynamic/tunnels.yml
mkdir -p /srv/traefik/tfwd
install -m 0644 deploy/config.example.yaml /srv/traefik/tfwd/config.yaml
# отредактировать config.yaml: domain, publicHosts, пути
`<`

## 4. Секреты

`<`bash
umask 077
mkdir -p /srv/traefik/secrets
# токены клиентов (YAML)
cat > /srv/traefik/secrets/tfwd_tokens <<'EOF'
tokens:
  - owner: vasyansk
    token: "<64 hex>"
EOF
# пользователи админ-UI, одна строка; ':' и ',' в паролях запрещены
printf '%s' 'admin:<пароль>,vasya:<пароль>' > /srv/traefik/secrets/tfwd_ui_users
`<`

Сгенерировать токен: `openssl rand -hex 32`.

## 5. Права на dynamic

Non-root контейнер (uid 65532) должен уметь писать `tunnels.yml`:

`<`bash
chown 65532:65532 /srv/traefik/dynamic
`<`

Traefik и traefik-manager работают от root, поэтому смена владельца каталога им не мешает.

## 6. Образ и compose

`<`bash
docker pull ghcr.io/vasyakrg/traefik-forwarder:vX.Y.Z
docker inspect --format '{{index .RepoDigests 0}}' ghcr.io/vasyakrg/traefik-forwarder:vX.Y.Z
`<`

Если пакет приватный:

`<`bash
docker login ghcr.io -u vasyakrg --password-stdin   # PAT с read:packages
`<`

Добавить в `/srv/traefik/docker-compose.yml` сервис `tfwd` и два секрета из
`deploy/compose-fragment.yml`, подставив digest.

## 7. Запуск и проверка

`<`bash
docker compose up -d tfwd
docker compose logs -f tfwd
docker compose exec tfwd /tfwd -healthcheck
`<`

Проверки:

`<`bash
# админ-UI: без пароля 401, с паролем 200 (только из сетей sec-only-local)
curl -sS -o /dev/null -w '%{http_code}\n' https://tunnels.dev.egorovanet.ru/
curl -sS -u admin:<пароль> https://tunnels.dev.egorovanet.ru/api/stats

# временный роутер туннеля (после подключения клиента)
docker compose exec traefik wget -qO- http://127.0.0.1:8081/api/http/routers | grep tfw-tunnel
`<`

## 8. Откат

`<`bash
docker compose stop tfwd
rm -f /srv/traefik/dynamic/tunnel-static.yml /srv/traefik/dynamic/tunnels.yml
# якорь можно оставить: сертификат уже выпущен
`<`

## Замечания

- tfwd — единственный экземпляр: два процесса будут перезаписывать `tunnels.yml`.
- При ошибке записи `tunnels.yml` туннели продолжают работать через catch-all;
  причина видна в `/healthz` и баннером в админ-UI.
- `dynamic/tunnels.yml` генерируется автоматически — не редактировать.
