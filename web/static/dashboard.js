(function () {
  const refreshSeconds = Number(document.body.dataset.refreshSeconds) || 10;
  const FILTER_STORAGE_KEY = "health-analytics.dashboard-filters";
  const defaultState = { type: "all", status: "all", seen: "any" };
  const state = loadFilterState();
  const SVG_NS = "http://www.w3.org/2000/svg";

  const typeFilter = document.getElementById("type-filter");
  const statusFilter = document.getElementById("status-filter");
  const seenFilter = document.getElementById("seen-filter");
  const rows = document.getElementById("endpoint-rows");
  const updated = document.getElementById("updated");
  const clearButton = document.getElementById("clear-filters");
  const cards = Array.from(document.querySelectorAll(".stat[data-kind]"));

  let lastData = null;
  let cardsKey = "";
  let rowsKey = "";

  function allowedValue(value, options, fallback) {
    return options.includes(value) ? value : fallback;
  }

  function loadFilterState() {
    try {
      const saved = JSON.parse(localStorage.getItem(FILTER_STORAGE_KEY) || "{}");
      return {
        type: allowedValue(saved.type, ["all", "HTTP", "DNS", "Certificate", "TCP"], defaultState.type),
        status: allowedValue(saved.status, ["all", "up", "down"], defaultState.status),
        seen: allowedValue(saved.seen, ["any", "300", "3600", "86400", "older"], defaultState.seen),
      };
    } catch (error) {
      return { ...defaultState };
    }
  }

  function saveFilterState() {
    try {
      localStorage.setItem(FILTER_STORAGE_KEY, JSON.stringify(state));
    } catch (error) {
    }
  }

  function syncFilterControls() {
    typeFilter.value = state.type;
    statusFilter.value = state.status;
    seenFilter.value = state.seen;
  }

  function formatCount(value) {
    return Number(value).toLocaleString("en-US");
  }

  function endpointsText(count) {
    return formatCount(count) + (count === 1 ? " endpoint monitored" : " endpoints monitored");
  }

  function setText(parent, field, text) {
    const node = parent.querySelector('[data-field="' + field + '"]');
    if (node && node.textContent !== text) node.textContent = text;
  }

  function renderCards(totals) {
    const key = JSON.stringify([totals, state.type]);
    if (key === cardsKey) return;
    cardsKey = key;
    for (const card of cards) {
      const totalRow = totals.find((t) => t.kind === card.dataset.kind) || { total: 0, passed: 0, failed: 0, configured: 0 };
      setText(card, "total", formatCount(totalRow.total));
      setText(card, "passed", formatCount(totalRow.passed) + " passed");
      setText(card, "failed", formatCount(totalRow.failed) + " failed");
      setText(card, "configured", endpointsText(totalRow.configured));
      const selected = state.type === card.dataset.kind;
      card.classList.toggle("selected", selected);
      card.setAttribute("aria-pressed", String(selected));
    }
  }

  function sparkline(values) {
    if (!values || values.length < 2) return null;
    const width = 160, height = 32;
    const maxValue = Math.max(1, ...values);
    const step = width / (values.length - 1);
    const svg = document.createElementNS(SVG_NS, "svg");
    svg.setAttribute("class", "spark");
    svg.setAttribute("viewBox", "0 0 " + width + " " + height);
    svg.setAttribute("preserveAspectRatio", "none");
    const line = document.createElementNS(SVG_NS, "polyline");
    line.setAttribute("points", values.map((v, i) => (i * step).toFixed(1) + "," + (height - 2 - (v / maxValue) * (height - 4)).toFixed(1)).join(" "));
    svg.appendChild(line);
    return svg;
  }

  function cell(text, className) {
    const td = document.createElement("td");
    if (className) td.className = className;
    td.textContent = text;
    return td;
  }

  function matches(endpoint, now) {
    if (state.type !== "all" && endpoint.kind !== state.type) return false;
    if (state.status === "up" && !endpoint.healthy) return false;
    if (state.status === "down" && endpoint.healthy) return false;
    const age = now - endpoint.lastCheckedAt;
    if (state.seen === "older") return age > 86400;
    if (state.seen !== "any") return age <= Number(state.seen);
    return true;
  }

  function buildRow(endpoint) {
    const tr = document.createElement("tr");
    tr.appendChild(cell(endpoint.kind, "muted"));
    tr.appendChild(cell(endpoint.label));
    const statusTd = document.createElement("td");
    const badge = document.createElement("span");
    badge.className = "status " + (endpoint.healthy ? "up" : "down");
    badge.textContent = endpoint.healthy ? "UP" : "DOWN";
    statusTd.appendChild(badge);
    tr.appendChild(statusTd);
    tr.appendChild(cell(endpoint.pingMs === null ? "—" : endpoint.pingMs + " ms"));
    const trendTd = document.createElement("td");
    const spark = sparkline(endpoint.latencies);
    if (spark) {
      const link = document.createElement("a");
      link.className = "spark-link";
      link.href = "/endpoints?kind=" + encodeURIComponent(endpoint.kind) + "&label=" + encodeURIComponent(endpoint.label);
      link.title = "View ping history";
      link.appendChild(spark);
      trendTd.appendChild(link);
    }
    tr.appendChild(trendTd);
    let daysText = "—";
    if (endpoint.daysLeft !== null) daysText = endpoint.expired ? "expired" : String(endpoint.daysLeft);
    tr.appendChild(cell(daysText));
    tr.appendChild(cell(endpoint.expires || "—"));
    tr.appendChild(cell(endpoint.lastChecked, "muted"));
    return tr;
  }

  function renderRows(data) {
    const visible = data.endpoints.filter((e) => matches(e, data.now));
    const key = JSON.stringify([visible, data.endpoints.length]);
    if (key === rowsKey) return;
    rowsKey = key;
    const frag = document.createDocumentFragment();
    if (visible.length === 0) {
      const tr = document.createElement("tr");
      const td = document.createElement("td");
      td.colSpan = 8;
      td.className = "empty";
      td.textContent = data.endpoints.length === 0 ? "No checks have run yet." : "No endpoints match the current filters.";
      tr.appendChild(td);
      frag.appendChild(tr);
    } else {
      for (const endpoint of visible) frag.appendChild(buildRow(endpoint));
    }
    rows.replaceChildren(frag);
  }

  function filtersActive() {
    return state.type !== "all" || state.status !== "all" || state.seen !== "any";
  }

  function applyView() {
    saveFilterState();
    syncFilterControls();
    clearButton.hidden = !filtersActive();
    if (!lastData) return;
    renderCards(lastData.totals);
    renderRows(lastData);
  }

  function render(data) {
    lastData = data;
    applyView();
    updated.textContent = "Updated " + data.generated;
  }

  async function refresh() {
    try {
      const response = await fetch("/api/dashboard", { credentials: "same-origin", cache: "no-store" });
      if (response.status === 401) { window.location.assign("/login"); return; }
      if (response.status === 403) { window.location.assign("/password"); return; }
      if (!response.ok) throw new Error("HTTP " + response.status);
      render(await response.json());
    } catch (err) {
      updated.textContent = "Update failed, retrying…";
    } finally {
      setTimeout(refresh, refreshSeconds * 1000);
    }
  }

  cards.forEach((card) => {
    card.addEventListener("click", () => {
      state.type = state.type === card.dataset.kind ? "all" : card.dataset.kind;
      applyView();
    });
  });
  typeFilter.addEventListener("change", () => { state.type = typeFilter.value; applyView(); });
  statusFilter.addEventListener("change", () => { state.status = statusFilter.value; applyView(); });
  seenFilter.addEventListener("change", () => { state.seen = seenFilter.value; applyView(); });
  clearButton.addEventListener("click", () => {
    Object.assign(state, defaultState);
    applyView();
  });

  applyView();
  refresh();
})();
