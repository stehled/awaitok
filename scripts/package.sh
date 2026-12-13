#!/usr/bin/env bash
set -euo pipefail
name="awaitok-$VERSION-linux-$ARCH"
bundle="dist/$name"
mkdir -p dist
mkdir "$bundle"
mkdir -p "$bundle/docs/assets"
cp docs/assets/flow.svg "$bundle/docs/assets/"
docker save "awaitok:$VERSION" | gzip -n > "$bundle/awaitok.tar.gz"
sed '/^    build:/,/^        VERSION:/d' compose.yaml > "$bundle/compose.yaml"
printf 'AWAITOK_IMAGE=awaitok:%s\nAWAITOK_HOME=.\n' "$VERSION" > "$bundle/.env.example"
cp LICENSE QUICKSTART.md "$bundle/"
cp "$SBOM" "$bundle/sbom.spdx.json"
jq -n --arg commit "$GITHUB_SHA" --arg version "$VERSION" --arg platform "linux/$ARCH" \
  --arg run "$GITHUB_SERVER_URL/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID" \
  --arg image "$(docker image inspect "awaitok:$VERSION" --format '{{.Id}}')" \
  '{commit:$commit,version:$version,platform:$platform,run:$run,image:$image}' > "$bundle/build.json"
(cd "$bundle" && sha256sum docs/assets/flow.svg .env.example awaitok.tar.gz compose.yaml LICENSE QUICKSTART.md sbom.spdx.json build.json > SHA256SUMS)
tar -C dist -cf "dist/$name.tar" "$name"
(cd dist && sha256sum "$name.tar" > "$name.tar.sha256")
