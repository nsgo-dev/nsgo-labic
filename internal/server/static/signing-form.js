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
