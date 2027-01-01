// Keeps the machines on the page current: every 20 seconds, the values of the same page of the list are written into its rows.
(() => {
  const rows = document.getElementById("agent-rows");
  if (!rows) {
    return;
  }

  const reduceMotion = window.matchMedia("(prefers-reduced-motion: reduce)").matches;
  // The address with the version that the page asked for.
  const icons = document.querySelector('use[href*="/icons.svg"]').getAttribute("href").split("#")[0];
  const states = { offline: ["cancelled", "Offline"], online: ["succeeded", "Online"], busy: ["running", "Busy"] };

  const setText = (row, field, value) => {
    const cell = row.querySelector('[data-field="' + field + '"]');
    if (!cell || cell.textContent === value) {
      return;
    }
    cell.textContent = value;
    if (!reduceMotion) {
      cell.classList.remove("changed");
      void cell.offsetWidth;
      cell.classList.add("changed");
    }
  };

  const setBar = (row, field, percent) => {
    const bar = row.querySelector('[data-bar="' + field + '"]');
    if (bar) {
      bar.setAttribute("width", Math.min(100, Math.max(0, percent)).toFixed(1) + "%");
    }
  };

  // The same mark as the server writes: a glyph and a word.
  const setState = (row, agent) => {
    const cell = row.querySelector('[data-field="state"]');
    if (!cell || !agent.last_seen_at) {
      return;
    }
    const [glyph, word] = states[agent.online ? (agent.busy ? "busy" : "online") : "offline"];
    if (cell.textContent.trim() === word) {
      return;
    }
    const mark = document.createElement("span");
    mark.className = "st st-" + glyph;
    const icon = document.createElementNS("http://www.w3.org/2000/svg", "svg");
    icon.setAttribute("class", "i");
    icon.setAttribute("aria-hidden", "true");
    const use = document.createElementNS("http://www.w3.org/2000/svg", "use");
    use.setAttribute("href", icons + "#s-" + glyph);
    icon.append(use);
    const text = document.createElement("span");
    text.className = "word";
    text.textContent = word;
    mark.append(icon, text);
    cell.replaceChildren(mark);
  };

  // As the server writes it: 2 Jan, 15:04 in UTC.
  const formatSeen = (value) => {
    const date = new Date(value);
    if (!value || Number.isNaN(date.getTime())) {
      return "";
    }
    const month = date.toLocaleString("en-US", { month: "short", timeZone: "UTC" });
    return date.getUTCDate() + " " + month + ", " + date.toISOString().slice(11, 16);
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
        const memory = Number(agent.memory_percent) || 0;
        setText(row, "cpu", cpu.toFixed(1) + "%, load " + (Number(agent.load1) || 0).toFixed(2));
        setText(row, "cpu-percent", cpu.toFixed(1) + "%");
        setText(row, "memory", agent.memory_usage);
        setText(row, "memory-percent", memory.toFixed(1) + "%");
        setText(row, "disk", agent.disk_usage);
        setBar(row, "cpu", cpu);
        setBar(row, "cpu-percent", cpu);
        setBar(row, "memory", memory);
        setBar(row, "memory-percent", memory);
        setBar(row, "disk", Number(agent.disk_percent) || 0);
        setText(row, "labels", agent.labels || ("self-hosted," + agent.os + "," + agent.arch));
        setText(row, "active", String(Number(agent.active_jobs) || 0) + "/" + String(Number(agent.max_jobs) || 1));
        setState(row, agent);
        const seen = row.querySelector('[data-field="seen"]');
        if (seen) {
          setText(row, "seen", formatSeen(agent.last_seen_at));
          seen.closest("small").hidden = Boolean(agent.online) || !agent.last_seen_at;
        }
      }
    } catch (_) {
      // The next interval retries. The server-rendered values stay visible.
    }
  };

  refresh();
  setInterval(refresh, 20000);
})();
