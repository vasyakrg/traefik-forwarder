#!/usr/bin/env bash
# Идемпотентная помощь при выкладке tfwd на хост Traefik.
# Запускать НА ХОСТЕ из распакованного релиза/репозитория:
#   scripts/deploy-host.sh [/srv/traefik]
# Параметры (домен, имена, владелец) берутся из .env рядом со стеком
# (/srv/traefik/.env) или из корня репозитория; шаблоны — deploy/templates.
# Секреты и docker-compose.yml скрипт не трогает — их готовят по runbook.
set -euo pipefail

SRC="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DST="${1:-/srv/traefik}"
ENV_FILE="${TFW_ENV_FILE:-}"

if [ "$(id -u)" != "0" ]; then
  echo "нужен root (chown dynamic)" >&2
  exit 1
fi

if [ -z "$ENV_FILE" ]; then
  for cand in "$DST/.env" "$SRC/.env"; do
    [ -f "$cand" ] && { ENV_FILE="$cand"; break; }
  done
fi
[ -n "$ENV_FILE" ] && [ -f "$ENV_FILE" ] || {
  echo "нет .env: создайте $DST/.env из .env.example (домен, имена, владелец)" >&2
  exit 1
}

echo "источник: $SRC"
echo "назначение: $DST"
echo "env: $ENV_FILE"

RENDER="$(mktemp -d)"
trap 'rm -rf "$RENDER"' EXIT
TFW_ENV_FILE="$ENV_FILE" "$SRC/scripts/render-deploy.sh" "$RENDER" >/dev/null

mkdir -p "$DST/dynamic" "$DST/tfwd" "$DST/secrets"
chmod 700 "$DST/secrets"
install -m 0644 "$RENDER/tunnel-static.yml" "$DST/dynamic/tunnel-static.yml"
echo "обновлён dynamic/tunnel-static.yml"

if [ ! -f "$DST/dynamic/tunnels.yml" ]; then
  printf 'http:\n  routers: {}\n' > "$DST/dynamic/tunnels.yml"
  chmod 0644 "$DST/dynamic/tunnels.yml"
  echo "создан пустой dynamic/tunnels.yml"
fi

if [ ! -f "$DST/tfwd/config.yaml" ]; then
  install -m 0644 "$RENDER/config.yaml" "$DST/tfwd/config.yaml"
  echo "создан tfwd/config.yaml — проверьте domain/publicHosts"
else
  echo "tfwd/config.yaml уже есть — не трогаю"
fi

if [ ! -f "$DST/secrets/tfwd_tokens" ]; then
  TOKEN="$(openssl rand -hex 32)"
  # TFW_OWNER задан в .env
  # shellcheck disable=SC1090
  OWNER="$( . "$ENV_FILE"; printf '%s' "${TFW_OWNER:-dev}")"
  umask 077
  printf 'tokens:\n  - owner: %s\n    token: "%s"\n' "$OWNER" "$TOKEN" > "$DST/secrets/tfwd_tokens"
  echo "создан secrets/tfwd_tokens (owner $OWNER, токен: $TOKEN)"
fi

if [ ! -f "$DST/secrets/tfwd_ui_users" ]; then
  PASS="$(openssl rand -hex 12)"
  umask 077
  printf 'admin:%s' "$PASS" > "$DST/secrets/tfwd_ui_users"
  echo "создан secrets/tfwd_ui_users (admin / $PASS)"
fi

chown 65532:65532 "$DST/dynamic"

cat <<EOF

Дальше вручную (см. deploy/runbook.md):
  * сгенерированные файлы для просмотра: TFW_ENV_FILE=$ENV_FILE scripts/render-deploy.sh
  * якорь из deploy/rendered/certs-anchor.yml добавить в dynamic/certs.yml
  * сервис tfwd и секреты из deploy/rendered/compose-fragment.yml — в docker-compose.yml
  * docker compose up -d tfwd && docker compose logs -f tfwd
EOF
