// Applies the chosen theme before the first paint. Without a choice, the page follows prefers-color-scheme by itself.
(() => {
  const root = document.documentElement;
  const key = "labic-theme";
  const system = window.matchMedia("(prefers-color-scheme: dark)");
  const read = () => {
    try {
      return localStorage.getItem(key);
    } catch (_) {
      return null;
    }
  };
  const write = (value) => {
    try {
      localStorage.setItem(key, value);
    } catch (_) {
      // A blocked storage keeps the choice for this page only.
    }
  };
  const apply = (value) => {
    if (value === "light" || value === "dark") {
      root.dataset.theme = value;
    } else {
      delete root.dataset.theme;
    }
  };
  if (read()) {
    apply(read());
  }

  document.addEventListener("DOMContentLoaded", () => {
    // Three buttons, one of which follows the system.
    const choices = [...document.querySelectorAll("[data-theme-set]")];
    // One button that changes between light and dark.
    const toggles = [...document.querySelectorAll("[data-theme-toggle]")];
    const dark = () => (root.dataset.theme ? root.dataset.theme === "dark" : system.matches);
    const sync = () => {
      for (const button of choices) {
        button.setAttribute("aria-pressed", String(button.dataset.themeSet === (root.dataset.theme || "system")));
      }
      for (const button of toggles) {
        button.setAttribute("aria-pressed", String(dark()));
        button.textContent = dark() ? "Light mode" : "Dark mode";
      }
    };
    const choose = (value) => {
      apply(value);
      write(value);
      sync();
    };
    for (const button of choices) {
      button.addEventListener("click", () => choose(button.dataset.themeSet));
    }
    for (const button of toggles) {
      button.addEventListener("click", () => choose(dark() ? "light" : "dark"));
    }
    system.addEventListener("change", sync);
    sync();
  });
})();
