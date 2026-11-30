#!/usr/bin/env bash
# shellcheck disable=SC1090
# Рендер deploy-шаблонов из локального .env в готовые файлы.
#
#   scripts/render-deploy.sh [выходной-каталог]   # по умолчанию deploy/rendered
#   TFW_ENV_FILE=/path/.env scripts/render-deploy.sh /tmp/out
#
# В репозитории нет реальных доменов, IP и путей: всё подставляется здесь.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
ENV_FILE="${TFW_ENV_FILE:-$ROOT/.env}"
OUT_DIR="${1:-$ROOT/deploy/rendered}"

die() { echo "render-deploy: $*" >&2; exit 1; }

[ -f "$ENV_FILE" ] || die "нет $ENV_FILE — скопируйте .env.example в .env и заполните"
# shellcheck disable=SC1090
set -a; . "$ENV_FILE"; set +a

[ -n "${TFW_DOMAIN:-}" ] || die "TFW_DOMAIN не задан в $ENV_FILE"

TFW_CONNECT_HOST="${TFW_CONNECT_HOST:-connect.$TFW_DOMAIN}"
TFW_UI_HOST="${TFW_UI_HOST:-tunnels.$TFW_DOMAIN}"
TFW_APEX_HOST="${TFW_APEX_HOST:-$TFW_DOMAIN}"
TFW_ACME_RESOLVER="${TFW_ACME_RESOLVER:-le}"
TFW_IMAGE="${TFW_IMAGE:-ghcr.io/vasyakrg/traefik-forwarder}"
TFW_OWNER="${TFW_OWNER:-dev}"
TFW_CONFIG_PATH="${TFW_CONFIG_PATH:-$HOME/.config/tfw/config.yaml}"
TFW_PLIST_LABEL="${TFW_PLIST_LABEL:-local.tfw}"
TFW_VERSION="${TFW_VERSION:-$(tr -d '[:space:]' < "$ROOT/VERSION" 2>/dev/null || echo 0.0.0)}"
export TFW_CONNECT_HOST TFW_UI_HOST TFW_APEX_HOST TFW_ACME_RESOLVER TFW_IMAGE TFW_OWNER \
  TFW_CONFIG_PATH TFW_PLIST_LABEL TFW_VERSION

# домен для регулярки Traefik: точки экранированы
domain_re="$(printf '%s' "$TFW_DOMAIN" | sed 's/\./\\./g')"
domain_slug="$(printf '%s' "$TFW_DOMAIN" | tr '[:upper:].' '[:lower:]-')"

# sed: экранируем символы, значимые в строке замены
sed_esc() { printf '%s' "$1" | sed -e 's/[\\&|]/\\&/g'; }

subst() {
  local src="$1" dst="$2"
  sed \
    -e "s|@@TFW_DOMAIN_RE@@|$(sed_esc "$domain_re")|g" \
    -e "s|@@TFW_DOMAIN_SLUG@@|$(sed_esc "$domain_slug")|g" \
    -e "s|@@TFW_CONNECT_HOST@@|$(sed_esc "$TFW_CONNECT_HOST")|g" \
    -e "s|@@TFW_UI_HOST@@|$(sed_esc "$TFW_UI_HOST")|g" \
    -e "s|@@TFW_APEX_HOST@@|$(sed_esc "$TFW_APEX_HOST")|g" \
    -e "s|@@TFW_ACME_RESOLVER@@|$(sed_esc "$TFW_ACME_RESOLVER")|g" \
    -e "s|@@TFW_IMAGE@@|$(sed_esc "$TFW_IMAGE")|g" \
    -e "s|@@TFW_VERSION@@|$(sed_esc "$TFW_VERSION")|g" \
    -e "s|@@TFW_PLIST_LABEL@@|$(sed_esc "$TFW_PLIST_LABEL")|g" \
    -e "s|@@TFW_CONFIG_PATH@@|$(sed_esc "$TFW_CONFIG_PATH")|g" \
    -e "s|@@TFW_DOMAIN@@|$(sed_esc "$TFW_DOMAIN")|g" \
    "$src" > "$dst"
  if grep -q '@@TFW_' "$dst"; then
    echo "незаполненные плейсхолдеры в $dst:" >&2
    grep -o '@@TFW_[A-Z_]*@@' "$dst" | sort -u >&2
    exit 1
  fi
}

mkdir -p "$OUT_DIR"
TMPL="$ROOT/deploy/templates"

subst "$TMPL/tunnel-static.yml.tmpl"   "$OUT_DIR/tunnel-static.yml"
subst "$TMPL/certs-anchor.yml.tmpl"    "$OUT_DIR/certs-anchor.yml"
subst "$TMPL/config.yaml.tmpl"         "$OUT_DIR/config.yaml"
subst "$TMPL/compose-fragment.yml.tmpl" "$OUT_DIR/compose-fragment.yml"
subst "$TMPL/launchd.plist.tmpl"       "$OUT_DIR/$TFW_PLIST_LABEL.plist"

cat <<EOF
готово: $OUT_DIR
  домен:        $TFW_DOMAIN
  connect:      $TFW_CONNECT_HOST
  админ-UI:     $TFW_UI_HOST
  apex:         $TFW_APEX_HOST
  образ:        $TFW_IMAGE:$TFW_VERSION
EOF
