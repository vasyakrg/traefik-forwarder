#!/usr/bin/env bash
# Идемпотентная помощь при выкладке tfwd на хост Traefik.
# Запускать НА ХОСТЕ из распакованного релиза/репозитория: scripts/deploy-host.sh [/srv/traefik]
# Секреты и docker-compose.yml скрипт не трогает — их готовят по runbook.
set -euo pipefail

SRC="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DST="${1:-/srv/traefik}"

if [ "$(id -u)" != "0" ]; then
  echo "нужен root (chown dynamic)" >&2
  exit 1
fi

for f in "$SRC/deploy/dynamic/tunnel-static.yml" "$SRC/deploy/config.example.yaml"; do
  [ -f "$f" ] || { echo "нет $f — запускайте из репозитория/релиза" >&2; exit 1; }
done

echo "источник: $SRC"
echo "назначение: $DST"

mkdir -p "$DST/tfwd" "$DST/secrets"
chmod 700 "$DST/secrets"
install -m 0644 "$SRC/deploy/dynamic/tunnel-static.yml" "$DST/dynamic/tunnel-static.yml"

if [ ! -f "$DST/dynamic/tunnels.yml" ]; then
  printf 'http:\n  routers: {}\n' > "$DST/dynamic/tunnels.yml"
  chmod 0644 "$DST/dynamic/tunnels.yml"
  echo "создан пустой dynamic/tunnels.yml"
fi

if [ ! -f "$DST/tfwd/config.yaml" ]; then
  install -m 0644 "$SRC/deploy/config.example.yaml" "$DST/tfwd/config.yaml"
  echo "создан tfwd/config.yaml — отредактируйте domain/publicHosts"
else
  echo "tfwd/config.yaml уже есть — не трогаю"
fi

if [ ! -f "$DST/secrets/tfwd_tokens" ]; then
  TOKEN="$(openssl rand -hex 32)"
  umask 077
  printf 'tokens:\n  - owner: vasyansk\n    token: "%s"\n' "$TOKEN" > "$DST/secrets/tfwd_tokens"
  echo "создан secrets/tfwd_tokens (owner vasyansk, токен: $TOKEN)"
fi

if [ ! -f "$DST/secrets/tfwd_ui_users" ]; then
  PASS="$(openssl rand -hex 12)"
  umask 077
  printf 'admin:%s' "$PASS" > "$DST/secrets/tfwd_ui_users"
  echo "создан secrets/tfwd_ui_users (admin / $PASS)"
fi

chown 65532:65532 "$DST/dynamic"

cat <<'EOF'

Дальше вручную (см. deploy/runbook.md):
  1) добавить якорь из deploy/dynamic/certs-anchor.yml в dynamic/certs.yml
  2) добавить сервис tfwd и секреты из deploy/compose-fragment.yml в docker-compose.yml
  3) docker compose up -d tfwd && docker compose logs -f tfwd
EOF
