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

// Deliberately omit decision shortcuts. Alt+Shift+1/2/3 only navigate.
document.addEventListener("keydown", event => {
  if (!event.altKey || !event.shiftKey || event.ctrlKey || event.metaKey ||
      event.target.closest("input,textarea,select") || document.querySelector(".editing[open],dialog[open]")) return;
  const link = document.querySelectorAll("header nav a")[["Digit1", "Digit2", "Digit3"].indexOf(event.code)];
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
      const version = response.headers.get("X-Inbox-Version");
      if (!response.ok || !version) throw new Error();
      status.textContent = "";
      if (idle() && version !== inbox.dataset.inbox) location.reload();
    } catch {
      status.textContent = "Refresh paused";
    } finally {
      setTimeout(check, 30000);
    }
  }
  setTimeout(check, 30000);
}
