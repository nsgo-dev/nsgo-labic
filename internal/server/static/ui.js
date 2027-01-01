// Small comforts for every page. Forms, menus and dialogs work without this file.
(() => {
  // The page brings the translations. English needs none.
  const words = JSON.parse(document.getElementById("words")?.textContent || "{}");
  const say = (text, values = {}) => (words[text] ?? text).replace(/\{(\w+)\}/g, (_, name) => values[name]);

  // Only one menu is open, and a click elsewhere or Escape closes it.
  const menus = [...document.querySelectorAll("details.menu")];
  document.addEventListener("click", (event) => {
    const inside = event.target.closest("details.menu");
    for (const menu of menus) {
      if (menu !== inside) menu.open = false;
    }
  });
  document.addEventListener("keydown", (event) => {
    const open = event.key === "Escape" && menus.find((menu) => menu.open);
    if (open) {
      open.open = false;
      open.querySelector("summary").focus();
    }
  });

  // Rows of links scroll sideways on a phone. They start with the current one in full view.
  for (const link of document.querySelectorAll(".tabs [aria-current], .navs [aria-current]")) {
    const row = link.closest(".tabs, .navs");
    const [box, view] = [link.getBoundingClientRect(), row.getBoundingClientRect()];
    if (box.right > view.right - 44) row.scrollLeft += box.right - view.right + 44;
    if (box.left < view.left + 20) row.scrollLeft += box.left - view.left - 20;
  }

  // Tabs that lead to sections of their page follow the address.
  const sections = [...document.querySelectorAll('.tabs a[href^="#"]')];
  const follow = () => {
    const current = sections.find((link) => link.hash === location.hash);
    if (current) for (const link of sections) link === current ? link.setAttribute("aria-current", "true") : link.removeAttribute("aria-current");
  };
  addEventListener("hashchange", follow);
  follow();

  // Copies data-copy, or the text of the element with the id in data-copy-from.
  for (const button of document.querySelectorAll("[data-copy], [data-copy-from]")) {
    button.hidden = false;
    button.addEventListener("click", async () => {
      const source = button.dataset.copyFrom;
      await navigator.clipboard.writeText(source ? document.getElementById(source).textContent : button.dataset.copy);
      const label = button.querySelector("span");
      const before = label.textContent;
      label.textContent = say("Copied");
      setTimeout(() => (label.textContent = before), 1600);
    });
  }

  // Filters apply when they change, so their button is only for pages without scripts.
  for (const form of document.querySelectorAll("form[data-auto]")) {
    form.querySelector("[type=submit]").hidden = true;
    form.addEventListener("change", () => form.requestSubmit());
  }

  // A value that is stored with its button alone, because arrow keys change a closed select on the way to the wanted choice. The button appears once another value is chosen.
  for (const form of document.querySelectorAll("form[data-save]")) {
    const [select, button] = [form.querySelector("select"), form.querySelector("[type=submit]")];
    const stored = (select.querySelector("[selected]") ?? select.options[0]).value;
    const sync = () => (button.hidden = select.value === stored);
    form.addEventListener("change", sync);
    addEventListener("pageshow", sync); // A browser that goes back restores the choice.
    sync();
  }

  // A form is sent once: its button turns until the next page is there. The form works again when the browser comes back to the page, or when no answer came.
  document.addEventListener("submit", (event) => {
    const [form, button] = [event.target, event.submitter];
    if (event.defaultPrevented || form.method !== "post") return;
    if (form.hasAttribute("data-sent")) {
      event.preventDefault();
      return;
    }
    const release = () => {
      form.removeAttribute("data-sent");
      button?.removeAttribute("aria-busy");
    };
    form.setAttribute("data-sent", "");
    button?.setAttribute("aria-busy", "true");
    addEventListener("pageshow", release, { once: true });
    setTimeout(release, 30000);
  });

  // A button that can be used again after data-wait seconds. The server refuses it until then too.
  for (const button of document.querySelectorAll("[data-wait]")) {
    const [label, start] = [button.textContent, performance.now()];
    const tick = () => {
      const left = Math.ceil(Number(button.dataset.wait) - (performance.now() - start) / 1000);
      button.disabled = left > 0;
      button.textContent = left > 0 ? say("Send again in {n} s", { n: left }) : label;
      if (left <= 0) clearInterval(timer);
    };
    const timer = setInterval(tick, 1000);
    tick();
  }

  // Goes on counting the time of what runs, from the seconds that the server wrote.
  const counters = [...document.querySelectorAll("[data-seconds]")];
  if (counters.length > 0) {
    const two = (n) => String(n).padStart(2, "0");
    const took = (s) => (s < 60 ? s + "s" : s < 3600 ? Math.floor(s / 60) + "m " + two(s % 60) + "s" : Math.floor(s / 3600) + "h " + two(Math.floor(s / 60) % 60) + "m");
    const start = performance.now();
    setInterval(() => {
      const passed = Math.floor((performance.now() - start) / 1000);
      for (const counter of counters) counter.textContent = took(Number(counter.dataset.seconds) + passed);
    }, 1000);
  }

  // Proposes the default branch of the chosen repository, until someone types a ref.
  for (const repository of document.querySelectorAll("select[data-branch-of]")) {
    const ref = document.getElementById(repository.dataset.branchOf);
    const branch = () => repository.selectedOptions[0]?.dataset.branch || "main";
    let proposed = branch();
    repository.addEventListener("change", () => {
      if (ref.value === "" || ref.value === proposed) ref.value = branch();
      proposed = branch();
    });
  }

  const quick = document.querySelector(".quick-toggle");
  if (quick) {
    const composer = document.getElementById(quick.getAttribute("aria-controls"));
    quick.hidden = false;
    quick.setAttribute("aria-expanded", String(!!composer.parentElement.querySelector("#refused")));
    quick.addEventListener("click", () => {
      const expand = quick.getAttribute("aria-expanded") === "false";
      quick.setAttribute("aria-expanded", String(expand));
      if (expand) composer.querySelector("select").focus();
    });
  }

  // Recompute from the actual controls, including after back/forward navigation.
  const number = new Intl.NumberFormat("en-US");
  for (const form of document.querySelectorAll("form[data-minutes]")) {
    const boxes = [...form.querySelectorAll('input[name="target"]')];
    const clear = form.querySelector("[data-clear]");
    const done = form.querySelector("[data-done]");
    const menu = form.querySelector("details.menu");
    const problem = form.querySelector("[data-target-error]");
    let attempted = false;
    const sync = () => {
      const chosen = boxes.filter((box) => box.checked);
      const own = form.querySelector('input[name="pool"]:checked')?.value === "self";
      const hint = form.querySelector("[data-cloud-hint]");
      if (hint) hint.hidden = own;
      for (const rate of form.querySelectorAll(".matrix .sys + .ticks + .rate")) rate.hidden = own;
      const store = form.querySelector('input[name="channel"]:checked')?.value === "store";
      const reserved = own ? 0 : chosen.reduce((sum, box) => sum + Number(box.dataset.rate), 0) * Number(form.dataset.minutes);
      const total = form.querySelector("[data-total]");
      if (total) total.textContent = say("{n} selected", { n: chosen.length });
      if (clear) clear.hidden = chosen.length === 0;
      for (const out of form.querySelectorAll("[data-count]")) {
        out.textContent = chosen.length === 1 ? chosen[0].getAttribute("aria-label") : chosen.length ? say("{n} targets", { n: chosen.length }) : say("Choose targets");
      }
      for (const out of form.querySelectorAll("[data-start]")) {
        out.textContent = chosen.length > 1 ? say("Start {n} builds", { n: chosen.length }) : say("Start build");
      }
      for (const row of form.querySelectorAll("[data-row]")) {
        row.hidden = !chosen.some((box) => box.value === row.dataset.row);
        row.querySelector("[data-price]").hidden = own;
      }
      for (const out of form.querySelectorAll("[data-selected]")) out.hidden = !chosen.length;
      for (const out of form.querySelectorAll("[data-reserved]")) out.textContent = number.format(reserved);
      for (const out of form.querySelectorAll("[data-reserves]")) out.hidden = reserved === 0;
      if (!problem) return;
      const incompatible = chosen.find((box) => box.hasAttribute(own ? "data-cloud-only" : "data-own-only"));
      const unsupported = store && chosen.find((box) => box.hasAttribute("data-no-store"));
      let message = "";
      if (incompatible) message = say(own ? "{target} requires NSGo Cloud." : "{target} requires your build hosts.", { target: incompatible.getAttribute("aria-label") });
      else if (unsupported) message = say("{target} has no app store package.", { target: unsupported.getAttribute("aria-label") });
      else if (!chosen.length && attempted) message = say("Choose at least one target.");
      problem.textContent = message;
      problem.hidden = !message;
    };
    if (clear) clear.addEventListener("click", () => {
      attempted = false;
      for (const box of boxes) box.checked = false;
      sync();
      boxes[0]?.focus();
    });
    if (done) {
      done.hidden = false;
      done.addEventListener("click", () => {
        menu.open = false;
        menu.querySelector("summary").focus();
      });
    }
    if (problem) form.addEventListener("submit", (event) => {
      if (event.submitter?.formNoValidate) return;
      attempted = true;
      sync();
      if (problem.hidden) return;
      event.preventDefault();
      if (menu) menu.open = true;
      problem.focus();
      problem.scrollIntoView({ block: "center" });
    });
    form.addEventListener("change", sync);
    addEventListener("pageshow", sync);
    sync();
  }
})();
