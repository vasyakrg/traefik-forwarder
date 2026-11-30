#!/usr/bin/env bash
# Скриншоты админки для README: поднимает локальный стенд (tfwd + три клиента
# tfw + фейковые апстримы), входит в админку по паролю и TOTP и снимает все
# вкладки headless-Chrome'ом через CDP. Кладёт docs/img/ui-*.webp.
#
#   scripts/ui-shots.sh          # снять и обновить docs/img
#   KEEP=1 scripts/ui-shots.sh   # оставить стенд живым (127.0.0.1:18080)
#
# Нужны: go, node >= 21, python3 + Pillow, Chrome (или CHROME=/path/to/chrome).
set -eo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

[ -n "$GOPATH" ] || export GOPATH="$ROOT/.gopath"
[ -n "$GOMODCACHE" ] || export GOMODCACHE="$ROOT/.gomodcache"
[ -n "$GOCACHE" ] || export GOCACHE="$ROOT/.cache/go-build"
export CGO_ENABLED=0

PORT_UI=18080
UP_PORTS="18091 18092 18093 18094"
for port in $PORT_UI $UP_PORTS; do
  if lsof -nP -iTCP:"$port" -sTCP:LISTEN >/dev/null 2>&1; then
    echo "порт $port занят — остановите процесс (lsof -i tcp:$port)" >&2
    exit 1
  fi
done

DOMAIN=dev.example.com
UI_HOST=tunnels.$DOMAIN
# Демо-учётка; третий элемент — фиктивный base32-секрет TOTP (не секрет).
UI_USERS="admin:demo-pass:GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
TOKEN_A="0123456789abcdef0123456789abcdef"
TOKEN_B="11111111111111111111111111111111"
TOKEN_C="22222222222222222222222222222222"

TMP="$(mktemp -d)"
cleanup() {
  pkill -f "$TMP/" 2>/dev/null || true
  rm -rf "$TMP"
}
trap cleanup EXIT

go build -trimpath -ldflags "-s -w -X github.com/vasyakrg/traefik-forwarder/internal/buildinfo.Version=$(cat VERSION)" -o "$TMP/tfwd" ./cmd/tfwd
go build -trimpath -o "$TMP/tfw" ./cmd/tfw

cat > "$TMP/upstream.py" <<'PY'
import json, sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

class H(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    def handle_one(self):
        p = self.path.split("?")[0]
        if p.startswith("/boom"):
            code = 500
        elif p.startswith("/missing") or p.startswith("/v1/unknown"):
            code = 404
        else:
            code = 200
        body = json.dumps({"path": self.path, "status": code}).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json; charset=utf-8")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)
    do_GET = do_POST = do_PUT = do_DELETE = handle_one
    def log_message(self, *a):
        pass

ThreadingHTTPServer(("127.0.0.1", int(sys.argv[1])), H).serve_forever()
PY

cat > "$TMP/tfwd.yaml" <<EOF
domain: $DOMAIN
publicHosts: { connect: connect.$DOMAIN, ui: $UI_HOST }
listen: "127.0.0.1:$PORT_UI"
routers: { file: "$TMP/tunnels.yml", debounce: 10ms }
auth: { tokensFile: "$TMP/tokens.yaml" }
ui: { users: "$UI_USERS" }
logLevel: info
logFormat: text
EOF

cat > "$TMP/tokens.yaml" <<EOF
tokens:
  - owner: dev
    token: "$TOKEN_A"
  - owner: alice
    token: "$TOKEN_B"
    maxTunnels: 2
  - owner: ci-bot
    token: "$TOKEN_C"
EOF

for port in $UP_PORTS; do
  nohup python3 "$TMP/upstream.py" "$port" >/dev/null 2>&1 &
done

cat > "$TMP/a.yaml" <<EOF
server: http://connect.$DOMAIN
token: "$TOKEN_A"
tunnels:
  - { name: app, local: "http://127.0.0.1:18091" }
  - { name: orders, local: "http://127.0.0.1:18092" }
EOF
cat > "$TMP/b.yaml" <<EOF
server: http://connect.$DOMAIN
token: "$TOKEN_B"
tunnels:
  - { name: docs, local: "http://127.0.0.1:18093", auth: "user:pass" }
EOF
cat > "$TMP/c.yaml" <<EOF
server: http://connect.$DOMAIN
token: "$TOKEN_C"
tunnels:
  - { name: metrics, local: "http://127.0.0.1:18094" }
EOF

nohup "$TMP/tfwd" -config "$TMP/tfwd.yaml" >"$TMP/tfwd.log" 2>&1 &
sleep 1
for f in a b c; do
  nohup "$TMP/tfw" --config "$TMP/$f.yaml" --server-addr "127.0.0.1:$PORT_UI" --no-tui --no-ui >"$TMP/$f.log" 2>&1 &
done

req() { local h=$1 p=$2; shift 2; curl -s -o /dev/null -w '%{http_code}' -H "Host: $h" "http://127.0.0.1:$PORT_UI$p" "$@" || true; }
code=""
for _ in $(seq 1 40); do
  code="$(req "app.$DOMAIN" /)"
  [ "$code" = "200" ] && break
  sleep 0.25
done
[ "$code" = "200" ] || { echo "стенд не поднялся"; cat "$TMP/tfwd.log"; exit 1; }

# Немного истории: цифры в таблице туннелей и события подключений.
for p in / /api/session /api/orders /assets/main.css; do req "app.$DOMAIN" "$p" >/dev/null; done
for p in /v1/items /v1/items/42 /v1/orders; do req "orders.$DOMAIN" "$p" >/dev/null; done
req "orders.$DOMAIN" /v1/orders -X POST -d '{"id":7}' >/dev/null
req "docs.$DOMAIN" / >/dev/null                       # 401: туннель под basic-auth
req "docs.$DOMAIN" /guide/intro -u user:pass >/dev/null
for _ in 1 2 3 4 5; do req "metrics.$DOMAIN" /metrics >/dev/null; done

# Событие отключения/переподключения — иначе лента «События» из одних connected.
pkill -f "$TMP/c.yaml" 2>/dev/null || true
sleep 1
nohup "$TMP/tfw" --config "$TMP/c.yaml" --server-addr "127.0.0.1:$PORT_UI" --no-tui --no-ui >"$TMP/c.log" 2>&1 &
sleep 1

BASE="http://$UI_HOST:$PORT_UI" OUT="$TMP/out" DEMO_DOMAIN="$DOMAIN" UI_USER=admin \
  UI_PASS=demo-pass UI_TOTP=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ PROFILE="$TMP/profile" \
  node "$ROOT/scripts/ui-shots.mjs" >/dev/null

# PNG из браузера — 2800 px по ширине; в репозиторий кладём webp 1600 px.
mkdir -p docs/img
python3 - "$TMP/out" <<'PY'
import glob, os, sys
from PIL import Image

for p in sorted(glob.glob(os.path.join(sys.argv[1], "*.png"))):
    im = Image.open(p).convert("RGB")
    im = im.resize((1600, round(im.height * 1600 / im.width)), Image.LANCZOS)
    dst = os.path.join("docs/img", os.path.basename(p).replace(".png", ".webp"))
    im.save(dst, "WEBP", quality=88, method=6)
    print("%s %dx%d %d КБ" % (dst, im.width, im.height, os.path.getsize(dst) // 1024))
PY

if [ -n "$KEEP" ]; then
  echo "стенд оставлен на 127.0.0.1:$PORT_UI" >&2
  trap - EXIT
fi
