"use strict";

// Only enhance server-rendered controls. Never interpret payload or schema text as HTML.
for (const source of document.querySelectorAll("[data-copy], pre:not(.diff pre)")) {
  if (!navigator.clipboard) break;
  const button = document.createElement("button");
  button.type = "button";
  button.className = "copy secondary";
  button.textContent = "Copy";
  button.addEventListener("click", async () => {
    try {
      await navigator.clipboard.writeText(source.textContent);
      button.textContent = "Copied";
    } catch {
      button.textContent = "Copy failed";
    }
    setTimeout(() => { button.textContent = "Copy"; }, 2000);
  });
  source.after(button);
}

const times = document.querySelectorAll("time[data-countdown]");
for (const time of times) {
  time.title = time.textContent;
  // List entries are links. The detail page provides the exact time on touch devices.
  if (!time.closest("a")) {
    const details = document.createElement("details");
    const summary = document.createElement("summary");
    time.replaceWith(details);
    summary.append(time);
    details.append(summary, document.createTextNode(time.title));
  }
}

function updateTimes() {
  for (const time of times) {
    const delta = Date.parse(time.dateTime) - Date.now();
    if (!Number.isFinite(delta)) continue;
    const retry = time.dataset.countdown === "Retry";
    const mins = Math.ceil(delta / 60000);
    const duration = delta < 60000 ? "<1 min" :
      mins < 60 ? mins + " min" : Math.floor(mins / 60) + " h" + (mins % 60 ? " " + mins % 60 + " min" : "");
    time.textContent = delta <= 0 ? (retry ? "Retry due" : "Expired") :
      (retry ? "Retry in " : "Expires in ") + duration;
    if (!retry) time.dataset.urgency = delta < 300000 ? "high" : delta < 1800000 ? "soon" : "normal";
  }
}
if (times.length) {
  updateTimes();
  setInterval(updateTimes, 10000);
}

for (const menu of document.querySelectorAll("details.menu")) {
  document.addEventListener("click", event => {
    if (!menu.contains(event.target)) menu.open = false;
  });
  menu.addEventListener("keydown", event => {
    if (event.key !== "Escape" || !menu.open) return;
    menu.open = false;
    menu.querySelector("summary").focus();
  });
}

// Deliberately omit decision shortcuts. Alt+Shift+1/2 only navigate.
document.addEventListener("keydown", event => {
  if (!event.altKey || !event.shiftKey || event.ctrlKey || event.metaKey ||
      event.target.closest("input,textarea,select") || document.querySelector(".editing,dialog[open]")) return;
  const link = document.querySelectorAll("header nav a")[["Digit1", "Digit2"].indexOf(event.code)];
  if (link) {
    event.preventDefault();
    link.click();
  }
});

const inbox = document.querySelector("[data-inbox]");
if (inbox) {
  const status = document.createElement("span");
  status.className = "sync";
  status.setAttribute("role", "status");
  inbox.querySelector("h1").append(status);
  const idle = () => !document.hidden && document.activeElement === document.body &&
    !inbox.querySelector("details[open]") && window.scrollY === 0;
  async function check() {
    try {
      if (!idle()) return;
      const response = await fetch(location.href, {
        method: "HEAD", cache: "no-store", mode: "same-origin", redirect: "error",
        signal: AbortSignal.timeout(10000)
      });
      const version = response.headers.get("AwaitOK-Inbox-Version");
      if (!response.ok || !version) throw new Error();
      status.textContent = "";
      if (idle() && version !== inbox.dataset.inbox) location.reload();
    } catch {
      status.textContent = "Refresh paused";
    } finally {
      setTimeout(check, 10000);
    }
  }
  setTimeout(check, 10000);
}

// Draw only the edges. Links and their dependency labels work without JS.
for (const graph of document.querySelectorAll(".graph")) {
  const edges = graph.querySelector("svg g");
  const nodes = new Map(Array.from(graph.querySelectorAll("[data-step]"), node => [node.dataset.step, node]));
  const children = new Map();
  for (const node of nodes.values()) {
    for (const parent of node.dataset.parents.split(" ").filter(Boolean)) {
      children.set(parent, (children.get(parent) || 0) + 1);
    }
  }
  function draw() {
    const origin = graph.getBoundingClientRect();
    const rects = new Map();
    for (const [name, node] of nodes) {
      const r = node.getBoundingClientRect();
      const left = r.left - origin.left, top = r.top - origin.top;
      rects.set(name, { top, bottom: top + r.height, x: left + r.width / 2 });
    }
    const paths = [];
    function line(d, arrow = false) {
      const path = document.createElementNS("http://www.w3.org/2000/svg", "path");
      path.setAttribute("d", d);
      if (arrow) path.classList.add("arrowheads");
      paths.push(path);
    }
    for (const [name, node] of nodes) {
      if (!node.dataset.parents) continue;
      const target = rects.get(name);
      const parents = node.dataset.parents.split(" ");
      const end = target.top - 13;
      for (const parent of parents) {
        const source = rects.get(parent);
        const start = `M${source.x},${source.bottom}`;
        if (nodes.get(parent).parentElement.nextElementSibling !== node.parentElement) {
          // Bypass intermediate rows in the left gutter.
          line(`${start} V${source.bottom + 14} H8 V${target.top - 20} H${target.x} V${end}`);
        } else if (source.x === target.x) {
          line(`${start} V${end}`);
        } else {
          const mid = (source.bottom + target.top) / 2;
          const dx = Math.sign(target.x - source.x) * Math.min(7, Math.abs(target.x - source.x) / 2);
          const exit = children.get(parent) > 1
            ? `V${mid}`
            : `V${mid - 7} Q${source.x},${mid} ${source.x + dx},${mid}`;
          const turn = parents.length > 1
            ? `H${target.x}`
            : `H${target.x - dx} Q${target.x},${mid} ${target.x},${mid + 7}`;
          line(`${start} ${exit} ${turn} V${end}`);
        }
      }
      // A join has one arrowhead regardless of how many branches feed it.
      line(`M${target.x},${end} V${target.top - 4}`, true);
    }
    edges.replaceChildren(...paths);
  }
  const observer = new ResizeObserver(draw);
  graph.dataset.drawn = "";
  observer.observe(graph);
  for (const node of nodes.values()) observer.observe(node);
}

// Variable references are DOM nodes, never tokens parsed out of user text.
for (const preview of document.querySelectorAll(".variable-preview")) {
  const sources = preview.nextElementSibling;
  const original = Array.from(sources.childNodes);
  preview.addEventListener("click", event => {
    const chip = event.target.closest(".variable");
    if (chip) sources.textContent = chip.title;
  });
  preview.addEventListener("focusout", () => { sources.replaceChildren(...original); });
}

for (const template of document.querySelectorAll("template[data-variable-editor]")) {
  const form = template.closest("form");
  const path = template.dataset.variableEditor;
  const fallback = Array.from(form.querySelectorAll("[data-fallback]")).find(el => el.dataset.fallback === path)
    || form.elements.namedItem("edit:" + path)?.closest("label");
  if (!fallback) continue;
  const field = template.content.firstElementChild.cloneNode(true);
  const input = field.querySelector(".variable-input");
  const picker = field.querySelector("select");
  const value = field.querySelector("input");
  const info = field.querySelector(".variable-info");
  const move = info.querySelector("[data-move]");
  const remove = info.querySelector("[data-remove]");
  const controls = fallback.querySelectorAll("textarea, input, select");
  let caret, selected, moving = false;
  function serialize() {
    const parts = [];
    function text(s) {
      if (!s) return;
      if (typeof parts.at(-1) === "string") parts[parts.length - 1] += s;
      else parts.push(s);
    }
    function visit(node) {
      if (node.nodeType === Node.TEXT_NODE) text(node.data);
      else if (node.matches(".variable")) parts.push({ step: node.dataset.source, path: node.dataset.path });
      else if (node.tagName === "BR") text("\n");
      else {
        if (node.matches("div,p") && node.previousSibling) text("\n");
        node.childNodes.forEach(visit);
      }
    }
    if (!(input.childNodes.length === 1 && input.firstChild.nodeName === "BR")) input.childNodes.forEach(visit);
    return JSON.stringify(parts.length ? parts : [""]);
  }
  const original = serialize();
  function sync() {
    value.value = serialize();
    value.disabled = value.value === original;
    for (const control of controls) control.disabled = !value.disabled;
  }
  function remember() {
    const sel = getSelection();
    if (sel.rangeCount && input.contains(sel.getRangeAt(0).commonAncestorContainer)) {
      caret = sel.getRangeAt(0).cloneRange();
    }
  }
  function insert(node) {
    input.focus();
    if (!caret || !input.contains(caret.commonAncestorContainer)) {
      caret = document.createRange();
      caret.selectNodeContents(input);
      caret.collapse(false);
    }
    caret.deleteContents();
    caret.insertNode(node);
    caret.setStartAfter(node);
    caret.collapse(true);
    getSelection().removeAllRanges();
    getSelection().addRange(caret);
    sync();
  }
  function select(chip) {
    selected?.removeAttribute("aria-pressed");
    selected = chip;
    moving = false;
    info.hidden = !chip;
    if (chip) {
      chip.setAttribute("aria-pressed", "true");
      info.querySelector("span").textContent = chip.title;
      move.textContent = "Move";
      remove.hidden = false;
    }
  }
  input.addEventListener("input", () => { select(null); remember(); sync(); });
  input.addEventListener("keyup", remember);
  input.addEventListener("pointerup", remember);
  input.addEventListener("focusout", remember);
  input.addEventListener("click", event => {
    const chip = event.target.closest(".variable");
    if (chip) { select(chip); return; }
    remember();
    if (moving) insert(selected);
    select(null);
  });
  move.addEventListener("click", () => {
    if (moving) { select(null); return; }
    moving = true;
    move.textContent = "Cancel";
    remove.hidden = true;
    info.querySelector("span").textContent = "Click where you want to place " + selected.textContent + ".";
  });
  remove.addEventListener("click", () => {
    selected.remove();
    select(null);
    input.focus();
    sync();
  });
  picker.addEventListener("change", () => {
    const option = picker.selectedOptions[0];
    if (!option.value) return;
    const chip = document.createElement("button");
    chip.type = "button";
    chip.className = "variable";
    chip.contentEditable = "false";
    chip.textContent = option.value;
    chip.title = option.title;
    chip.dataset.source = option.dataset.source;
    chip.dataset.path = option.dataset.path;
    select(null);
    insert(chip);
    picker.selectedIndex = 0;
  });
  // External clipboard or drag data cannot create a reference.
  input.addEventListener("paste", event => {
    event.preventDefault();
    remember();
    insert(document.createTextNode(event.clipboardData.getData("text/plain")));
  });
  input.addEventListener("drop", event => event.preventDefault());
  input.addEventListener("beforeinput", event => {
    if (event.inputType.startsWith("format")) event.preventDefault();
    if (event.inputType === "insertParagraph" || event.inputType === "insertLineBreak") {
      event.preventDefault();
      remember();
      insert(document.createTextNode("\n"));
    }
  });
  form.addEventListener("submit", sync);
  template.before(field);
  fallback.hidden = true;
}
