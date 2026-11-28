// Progressive enhancements: dark-mode toggle, movement form (calls the REST API), live low-stock list (SSE).
(function () {
  "use strict";
  var root = document.documentElement;
  var media = window.matchMedia("(prefers-color-scheme: dark)");

  function currentTheme() {
    var t = root.getAttribute("data-theme");
    if (t === "light" || t === "dark") return t;
    return media.matches ? "dark" : "light";
  }
  function syncToggle() {
    var btn = document.getElementById("theme-toggle");
    if (!btn) return;
    var dark = currentTheme() === "dark";
    btn.setAttribute("aria-label", dark ? "Switch to light mode" : "Switch to dark mode");
    btn.setAttribute("aria-pressed", dark ? "true" : "false");
  }
  var toggle = document.getElementById("theme-toggle");
  if (toggle) {
    toggle.addEventListener("click", function () {
      var next = currentTheme() === "dark" ? "light" : "dark";
      root.setAttribute("data-theme", next);
      try { localStorage.setItem("theme", next); } catch (e) { /* storage unavailable */ }
      syncToggle();
    });
  }
  if (media.addEventListener) media.addEventListener("change", syncToggle);
  syncToggle();

  function fmt(n) { return Number(n).toLocaleString("en-US"); }

  function cell(text, cls) {
    var td = document.createElement("td");
    if (cls) td.className = cls;
    td.textContent = text;
    return td;
  }
  function when(iso) {
    var t = document.createElement("time");
    t.setAttribute("datetime", iso);
    t.textContent = new Date(iso).toUTCString().replace(/:\d\d GMT$/, " UTC").replace(/^\w+, /, "");
    var td = document.createElement("td");
    td.appendChild(t);
    return td;
  }
  function reveal(tableId, hintId) {
    var table = document.getElementById(tableId), hint = document.getElementById(hintId);
    if (table) table.hidden = false;
    if (hint) hint.hidden = true;
    return table;
  }
  // Product page: update or add the warehouse row and prepend the movement to the history.
  function renderLevel(l) {
    var key = l.product_id + "-" + l.warehouse_id;
    var existing = document.querySelector('[data-level="' + key + '"]');
    if (existing) { existing.textContent = fmt(l.quantity); return; }
    var table = reveal("levels", "levels-empty");
    if (!table) return;
    var tr = document.createElement("tr");
    tr.setAttribute("data-row", key);
    var wh = document.createElement("td");
    var code = document.createElement("span");
    code.className = "mono";
    code.textContent = l.warehouse_code;
    wh.append(code, " " + l.warehouse_name);
    var qty = cell(fmt(l.quantity), "num");
    qty.setAttribute("data-level", key);
    tr.append(wh, qty, when(l.updated_at));
    table.tBodies[0].appendChild(tr);
  }
  function renderMovement(m, l) {
    var table = reveal("movements", "movements-empty");
    if (!table) return;
    var tr = document.createElement("tr");
    var kind = document.createElement("span");
    kind.className = "kind kind-" + m.kind;
    kind.textContent = m.kind;
    var k = document.createElement("td");
    k.appendChild(kind);
    tr.append(when(m.created_at), k, cell(l.warehouse_code, "mono"),
      cell((m.quantity_delta > 0 ? "+" : "") + fmt(m.quantity_delta), "num"), cell(fmt(m.quantity_after), "num"),
      cell(m.reference), cell(m.actor, "mono"));
    table.tBodies[0].insertBefore(tr, table.tBodies[0].firstChild);
  }

  // ---- movement form ----
  var form = document.getElementById("movement-form");
  if (form) {
    var keyInput = form.querySelector("#api-key");
    var result = document.getElementById("movement-result");
    try { keyInput.value = sessionStorage.getItem("inventory_api_key") || ""; } catch (e) { /* ignore */ }

    function show(ok, text) {
      result.className = "result " + (ok ? "ok" : "fail");
      result.setAttribute("role", ok ? "status" : "alert");
      result.textContent = text;
    }

    form.addEventListener("submit", function (ev) {
      ev.preventDefault();
      var key = keyInput.value.trim();
      if (!key) { show(false, "Enter an API key to record a movement."); keyInput.focus(); return; }
      try { sessionStorage.setItem("inventory_api_key", key); } catch (e) { /* ignore */ }
      var qty = parseInt(form.quantity.value, 10);
      var body = {
        product_id: parseInt(form.product_id.value, 10),
        warehouse_id: parseInt(form.warehouse_id.value, 10),
        kind: form.kind.value,
        quantity: isNaN(qty) ? 0 : qty,
        reference: form.reference.value.trim()
      };
      var btn = form.querySelector("button[type=submit]");
      btn.disabled = true;
      fetch("/api/v1/movements", {
        method: "POST",
        headers: { "Content-Type": "application/json", "Authorization": "Bearer " + key },
        body: JSON.stringify(body)
      }).then(function (res) {
        return res.json().catch(function () { return {}; }).then(function (data) { return { res: res, data: data }; });
      }).then(function (r) {
        if (r.res.ok) {
          var m = r.data.movement, l = r.data.level;
          var sign = m.quantity_delta > 0 ? "+" : "";
          show(true, "Applied " + m.kind + " " + sign + fmt(m.quantity_delta) + " at " + l.warehouse_code + ". Now " + fmt(l.quantity) + " there.");
          renderLevel(l);
          renderMovement(m, l);
          return fetch("/api/v1/products/" + l.product_id).then(function (p) { return p.json(); }).then(function (p) {
            document.querySelectorAll('[data-total="' + p.id + '"]').forEach(function (el) { el.textContent = fmt(p.on_hand); });
          });
        }
        var e = r.data.error || {};
        var msg = e.message || ("Request failed (" + r.res.status + ")");
        if (e.code === "insufficient_stock") msg = "Insufficient stock: only " + fmt(e.details.available) + " available, " + fmt(e.details.requested) + " requested.";
        else if (r.res.status === 401) msg = "API key rejected: " + msg;
        else if (r.res.status === 429) msg = "Too many writes with this key. Retry in " + (r.res.headers.get("Retry-After") || "a few") + " s.";
        show(false, msg);
      }).catch(function () {
        show(false, "Network error: the request did not reach the server.");
      }).then(function () { btn.disabled = false; });
    });
  }

  // ---- live low-stock list ----
  var list = document.getElementById("low-stock");
  if (list && window.EventSource) {
    var live = document.getElementById("low-live");
    var empty = document.getElementById("low-empty");
    var pending = null; // items received during a (re)sync

    function setLive(state, text) { live.setAttribute("data-state", state); live.textContent = text; }
    function itemNode(it) {
      var li = document.createElement("li");
      li.setAttribute("data-product", it.product_id);
      var a = document.createElement("a");
      a.href = "/products/" + it.product_id;
      a.textContent = it.sku;
      var name = document.createElement("span");
      name.className = "low-name";
      name.textContent = it.name;
      var badge = document.createElement("span");
      badge.className = "badge badge-low";
      badge.textContent = fmt(it.on_hand) + " / " + fmt(it.threshold);
      li.append(a, " ", name, " ", badge);
      return li;
    }
    function refreshEmpty() { empty.hidden = list.children.length > 0; }
    function upsert(it, flash) {
      var node = itemNode(it);
      if (flash) node.classList.add("flash");
      var old = list.querySelector('[data-product="' + it.product_id + '"]');
      if (old) list.replaceChild(node, old); else list.appendChild(node);
      refreshEmpty();
    }
    function remove(it) {
      var old = list.querySelector('[data-product="' + it.product_id + '"]');
      if (old) old.remove();
      refreshEmpty();
    }

    var es = new EventSource(list.getAttribute("data-stream"));
    es.addEventListener("open", function () { pending = []; setLive("connecting", "syncing…"); });
    es.addEventListener("snapshot", function (e) { if (pending) pending.push(JSON.parse(e.data)); });
    es.addEventListener("synced", function () {
      list.replaceChildren();
      (pending || []).forEach(function (it) { upsert(it, false); });
      pending = null;
      refreshEmpty();
      setLive("live", "live");
    });
    es.addEventListener("low", function (e) { upsert(JSON.parse(e.data), true); });
    es.addEventListener("recovered", function (e) { remove(JSON.parse(e.data)); });
    es.addEventListener("error", function () { setLive("connecting", "reconnecting…"); });
  }
})();
