// A small orders service: the "old" side of the sample migration.
import http from "node:http";
import pg from "pg";

const pool = new pg.Pool({ connectionString: process.env.DATABASE_URL, max: 20 });
pool.on("error", () => {});
const cols = "id, customer, item, quantity, price, status, created_at, updated_at";

const send = (res, status, body) => {
  res.writeHead(status, { "Content-Type": "application/json" });
  res.end(JSON.stringify(body));
};

const order = (r) => ({
  id: Number(r.id), customer: r.customer, item: r.item, quantity: r.quantity, price: r.price,
  status: r.status, created_at: r.created_at.toISOString(), updated_at: r.updated_at.toISOString(),
});

const read = async (req) => {
  let body = "";
  for await (const chunk of req) {
    body += chunk;
    if (body.length > 65536) throw new Error("too large");
  }
  return JSON.parse(body);
};

const text = (v) => typeof v === "string" && v.length > 0 && v.length <= 200;

const server = http.createServer(async (req, res) => {
  const url = new URL(req.url, "http://x");
  const id = url.pathname.match(/^\/orders\/(\d{1,15})$/)?.[1];
  try {
    if (req.method === "GET" && url.pathname === "/healthz") return send(res, 200, { ok: true });
    if (req.method === "POST" && url.pathname === "/orders") {
      let b;
      try { b = await read(req); } catch { return send(res, 400, { error: "invalid JSON" }); }
      if (!text(b?.customer) || !text(b?.item) || !Number.isInteger(b?.quantity) || b.quantity < 1 || !/^\d{1,10}\.\d{2}$/.test(b?.price))
        return send(res, 400, { error: "invalid order" });
      const key = req.headers["idempotency-key"] || null;
      const r = await pool.query(
        `INSERT INTO orders (customer, item, quantity, price, idempotency_key) VALUES ($1,$2,$3,$4,$5)
         ON CONFLICT (idempotency_key) DO UPDATE SET idempotency_key = excluded.idempotency_key RETURNING ${cols}`,
        [b.customer, b.item, b.quantity, b.price, key]);
      return send(res, 201, order(r.rows[0]));
    }
    if (req.method === "GET" && url.pathname === "/orders") {
      const r = await pool.query(`SELECT ${cols} FROM orders WHERE customer = $1 ORDER BY id DESC LIMIT 20`, [url.searchParams.get("customer") ?? ""]);
      return send(res, 200, { orders: r.rows.map(order) });
    }
    if (id && req.method === "GET") {
      const r = await pool.query(`SELECT ${cols} FROM orders WHERE id = $1`, [id]);
      return r.rows[0] ? send(res, 200, order(r.rows[0])) : send(res, 404, { error: "not found" });
    }
    if (id && req.method === "PATCH") {
      let b;
      try { b = await read(req); } catch { return send(res, 400, { error: "invalid JSON" }); }
      if (!["new", "paid", "shipped"].includes(b?.status)) return send(res, 400, { error: "invalid status" });
      const r = await pool.query(`UPDATE orders SET status = $2, updated_at = now() WHERE id = $1 RETURNING ${cols}`, [id, b.status]);
      return r.rows[0] ? send(res, 200, order(r.rows[0])) : send(res, 404, { error: "not found" });
    }
    send(res, 404, { error: "not found" });
  } catch (e) {
    console.error(JSON.stringify({ level: "error", msg: e.message }));
    send(res, 500, { error: "internal" });
  }
});
server.keepAliveTimeout = 90_000; // longer than the proxy keeps idle connections
server.listen(Number(process.env.PORT ?? 3000));
process.on("SIGTERM", () => server.close(() => pool.end().then(() => process.exit(0))));
