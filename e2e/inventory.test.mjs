// Browser end-to-end tests against `docker compose up` (default http://localhost:8080, override
// with E2E_BASE_URL; the write key with E2E_API_KEY). Screenshots go to docs/screenshots/.
import { test, before, after } from "node:test";
import assert from "node:assert/strict";
import { mkdirSync } from "node:fs";
import { createRequire } from "node:module";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const require = createRequire(import.meta.url);
const { chromium } = require("playwright");

const BASE = (process.env.E2E_BASE_URL || "http://localhost:8080").replace(/\/$/, "");
const KEY = process.env.E2E_API_KEY || "dev-key-change-me-0123456789";
const SHOTS = join(dirname(fileURLToPath(import.meta.url)), "..", "docs", "screenshots");
const VIEWPORT = { width: 1280, height: 800 };
mkdirSync(SHOTS, { recursive: true });

let browser;
before(async () => { browser = await chromium.launch(); });
after(async () => { await browser?.close(); });

async function newPage(opts = {}) {
  const ctx = await browser.newContext({ viewport: VIEWPORT, ...opts });
  return ctx.newPage();
}

async function api(method, path, body, key = KEY) {
  const res = await fetch(BASE + path, {
    method,
    headers: { "Content-Type": "application/json", ...(key ? { Authorization: "Bearer " + key } : {}) },
    body: body ? JSON.stringify(body) : undefined,
  });
  return { status: res.status, body: await res.json().catch(() => null) };
}

const uniq = (p) => `${p}-${Date.now().toString(36).toUpperCase()}`;

test("health endpoint reports the database, uncached", async () => {
  const res = await fetch(`${BASE}/health`);
  assert.equal(res.status, 200);
  assert.deepEqual(await res.json(), { status: "ok", checks: { db: "ok" } });
  assert.equal(res.headers.get("cache-control"), "no-store");
});

test("home page lists seeded products with security headers (light screenshot)", async () => {
  const page = await newPage({ colorScheme: "light" });
  const res = await page.goto(BASE + "/");
  assert.equal(res.status(), 200);
  const h = res.headers();
  assert.match(h["content-security-policy"], /frame-ancestors 'none'/);
  assert.equal(h["x-content-type-options"], "nosniff");
  await page.getByRole("heading", { name: "Inventory", level: 1 }).waitFor();
  await page.getByRole("link", { name: "KB-ERGO-01" }).waitFor();
  await page.locator("#low-live[data-state=live]").waitFor();
  assert.equal(await page.evaluate(() => document.documentElement.getAttribute("data-theme")), null);
  await page.screenshot({ path: join(SHOTS, "home-light.png") });
  await page.context().close();
});

test("browse: search filters the list and the product page shows stock per warehouse", async () => {
  const page = await newPage({ colorScheme: "light" });
  await page.goto(BASE + "/");
  await page.getByRole("searchbox", { name: "Search SKU or name" }).fill("cable");
  await page.getByRole("button", { name: "Search" }).click();
  await page.waitForURL(/q=cable/);
  const rows = page.locator("table.data tbody tr");
  assert.equal(await rows.count(), 1);
  await page.getByRole("link", { name: "CBL-USBC-2M" }).click();
  await page.getByRole("heading", { name: "USB-C cable 2 m" }).waitFor();
  const levels = page.getByRole("table").first();
  await levels.getByText("BER-1").waitFor();
  await levels.getByText("NYC-1").waitFor();
  assert.equal(await page.getByTestId("on-hand").textContent(), "435");
  await page.context().close();
});

test("movement via the UI with an API key updates stock; overselling shows an error", async () => {
  const created = await api("POST", "/api/v1/products", { sku: uniq("E2E"), name: "E2E pallet jack", price_minor: 34900, currency: "EUR", low_stock_threshold: 2 });
  assert.equal(created.status, 201);
  const p = created.body;

  const page = await newPage({ colorScheme: "light" });
  await page.goto(`${BASE}/products/${p.id}`);
  const result = page.locator("#movement-result");

  // A wrong key is rejected by the API and explained in the form.
  await page.getByLabel("API key").fill("not-the-right-key-123");
  await page.getByLabel("Quantity").fill("5");
  await page.getByRole("button", { name: "Apply movement" }).click();
  await page.getByRole("alert").filter({ hasText: "API key rejected" }).waitFor();

  await page.getByLabel("API key").fill(KEY);
  await page.getByLabel("Kind").selectOption("receive");
  await page.getByLabel("Quantity").fill("5");
  await page.getByLabel(/Reference/).fill("PO-E2E");
  await page.getByRole("button", { name: "Apply movement" }).click();
  await result.filter({ hasText: "Applied receive +5" }).waitFor();
  await page.getByTestId("on-hand").filter({ hasText: /^5$/ }).waitFor();
  // The stock table and the history update in place, without a reload.
  await page.locator("#levels [data-level]").filter({ hasText: /^5$/ }).waitFor();
  assert.equal(await page.locator("#movements tbody tr").count(), 1);

  await page.getByLabel("Kind").selectOption("ship");
  await page.getByLabel("Quantity").fill("6");
  await page.getByRole("button", { name: "Apply movement" }).click();
  const err = page.getByRole("alert").filter({ hasText: "Insufficient stock: only 5 available, 6 requested." });
  await err.waitFor();
  assert.match(await result.getAttribute("class"), /fail/);
  await page.screenshot({ path: join(SHOTS, "movement-error.png") });

  // The stock did not change and the history shows exactly one movement by the key's label.
  await page.reload();
  assert.equal(await page.getByTestId("on-hand").textContent(), "5");
  const moves = page.locator("#movements tbody tr");
  assert.equal(await moves.count(), 1);
  assert.match(await moves.first().textContent(), /receive.*\+5.*PO-E2E.*key-1/s);
  await page.evaluate(() => window.scrollTo(0, 0));
  await page.screenshot({ path: join(SHOTS, "product.png") });

  // Client-side validation errors from the API are shown too (quantity 0).
  await page.getByLabel("API key").fill(KEY);
  await page.getByLabel("Quantity").fill("0");
  await page.getByRole("button", { name: "Apply movement" }).click();
  await page.getByRole("alert").filter({ hasText: "quantity" }).waitFor();
  await page.context().close();
});

test("low-stock panel updates live from LISTEN/NOTIFY without a reload", async () => {
  const page = await newPage({ colorScheme: "light" });
  await page.goto(BASE + "/");
  await page.locator("#low-live[data-state=live]").waitFor();

  const created = await api("POST", "/api/v1/products", { sku: uniq("LIVE"), name: "Live low-stock item", price_minor: 500, currency: "USD", low_stock_threshold: 4 });
  assert.equal(created.status, 201);
  const item = page.locator(`#low-stock li[data-product="${created.body.id}"]`);
  await item.waitFor({ timeout: 5000 });
  assert.match(await item.textContent(), /0 \/ 4/);

  const { body: ws } = await api("GET", "/api/v1/warehouses", null, "");
  const moved = await api("POST", "/api/v1/movements", { product_id: created.body.id, warehouse_id: ws.data[0].id, kind: "receive", quantity: 9 });
  assert.equal(moved.status, 201);
  await item.waitFor({ state: "detached", timeout: 5000 });
  await page.context().close();
});

test("/metrics exposes HTTP route and inventory counters", async () => {
  const res = await fetch(BASE + "/metrics");
  assert.equal(res.status, 200);
  const text = await res.text();
  assert.match(text, /http_requests_total\{code="201",method="POST",route="\/api\/v1\/movements"\} \d+/);
  assert.match(text, /http_requests_total\{code="409",method="POST",route="\/api\/v1\/movements"\} \d+/);
  assert.match(text, /inventory_movements_rejected_total\{reason="insufficient_stock"\} \d+/);
  assert.match(text, /inventory_movements_total\{api="rest",kind="receive"\} \d+/);
  assert.match(text, /^inventory_products \d+$/m);
  assert.match(text, /^inventory_low_stock_products \d+$/m);
  assert.match(text, /http_request_duration_seconds_bucket\{method="GET",route="\/",le="0\.1"\}/);
});

test("dark mode follows the system and the toggle persists (dark screenshot)", async () => {
  const page = await newPage({ colorScheme: "dark" });
  await page.goto(BASE + "/");
  await page.locator("#low-live[data-state=live]").waitFor();
  const bg = await page.evaluate(() => getComputedStyle(document.body).backgroundColor);
  assert.equal(bg, "rgb(11, 18, 32)");
  await page.screenshot({ path: join(SHOTS, "home-dark.png") });

  const toggle = page.getByRole("button", { name: "Switch to light mode" });
  await toggle.click();
  assert.equal(await page.evaluate(() => document.documentElement.getAttribute("data-theme")), "light");
  await page.reload();
  assert.equal(await page.evaluate(() => document.documentElement.getAttribute("data-theme")), "light");
  assert.notEqual(await page.evaluate(() => getComputedStyle(document.body).backgroundColor), "rgb(11, 18, 32)");
  await page.getByRole("button", { name: "Switch to dark mode" }).waitFor();
  await page.context().close();
});

test("REST writes without a key are refused; validation errors list the fields", async () => {
  const noKey = await api("POST", "/api/v1/warehouses", { code: "X-1", name: "x" }, "");
  assert.equal(noKey.status, 401);
  const bad = await api("POST", "/api/v1/products", { sku: "?", name: "", price_minor: -1, currency: "XXX" });
  assert.equal(bad.status, 400);
  assert.equal(bad.body.error.code, "validation_failed");
  assert.deepEqual(bad.body.error.details.fields.map((f) => f.field).sort(), ["currency", "name", "price_minor", "sku"]);
});
