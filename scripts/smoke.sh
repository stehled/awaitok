#!/bin/sh
# Exercise the release CLI outside the source tree, with no inherited settings.
set -eu
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
make binary OUT="$dir/awaitok" VERSION=smoke
cd "$dir"
run() { env -i ./awaitok "$@"; }
test "$(run version)" = 'awaitok smoke'
run init
test "$(run validate)" = propose_note_create
printf '%s\n' '{"title":"Smoke","content":"Local only"}' > note.json
run evaluate --role operator --type note.create --payload note.json
run keygen secret public
run export-public secret > exported
cmp public exported
