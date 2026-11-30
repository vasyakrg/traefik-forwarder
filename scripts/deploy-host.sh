#!/usr/bin/env bash
# Идемпотентная выкладка tfwd на хост Traefik.
# Запускать НА ХОСТЕ из распакованного релиза/репозитория:
#   scripts/deploy-host.sh [/srv/traefik]
# Параметры (домен, имена, владелец) берутся из .env: сначала $DST/.env, затем $SRC/.env
# (или TFW_ENV_FILE). Шаблоны — deploy/templates, рендер — scripts/render-deploy.sh.
# Секреты не перезаписываются: существующие файлы остаются как есть.
set -euo pipefail

SRC="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DST="${1:-/srv/traefik}"
ENV_FILE="${TFW_ENV_FILE:-}"

if [ "$(id -u)" != "0" ]; then
  echo "нужен root (chown dynamic и секретов)" >&2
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
# Группа 65532: tfwd создаёт временные файлы при атомарной замене токенов/учёток.
chown root:65532 "$DST/secrets"
chmod 2770 "$DST/secrets"

# gen_totp_secret — 20 случайных байт в base32 без padding (RFC 4648).
gen_totp_secret() {
  if command -v base32 >/dev/null 2>&1; then
    head -c 20 /dev/urandom | base32 | tr -d '=\n'
  elif command -v python3 >/dev/null 2>&1; then
    python3 -c 'import base64,os;print(base64.b32encode(os.urandom(20)).decode().rstrip("="))'
  else
    echo "нужен base32 или python3 для генерации TOTP-секрета" >&2
    return 1
  fi
}

install -m 0644 "$RENDER/tunnel-static.yml" "$DST/dynamic/tunnel-static.yml"
echo "обновлён dynamic/tunnel-static.yml"

if [ ! -f "$DST/dynamic/tunnels.yml" ]; then
  printf 'http:\n  routers: {}\n' > "$DST/dynamic/tunnels.yml"
  chmod 0644 "$DST/dynamic/tunnels.yml"
  echo "создан пустой dynamic/tunnels.yml"
fi

# Якорь wildcard-сертификата: дописываем в certs.yml, только если его там ещё нет.
certs="$DST/dynamic/certs.yml"
anchor_name="$(grep -m1 -E '^acme-anchor-[a-z0-9-]+:' "$RENDER/certs-anchor.yml" | cut -d: -f1)"
if [ -f "$certs" ]; then
  if grep -qE "^[[:space:]]*$anchor_name:" "$certs"; then
    echo "якорь $anchor_name уже есть в dynamic/certs.yml"
  else
    cp -a "$certs" "$certs.bak-$(date +%Y%m%d-%H%M%S)"
    { echo; sed -e 's/^/    /' "$RENDER/certs-anchor.yml"; } >> "$certs"
    echo "добавлен якорь $anchor_name в dynamic/certs.yml (бэкап рядом)"
  fi
else
  echo "dynamic/certs.yml не найден — добавьте якорь вручную: $RENDER/certs-anchor.yml" >&2
fi

if [ ! -f "$DST/tfwd/config.yaml" ]; then
  install -m 0644 "$RENDER/config.yaml" "$DST/tfwd/config.yaml"
  echo "создан tfwd/config.yaml"
else
  echo "tfwd/config.yaml уже есть — не трогаю"
fi

if [ ! -f "$DST/secrets/tfwd_tokens" ]; then
  TOKEN="$(openssl rand -hex 32)"
  # shellcheck disable=SC1090
  OWNER="$( . "$ENV_FILE"; printf '%s' "${TFW_OWNER:-dev}")"
  umask 077
  printf 'tokens:\n  - owner: %s\n    token: "%s"\n' "$OWNER" "$TOKEN" > "$DST/secrets/tfwd_tokens"
  echo "создан secrets/tfwd_tokens (owner $OWNER, токен: $TOKEN)"
fi

if [ ! -f "$DST/secrets/tfwd_ui_users" ]; then
  PASS="$(openssl rand -hex 12)"
  TOTP="$(gen_totp_secret)"
  umask 077
  printf 'admin:%s:%s\n' "$PASS" "$TOTP" > "$DST/secrets/tfwd_ui_users"
  echo "создан secrets/tfwd_ui_users (admin / $PASS, TOTP-секрет $TOTP)"
else
  # Обновление со старого формата "user:password": дописываем TOTP-секрет,
  # иначе tfwd откажется стартовать с requireTwoFactor: true.
  users_line="$(head -n1 "$DST/secrets/tfwd_ui_users")"
  case "$users_line" in
    *:*:*)
      echo "TOTP-секрет в secrets/tfwd_ui_users уже есть"
      ;;
    *)
      TOTP="$(gen_totp_secret)"
      cp -a "$DST/secrets/tfwd_ui_users" "$DST/secrets/tfwd_ui_users.bak-$(date +%Y%m%d-%H%M%S)"
      umask 077
      printf '%s:%s\n' "$users_line" "$TOTP" > "$DST/secrets/tfwd_ui_users"
      echo "в secrets/tfwd_ui_users дописан TOTP-секрет: $TOTP (бэкап рядом)"
      ;;
  esac
fi

install -m 0644 "$RENDER/docker-compose.yml" "$DST/tfwd/docker-compose.yml"
echo "обновлён tfwd/docker-compose.yml"

# tfwd работает non-root (uid 65532): ему нужны чтение секретов и запись tunnels.yml.
chown 65532:65532 "$DST/secrets/tfwd_tokens" "$DST/secrets/tfwd_ui_users"
# 0600: админка правит оба файла (создание/ротация токенов, учётки и 2FA).
chmod 0600 "$DST/secrets/tfwd_tokens" "$DST/secrets/tfwd_ui_users"
# Каталог остаётся во владении root: Traefik работает с cap_drop ALL и без
# CAP_DAC_OVERRIDE не прочитает чужой каталог 0700. Группа 65532 даёт запись tfwd.
chown root:65532 "$DST/dynamic"
chmod 2770 "$DST/dynamic"

cat <<EOF

Дальше (см. deploy/runbook.md):
  cd $DST/tfwd && docker compose up -d && docker compose logs -f tfwd
  - админ-UI закрыт sec-only-local@file; вход — логин, пароль и TOTP-код
  - токен клиента, пароль админ-UI и TOTP-секрет напечатаны выше (или в $DST/secrets)
  - TOTP-секрет добавьте в 1Password/authenticator вручную: тип TOTP, SHA1, 6 цифр, 30 с
EOF
