#!/usr/bin/env bash
# Called only by the protected main-branch publish job.
set -euo pipefail
cd artifacts
for arch in amd64 arm64; do
  name="awaitok-$VERSION-linux-$arch"
  sha256sum -c "$name.tar.sha256"
  tar xf "$name.tar"
  (cd "$name" && sha256sum -c SHA256SUMS)
  jq -e --arg sha "$GITHUB_SHA" --arg platform "linux/$arch" \
    '.commit==$sha and .platform==$platform' "$name/build.json" >/dev/null
done
if [[ $RELEASE == true ]]; then
  # Treat authentication and transport errors as failures, not missing tags.
  if result=$(gh api "repos/$GITHUB_REPOSITORY/git/ref/tags/v$VERSION" 2>&1); then
    echo "Tag v$VERSION already exists" >&2; exit 1
  elif [[ $result != *"HTTP 404"* ]]; then
    echo "Cannot verify release tag" >&2; exit 1
  fi
fi
if [[ $PUBLISH == true ]]; then
  printf '%s' "$GH_TOKEN" | docker login ghcr.io -u "$GITHUB_ACTOR" --password-stdin
  if result=$(docker buildx imagetools inspect "$IMAGE:$VERSION" 2>&1); then
    echo "Image version already exists" >&2; exit 1
  elif [[ $result != *"not found"* && $result != *"manifest unknown"* ]]; then
    echo "Cannot verify image tag" >&2; exit 1
  fi
  refs=()
  for arch in amd64 arm64; do
    name="awaitok-$VERSION-linux-$arch"
    docker load -i "$name/awaitok.tar.gz"
    id=$(jq -r .image "$name/build.json")
    test "$(docker inspect --format '{{.Id}}' "awaitok:$VERSION")" = "$id"
    ref="$IMAGE:build-$GITHUB_RUN_ID-$GITHUB_RUN_ATTEMPT-$arch"
    docker tag "$id" "$ref"
    docker push "$ref"
    refs+=("$ref")
  done
  staging="$IMAGE:build-$GITHUB_RUN_ID-$GITHUB_RUN_ATTEMPT"
  docker buildx imagetools create -t "$staging" "${refs[@]}"
  digest=$(docker buildx imagetools inspect "$staging" | awk '/^Digest:/ {print $2}')
  [[ $digest =~ ^sha256:[0-9a-f]{64}$ ]]
  cosign sign --yes "$IMAGE@$digest"
  jq -s '.' awaitok-*/build.json > provenance.json
  cosign attest --yes --type custom --predicate provenance.json "$IMAGE@$digest"
  tags=(-t "$IMAGE:$VERSION")
  if [[ $VERSION == "$SHA_TAG" ]]; then
    tags+=(-t "$IMAGE:dev")
  elif [[ -n $SERIES ]]; then
    tags+=(-t "$IMAGE:$SERIES")
  fi
  if [[ $LATEST == true ]]; then tags+=(-t "$IMAGE:latest"); fi
  docker buildx imagetools create "${tags[@]}" "$IMAGE@$digest"
fi
if [[ $RELEASE == true && $PUBLISH == false ]]; then
  for archive in *.tar; do
    cosign sign-blob --yes --bundle "$archive.sigstore.json" "$archive"
  done
  gh release create "v$VERSION" ./*.tar ./*.tar.sha256 ./*.sigstore.json \
    --repo "$GITHUB_REPOSITORY" --target "$GITHUB_SHA" --generate-notes \
    --latest="$LATEST" --prerelease="$PRE"
fi
