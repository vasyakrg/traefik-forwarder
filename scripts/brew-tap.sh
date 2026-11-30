#!/usr/bin/env bash
# Обновляет формулу tfw в Homebrew-тапе (vasyakrg/homebrew-tap).
# Релиз должен быть опубликован: берём checksums.txt из GitHub Release.
#
#   scripts/brew-tap.sh [X.Y.Z] [--dry-run]
#
# Нужен gh с доступом к обоим репозиториям. Каталог тапа — Formula/tfw.rb.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
REPO="${TFW_REPO:-vasyakrg/traefik-forwarder}"
TAP_REPO="${TFW_TAP_REPO:-vasyakrg/homebrew-tap}"
TAP_BRANCH="${TFW_TAP_BRANCH:-main}"

VERSION=""
DRY_RUN=0
for arg in "$@"; do
  case "$arg" in
    --dry-run) DRY_RUN=1 ;;
    -h|--help) sed -n '2,9p' "$0" >&2; exit 0 ;;
    -*) echo "неизвестный флаг: $arg" >&2; exit 2 ;;
    *) [ -n "$VERSION" ] && { echo "лишний аргумент: $arg" >&2; exit 2; }; VERSION="$arg" ;;
  esac
done
[ -n "$VERSION" ] || VERSION="$(tr -d '[:space:]' < "$ROOT/VERSION")"
[[ "$VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "некорректная версия: $VERSION" >&2; exit 2; }
command -v gh >/dev/null || { echo "нужен gh CLI" >&2; exit 1; }

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

echo "релиз: $REPO v$VERSION"
gh release download "v$VERSION" -R "$REPO" -p checksums.txt -D "$TMP" --clobber
sum() {
  local f="$1" v
  v="$(awk -v f="$f" '$2 == f { print $1 }' "$TMP/checksums.txt")"
  [ -n "$v" ] || { echo "в checksums.txt нет $f" >&2; exit 1; }
  printf '%s' "$v"
}
asset="tfw_${VERSION}_darwin_arm64.tar.gz";  mac_arm="$(sum "$asset")"
asset="tfw_${VERSION}_darwin_amd64.tar.gz"; mac_intel="$(sum "$asset")"
asset="tfw_${VERSION}_linux_arm64.tar.gz";   linux_arm="$(sum "$asset")"
asset="tfw_${VERSION}_linux_amd64.tar.gz";   linux_intel="$(sum "$asset")"

url_base="https://github.com/$REPO/releases/download/v$VERSION"

cat > "$TMP/tfw.rb" <<RUBY
class Tfw < Formula
  desc "Tunnel local ports through Traefik"
  homepage "https://github.com/$REPO"

  on_macos do
    on_arm do
      url "$url_base/tfw_${VERSION}_darwin_arm64.tar.gz"
      sha256 "$mac_arm"
    end
    on_intel do
      url "$url_base/tfw_${VERSION}_darwin_amd64.tar.gz"
      sha256 "$mac_intel"
    end
  end

  on_linux do
    on_arm do
      url "$url_base/tfw_${VERSION}_linux_arm64.tar.gz"
      sha256 "$linux_arm"
    end
    on_intel do
      url "$url_base/tfw_${VERSION}_linux_amd64.tar.gz"
      sha256 "$linux_intel"
    end
  end

  def install
    bin.install Dir["tfw_*"].first => "tfw"
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/tfw --version")
  end
end
RUBY

if [ "$DRY_RUN" = "1" ]; then
  cat "$TMP/tfw.rb"
  exit 0
fi

gh repo clone "$TAP_REPO" "$TMP/tap" -- --depth 1 --branch "$TAP_BRANCH" >/dev/null
mkdir -p "$TMP/tap/Formula"
cp "$TMP/tfw.rb" "$TMP/tap/Formula/tfw.rb"

if git -C "$TMP/tap" status --porcelain -- Formula/tfw.rb | grep -q .; then
  git -C "$TMP/tap" add Formula/tfw.rb
  git -C "$TMP/tap" -c user.name="tfw release" -c user.email="tfw@users.noreply.github.com" \
    commit -q -m "tfw $VERSION"
  git -C "$TMP/tap" push -q origin "$TAP_BRANCH"
  echo "тап обновлён: https://github.com/$TAP_REPO/blob/$TAP_BRANCH/Formula/tfw.rb"
else
  echo "формула уже описывает $VERSION — изменений нет"
fi
