#!/usr/bin/env bash
set -euo pipefail
export AWAITOK_IMAGE=${1:-awaitok:local}
export COMPOSE_PROJECT_NAME="awaitok-smoke-$$"
AWAITOK_UID=$(id -u)
AWAITOK_GID=$(id -g)
AWAITOK_HOME=$(mktemp -d)
export AWAITOK_UID AWAITOK_GID AWAITOK_HOME
trap 'docker compose --profile demo down -v; rm -rf "$AWAITOK_HOME"' EXIT
docker compose config -q
docker run --rm --network none "$AWAITOK_IMAGE" version
for name in deployment contract notification; do
  docker run --rm --network none "$AWAITOK_IMAGE" schema "$name" | cmp - "pkg/schema/$name-v1.json"
done
docker compose run --rm setup
docker compose run --rm setup
docker compose run --rm awaitok validate /install/config/deployment.json
docker compose run --rm awaitok doctor --json /install/config/deployment.json
docker compose up --wait --wait-timeout 60 --no-build awaitok
docker compose exec -T awaitok /awaitok healthcheck
docker compose exec -T awaitok /awaitok backup --output /backups/check.db
test -s "$AWAITOK_HOME/backups/check.db"
docker compose down -v
demo="$COMPOSE_PROJECT_NAME-demo"
docker compose run --name "$demo" -d -p 127.0.0.1::8081 demo
trap 'docker rm -fv "$demo"; docker compose --profile demo down -v; rm -rf "$AWAITOK_HOME"' EXIT
base="http://$(docker port "$demo" 8081/tcp)"
request() { curl --retry 4 --retry-connrefused --retry-delay 1 -fsS -H 'Host: localhost:8081' "$@"; }
request --retry-all-errors "$base/" | grep 'Create sample proposal'
request -X POST -H 'Origin: http://localhost:8081' "$base/demo/sample"
request "$base/" > "$AWAITOK_HOME/inbox"
styles=$(grep -oE '/assets/[0-9a-f]{64}/css/[a-z]+\.css' "$AWAITOK_HOME/inbox")
test "$(printf '%s\n' "$styles" | wc -l)" -eq 4
while read -r stylesheet; do
  request "$base$stylesheet" > "$AWAITOK_HOME/style.css"
  test -s "$AWAITOK_HOME/style.css"
done <<< "$styles"
test "$(grep -oE '/actions/[0-9a-f-]+' "$AWAITOK_HOME/inbox" | wc -l)" -eq 2
action=$(grep -oE '/actions/[0-9a-f-]+' "$AWAITOK_HOME/inbox" | sed -n '1p')
request "$base$action" > "$AWAITOK_HOME/form"
field() {
  awk -F '"' -v key="$1" '$4 == key { print $6; exit }' "$AWAITOK_HOME/form"

}
request -H 'Origin: http://localhost:8081' -d decision=approve \
  --data-urlencode "hash=$(field hash)" --data-urlencode "revision=$(field revision)" \
  --data-urlencode "csrf=$(field csrf)" "$base$action/decision"
for i in {1..15}; do
  request "$base/history" > "$AWAITOK_HOME/history"
  if grep -qi rejected "$AWAITOK_HOME/history"; then
    if request "$base/history/${action##*/}" | grep -qi delivered; then exit 0; fi
  fi
  sleep 1
done
docker logs "$demo"
cat "$AWAITOK_HOME/history"
exit 1
