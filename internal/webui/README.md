# Review UI

Both production and demo create a renderer when the review handler starts.
Go embeds the templates and static files. The running binary needs no UI
directory, Node.js or external asset host. The server renders every page.
Without browser scripting the forms, filters, pagination, UTC timestamps
and approval flow still work.

- `templates/layouts/base.html` supplies the HTML shell and stylesheet links.
- `templates/pages/` contains the screens. Use a unique `page.*` name.
- `templates/components/` holds reusable `component.*` templates.
- `assets/css/` contains variables, base rules, components and review styles.
- `models.go` defines the data exposed to templates. `fields.go` builds the
  nested payload display from the pinned schema and stored values and applies
  the configured [field order](../../docs/configuration.md#order-displayed-fields).

The edit link opens a separate server-rendered view. The editor and
decision form never appear together. Save creates a new revision. Discard
loads the stored revision. Neither operation approves the proposal.
Field types describe stored JSON values. A schema title appears alongside
the underlying key when they differ.

The proposal handlers own authentication, permissions, CSRF, transactions
and validation. Keep untrusted values in normal html/template expressions.
The only markup shown is an operator's [HTML preset](../../docs/presets.md#html-and-images),
served separately with a sandbox policy and embedded in a sandboxed frame.
Pass only the data required by a screen. Render into a buffer before writing
to the client so a failed template cannot return a partial approval form.

Use `{{asset "css/base.css"}}` for asset URLs. Only approved public files
belong under assets. Each CSS, JS, SVG and PNG file is served on the UI listener at a URL containing
its SHA-256 digest. The review gateway must forward /assets/ and supply
the same UI authentication as for HTML pages. HTML is never cached. A proxy
may cache the static bytes for one year. Templates have no HTTP route.

After adding a new asset type or template directory, check embed.go, .dockerignore
and the ParseFS patterns. Rebuild the binary after edits. Run
`go test ./internal/webui ./cmd/awaitok` and `bash scripts/smoke-image.sh awaitok:local`
after building the image with
`docker compose -f compose.yaml -f compose.build.yaml build awaitok`.

## Browser behavior and untrusted data

`favicon.svg` is the tab icon and `app.svg` the full-bleed source for maskable
and iOS icons. After editing either, regenerate the PNG files with
`node scripts/browser/icons.mjs`.

The manifest supports launching the online UI from a home screen. There is
no service worker or offline approval queue. Alt+Shift+1 and 2 open
Inbox and History outside editors and confirmations. The visible
inbox checks for updates every 10 seconds when idle at the top of the list.
The gateway should allow authenticated HEAD requests to the inbox.

Keep schema strings, request values, identities and validation messages in
ordinary Go strings. Never convert them to trusted HTML, JS, CSS or URL types.
Keep browser updates limited to text nodes and fixed DOM elements. The script
hash is computed from the embedded bytes at startup for CSP and Subresource
Integrity. Do not rewrite or minify assets at the proxy. The same-origin
referrer policy preserves the Origin check on browser form submissions.

## Local checks

Run from the repository root with Go, Node.js, npm and Docker available.
The browser test uses a disposable demo on localhost port 8081. The fixture
directory contains synthetic test responses only.

```sh
export AWAITOK_BROWSER_FIXTURES="$(mktemp -d)"
go test -count=1 -run '^TestReviewUntrustedSchemaAndEdits$' ./cmd/awaitok
npm ci --prefix scripts/browser --ignore-scripts
scripts/browser/node_modules/.bin/playwright install chromium
docker build -t awaitok:ci .
bash scripts/browser/run.sh
```

Use `go test ./internal/proposal -run '^$' -bench BenchmarkReview100K -benchmem`
to compare list reads on a temporary SQLite database with 10,000 pending
and 90,000 delivered actions. The benchmark includes HTTP rendering and
excludes fixture setup.
