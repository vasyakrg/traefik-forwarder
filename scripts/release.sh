#!/usr/bin/env bash
# Бампит версию, коммитит VERSION, ставит аннотированный тег и пушит.
# Публикацию артефактов делает .github/workflows/release.yml по тегу.
#
#   scripts/release.sh patch|minor|major|X.Y.Z [--dry-run] [--no-push] [--watch]
set -euo pipefail

ROOT="$(git rev-parse --show-toplevel)"
cd "$ROOT"

DRY_RUN=0
NO_PUSH=0
WATCH=0
TAP=0
BUMP=""

usage() {
  cat >&2 <<'EOF'
usage: scripts/release.sh <patch|minor|major|X.Y.Z> [--dry-run] [--no-push] [--watch]

  --dry-run  показать план, ничего не менять
  --no-push  сделать коммит и тег локально, не пушить
  --watch    дождаться workflow и проверить, что релиз опубликован
  --tap      после релиза обновить формулу в Homebrew-тапе (нужен --watch)
EOF
  exit 2
}

for arg in "$@"; do
  case "$arg" in
    --dry-run) DRY_RUN=1 ;;
    --no-push) NO_PUSH=1 ;;
    --watch)   WATCH=1 ;;
    --tap)     TAP=1 ;;
    -h|--help) usage ;;
    -*) echo "неизвестный флаг: $arg" >&2; usage ;;
    *) [ -n "$BUMP" ] && { echo "лишний аргумент: $arg" >&2; usage; }; BUMP="$arg" ;;
  esac
done
[ -n "$BUMP" ] || usage

command -v gh >/dev/null || { echo "нужен gh CLI" >&2; exit 1; }

# --- предусловия -----------------------------------------------------------
if [ -n "$(git status --porcelain)" ]; then
  echo "рабочее дерево грязное — закоммитьте или спрячьте изменения" >&2
  exit 1
fi

branch="$(git rev-parse --abbrev-ref HEAD)"
if [ "$branch" != "main" ]; then
  echo "релиз только с ветки main (сейчас: $branch)" >&2
  exit 1
fi

git fetch --tags --quiet
if git rev-parse --abbrev-ref --symbolic-full-name '@{u}' >/dev/null 2>&1; then
  behind="$(git rev-list --count 'HEAD..@{u}')"
  if [ "$behind" != "0" ]; then
    echo "локальная ветка отстаёт от upstream на $behind коммитов — сделайте pull" >&2
    exit 1
  fi
fi

current="$(git describe --tags --abbrev=0 --match 'v*' 2>/dev/null || true)"
current="${current#v}"
if [ -z "$current" ]; then
  current="$(tr -d '[:space:]' < VERSION)"
fi

# --- вычисление следующей версии -------------------------------------------
case "$BUMP" in
  patch|minor|major)
    IFS=. read -r major minor patch <<<"$current"
    case "$BUMP" in
      major) major=$((major+1)); minor=0; patch=0 ;;
      minor) minor=$((minor+1)); patch=0 ;;
      patch) patch=$((patch+1)) ;;
    esac
    next="$major.$minor.$patch"
    ;;
  *)
    next="$BUMP"
    ;;
esac

if ! [[ "$next" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo "некорректная версия: $next (ожидается X.Y.Z)" >&2
  exit 1
fi
if git rev-parse -q --verify "refs/tags/v$next" >/dev/null; then
  echo "тег v$next уже существует" >&2
  exit 1
fi

tag="v$next"
echo "версия: $current -> $next (тег $tag)"

if [ "$DRY_RUN" = "1" ]; then
  echo "--dry-run: VERSION, коммит, тег и пуш не выполняются"
  exit 0
fi

# --- изменения --------------------------------------------------------------
printf '%s\n' "$next" > VERSION
if [ -n "$(git status --porcelain VERSION)" ]; then
  git add VERSION
  git commit -q -m "chore(release): $tag"
else
  echo "VERSION уже $next — коммит не нужен"
fi
git tag -a "$tag" -m "Release $tag"

if [ "$NO_PUSH" = "1" ]; then
  echo "локально созданы коммит и тег $tag (--no-push)"
  exit 0
fi

git push -q origin main
git push -q origin "$tag"
echo "запушено: main и $tag"

remote_url="$(git remote get-url origin)"
repo="$(printf '%s' "$remote_url" | sed -E 's#.*github\.com[:/](.+)$#\1#')"
repo="${repo%.git}"
echo "workflow: https://github.com/$repo/actions"

if [ "$TAP" = "1" ] && [ "$WATCH" != "1" ]; then
  echo "--tap требует --watch: формула собирается из checksums.txt опубликованного релиза" >&2
  exit 2
fi

if [ "$WATCH" = "1" ]; then
  sleep 5
  run_id="$(gh run list -R "$repo" --workflow release.yml --limit 1 --json databaseId --jq '.[0].databaseId')"
  [ -n "$run_id" ] || { echo "workflow release.yml не найден" >&2; exit 1; }
  gh run watch "$run_id" -R "$repo" --exit-status
  gh release view "$tag" -R "$repo"
  if [ "$TAP" = "1" ]; then
    "$ROOT/scripts/brew-tap.sh" "${tag#v}"
  fi
fi
