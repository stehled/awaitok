import fs from "node:fs";
import path from "node:path";
import { execFileSync } from "node:child_process";
import MarkdownIt from "markdown-it";

const md = new MarkdownIt({ html: false });
const base = "https://github.com/stehled/awaitok/";
const dir = "dist/site";
const docs = new Map();
const esc = md.utils.escapeHtml;
const read = file => fs.readFileSync(file, "utf8");
const slug = title => title.toLowerCase().replace(/[^\p{L}\p{N}_ -]/gu, "").replaceAll(" ", "-");
const files = execFileSync("git", ["ls-files", "-co", "--exclude-standard", "-z", "*.md"])
  .toString().split("\0").filter(Boolean);
let links = 0, json = 0;
for (const file of files) {
  const tokens = md.parse(read(file), {});
  const anchors = new Set(), sections = [];
  let title = file;
  for (const [i, token] of tokens.entries()) {
    if (token.type === "heading_open") {
      const label = tokens[i + 1].children.map(t => t.content).join("");
      const root = slug(label);
      let id = root, n = 0;
      while (anchors.has(id)) id = root + "-" + (++n);
      anchors.add(id);
      token.attrSet("id", id);
      if (token.tag === "h1") title = label;
      if (token.tag === "h2") sections.push({ id, label });
    }
    if (token.type === "fence" && token.info.trim() === "json") {
      try { JSON.parse(token.content); json++; }
      catch { throw Error(file + " invalid JSON at line " + (token.map[0] + 1)); }
    }
  }
  const output = file === "docs/README.md" ? "index.html" :
    /^(docs\/[^/]+|QUICKSTART|GLOSSARY|README|examples\/README)\.md$/.test(file)
      ? file.replace(/\.md$/, ".html").replaceAll("/", "-") : null;
  docs.set(file, { tokens, title, sections, anchors, output });
}
for (const [file, doc] of docs) {
  for (const token of doc.tokens.flatMap(t => t.children || [])) {
    const attr = token.type === "image" ? "src" : "href";
    const original = token.attrGet(attr);
    if (!original) continue;
    const url = original.replace(/^https:\/\/github\.com\/stehled\/awaitok\/(?:blob|tree)\/main\//, "");
    if (/^\w+:/.test(url)) continue;
    const [name, hash] = decodeURIComponent(url).split("#");
    const dest = name ? path.join(url === original ? path.dirname(file) : ".", name) : file;
    if (dest.startsWith("../") || !fs.existsSync(dest) ||
        (hash && dest.endsWith(".md") && !docs.get(dest)?.anchors.has(hash)))
      throw Error(file + " broken reference " + original);
    links++;
    const local = docs.get(dest)?.output;
    const external = base + (fs.statSync(dest).isDirectory() ? "tree" : "blob") + "/main/" + dest;
    token.attrSet(attr, (local || (dest.startsWith("docs/assets/") ? dest.slice(5) : external)) +
      (hash ? "#" + hash : ""));
  }
}
const paper = docs.get("docs/whitepaper.md").tokens;
for (const file of ["examples/config/note.create.json", "examples/publisher/.well-known/awaitok.json"]) {
  if (!paper.some(t => t.type === "fence" && t.content === read(file))) throw Error("Whitepaper differs from " + file);
}
const fence = md.renderer.rules.fence;
md.renderer.rules.fence = (tokens, i, ...rest) => tokens[i].info.trim() === "mermaid"
  ? '<div class="diagram"><pre class="mermaid">' + esc(tokens[i].content) + '</pre></div>'
  : fence(tokens, i, ...rest);
fs.rmSync(dir, { recursive: true, force: true });
fs.mkdirSync(dir, { recursive: true });
fs.cpSync("docs/assets", dir + "/assets", { recursive: true });
fs.copyFileSync("scripts/tooling/node_modules/mermaid/dist/mermaid.min.js", dir + "/mermaid.min.js");
fs.copyFileSync("scripts/tooling/node_modules/mermaid/LICENSE", dir + "/mermaid-LICENSE.txt");
fs.copyFileSync("scripts/tooling/site.css", dir + "/site.css");
const guides = [...docs.values()].filter(d => d.output);
for (const doc of guides) {
  const nav = guides.map(g => `<a href="${g.output}" ${g === doc ? 'aria-current="page"' : ""}>${esc(g.title)}</a>`).join("");
  const toc = doc.sections.map(s => `<a href="#${s.id}">${esc(s.label)}</a>`).join("");
  const content = md.renderer.render(doc.tokens, md.options, {});
  fs.writeFileSync(dir + "/" + doc.output, `<!doctype html>
<html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>${esc(doc.title)} · AwaitOK</title><link rel="stylesheet" href="site.css">
<header><a href="index.html">AwaitOK <span>Documentation</span></a><a href="${base}">GitHub ↗</a></header>
<div class="shell"><nav><details open><summary>Guides</summary>${nav}</details></nav>
<main>${content}</main><aside>${toc ? "<strong>On this page</strong>" + toc : ""}</aside></div>
<script>const small=matchMedia("(max-width: 800px)");
function layout(){document.querySelector("nav details").open=!small.matches}
layout();small.addEventListener("change",layout);</script>
${content.includes('class="mermaid"') ? '<script src="mermaid.min.js"></script><script>mermaid.initialize({securityLevel:"strict",startOnLoad:true});</script>' : ""}
</html>`);
}
console.log(guides.length, "pages,", links, "links,", json, "JSON blocks");
