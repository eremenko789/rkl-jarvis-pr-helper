#!/bin/sh
# Инициализация тестового стенда:
# 1. создаёт администратора Gitea и сохраняет access token;
# 2. генерирует конфиг webhook-service с этим токеном.
set -eu

GITEA_CONFIG=/data/gitea/conf/app.ini
GITEA_WORK=/data
TOKEN_FILE=/data/e2e-token

run_admin() {
  su-exec git /usr/local/bin/gitea "$@" -c "$GITEA_CONFIG" --work-path "$GITEA_WORK"
}

echo "[e2e-init] creating Gitea admin user ${GITEA_ADMIN_USER}"
if ! run_admin admin user create \
  --username "$GITEA_ADMIN_USER" \
  --password "$GITEA_ADMIN_PASSWORD" \
  --email "$GITEA_ADMIN_EMAIL" \
  --admin \
  --must-change-password=false; then
  echo "[e2e-init] user ${GITEA_ADMIN_USER} already exists or could not be created (continuing)"
fi

if [ ! -s "$TOKEN_FILE" ]; then
  echo "[e2e-init] generating Gitea access token"
  token_name="webhook-service-$(date +%s)"
  run_admin admin user generate-access-token \
    --username "$GITEA_ADMIN_USER" \
    --token-name "$token_name" \
    --scopes all \
    --raw > "$TOKEN_FILE"
  chmod 600 "$TOKEN_FILE"
else
  echo "[e2e-init] reusing existing Gitea access token"
fi

GITEA_TOKEN=$(tr -d '\r\n' < "$TOKEN_FILE")
if [ -z "$GITEA_TOKEN" ]; then
  echo "[e2e-init] ERROR: Gitea token is empty" >&2
  exit 1
fi

# Создаём репозитории с правилами автомерджа заранее, чтобы сервис мог
# синхронизировать bare-зеркала при старте до приёма вебхуков.
for repo in automerge automerge-conflict automerge-panel; do
  if ! curl -fsS -o /dev/null \
    -H "Authorization: token ${GITEA_TOKEN}" \
    -H "Content-Type: application/json" \
    -X POST "http://localhost:3000/api/v1/user/repos" \
    -d "{\"name\":\"${repo}\",\"auto_init\":true,\"default_branch\":\"main\",\"private\":false}"; then
    echo "[e2e-init] repository e2e/${repo} already exists or could not be created (continuing)"
  fi
done

export GITEA_TOKEN
mkdir -p /out
envsubst '${GITEA_TOKEN}' < /template/webhook.yaml > /out/config.yaml
chmod 644 /out/config.yaml
echo "[e2e-init] webhook-service config generated"
