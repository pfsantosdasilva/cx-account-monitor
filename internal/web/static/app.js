// Polls the public read API and draws the dashboard. Account ids and summaries
// come from ingested data: they only ever reach the page as text.
"use strict";

(function () {
  const POLL_MS = 15000;
  const TIMEOUT_MS = 10000;
  const MAX_RESOLVED = 10;
  const RULES = new Map([
    ["error-rate", "High error rate"],
    ["latency-p95", "Slow responses"],
    ["inactivity", "Account went silent"],
  ]);
  const SEVERITIES = ["low", "medium", "high", "critical"];

  const byId = (id) => document.getElementById(id);

  let timer = 0;
  let busy = false;
  let lastGood = null; // when the data on screen was generated

  function element(tag, text, className) {
    const node = document.createElement(tag);
    if (text !== undefined) node.textContent = String(text);
    if (className) node.className = className;
    return node;
  }

  function duration(seconds) {
    const s = Math.max(0, Math.floor(seconds));
    if (s < 60) return s + " s";
    if (s < 3600) return Math.floor(s / 60) + " min";
    if (s < 86400) return Math.floor(s / 3600) + " h " + Math.floor((s % 3600) / 60) + " min";
    return Math.floor(s / 86400) + " d";
  }

  const between = (from, to) => duration((Date.parse(to) - Date.parse(from)) / 1000);
  const clock = (time) => new Date(time).toLocaleTimeString();

  // Changed only when the text does, so that screen readers hear it once.
  function setText(id, text) {
    const node = byId(id);
    if (node.textContent !== text) node.textContent = text;
  }

  function showList(listId, emptyId, items, emptyText) {
    byId(listId).replaceChildren(...items);
    setText(emptyId, emptyText);
    byId(emptyId).hidden = items.length > 0;
  }

  function incidentItem(incident, now) {
    const severity = SEVERITIES.includes(incident.severity) ? incident.severity : "low";
    const item = element("li", undefined, "severity-" + severity);
    const title = element("p");
    title.append(
      element("span", severity, "badge"),
      element("strong", incident.account_id),
      " · " + (RULES.get(incident.rule_id) || incident.rule_id),
    );
    const when = incident.status === "open"
      ? "Open for " + between(incident.opened_at, now)
      : "Resolved " + between(incident.resolved_at, now) + " ago, after " +
        between(incident.opened_at, incident.resolved_at);
    item.append(title, element("p", incident.summary), element("p", when, "meta"));
    return item;
  }

  function accountRow(account) {
    const row = element("tr");
    const name = element("th", account.account_id);
    name.scope = "row";
    const alerting = account.status === "alerting";
    const w = account.window;
    let p95 = "–";
    if (w.p95_latency_ms !== null) {
      p95 = (w.p95_latency_ms >= 10000 ? "≥ " : "") + w.p95_latency_ms + " ms";
    }
    row.append(
      name,
      element("td", alerting ? "Alerting" : "OK", alerting ? "status-alerting" : "status-ok"),
      element("td", w.total > 0 ? (w.error_rate * 100).toFixed(1) + "%" : "–"),
      element("td", p95),
      element("td", w.total),
      element("td", account.inactive_seconds === null ? "never" : duration(account.inactive_seconds) + " ago"),
    );
    return row;
  }

  function render(accounts, incidents) {
    const now = incidents.generated_at;
    const open = incidents.incidents.filter((i) => i.status === "open");
    const resolved = incidents.incidents
      .filter((i) => i.status === "resolved")
      .sort((a, b) => Date.parse(b.resolved_at) - Date.parse(a.resolved_at))
      .slice(0, MAX_RESOLVED);
    const rows = accounts.accounts.map(accountRow);

    setText("count-accounts", String(rows.length));
    setText("count-alerting", String(accounts.accounts.filter((a) => a.status === "alerting").length));
    setText("count-open", String(open.length));
    setText("updated", clock(accounts.generated_at));
    showList("open-list", "open-empty", open.map((i) => incidentItem(i, now)), "No open incidents");
    showList("resolved-list", "resolved-empty", resolved.map((i) => incidentItem(i, now)),
      "No recently resolved incidents");
    byId("accounts-body").replaceChildren(...rows);
    setText("accounts-empty", "No accounts have sent data yet");
    byId("accounts-empty").hidden = rows.length > 0;
    byId("accounts-scroll").hidden = rows.length === 0;
  }

  async function getJSON(path, signal) {
    const response = await fetch(path, { signal, cache: "no-store" });
    if (!response.ok) throw new Error(path + " answered " + response.status);
    return response.json();
  }

  // One refresh at a time; the next one is scheduled when this one ends.
  async function refresh() {
    if (busy) return;
    busy = true;
    clearTimeout(timer);
    const abort = new AbortController();
    const timeout = setTimeout(() => abort.abort(), TIMEOUT_MS);
    try {
      const [accounts, incidents] = await Promise.all([
        getJSON("/v1/accounts", abort.signal),
        getJSON("/v1/incidents", abort.signal),
      ]);
      render(accounts, incidents);
      lastGood = accounts.generated_at;
      setText("notice", accounts.truncated || incidents.truncated
        ? "There are more accounts than this page shows: their incidents are left out too."
        : "");
    } catch (error) {
      console.warn("refresh failed:", error);
      setText("notice", lastGood
        ? "The data may be stale: the last good update was at " + clock(lastGood) + ". Retrying."
        : "Could not load the data yet. Retrying.");
    } finally {
      clearTimeout(timeout);
      abort.abort(); // drops the other request if one of the two failed
      busy = false;
      if (!document.hidden) timer = setTimeout(refresh, POLL_MS);
    }
  }

  document.addEventListener("visibilitychange", () => {
    if (document.hidden) clearTimeout(timer);
    else refresh();
  });

  byId("live").hidden = false;
  refresh();
})();
