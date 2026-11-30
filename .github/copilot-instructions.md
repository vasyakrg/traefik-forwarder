# Инструкции для Copilot и других ИИ-агентов

Полный контракт — [AGENTS.md](../AGENTS.md). Здесь только напоминание:

- секреты (`.env`, `secrets/tfwd_tokens`, `secrets/tfwd_ui_users`, TOTP) не
  выводить в чат и не коммитить;
- `scripts/deploy-host.sh` выполняется на хосте Traefik от root;
- не редактировать `dynamic/tunnels.yml` и не перезапускать Traefik;
- сервер проверяется по чек-листу AGENTS.md §4.5, включая сквозной туннель;
- клиент ставится через `brew install vasyakrg/tap/tfw` или бинарём из Releases.
