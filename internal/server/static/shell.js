// Folds the side bar to its icons. It runs in the head, so that the page does not jump.
(() => {
  const key = "labic-sidebar";
  const root = document.documentElement;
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
  root.classList.toggle("side-collapsed", read() === "collapsed");
  document.addEventListener("DOMContentLoaded", () => {
    for (const button of document.querySelectorAll("[data-side-toggle]")) {
      const sync = () => button.setAttribute("aria-expanded", String(!root.classList.contains("side-collapsed")));
      button.hidden = false;
      button.addEventListener("click", () => {
        write(root.classList.toggle("side-collapsed") ? "collapsed" : "expanded");
        sync();
      });
      sync();
    }
  });
})();
