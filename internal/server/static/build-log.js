// Follows the log of a build that has not ended. The page is loaded again when the state changes, because everything around the log follows from it.
(() => {
  const log = document.getElementById("build-log");
  if (!log) return;
  const empty = document.getElementById("build-log-empty");
  let after = log.dataset.after;
  let number = Number(log.dataset.lines);

  const append = (lines) => {
    if (lines.length === 0) return;
    const stick = log.scrollHeight - log.scrollTop - log.clientHeight < 40;
    for (const line of lines) {
      number += 1;
      const item = document.createElement("li");
      item.id = "L" + number;
      if (/^(Running nsgo |Packages ready)/.test(line.text)) item.className = "k";
      const link = document.createElement("a");
      link.href = "#L" + number;
      link.textContent = number;
      link.setAttribute("aria-label", "Line " + number);
      const text = document.createElement("span");
      text.textContent = line.text;
      item.append(link, text);
      log.append(item);
      after = line.id;
    }
    if (empty) empty.hidden = true;
    log.closest(".logbox").hidden = false;
    if (stick) log.scrollTop = log.scrollHeight;
  };

  const poll = async () => {
    try {
      const response = await fetch(log.dataset.url + "?after=" + encodeURIComponent(after), { headers: { Accept: "application/json" }, credentials: "same-origin" });
      if (response.ok) {
        const page = await response.json();
        append(page.lines ?? []);
        if (page.state !== log.dataset.state) {
          location.reload();
          return;
        }
      }
    } catch (_) {
      // The next request may work. The lines on the page stay.
    }
    setTimeout(poll, 2000);
  };
  log.scrollTop = log.scrollHeight;
  setTimeout(poll, 2000);
})();
