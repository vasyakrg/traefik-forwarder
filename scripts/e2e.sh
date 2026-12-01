#!/usr/bin/env bash
# Локальный end-to-end без Traefik: поднимает tfwd на loopback, клиент к нему,
# проверяет GET/POST/404/UI и гасит всё.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

# Кэш Go держим внутри репозитория: ~/go/pkg/mod и ~/Library/Caches/go-build
# в песочницах бывают недоступны на запись.
export GOPATH="${GOPATH:-$ROOT/.gopath}"
export GOMODCACHE="${GOMODCACHE:-$ROOT/.gomodcache}"
export GOCACHE="${GOCACHE:-$ROOT/.cache/go-build}"
export CGO_ENABLED=0

TMP="$(mktemp -d)"
cleanup() {
  [ -n "${PID_SRV:-}" ] && kill "$PID_SRV" 2>/dev/null || true
  [ -n "${PID_CLI:-}" ] && kill "$PID_CLI" 2>/dev/null || true
  [ -n "${PID_DYN:-}" ] && kill "$PID_DYN" 2>/dev/null || true
  [ -n "${PID_UP:-}" ] && kill "$PID_UP" 2>/dev/null || true
  wait 2>/dev/null || true
  rm -rf "$TMP"
}
trap cleanup EXIT

for port in 18080 18081 18090; do
  if lsof -nP -iTCP:$port -sTCP:LISTEN >/dev/null 2>&1; then
    echo "порт $port занят — остановите старый процесс (lsof -i tcp:$port)" >&2
    exit 1
  fi
done

go build -o "$TMP/tfwd" ./cmd/tfwd
go build -o "$TMP/tfw" ./cmd/tfw

cat > "$TMP/tfwd.yaml" <<EOF
domain: test.local
publicHosts: { connect: connect.test.local, ui: ui.test.local }
listen: "127.0.0.1:18080"
routers: { file: "$TMP/tunnels.yml", debounce: 10ms }
auth: { tokensFile: "$TMP/tokens.yaml" }
ui: { users: "e2e:secret:GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ" }
logLevel: debug
logFormat: text
EOF

cat > "$TMP/tokens.yaml" <<EOF
tokens:
  - owner: e2e
    token: "0123456789abcdef0123456789abcdef"
EOF

cat > "$TMP/tfw.yaml" <<EOF
server: http://connect.test.local
token: "0123456789abcdef0123456789abcdef"
ui: { listen: "127.0.0.1:18081" }
tunnels:
  - { name: demo, local: "http://127.0.0.1:18090" }
EOF

# upstream
( cd "$TMP" && python3 -m http.server 18090 >/dev/null 2>&1 ) &
PID_UP=$!

"$TMP/tfwd" -config "$TMP/tfwd.yaml" >"$TMP/tfwd.log" 2>&1 &
PID_SRV=$!
sleep 1

http_code() { curl -sS -o /dev/null -w '%{http_code}' -H "Host: $1" "http://127.0.0.1:18080$2"; }

"$TMP/tfw" --config "$TMP/tfw.yaml" --server-addr 127.0.0.1:18080 --no-tui >"$TMP/tfw.log" 2>&1 &
PID_CLI=$!

# ждём готовности туннеля вместо фиксированного sleep
code=""
for _ in $(seq 1 40); do
  code="$(http_code demo.test.local / 2>/dev/null || true)"
  [ "$code" = "200" ] && break
  sleep 0.25
done

echo "--- tunnels.yml ---"
cat "$TMP/tunnels.yml" 2>/dev/null || true

echo "GET demo.test.local -> $code"
[ "$code" = "200" ] || { echo "FAIL: ожидался 200"; cat "$TMP/tfwd.log" "$TMP/tfw.log"; exit 1; }

code="$(http_code nope.test.local /)"
echo "GET nope.test.local -> $code"
[ "$code" = "404" ] || { echo "FAIL: ожидался 404"; exit 1; }

code="$(curl -sS -o /dev/null -w '%{http_code}' -H 'Host: ui.test.local' http://127.0.0.1:18080/api/tunnels)"
echo "GET ui/api/tunnels (no auth) -> $code"
[ "$code" = "401" ] || { echo "FAIL: ожидался 401"; exit 1; }

# Форма входа + TOTP: код считает сам tfwd, cookie сохраняем в файл.
totp_code="$("$TMP/tfwd" totp -secret "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ" -no-qr | sed -n 's/^код сейчас: *\([0-9]*\).*/\1/p')"
[ -n "$totp_code" ] || { echo "FAIL: не удалось посчитать код TOTP"; exit 1; }
login_code="$(curl -sS -o /dev/null -w '%{http_code}' -c "$TMP/cookies" -H 'Host: ui.test.local' \
  --data-urlencode "user=e2e" --data-urlencode "pass=secret" --data-urlencode "code=$totp_code" \
  http://127.0.0.1:18080/login)"
echo "POST ui/login (2FA) -> $login_code"
[ "$login_code" = "303" ] || { echo "FAIL: ожидался редирект 303"; exit 1; }

code="$(curl -sS -o /dev/null -w '%{http_code}' -b "$TMP/cookies" -H 'Host: ui.test.local' http://127.0.0.1:18080/api/tunnels)"
echo "GET ui/api/tunnels (session) -> $code"
[ "$code" = "200" ] || { echo "FAIL: ожидался 200"; exit 1; }

code="$(curl -sS -o /dev/null -w '%{http_code}' -H 'Host: ui.test.local' --data-urlencode "user=e2e" --data-urlencode "pass=secret" --data-urlencode "code=000000" http://127.0.0.1:18080/login)"
echo "POST ui/login (bad 2FA) -> $code"
[ "$code" = "401" ] || { echo "FAIL: ожидался 401"; exit 1; }

# CRUD токенов из админки: CSRF обязателен, файл токенов переписывается.
csrf="$(curl -sS -b "$TMP/cookies" -H 'Host: ui.test.local' http://127.0.0.1:18080/api/session \
  | sed -n 's/.*"csrfToken":"\([^"]*\)".*/\1/p')"
[ -n "$csrf" ] || { echo "FAIL: нет CSRF-токена"; exit 1; }

code="$(curl -sS -o /dev/null -w '%{http_code}' -b "$TMP/cookies" -H 'Host: ui.test.local' \
  -H 'Content-Type: application/json' -d '{"owner":"newbie","maxTunnels":1}' \
  http://127.0.0.1:18080/api/tokens)"
echo "POST ui/api/tokens (no CSRF) -> $code"
[ "$code" = "403" ] || { echo "FAIL: ожидался 403"; exit 1; }

code="$(curl -sS -o /dev/null -w '%{http_code}' -b "$TMP/cookies" -H 'Host: ui.test.local' \
  -H "X-CSRF-Token: $csrf" -H 'Content-Type: application/json' \
  -d '{"owner":"newbie","maxTunnels":1}' http://127.0.0.1:18080/api/tokens)"
echo "POST ui/api/tokens -> $code"
[ "$code" = "201" ] || { echo "FAIL: ожидался 201"; exit 1; }
grep -q 'owner: newbie' "$TMP/tokens.yaml" || { echo "FAIL: токен не сохранился"; exit 1; }

code="$(curl -sS -o /dev/null -w '%{http_code}' -b "$TMP/cookies" -H 'Host: ui.test.local' \
  -H "X-CSRF-Token: $csrf" -X DELETE http://127.0.0.1:18080/api/tokens/newbie)"
echo "DELETE ui/api/tokens/newbie -> $code"
[ "$code" = "200" ] || { echo "FAIL: ожидался 200"; exit 1; }

# Клиент без tunnels: достаточно server+token, туннель поднимается на лету из UI.
cat > "$TMP/tfw-dyn.yaml" <<EOF
server: http://connect.test.local
token: "0123456789abcdef0123456789abcdef"
EOF

"$TMP/tfw" --config "$TMP/tfw-dyn.yaml" --server-addr 127.0.0.1:18080 --no-tui --ui-listen 127.0.0.1:18082 >"$TMP/tfw-dyn.log" 2>&1 &
PID_DYN=$!
for _ in $(seq 1 40); do
  curl -sS -o /dev/null http://127.0.0.1:18082/api/tunnels 2>/dev/null && break
  sleep 0.25
done

grep -q "туннели: пока нет" "$TMP/tfw-dyn.log" || { echo "FAIL: клиент не сообщил, что туннелей нет"; cat "$TMP/tfw-dyn.log"; exit 1; }

added="$(curl -sS -H 'Content-Type: application/json' -d '{"name":"dyn","local":"18090"}' http://127.0.0.1:18082/api/tunnels)"
echo "POST client ui/api/tunnels -> $added"
name="$(printf '%s' "$added" | sed -n 's/.*"name":"\([^"]*\)".*/\1/p')"
[ -n "$name" ] || { echo "FAIL: клиент не вернул имя туннеля"; exit 1; }

code=""
for _ in $(seq 1 40); do
  code="$(http_code "$name.test.local" / 2>/dev/null || true)"
  [ "$code" = "200" ] && break
  sleep 0.25
done
echo "GET $name.test.local (из UI) -> $code"
[ "$code" = "200" ] || { echo "FAIL: туннель из UI не работает"; cat "$TMP/tfwd.log" "$TMP/tfw-dyn.log"; exit 1; }

curl -sS -o /dev/null -H 'Content-Type: application/json' -d '{}' "http://127.0.0.1:18082/api/tunnels/$name/remove"
for _ in $(seq 1 40); do
  curl -sS http://127.0.0.1:18082/api/tunnels | grep -q "\"$name\"" || break
  sleep 0.25
done
if curl -sS http://127.0.0.1:18082/api/tunnels | grep -q "\"$name\""; then
  echo "FAIL: туннель не удалился из UI"; exit 1
fi
echo "туннель $name удалён из UI"

echo "OK"
