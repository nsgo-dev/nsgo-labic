(() => {
  const rows = document.getElementById("agent-rows");
  if (!rows) {
    return;
  }
  const page = Number(rows.dataset.page) || 1;

  const reduceMotion = window.matchMedia("(prefers-reduced-motion: reduce)").matches;

  const setText = (row, field, value) => {
    const cell = row.querySelector('[data-field="' + field + '"]');
    if (!cell || cell.textContent === value) {
      return;
    }
    cell.textContent = value;
    if (!reduceMotion) {
      cell.classList.remove("tick");
      void cell.offsetWidth;
      cell.classList.add("tick");
    }
  };

  const setState = (row, online, busy) => {
    const cell = row.querySelector('[data-field="state"]');
    if (cell) {
      cell.textContent = online ? "online" : "offline";
      cell.className = "state " + (online ? "state-online" : "state-offline");
    }
    const busyCell = row.querySelector('[data-field="busy"]');
    if (busyCell) {
      busyCell.hidden = !busy;
    }
  };

  const formatSeen = (value) => {
    if (!value) {
      return "never";
    }
    const date = new Date(value);
    if (Number.isNaN(date.getTime())) {
      return "never";
    }
    return date.toISOString().slice(0, 16).replace("T", " ");
  };

  const refresh = async () => {
    const rows = document.getElementById("agent-rows");
    if (!rows) {
      return;
    }
    const page = Number(rows.dataset.page) || 1;
    try {
      const response = await fetch("/api/agents?page=" + encodeURIComponent(page), {
        headers: { Accept: "application/json" },
        credentials: "same-origin",
      });
      if (!response.ok) {
        return;
      }
      const data = await response.json();
      const agents = new Map((data.agents || []).map((agent) => [String(agent.id), agent]));
      for (const row of rows.querySelectorAll("tr[data-agent-id]")) {
        const agent = agents.get(row.dataset.agentId);
        if (!agent) {
          continue;
        }
        const cpu = Number(agent.cpu_percent) || 0;
        const load = Number(agent.load1) || 0;
        setText(row, "cpu", cpu.toFixed(1) + "% · load " + load.toFixed(2));
        setText(row, "memory", agent.memory_usage + " (" + (Number(agent.memory_percent) || 0).toFixed(1) + "%)");
        setText(row, "disk", agent.disk_usage + " (" + (Number(agent.disk_percent) || 0).toFixed(1) + "%)");
        setText(row, "seen", formatSeen(agent.last_seen_at));
        setText(row, "labels", agent.labels || ("self-hosted," + agent.os + "," + agent.arch));
        setText(row, "active", String(Number(agent.active_jobs) || 0) + "/" + String(Number(agent.max_jobs) || 1));
        setState(row, Boolean(agent.online), Boolean(agent.busy));
      }
    } catch (_) {
      // The next interval retries. The server-rendered values stay visible.
    }
  };

  refresh();
  setInterval(refresh, 20000);
})();
