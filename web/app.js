const KEY_STORAGE = "barta_ops_api_key";

const DEFAULT_CHANNEL_CONFIG = {
  EMAIL: {
    slug: "welcome_email",
    recipient: "test@example.com",
    priority: "NORMAL",
    payload: { Name: "Meraj", Code: "482910" },
  },
  SMS: {
    slug: "otp_login",
    recipient: "+8801700000000",
    priority: "OTP_HIGH",
    payload: { Code: "482910" },
  },
  WEBHOOK: {
    slug: "stock_alert",
    recipient: "http://mock-sms:8090/webhook/primary",
    priority: "NORMAL",
    payload: { Item: "Sugar", Qty: 2 },
  },
};

const state = {
  apiKey: sessionStorage.getItem(KEY_STORAGE) || "",
  selectedId: "",
  templates: [],
  timer: null,
};

const $ = (id) => document.getElementById(id);

function el(tag, attrs = {}, ...children) {
  const node = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v === null || v === undefined || v === false) continue;
    if (k === "className") node.className = v;
    else if (k === "textContent") node.textContent = v;
    else if (k.startsWith("on") && typeof v === "function") {
      node.addEventListener(k.slice(2).toLowerCase(), v);
    } else if (v === true) {
      node.setAttribute(k, "");
    } else {
      node.setAttribute(k, String(v));
    }
  }
  for (const child of children.flat()) {
    if (child === null || child === undefined || child === false) continue;
    node.appendChild(
      typeof child === "string" || typeof child === "number"
        ? document.createTextNode(String(child))
        : child
    );
  }
  return node;
}

function pillClassForState(val) {
  switch (val) {
    case "CLOSED":
    case "SENT":
    case "SUCCESS":
    case "ok":
      return "pill pill-ok";
    case "HALF_OPEN":
    case "PROCESSING":
    case "CIRCUIT_OPEN_SKIP":
      return "pill pill-warn";
    case "OPEN":
      return "pill pill-err pill-pulse";
    case "DEAD_LETTER":
    case "FAILED":
    case "TIMEOUT":
    case "HTTP_5XX":
    case "HTTP_4XX":
    case "down":
      return "pill pill-err";
    case "QUEUED":
      return "pill pill-info";
    default:
      return "pill pill-muted";
  }
}

function formatTime(iso) {
  if (!iso) return "—";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleTimeString([], { hour12: false });
}

function shortId(id) {
  if (!id) return "—";
  return id.length > 10 ? id.slice(0, 8) + "…" : id;
}

function hasRedactedField(obj) {
  if (!obj || typeof obj !== "object") return false;
  return Object.values(obj).some((v) => v === "***REDACTED***");
}

function setNotice(node, kind, text, actionLabel, onAction) {
  node.hidden = false;
  node.className = "notice notice-" + kind;
  node.replaceChildren(el("span", { textContent: text }));
  if (actionLabel && typeof onAction === "function") {
    node.appendChild(
      el("button", { type: "button", className: "btn btn-ghost", textContent: actionLabel, onclick: onAction })
    );
  }
}

async function apiFetch(path, options = {}) {
  const headers = Object.assign({}, options.headers || {});
  if (state.apiKey) headers["X-API-Key"] = state.apiKey;
  if (options.body && !headers["Content-Type"]) headers["Content-Type"] = "application/json";
  const res = await fetch(path, Object.assign({}, options, { headers }));
  const text = await res.text();
  let data = null;
  try {
    data = text ? JSON.parse(text) : null;
  } catch {
    data = { raw: text };
  }
  return { ok: res.ok, status: res.status, data, text };
}

async function refreshHealthAndMetrics() {
  try {
    const res = await fetch("/healthz");
    const data = await res.json();
    const apiOk = data.status === "ok";
    const apiPill = $("pill-api");
    apiPill.className = pillClassForState(apiOk ? "ok" : "down");
    apiPill.textContent = "API: " + (apiOk ? "ok" : "degraded");

    const pgPill = $("pill-pg");
    pgPill.className = pillClassForState(data.postgres);
    pgPill.textContent = "Postgres: " + data.postgres;

    const rPill = $("pill-redis");
    rPill.className = pillClassForState(data.redis);
    rPill.textContent = "Redis: " + data.redis;
  } catch {
    const apiPill = $("pill-api");
    apiPill.className = "pill pill-err";
    apiPill.textContent = "API: offline";
  }

  try {
    const res = await fetch("/metrics");
    if (!res.ok) return;
    const text = await res.text();
    const rx = /^barta_notifications_total\{status="([^"]+)"\}\s+(\d+)/gm;
    let m;
    while ((m = rx.exec(text)) !== null) {
      const node = $("kpi-" + m[1]);
      if (node) node.textContent = m[2];
    }
  } catch {
    // ignore transient metrics fetch errors
  }
}

function renderBreakers(providers) {
  const grid = $("breakers-grid");
  if (!Array.isArray(providers) || providers.length === 0) {
    grid.replaceChildren(
      el("p", {
        className: "muted small empty-msg",
        textContent: "No breaker snapshots in Redis yet (is the worker container running?).",
      })
    );
    return;
  }
  grid.replaceChildren(
    ...providers.map((p) =>
      el(
        "article",
        { className: "breaker-card state-" + (p.state || "UNKNOWN") },
        el(
          "div",
          { className: "breaker-top" },
          el(
            "div",
            {},
            el("div", { className: "breaker-ch", textContent: p.channel || "—" }),
            el("div", { className: "breaker-name", textContent: p.provider || "—" }),
            el("div", {
              className: "breaker-fb",
              textContent: p.fallback ? "Fallback: " + p.fallback : "No fallback",
            })
          ),
          el("span", { className: pillClassForState(p.state), textContent: p.state || "UNKNOWN" })
        ),
        el(
          "div",
          { className: "breaker-stats" },
          el("div", { className: "breaker-stat" }, el("span", { textContent: "REQ" }), el("strong", { textContent: p.requests ?? 0 })),
          el("div", { className: "breaker-stat" }, el("span", { textContent: "OK" }), el("strong", { textContent: p.total_successes ?? 0 })),
          el("div", { className: "breaker-stat" }, el("span", { textContent: "FAIL" }), el("strong", { textContent: p.total_failures ?? 0 })),
          el("div", { className: "breaker-stat" }, el("span", { textContent: "CONSEC" }), el("strong", { textContent: p.consecutive_failures ?? 0 }))
        ),
        el("div", { className: "muted small", textContent: "Updated " + formatTime(p.updated_at) })
      )
    )
  );
  $("breakers-updated").textContent = "Last sync " + new Date().toLocaleTimeString([], { hour12: false });
}

function renderTemplateSelect() {
  const select = $("send-template-select");
  const prev = select.value;
  const opts = [el("option", { value: "", textContent: "Custom slug…" })];
  for (const t of state.templates) {
    const val = t.channel + "::" + t.slug;
    const vars = Array.isArray(t.required_vars) && t.required_vars.length ? " (" + t.required_vars.join(", ") + ")" : "";
    opts.push(el("option", { value: val, textContent: `${t.channel} · ${t.slug} v${t.version}${vars}` }));
  }
  select.replaceChildren(...opts);
  if ([...select.options].some((o) => o.value === prev)) select.value = prev;
}

function applyChannelDefaults(ch) {
  const cfg = DEFAULT_CHANNEL_CONFIG[ch];
  if (!cfg) return;
  $("send-slug").value = cfg.slug;
  $("send-recipient").value = cfg.recipient;
  $("send-priority").value = cfg.priority;
  $("send-payload").value = JSON.stringify(cfg.payload, null, 2);
}

function renderRecent(items) {
  const tbody = $("recent-tbody");
  $("recent-count").textContent = `${items.length} row${items.length === 1 ? "" : "s"}`;
  if (!items.length) {
    tbody.replaceChildren(
      el("tr", {}, el("td", { colSpan: 8, className: "muted small empty-cell", textContent: "No matching notifications found." }))
    );
    return;
  }
  tbody.replaceChildren(
    ...items.map((n) =>
      el(
        "tr",
        {
          className: "clickable" + (n.id === state.selectedId ? " selected" : ""),
          onclick: () => inspectNotification(n.id),
        },
        el("td", { className: "mono", title: n.id, textContent: shortId(n.id) }),
        el("td", { className: "mono", textContent: n.channel }),
        el("td", { className: "mono", textContent: n.priority }),
        el("td", { className: "mono clip", title: n.recipient || "", textContent: n.recipient || "—" }),
        el("td", {}, el("span", { className: pillClassForState(n.status), textContent: n.status })),
        el("td", { className: "mono", textContent: String(n.attempt_count ?? 0) }),
        el("td", { className: "mono", textContent: n.provider_used || "—" }),
        el("td", { className: "mono", textContent: formatTime(n.updated_at) })
      )
    )
  );
}

function renderInspector(notif, attempts) {
  $("inspector-empty").hidden = true;
  $("inspector-body").hidden = false;

  const meta = $("inspector-meta");
  const cells = [
    ["ID", notif.id],
    ["Status", notif.status],
    ["Channel / Priority", `${notif.channel} · ${notif.priority}`],
    ["Attempts / Provider", `${notif.attempt_count ?? 0} · ${notif.provider_used || "—"}`],
    ["Recipient", notif.recipient || "—"],
    ["Idempotency-Key", notif.idempotency_key || "—"],
  ];
  meta.replaceChildren(
    ...cells.map(([label, value]) =>
      el(
        "div",
        { className: "meta-item" },
        el("span", { textContent: label }),
        label === "Status"
          ? el("div", { className: "meta-pill" }, el("span", { className: pillClassForState(value), textContent: value }))
          : el("strong", { textContent: value })
      )
    )
  );

  $("inspector-payload").textContent = JSON.stringify(notif.redacted_payload || {}, null, 2);

  const replayPanel = $("replay-panel");
  if (notif.status === "DEAD_LETTER") {
    replayPanel.hidden = false;
    const redacted = hasRedactedField(notif.redacted_payload);
    $("replay-hint").textContent = redacted
      ? "Sensitive fields were redacted at rest — supply a fresh JSON payload to replay."
      : "Optional: leave payload blank to replay with stored non-redacted fields.";
  } else {
    replayPanel.hidden = true;
    $("replay-result").hidden = true;
  }

  $("attempt-count-label").textContent = `(${attempts.length})`;
  const list = $("attempts-list");
  if (!attempts.length) {
    list.replaceChildren(el("p", { className: "muted small", textContent: "No delivery attempts logged yet." }));
    return;
  }
  list.replaceChildren(
    ...attempts.map((a) =>
      el(
        "div",
        { className: "attempt-row out-" + (a.outcome || "") },
        el(
          "div",
          { className: "attempt-top" },
          el("strong", { textContent: `#${a.attempt_no} · ${a.provider_name}` }),
          el("span", { className: pillClassForState(a.outcome), textContent: a.outcome })
        ),
        el("div", {
          className: "attempt-meta",
          textContent: `HTTP: ${a.response_status ?? "—"} · Latency: ${a.latency_ms ?? "—"}ms · ${formatTime(a.created_at)}`,
        }),
        a.error_summary ? el("div", { className: "attempt-err", textContent: a.error_summary }) : null
      )
    )
  );
}

async function inspectNotification(id) {
  const cleanId = String(id || "").trim();
  if (!cleanId || !state.apiKey) return;
  state.selectedId = cleanId;
  $("lookup-id").value = cleanId;

  const [nRes, aRes] = await Promise.all([
    apiFetch(`/v1/notifications/${encodeURIComponent(cleanId)}`),
    apiFetch(`/v1/notifications/${encodeURIComponent(cleanId)}/attempts`),
  ]);

  if (!nRes.ok) {
    $("inspector-body").hidden = true;
    $("inspector-empty").hidden = false;
    $("inspector-empty").replaceChildren(
      el("p", { className: "small", textContent: `Lookup failed (${nRes.status}): ${(nRes.data && nRes.data.error) || "not found"}` })
    );
    return;
  }
  renderInspector(nRes.data, Array.isArray(aRes.data) ? aRes.data : []);
  document.querySelectorAll("#recent-tbody tr").forEach((tr) => {
    const first = tr.querySelector("td");
    if (first && first.title === cleanId) tr.classList.add("selected");
    else tr.classList.remove("selected");
  });
}

function setConnectedUI(connected, msg) {
  $("disconnect-btn").hidden = !connected;
  $("send-btn").disabled = !connected;
  $("auth-status").textContent = msg;
}

async function loadProtectedData() {
  if (!state.apiKey) return false;
  const statusFilter = $("status-filter").value;
  const qs = statusFilter ? `?status=${encodeURIComponent(statusFilter)}&limit=25` : "?limit=25";

  const [hRes, nRes, tRes] = await Promise.all([
    apiFetch("/v1/providers/health"),
    apiFetch("/v1/notifications" + qs),
    apiFetch("/v1/templates"),
  ]);

  if (hRes.status === 401 || nRes.status === 401) {
    disconnect("Invalid X-API-Key (401)");
    return false;
  }

  if (hRes.ok && hRes.data) renderBreakers(hRes.data.providers || []);
  if (nRes.ok && nRes.data) renderRecent(nRes.data.notifications || []);
  if (tRes.ok && tRes.data) {
    state.templates = tRes.data.templates || [];
    renderTemplateSelect();
  }
  if (state.selectedId) {
    await inspectNotification(state.selectedId);
  }
  setConnectedUI(true, "Connected · key in sessionStorage");
  return true;
}

function disconnect(reason = "Disconnected · key cleared") {
  state.apiKey = "";
  state.selectedId = "";
  sessionStorage.removeItem(KEY_STORAGE);
  $("api-key-input").value = "";
  setConnectedUI(false, reason);
  $("breakers-grid").replaceChildren(el("p", { className: "muted small empty-msg", textContent: "Connect to load live breaker state." }));
  $("recent-tbody").replaceChildren(el("tr", {}, el("td", { colSpan: 8, className: "muted small empty-cell", textContent: "Connect with an API key to view notifications." })));
  $("recent-count").textContent = "0 rows";
  $("inspector-body").hidden = true;
  $("inspector-empty").hidden = false;
  stopPolling();
}

function stopPolling() {
  if (state.timer) {
    clearInterval(state.timer);
    state.timer = null;
  }
}

function startPolling() {
  stopPolling();
  if (!$("auto-refresh").checked) return;
  state.timer = setInterval(async () => {
    if (document.hidden) return;
    await refreshHealthAndMetrics();
    if (state.apiKey) await loadProtectedData();
  }, 2500);
}

$("auth-form").addEventListener("submit", async (e) => {
  e.preventDefault();
  const key = $("api-key-input").value.trim();
  if (!key) return;
  state.apiKey = key;
  $("auth-status").textContent = "Connecting…";
  const ok = await loadProtectedData();
  if (ok) {
    sessionStorage.setItem(KEY_STORAGE, key);
    startPolling();
  }
});

$("disconnect-btn").addEventListener("click", () => disconnect());

$("refresh-btn").addEventListener("click", async () => {
  await refreshHealthAndMetrics();
  if (state.apiKey) await loadProtectedData();
});

$("auto-refresh").addEventListener("change", () => {
  if ($("auto-refresh").checked) startPolling();
  else stopPolling();
});

$("status-filter").addEventListener("change", () => {
  if (state.apiKey) loadProtectedData();
});

$("send-channel").addEventListener("change", (e) => {
  applyChannelDefaults(e.target.value);
});

$("send-template-select").addEventListener("change", (e) => {
  const val = e.target.value;
  if (!val) return;
  const [channel, slug] = val.split("::");
  const found = state.templates.find((t) => t.channel === channel && t.slug === slug);
  if (!found) return;
  $("send-channel").value = found.channel;
  $("send-slug").value = found.slug;
  const defaults = DEFAULT_CHANNEL_CONFIG[found.channel];
  if (defaults) {
    $("send-recipient").value = defaults.recipient;
    $("send-priority").value = defaults.priority;
  }
  const obj = {};
  for (const v of found.required_vars || []) {
    if (defaults && defaults.payload && v in defaults.payload) obj[v] = defaults.payload[v];
    else obj[v] = v === "Code" ? "482910" : v === "Qty" ? 2 : "sample";
  }
  $("send-payload").value = JSON.stringify(obj, null, 2);
});

$("send-form").addEventListener("submit", async (e) => {
  e.preventDefault();
  const out = $("send-result");
  let payloadObj = {};
  const rawPayload = $("send-payload").value.trim();
  if (rawPayload) {
    try {
      payloadObj = JSON.parse(rawPayload);
    } catch {
      setNotice(out, "err", "Payload must be valid JSON.");
      return;
    }
  }
  const idemKey = $("send-idem").value.trim() || `ops-${Date.now()}-${Math.random().toString(16).slice(2, 6)}`;
  const body = {
    channel: $("send-channel").value,
    priority: $("send-priority").value,
    template_slug: $("send-slug").value.trim(),
    recipient: $("send-recipient").value.trim(),
    payload: payloadObj,
  };

  $("send-btn").disabled = true;
  try {
    const res = await apiFetch("/v1/notifications", {
      method: "POST",
      headers: { "Idempotency-Key": idemKey },
      body: JSON.stringify(body),
    });
    if (res.status === 202) {
      setNotice(out, "ok", `202 Accepted · Queued ${shortId(res.data.id)}`, "Inspect", () => inspectNotification(res.data.id));
      await inspectNotification(res.data.id);
      await loadProtectedData();
      await refreshHealthAndMetrics();
    } else if (res.status === 200) {
      setNotice(out, "warn", `200 OK · Idempotent replay of ${shortId(res.data.id)}`, "Inspect", () => inspectNotification(res.data.id));
      await inspectNotification(res.data.id);
    } else {
      const errMsg = (res.data && res.data.error) || res.text || "Request failed";
      setNotice(out, res.status === 429 ? "warn" : "err", `${res.status} · ${errMsg}`);
    }
  } finally {
    $("send-btn").disabled = !state.apiKey;
  }
});

$("lookup-form").addEventListener("submit", async (e) => {
  e.preventDefault();
  await inspectNotification($("lookup-id").value);
});

$("replay-btn").addEventListener("click", async () => {
  if (!state.selectedId) return;
  const out = $("replay-result");
  const raw = $("replay-payload").value.trim();
  let body = "{}";
  if (raw) {
    try {
      const parsed = JSON.parse(raw);
      body = JSON.stringify({ payload: parsed });
    } catch {
      setNotice(out, "err", "Replay payload must be valid JSON.");
      return;
    }
  }
  const res = await apiFetch(`/v1/notifications/${encodeURIComponent(state.selectedId)}/replay`, {
    method: "POST",
    body,
  });
  if (res.ok) {
    setNotice(out, "ok", `${res.status} · Re-queued for delivery`);
    $("replay-payload").value = "";
    await inspectNotification(state.selectedId);
    await loadProtectedData();
  } else {
    setNotice(out, "err", `${res.status} · ${(res.data && res.data.error) || "Replay failed"}`);
  }
});

(async function init() {
  applyChannelDefaults("EMAIL");
  await refreshHealthAndMetrics();
  if (state.apiKey) {
    $("api-key-input").value = state.apiKey;
    const ok = await loadProtectedData();
    if (ok) startPolling();
  } else {
    startPolling();
  }
})();