#!/usr/bin/env bash
set -euo pipefail

# Use a fresh demo with no real provider or external webhook.
image=${1:-awaitok:ci}
container=$(docker run --rm -d --tmpfs /tmp:mode=1777,size=64m \
  -p 127.0.0.1:8081:8081 "$image" demo --container)
trap 'docker stop "$container" >/dev/null' EXIT
curl -fsS --retry 10 --retry-connrefused --retry-delay 1 http://localhost:8081/ >/dev/null
node scripts/browser/review.mjs
