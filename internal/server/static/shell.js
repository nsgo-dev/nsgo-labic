(() => {
  const key = "labic-sidebar";
  const body = document.body;
  if (!body.classList.contains("shell")) {
    return;
  }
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
  if (read() === "collapsed") {
    body.classList.add("side-collapsed");
  }
  const sync = (button) => {
    button.setAttribute("aria-expanded", String(!body.classList.contains("side-collapsed")));
  };
  const start = () => {
    for (const button of document.querySelectorAll("[data-side-toggle]")) {
      sync(button);
      button.addEventListener("click", () => {
        body.classList.toggle("side-collapsed");
        write(body.classList.contains("side-collapsed") ? "collapsed" : "expanded");
        for (const other of document.querySelectorAll("[data-side-toggle]")) {
          sync(other);
        }
      });
    }
  };
  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", start);
  } else {
    start();
  }
})();
