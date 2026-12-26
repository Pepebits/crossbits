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
const live = document.getElementById("live");
let shown = live?.innerHTML; // as the server sent it, before the times change
const format = new Intl.DateTimeFormat(document.documentElement.lang, { dateStyle: "medium", timeStyle: "short" });
const relative = new Intl.RelativeTimeFormat(document.documentElement.lang, { numeric: "auto" });
function localTimes(root) {
  for (const t of root.querySelectorAll("time[datetime]")) {
    const date = new Date(t.dateTime);
    const minutes = Math.max(0, Math.round((date - Date.now()) / 60000));
    const words = "relative" in t.dataset ? `${minutes < 90 ? relative.format(minutes, "minute") : relative.format(Math.round(minutes / 60), "hour")} · ` : "";
    t.textContent = words + format.format(date);
  }
}
localTimes(document);
setInterval(() => localTimes(document), 30000);

// ---------- what a screen reader says without moving the focus ----------
const words = document.body.dataset;
const announcer = document.getElementById("announce");
function announce(message) {
  announcer.textContent = "";
  setTimeout(() => (announcer.textContent = message), 50);
}

// ---------- confirmations ----------
const dialog = document.getElementById("confirm");
let asked = null;
document.addEventListener("submit", (event) => {
  const form = event.target;
  const button = event.submitter;
  const from = button?.dataset.confirm ? button : form; // the question is of the form, or only of one of its buttons
  if (!from.dataset.confirm || form.elements.confirmed) return;
  event.preventDefault();
  document.getElementById("confirm-text").textContent = from.dataset.confirm;
  const yes = document.getElementById("confirm-yes");
  yes.textContent = from.dataset.yes;
  yes.className = "danger" in from.dataset ? "button danger" : "button primary";
  asked = { form, button };
  dialog.returnValue = "";
  dialog.showModal();
});
dialog.addEventListener("close", () => {
  const { form, button } = asked;
  asked = null;
  if (dialog.returnValue !== "yes") return;
  const said = document.createElement("input"); // the server asks again without it
  said.type = "hidden";
  said.name = "confirmed";
  said.value = "yes";
  form.append(said);
  form.requestSubmit(button);
});

// ---------- nobody leaves without saving by mistake ----------
const unsaved = new Set(document.querySelectorAll('form[data-guard="changed"]')); // it came back with an error
document.addEventListener("input", (event) => {
  const form = event.target.form;
  if (form && "guard" in form.dataset) unsaved.add(form);
});
const once = document.getElementById("once"); // a secret that is not shown again
if (once) {
  unsaved.add(once);
  once.addEventListener("copy", () => unsaved.delete(once));
  once.querySelector("[data-seen]").addEventListener("click", () => unsaved.delete(once));
}
addEventListener("beforeunload", (event) => {
  if (!unsaved.size) return;
  event.preventDefault();
  setTimeout(ready); // it only runs if somebody stays, and then every button has to work again
});

// ---------- a form is sent once, and says that it is working ----------
function ready() {
  for (const form of document.querySelectorAll("form[data-sent]")) {
    delete form.dataset.sent;
    form.querySelector("[name=confirmed]")?.remove();
  }
  for (const button of document.querySelectorAll("[data-label]")) {
    button.innerHTML = button.dataset.label;
    button.removeAttribute("aria-disabled");
    delete button.dataset.label;
  }
}
document.addEventListener("submit", (event) => {
  const form = event.target;
  if (event.defaultPrevented || form.method === "dialog") return;
  if (form.dataset.sent) return event.preventDefault();
  form.dataset.sent = "yes";
  unsaved.delete(form);
  const button = event.submitter ?? form.querySelector("button:not([type=button])");
  if (!button?.dataset.busy) return;
  button.dataset.label = button.innerHTML;
  button.setAttribute("aria-disabled", "true");
  button.textContent = button.dataset.busy;
  announce(button.dataset.busy);
});
addEventListener("pageshow", (event) => {
  if (event.persisted) ready(); // somebody came back to a page that was kept as it was
});

// ---------- copy, show a credential, and insert a part in a text ----------
document.addEventListener("click", async (event) => {
  const button = event.target.closest("button");
  if (!button) return;
  if (button.dataset.copy) {
    const label = button.firstElementChild;
    button.dataset.before ??= label.textContent;
    let message = words.copied;
    try {
      await navigator.clipboard.writeText(document.getElementById(button.dataset.copy).textContent);
      if (button.dataset.copy === "secret" || button.dataset.copy === "example") unsaved.delete(once);
    } catch {
      message = words.notCopied;
    }
    label.textContent = message;
    announce(message);
    clearTimeout(button.timer);
    button.timer = setTimeout(() => (label.textContent = button.dataset.before), 2500);
  } else if (button.dataset.reveal) {
    const field = document.getElementById(button.dataset.reveal);
    const show = field.type === "password";
    field.type = show ? "text" : "password";
    button.setAttribute("aria-pressed", show);
  } else if (button.dataset.insert) {
    const field = button.closest(".field").querySelector("textarea");
    if (!field.dataset.used) field.setSelectionRange(field.value.length, field.value.length); // nobody has chosen a place
    const space = field.selectionStart > 0 && !/\s/.test(field.value[field.selectionStart - 1]) ? " " : "";
    field.setRangeText(space + button.dataset.insert, field.selectionStart, field.selectionEnd, "end");
    field.focus();
    field.dispatchEvent(new Event("input", { bubbles: true }));
  }
});
document.addEventListener("focusin", (event) => {
  if (event.target.matches("textarea")) event.target.dataset.used = "yes";
});
for (const code of document.querySelectorAll("code[data-insert]")) {
  const button = document.createElement("button");
  button.type = "button";
  button.className = "button small";
  button.dataset.insert = code.dataset.insert;
  button.textContent = code.nextSibling.textContent.trim();
  code.parentElement.replaceChildren(button);
}

// ---------- the preview, while somebody writes ----------
const recipe = document.getElementById("recipe");
if (recipe) {
  let timer = 0;
  let quiet = 0;
  let running = null;
  recipe.addEventListener("input", () => {
    clearTimeout(timer);
    timer = setTimeout(async () => {
      running?.abort();
      running = new AbortController();
      try {
        const answer = await fetch(recipe.dataset.preview, { method: "POST", body: new URLSearchParams(new FormData(recipe)), signal: running.signal });
        if (!answer.ok || answer.redirected) return;
        const preview = document.getElementById("preview");
        preview.innerHTML = await answer.text();
        clearTimeout(quiet); // it is said when somebody stops, and not at each letter
        quiet = setTimeout(() => announce(preview.querySelector(":scope > p:not(.hint)")?.textContent ?? words.updated), 1200);
      } catch (error) {
        if (error.name !== "AbortError") console.warn(error);
      }
    }, 300);
  });
}

// ---------- the summary keeps itself up to date ----------
if (live) {
  setInterval(async () => {
    // Never under the hands of somebody: not while a button there has the focus or a question is open.
    if (document.hidden || dialog.open || live.contains(document.activeElement)) return;
    try {
      const answer = await fetch("/");
      if (!answer.ok || answer.redirected) return;
      const next = new DOMParser().parseFromString(await answer.text(), "text/html").getElementById("live");
      if (!next || dialog.open || live.contains(document.activeElement)) return;
      if (next.innerHTML === shown) return;
      shown = next.innerHTML;
      localTimes(next);
      live.replaceChildren(...next.childNodes);
    } catch {
      // The tunnel may be closed. The next round tries again.
    }
  }, 10000);
}
