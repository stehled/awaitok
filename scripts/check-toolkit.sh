#!/usr/bin/env bash
set -euo pipefail
mkdir -p dist/toolkit
go build -o dist/toolkit/awaitok ./cmd/awaitok
cli=dist/toolkit/awaitok
for kind in deployment contract notification manifest rule-test; do
  "$cli" schema "$kind" | cmp - "pkg/schema/$kind-v1.json"
done
for config in accounts files results; do
  "$cli" validate "examples/config/$config.json"
done
"$cli" validate examples/workflow/deployment.json
"$cli" test-rules --config examples/config/accounts.json examples/rules
"$cli" evaluate --config examples/config/accounts.json --type note.create --role operator --payload examples/local/note.json
cmp internal/catalog/example/note.create.json examples/config/note.create.json
cmp examples/config/note.create.json examples/publisher/.well-known/awaitok/v1/note.create.json
scripts/tooling/node_modules/.bin/tsc --target es2022 --module commonjs --strict \
  --typeRoots scripts/tooling/node_modules/@types --types node --outDir dist/toolkit pkg/typescript/awaitok.ts
python3 scripts/tooling/check-sdk.py
node scripts/tooling/site.mjs
