// Follows the log of a job until it has ended and its last lines have arrived. The page is loaded again when the state changes, because everything around the log follows from it.
(() => {
  const log = document.getElementById("job-log");
  if (!log) {
    return;
  }
  const empty = document.getElementById("job-log-empty");
  const url = log.dataset.url;
  let after = Number(log.dataset.after) || 0;
  let number = Number(log.dataset.lines) || 0;
  const state = log.dataset.state || "";
  const terminal = (value) => value === "completed" || value === "failed" || value === "cancelled";

  const append = (lines) => {
    if (!lines || lines.length === 0) {
      return;
    }
    const stick = log.scrollHeight - log.scrollTop - log.clientHeight < 40;
    for (const line of lines) {
      number += 1;
      const item = document.createElement("li");
      item.id = "L" + number;
      const link = document.createElement("a");
      link.href = "#L" + number;
      link.textContent = number;
      link.setAttribute("aria-label", "Line " + number);
      const text = document.createElement("span");
      text.textContent = line.text;
      item.append(link, text);
      log.append(item);
      after = Math.max(after, Number(line.id) || 0);
    }
    if (empty) {
      empty.hidden = true;
    }
    const box = log.closest(".logbox");
    if (box) {
      box.hidden = false;
    }
    if (stick) {
      log.scrollTop = log.scrollHeight;
    }
  };

  const poll = async () => {
    try {
      const response = await fetch(url + "?after=" + encodeURIComponent(after), {
        headers: { Accept: "application/json" },
        credentials: "same-origin",
      });
      if (response.ok) {
        const data = await response.json();
        append(data.lines);
        if (data.state && data.state !== state) {
          location.reload();
          return;
        }
        if (data.done) {
          return;
        }
      }
    } catch (_) {
      // The next poll retries. Existing lines stay visible.
    }
    setTimeout(poll, 2000);
  };

  if (!location.hash) {
    log.scrollTop = log.scrollHeight;
  }
  if (terminal(state)) {
    poll();
  } else {
    setTimeout(poll, 2000);
  }
})();
