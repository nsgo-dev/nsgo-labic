(() => {
  const root = document.documentElement;
  const key = "labic-theme";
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
  const prefersDark = window.matchMedia("(prefers-color-scheme: dark)").matches;
  const stored = read();
  root.dataset.theme = stored === "dark" || stored === "light" ? stored : (prefersDark ? "dark" : "light");

  const sync = (button) => {
    const dark = root.dataset.theme === "dark";
    button.setAttribute("aria-pressed", String(dark));
    button.textContent = dark ? "Light mode" : "Dark mode";
  };

  const start = () => {
    for (const button of document.querySelectorAll("[data-theme-toggle]")) {
      sync(button);
      button.addEventListener("click", () => {
        const next = root.dataset.theme === "dark" ? "light" : "dark";
        root.dataset.theme = next;
        write(next);
        for (const other of document.querySelectorAll("[data-theme-toggle]")) sync(other);
      });
    }
  };

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", start);
  } else {
    start();
  }
})();
