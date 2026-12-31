// Small comforts for every page. Forms, menus and dialogs work without this file.
(() => {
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
      label.textContent = "Copied";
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

  // Counts the chosen targets and what they reserve. data-minutes is the longest build of the plan, and data-rate the credits of a minute.
  const number = new Intl.NumberFormat("en-US");
  for (const form of document.querySelectorAll("form[data-minutes]")) {
    const boxes = [...form.querySelectorAll('input[name="target"]')];
    const sync = () => {
      const chosen = boxes.filter((box) => box.checked);
      const own = form.querySelector('input[name="pool"]:checked')?.value === "self";
      const reserved = own ? 0 : chosen.reduce((sum, box) => sum + Number(box.dataset.rate), 0) * Number(form.dataset.minutes);
      for (const out of form.querySelectorAll("[data-count]")) {
        out.textContent = chosen.length === 1 ? boxes.length === 1 ? "1 target" : chosen[0].getAttribute("aria-label") : (chosen.length || "no") + " targets";
      }
      for (const out of form.querySelectorAll("[data-start]")) {
        out.textContent = chosen.length > 1 ? "Start " + chosen.length + " builds" : "Start build";
      }
      for (const row of form.querySelectorAll("[data-row]")) {
        row.hidden = !chosen.some((box) => box.value === row.dataset.row);
      }
      for (const out of form.querySelectorAll("[data-reserved]")) {
        out.textContent = number.format(reserved);
      }
      for (const out of form.querySelectorAll("[data-reserves]")) {
        out.hidden = reserved === 0;
      }
    };
    form.addEventListener("change", sync);
    sync();
  }
})();
