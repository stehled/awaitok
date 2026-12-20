# Review UI

Both production and demo create a renderer when the review handler starts.
Go embeds the templates and static files. The running binary needs no UI
directory, JavaScript runtime or external asset host.

- `templates/layouts/base.html` supplies the HTML shell and stylesheet links.
- `templates/pages/` contains the six screens. Use a unique `page.*` name.
- `templates/components/` holds reusable `component.*` templates.
- `assets/css/` contains variables, base rules, components and review styles.
- `models.go` defines the data exposed to templates. `fields.go` builds the
  nested payload display from the pinned schema and stored values.

The proposal handlers own authentication, permissions, CSRF, transactions
and validation. Keep untrusted values in normal html/template expressions.
Pass only the data required by a screen. Render into a buffer before writing
to the client so a failed template cannot return a partial approval form.

Use `{{asset "css/base.css"}}` for asset URLs. Only approved public files
belong under assets. CSS is served on the UI listener at a URL containing
its SHA-256 digest. The review gateway must forward /assets/ and supply
the same UI authentication as for HTML pages. HTML is never cached. A proxy
may cache the static bytes for one year. Templates have no HTTP route.

After adding a new asset type or template directory, check embed.go, .dockerignore
and the ParseFS patterns. Rebuild the binary after edits. Run
`go test ./internal/webui ./cmd/awaitok` and `bash scripts/smoke-image.sh awaitok:local`
after building the image with `docker compose build awaitok`.
