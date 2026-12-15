(() => {
  const log = document.getElementById("job-log");
  if (!log) {
    return;
  }
  const empty = document.getElementById("job-log-empty");
  const jobId = log.dataset.job;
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
        "/jobs/" + encodeURIComponent(jobId) + "/logs?after=" + encodeURIComponent(after),
        { headers: { Accept: "application/json" }, credentials: "same-origin" },
      );
      if (response.ok) {
        const data = await response.json();
        appendLines(data.lines);
        state = data.state || state;
        if (data.done) {
          stopped = true;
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
