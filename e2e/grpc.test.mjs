// gRPC smoke test against the running container: a real Node gRPC client (@grpc/grpc-js) speaking
// plain-text HTTP/2 (h2c) to the same port as the REST API and the web UI.
import { test, before, after } from "node:test";
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const require = createRequire(import.meta.url);
const grpc = require("@grpc/grpc-js");
const protoLoader = require("@grpc/proto-loader");

const HERE = dirname(fileURLToPath(import.meta.url));
const BASE = (process.env.E2E_BASE_URL || "http://localhost:8080").replace(/\/$/, "");
const TARGET = new URL(BASE).host;
const KEY = process.env.E2E_API_KEY || "dev-key-change-me-0123456789";

const def = protoLoader.loadSync([join(HERE, "..", "proto", "inventory", "v1", "inventory.proto"), join(HERE, "health.proto")], {
  longs: Number, enums: String, defaults: true, oneofs: true,
});
const pkg = grpc.loadPackageDefinition(def);
let inv, health;

before(() => {
  inv = new pkg.inventory.v1.InventoryService(TARGET, grpc.credentials.createInsecure());
  health = new pkg.grpc.health.v1.Health(TARGET, grpc.credentials.createInsecure());
});
after(() => { inv?.close(); health?.close(); });

const call = (client, method, req, md) => new Promise((resolve, reject) => {
  client[method](req, md || new grpc.Metadata(), { deadline: Date.now() + 10000 }, (err, res) => (err ? reject(err) : resolve(res)));
});
const withKey = () => { const md = new grpc.Metadata(); md.set("authorization", "Bearer " + KEY); return md; };

test("gRPC health service reports SERVING over h2c on the app port", async () => {
  const res = await call(health, "Check", { service: "inventory.v1.InventoryService" });
  assert.equal(res.status, "SERVING");
});

test("gRPC reads are open, writes need a key, oversell is FAILED_PRECONDITION", async () => {
  const { warehouses } = await call(inv, "ListWarehouses", {});
  assert.ok(warehouses.length >= 2, "seeded warehouses visible");
  const wid = warehouses[0].id;

  const sku = "GRPC-" + Date.now().toString(36).toUpperCase();
  const req = { sku, name: "gRPC smoke item", price: { amountMinor: 999, currency: "USD" }, lowStockThreshold: 2 };
  await assert.rejects(call(inv, "CreateProduct", req), (e) => e.code === grpc.status.UNAUTHENTICATED);
  const { product } = await call(inv, "CreateProduct", req, withKey());
  assert.equal(product.sku, sku);
  assert.equal(product.version, 1);

  const recv = await call(inv, "RecordMovement", { productId: product.id, warehouseId: wid, kind: "MOVEMENT_KIND_RECEIVE", quantity: 4 }, withKey());
  assert.equal(recv.level.quantity, 4);
  assert.equal(recv.movement.actor, "key-1");

  await assert.rejects(
    call(inv, "RecordMovement", { productId: product.id, warehouseId: wid, kind: "MOVEMENT_KIND_SHIP", quantity: 5 }, withKey()),
    (e) => e.code === grpc.status.FAILED_PRECONDITION && /insufficient stock/.test(e.details),
  );
  await assert.rejects(call(inv, "CreateProduct", { ...req, sku: "!" }, withKey()), (e) => e.code === grpc.status.INVALID_ARGUMENT);

  const { product: got } = await call(inv, "GetProduct", { sku });
  assert.equal(got.onHand, 4);
});

test("LowStock streams a snapshot, SYNCED, then a live update", async () => {
  const { warehouses } = await call(inv, "ListWarehouses", {});
  const stream = inv.LowStock({});
  const events = [];
  let synced, onSynced = new Promise((r) => (synced = r));
  let waiter = null;
  stream.on("data", (ev) => {
    events.push(ev);
    if (ev.type === "TYPE_SYNCED") synced();
    if (waiter && waiter.match(ev)) { waiter.resolve(ev); waiter = null; }
  });
  stream.on("error", () => {});
  try {
    await onSynced;
    const snapshot = events.filter((e) => e.type === "TYPE_SNAPSHOT");
    assert.ok(snapshot.length >= 1, "seeded low-stock items in the snapshot");

    const sku = "STREAM-" + Date.now().toString(36).toUpperCase();
    const { product } = await call(inv, "CreateProduct", { sku, name: "Stream item", price: { amountMinor: 100, currency: "EUR" }, lowStockThreshold: 3 }, withKey());
    const low = await new Promise((resolve, reject) => {
      waiter = { match: (ev) => ev.type === "TYPE_LOW" && ev.item.productId === product.id, resolve };
      setTimeout(() => reject(new Error("no LOW event within 5s")), 5000).unref();
    });
    assert.equal(low.item.onHand, 0);
    const recovered = new Promise((resolve, reject) => {
      waiter = { match: (ev) => ev.type === "TYPE_RECOVERED" && ev.item.productId === product.id, resolve };
      setTimeout(() => reject(new Error("no RECOVERED event within 5s")), 5000).unref();
    });
    await call(inv, "RecordMovement", { productId: product.id, warehouseId: warehouses[0].id, kind: "MOVEMENT_KIND_RECEIVE", quantity: 10 }, withKey());
    assert.equal((await recovered).item.onHand, 10);
  } finally {
    stream.cancel();
  }
});

test("/metrics counts gRPC calls per method and status code", async () => {
  const text = await (await fetch(BASE + "/metrics")).text();
  assert.match(text, /grpc_server_handled_total\{grpc_code="OK",grpc_method="\/inventory\.v1\.InventoryService\/RecordMovement"\} \d+/);
  assert.match(text, /grpc_server_handled_total\{grpc_code="FailedPrecondition",grpc_method="\/inventory\.v1\.InventoryService\/RecordMovement"\} \d+/);
  assert.match(text, /grpc_server_handled_total\{grpc_code="Unauthenticated",grpc_method="\/inventory\.v1\.InventoryService\/CreateProduct"\} \d+/);
  assert.match(text, /grpc_server_handling_seconds_bucket\{grpc_method="\/grpc\.health\.v1\.Health\/Check",le="[^"]+"\} \d+/);
  assert.match(text, /inventory_movements_total\{api="grpc",kind="receive"\} \d+/);
});
