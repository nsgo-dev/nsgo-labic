(() => {
  const pagerSelector = ".pager a[href]";

  const isModifiedClick = (event) =>
    event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey;

  let pending = false;

  const setBusy = (section, busy) => {
    if (busy) {
      section.setAttribute("aria-busy", "true");
    } else {
      section.removeAttribute("aria-busy");
    }
  };

  const focusHeading = (section) => {
    const heading = section.querySelector("h2");
    if (!heading) {
      return;
    }
    heading.setAttribute("tabindex", "-1");
    heading.focus({ preventScroll: true });
  };

  const parseSection = (html, id) => {
    const doc = new DOMParser().parseFromString(html, "text/html");
    const section = doc.querySelector('section.card[id="' + id + '"]');
    return section ? document.importNode(section, true) : null;
  };

  const swapSection = async (targetURL, id, pane) => {
    const response = await fetch(targetURL, {
      headers: { Accept: "text/html" },
      credentials: "same-origin",
    });
    if (!response.ok) {
      throw new Error("pager fetch failed: " + response.status);
    }
    const replacement = parseSection(await response.text(), id);
    if (!replacement) {
      throw new Error("pager target section is missing");
    }
    const current = document.getElementById(id);
    if (!current) {
      throw new Error("pager current section is missing");
    }
    const anchor = pane.querySelector(".pager") || pane;
    const before = anchor.getBoundingClientRect().top;
    const oldWrap = pane.querySelector(".table-wrap");
    const oldWrapHeight = oldWrap ? oldWrap.getBoundingClientRect().height : 0;
    current.replaceWith(replacement);
    const nextPane = document.getElementById(id);
    const nextAnchor = nextPane.querySelector(".pager") || nextPane;
    const after = nextAnchor.getBoundingClientRect().top;
    if (Math.abs(after - before) > 0.5) {
      window.scrollBy(0, after - before);
    }
    // When the document bottom stops the scroll adjustment, keep the pager in
    // place by holding the table height for this page.
    const residual = before - nextAnchor.getBoundingClientRect().top;
    const nextWrap = nextPane.querySelector(".table-wrap");
    if (residual > 0.5 && nextWrap && oldWrapHeight > 0) {
      nextWrap.style.minHeight = Math.ceil(nextWrap.getBoundingClientRect().height + residual) + "px";
    }
    focusHeading(nextPane);
    return nextPane;
  };

  const replaceAllPagers = async (url) => {
    const response = await fetch(url, {
      headers: { Accept: "text/html" },
      credentials: "same-origin",
    });
    if (!response.ok) {
      throw new Error("pager fetch failed: " + response.status);
    }
    const doc = new DOMParser().parseFromString(await response.text(), "text/html");
    const ids = new Set();
    for (const section of document.querySelectorAll("section.card[id]")) {
      if (section.querySelector(".pager") || section.querySelector("#agent-rows")) {
        ids.add(section.id);
      }
    }
    for (const section of doc.querySelectorAll("section.card[id]")) {
      if (section.querySelector(".pager")) {
        ids.add(section.id);
      }
    }
    for (const id of ids) {
      const current = document.getElementById(id);
      const incoming = doc.querySelector('section.card[id="' + id + '"]');
      if (!current || !incoming || !incoming.querySelector(".pager")) {
        continue;
      }
      current.replaceWith(document.importNode(incoming, true));
    }
  };

  document.addEventListener("click", async (event) => {
    const link = event.target.closest && event.target.closest(pagerSelector);
    if (!link || isModifiedClick(event)) {
      return;
    }
    if (link.target && link.target !== "_self") {
      return;
    }
    const url = new URL(link.href, location.href);
    if (url.origin !== location.origin) {
      return;
    }
    const pane = link.closest("section.card[id]");
    if (!pane) {
      return;
    }
    event.preventDefault();
    if (pending) {
      return;
    }
    pending = true;
    setBusy(pane, true);
    const target = url.pathname + url.search + url.hash;
    try {
      await swapSection(url.href, pane.id, pane);
      history.pushState({ pager: true }, "", target);
    } catch (error) {
      if (error && error.name === "AbortError") {
        setBusy(pane, false);
      } else {
        window.location.assign(url.href);
      }
    } finally {
      pending = false;
    }
  });

  window.addEventListener("popstate", async () => {
    if (pending) {
      return;
    }
    pending = true;
    try {
      await replaceAllPagers(location.href);
    } catch (error) {
      if (!error || error.name !== "AbortError") {
        window.location.reload();
      }
    } finally {
      pending = false;
    }
  });
})();
