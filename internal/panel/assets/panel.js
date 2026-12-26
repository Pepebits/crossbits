// The panel works without this file. It only adds comfort: local times, confirmations, the live preview and
// a summary that keeps itself up to date.
"use strict";

// ---------- the link that opens the panel ----------
const login = document.getElementById("login");
function enter() {
  if (!login || location.hash.length < 2) return;
  login.elements.code.value = location.hash.slice(1);
  history.replaceState(null, "", location.pathname);
  login.requestSubmit();
}
enter();
addEventListener("hashchange", enter); // a link opened in a tab that already shows this page

// ---------- times in the zone of the reader ----------
const format = new Intl.DateTimeFormat(document.documentElement.lang, { dateStyle: "medium", timeStyle: "short" });
function localTimes(root) {
  for (const t of root.querySelectorAll("time[datetime]")) t.textContent = format.format(new Date(t.dateTime));
}
localTimes(document);

// ---------- confirmations ----------
const dialog = document.getElementById("confirm");
let asked = null;
document.addEventListener("submit", (event) => {
  const form = event.target;
  if (!form.dataset.confirm || form === asked) return;
  event.preventDefault();
  document.getElementById("confirm-text").textContent = form.dataset.confirm;
  document.getElementById("confirm-yes").textContent = form.dataset.yes;
  asked = form;
  dialog.returnValue = "";
  dialog.showModal();
});
dialog.addEventListener("close", () => {
  const form = asked;
  if (dialog.returnValue === "yes") form.requestSubmit();
  asked = null;
});

// ---------- the preview, while somebody writes ----------
const recipe = document.getElementById("recipe");
if (recipe) {
  let timer = 0;
  let running = null;
  recipe.addEventListener("input", () => {
    clearTimeout(timer);
    timer = setTimeout(async () => {
      running?.abort();
      running = new AbortController();
      try {
        const answer = await fetch(recipe.dataset.preview, { method: "POST", body: new URLSearchParams(new FormData(recipe)), signal: running.signal });
        if (answer.ok && !answer.redirected) document.getElementById("preview").innerHTML = await answer.text();
      } catch (error) {
        if (error.name !== "AbortError") console.warn(error);
      }
    }, 300);
  });
}

// ---------- the summary keeps itself up to date ----------
const live = document.getElementById("live");
if (live) {
  setInterval(async () => {
    // Never under the hands of somebody: not while a button there has the focus or a question is open.
    if (document.hidden || dialog.open || live.contains(document.activeElement)) return;
    try {
      const answer = await fetch("/");
      if (!answer.ok || answer.redirected) return;
      const next = new DOMParser().parseFromString(await answer.text(), "text/html").getElementById("live");
      if (!next || dialog.open || live.contains(document.activeElement)) return;
      localTimes(next);
      if (next.innerHTML !== live.innerHTML) live.replaceChildren(...next.childNodes);
    } catch {
      // The tunnel may be closed. The next round tries again.
    }
  }, 10000);
}
