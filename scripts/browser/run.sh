#!/usr/bin/env bash
set -euo pipefail

# Use a fresh demo with no real provider or external webhook.
image=${1:-awaitok:ci}
container=$(docker run --rm -d --tmpfs /tmp:mode=1777,size=64m \
  -p 127.0.0.1:8081:8081 "$image" demo --container)
trap 'docker stop "$container" >/dev/null 2>&1 || true' EXIT

# Docker can accept and reset a connection before the demo starts listening.
# Retry only this read-only startup probe, never the browser test itself.
if ! curl -fsS --retry 10 --retry-all-errors --retry-delay 1 --max-time 3 --retry-max-time 15 \
  http://localhost:8081/ >/dev/null; then
  docker logs --tail 50 "$container" >&2 || true
  exit 1
fi

node scripts/browser/review.mjs
