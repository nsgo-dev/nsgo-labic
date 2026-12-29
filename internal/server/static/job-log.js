(() => {
  const log = document.getElementById("job-log");
  if (!log) {
    return;
  }
  const empty = document.getElementById("job-log-empty");
  const badge = document.getElementById(log.dataset.badge || "");
  const url = log.dataset.url || "/jobs/" + encodeURIComponent(log.dataset.job) + "/logs";
  let after = Number(log.dataset.after) || 0;
  let state = log.dataset.state || "";
  let stopped = false;
  const terminal = (value) => value === "completed" || value === "failed" || value === "cancelled";

  const nearBottom = () => log.scrollHeight - log.scrollTop - log.clientHeight < 40;

  const appendLines = (lines) => {
    if (!lines || lines.length === 0) {
      return;
    }
    const stick = nearBottom();
    let text = log.textContent;
    for (const line of lines) {
      text += line.text + "\n";
      after = Math.max(after, Number(line.id) || 0);
    }
    log.textContent = text;
    if (empty) {
      empty.hidden = true;
    }
    if (stick) {
      log.scrollTop = log.scrollHeight;
    }
  };

  const poll = async () => {
    if (stopped) {
      return;
    }
    try {
      const response = await fetch(
        url + "?after=" + encodeURIComponent(after),
        { headers: { Accept: "application/json" }, credentials: "same-origin" },
      );
      if (response.ok) {
        const data = await response.json();
        appendLines(data.lines);
        state = data.state || state;
        if (badge) {
          badge.textContent = state;
          badge.className = "state state-" + state;
        }
        if (data.done) {
          stopped = true;
          if (log.dataset.reload !== undefined) {
            // The build ended while the page was open: show its packages.
            location.reload();
          }
          return;
        }
      }
    } catch (_) {
      // The next poll retries. Existing lines stay visible.
    }
    setTimeout(poll, 2000);
  };

  if (terminal(state)) {
    poll();
  } else {
    setTimeout(poll, 2000);
  }
})();
