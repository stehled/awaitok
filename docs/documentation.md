# Documentation site

From the repository root, install the locked tooling and run the same checks as CI.

```sh
npm ci --prefix scripts/tooling --ignore-scripts
bash scripts/check-toolkit.sh
python3 -m http.server 8000 --bind 127.0.0.1 --directory dist/site
```

Open `http://127.0.0.1:8000/`. To rebuild only the HTML, run
`node scripts/tooling/site.mjs`. The generator replaces `dist/site`.
It checks internal links, heading anchors, JSON syntax and byte equality of
the whitepaper examples. JavaScript renders Mermaid diagrams from a local
bundle. Raw HTML in Markdown is disabled. Browser tests check images,
diagrams and layout at mobile and desktop widths.

The [Documentation workflow](../.github/workflows/docs.yml) builds an
artifact for pushes to main and manual runs. To opt into publication,
select GitHub Actions as the Pages source, configure the `github-pages`
environment and set repository variable `AWAITOK_PAGES` to `true`.
Only builds from main may deploy. Remove the variable to stop future
deployments. Existing published pages remain online until unpublished.
