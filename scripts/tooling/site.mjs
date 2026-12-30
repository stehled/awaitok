// From the repository root, run npm ci --prefix scripts/tooling --ignore-scripts
// then node scripts/tooling/site.mjs to rebuild dist/site. Preview with
// python3 -m http.server 8000 --bind 127.0.0.1 --directory dist/site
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
// Navigation order and short labels are independent of paths and Markdown titles.
const groups = {
  "Get started": {
    "docs/README.md": "Documentation home",
    "README.md": "What is AwaitOK?",
    "docs/demo.md": "Try the demo",
    "QUICKSTART.md": "Quick setup",
    "docs/docker.md": "Docker and Compose",
  },
  "Configure approvals": {
    "docs/configuration.md": "Actions and contracts",
    "docs/connections.md": "Accounts and permissions",
    "docs/presets.md": "Signatures and fixed values",
    "docs/rules.md": "Approval rules",
    "docs/workflows.md": "Workflows and checkpoints",
    "docs/attachments.md": "File attachments",
    "examples/README.md": "Configuration examples",
  },
  "Integrations": {
    "docs/publishing-webhooks.md": "Set up a webhook",
    "docs/writing-executors.md": "Build an executor",
    "docs/executor-sdks.md": "Executor SDKs",
    "docs/webhook.md": "Webhook protocol",
    "docs/notifications.md": "Notifications and Discord",
  },
  "Deployment and operations": {
    "docs/production.md": "Production checklist",
    "docs/gateway.md": "JWT gateway",
    "docs/operations.md": "Operate AwaitOK",
    "docs/backup.md": "Backup and recovery",
    "docs/operator-cli.md": "Operator CLI",
  },
  "Reference": {
    "docs/whitepaper.md": "Technical whitepaper",
    "GLOSSARY.md": "Glossary",
  },
};
const guides = new Set();
for (const entries of Object.values(groups)) {
  for (const [file, label] of Object.entries(entries)) {
    const guide = docs.get(file);
    if (!guide?.output || guides.has(guide)) throw Error("Invalid navigation entry " + file);
    guide.label = label;
    guides.add(guide);
  }
}
for (const [file, doc] of docs) {
  if (doc.output && !guides.has(doc)) throw Error("Choose a guide group for " + file);
}
for (const doc of guides) {
  const nav = Object.entries(groups).map(([name, entries]) => {
    const links = Object.keys(entries).map(file => {
      const guide = docs.get(file);
      return `<a href="${guide.output}"${guide === doc ? ' aria-current="page"' : ""}>${esc(guide.label)}</a>`;
    });
    return `<details open class="group"><summary>${esc(name)}</summary>${links.join("")}</details>`;
  }).join("");
  const toc = doc.sections.map(s => `<a href="#${s.id}">${esc(s.label)}</a>`).join("");
  const content = md.renderer.render(doc.tokens, md.options, {});
  fs.writeFileSync(dir + "/" + doc.output, `<!doctype html>
<html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>${esc(doc.label)} · AwaitOK</title><link rel="stylesheet" href="site.css">
<header><a href="index.html">AwaitOK <span>Documentation</span></a><a href="${base}">GitHub ↗</a></header>
<div class="shell"><nav aria-label="Guides"><details open><summary>Guides</summary>${nav}</details></nav>
<main>${content}</main><aside>${toc ? "<strong>On this page</strong>" + toc : ""}</aside></div>
<script>const small=matchMedia("(max-width: 800px)");
function layout(){
  const nav=document.querySelector("nav");
  nav.querySelector("details").open=!small.matches;
  for(const group of nav.querySelectorAll(".group")){
    group.open=!small.matches || !!group.querySelector("[aria-current]");
  }
  if(!small.matches){
    const active=nav.querySelector("[aria-current]");
    if(active.offsetTop+active.offsetHeight>nav.clientHeight)
      nav.scrollTop=active.offsetTop-nav.clientHeight/2;
  }
}
layout();small.addEventListener("change",layout);</script>
${content.includes('class="mermaid"') ? '<script src="mermaid.min.js"></script><script>mermaid.initialize({securityLevel:"strict",startOnLoad:true});</script>' : ""}
</html>`);
}
console.log(guides.size, "pages,", links, "links,", json, "JSON blocks");
