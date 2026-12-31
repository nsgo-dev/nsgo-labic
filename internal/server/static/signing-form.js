// A button beside a missing credential links to the form that adds it. Browsers open the details around the target of a link, and this does it for the older ones that do not.
(() => {
  const reveal = () => {
    const form = location.hash.startsWith("#add-") && document.getElementById(location.hash.slice(1));
    if (!form) return;
    const around = form.closest("details");
    if (!around.open) around.open = true;
    form.scrollIntoView({ block: "center" });
    form.querySelector("input:not([type=hidden]), select")?.focus({ preventScroll: true });
  };
  addEventListener("hashchange", reveal);
  // A second click on the same link changes no address, and the browser's own jump, which comes after the click, would take the focus back.
  document.addEventListener("click", (event) => {
    if (location.hash && event.target.closest?.("a")?.getAttribute("href") === location.hash) setTimeout(reveal);
  });
  reveal();
})();

// Ticks the targets that a known variable is for, until someone chooses them.
(() => {
  const form = document.querySelector("form[data-scopes]");
  if (!form) {
    return;
  }
  const scopes = JSON.parse(form.dataset.scopes);
  const boxes = [...form.querySelectorAll('input[name="systems"]')];
  const packages = form.querySelector('select[name="packages"]');
  const name = form.querySelector('input[name="name"]');
  let chosen = boxes.some((box) => box.checked);
  for (const control of [...boxes, packages]) {
    control.addEventListener("change", () => (chosen = true));
  }
  name.addEventListener("input", () => {
    if (chosen) {
      return;
    }
    const scope = scopes[name.value.trim()] ?? { systems: [], packages: "" };
    for (const box of boxes) {
      box.checked = scope.systems.includes(box.value);
    }
    packages.value = scope.packages;
  });
})();
