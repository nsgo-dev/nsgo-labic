// Sections that became pages of their own. The forms for triggers, signing and a new build were parts of the builds page, and the repositories and the email address of the workspace page. Old links to them lead to their own pages.
(() => {
  // The parts of the overview of the runner service that have their own pages. The overview keeps short forms of some of them, so only the ones it lost lead away.
  if (location.pathname === "/dashboard") {
    const moved = { "#groups": "/groups", "#audit": "/events", "#ignored": "/jobs#ignored" };
    if (moved[location.hash]) location.replace(moved[location.hash]);
    return;
  }
  const pages = { "#triggers": "/triggers", "#signing": "/signing", "#email": "/account#email", "#repositories": "/repositories" };
  const page = pages[location.hash] ?? (location.hash === "#new-build" && !document.getElementById("new-build") ? "/builds/new" : null);
  if (page) location.replace(page);
})();
