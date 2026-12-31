import express, { NextFunction, Request, Response } from "express";
import { admin, hash, matches, sign, signedIn } from "./auth";
import { pool, transaction } from "./db";
import { HttpError } from "./errors";
import { check, id, rules } from "./validate";

const app = express();
app.disable("x-powered-by");
app.disable("etag");
app.use((_req, res, next) => { res.set("Cache-Control", "no-store"); next(); });
app.use(express.json({ limit: "20kb" }));

const product = (p: any) => ({
  id: Number(p.id), name: p.name, description: p.description, price: Number(p.price), inStock: p.stock > 0,
  tags: p.tags, updatedAt: p.updated_at,
});

app.get("/healthz", async (_req, res) => {
  await pool.query("SELECT 1");
  res.json({ status: "ok" });
});

app.post("/auth/register", async (req, res) => {
  const b = check(req.body, { email: rules.email, name: rules.text(1, 80), password: rules.text(8, 100) });
  const r = await pool.query("INSERT INTO users (email, name, password) VALUES (lower($1), $2, $3) ON CONFLICT (email) DO NOTHING RETURNING id, email, name, role",
    [b.email, b.name.trim(), await hash(b.password)]);
  if (r.rowCount === 0) throw new HttpError(409, "this email address is taken");
  res.status(201).location("/me").json({ user: r.rows[0], token: sign(r.rows[0]) });
});

app.post("/auth/login", async (req, res) => {
  const b = check(req.body, { email: rules.email, password: rules.text(1, 100) });
  const { rows: [u] } = await pool.query("SELECT id, role, password FROM users WHERE email = lower($1)", [b.email]);
  if (!u || !(await matches(b.password, u.password))) throw new HttpError(401, "wrong email address or password");
  res.json({ token: sign(u), expiresIn: 3600 });
});

app.get("/me", signedIn, async (req, res) => {
  const { rows: [u] } = await pool.query("SELECT id, email, name, role, created_at FROM users WHERE id = $1", [req.user!.id]);
  if (!u) throw new HttpError(404, "not found");
  res.json(u);
});

app.get("/products", async (req, res) => {
  const page = Math.max(1, parseInt(String(req.query.page ?? "1"), 10) || 1);
  const limit = Math.min(50, Math.max(1, parseInt(String(req.query.limit ?? "10"), 10) || 10));
  const sort = ({ price: "price, id", "-price": "price DESC, id", name: "name COLLATE \"C\", id" } as Record<string, string>)[String(req.query.sort)] ?? "id";
  const tags = ([] as unknown[]).concat(req.query.tag ?? []).map(String);
  const where = "NOT archived AND ($1 = '' OR name ILIKE '%' || $1 || '%') AND tags @> $2::text[]";
  const args = [String(req.query.q ?? ""), tags];
  const [list, count] = await Promise.all([
    pool.query(`SELECT * FROM products WHERE ${where} ORDER BY ${sort} LIMIT $3 OFFSET $4`, [...args, limit, (page - 1) * limit]),
    pool.query(`SELECT count(*) FROM products WHERE ${where}`, args),
  ]);
  const total = Number(count.rows[0].count);
  if (page * limit < total) res.set("Link", `</products?page=${page + 1}&limit=${limit}>; rel="next"`);
  res.json({ items: list.rows.map(product), page, pages: Math.ceil(total / limit), total });
});

app.get("/products/:id", async (req, res) => {
  const { rows: [p] } = await pool.query("SELECT * FROM products WHERE id = $1 AND NOT archived", [id(req.params.id)]);
  if (!p) throw new HttpError(404, "not found");
  res.json(product(p));
});

const fields = { name: rules.text(1, 120), price: rules.money, stock: rules.whole(0, 1e6) };
const extra = { description: rules.text(0, 2000), tags: rules.tags };

app.post("/products", signedIn, admin, async (req, res) => {
  const b = check(req.body, fields, extra, ["description"]);
  const { rows: [p] } = await pool.query("INSERT INTO products (name, price, stock, description, tags) VALUES ($1, $2, $3, $4, $5) RETURNING *",
    [b.name, b.price, b.stock, b.description, b.tags ?? []]);
  res.status(201).location(`/products/${p.id}`).json(product(p));
});

app.patch("/products/:id", signedIn, admin, async (req, res) => {
  const b = check(req.body, {}, { ...fields, ...extra }, ["description"]);
  const names = Object.keys(b);
  if (names.length === 0) throw new HttpError(400, "nothing to change");
  const set = names.map((n, i) => `${n} = $${i + 2}`).join(", ");
  const { rows: [p] } = await pool.query(`UPDATE products SET ${set}, updated_at = now() WHERE id = $1 AND NOT archived RETURNING *`,
    [id(req.params.id as string), ...names.map((n) => b[n])]);
  if (!p) throw new HttpError(404, "not found");
  res.json(product(p));
});

app.delete("/products/:id", signedIn, admin, async (req, res) => {
  const r = await pool.query("UPDATE products SET archived = true WHERE id = $1 AND NOT archived", [id(req.params.id as string)]);
  if (r.rowCount === 0) throw new HttpError(404, "not found");
  res.status(204).end();
});

const cart = async (user: string) => {
  const { rows } = await pool.query(`SELECT c.product_id, c.quantity, p.name, p.price FROM cart_items c JOIN products p ON p.id = c.product_id
    WHERE c.user_id = $1 AND NOT p.archived ORDER BY c.product_id`, [user]);
  const items = rows.map((r) => ({ productId: Number(r.product_id), name: r.name, quantity: r.quantity, sum: Math.round(Number(r.price) * 100) * r.quantity / 100 }));
  return { items, total: Math.round(items.reduce((s, i) => s + i.sum, 0) * 100) / 100 };
};

app.get("/cart", signedIn, async (req, res) => { res.json(await cart(req.user!.id)); });

app.put("/cart/items/:productId", signedIn, async (req, res) => {
  const pid = id(req.params.productId as string);
  const b = check(req.body, { quantity: rules.whole(1, 99) });
  const r = await pool.query(`INSERT INTO cart_items (user_id, product_id, quantity) SELECT $1, id, $3 FROM products WHERE id = $2 AND NOT archived
    ON CONFLICT (user_id, product_id) DO UPDATE SET quantity = excluded.quantity`, [req.user!.id, pid, b.quantity]);
  if (r.rowCount === 0) throw new HttpError(404, "not found");
  res.json(await cart(req.user!.id));
});

app.delete("/cart/items/:productId", signedIn, async (req, res) => {
  await pool.query("DELETE FROM cart_items WHERE user_id = $1 AND product_id = $2", [req.user!.id, id(req.params.productId as string)]);
  res.json(await cart(req.user!.id));
});

const order = (o: any) => ({ id: Number(o.id), status: o.status, total: o.total, createdAt: o.created_at });

app.post("/orders", signedIn, async (req, res) => {
  const o = await transaction(async (c) => {
    const { rows } = await c.query(`SELECT p.id, p.name, p.price, p.stock, c.quantity FROM cart_items c JOIN products p ON p.id = c.product_id
      WHERE c.user_id = $1 AND NOT p.archived ORDER BY p.id FOR UPDATE`, [req.user!.id]);
    if (rows.length === 0) throw new HttpError(400, "the cart is empty");
    const short = rows.filter((r) => r.stock < r.quantity);
    if (short.length > 0) throw new HttpError(409, "not enough in stock", Object.fromEntries(short.map((r) => [r.id, `${r.name}: ${r.stock} left`])));
    const cents = rows.reduce((s, r) => s + Math.round(Number(r.price) * 100) * r.quantity, 0);
    const { rows: [o] } = await c.query("INSERT INTO orders (user_id, total) VALUES ($1, $2) RETURNING *", [req.user!.id, (cents / 100).toFixed(2)]);
    for (const r of rows) {
      await c.query("INSERT INTO order_items (order_id, product_id, quantity, price) VALUES ($1, $2, $3, $4)", [o.id, r.id, r.quantity, r.price]);
      await c.query("UPDATE products SET stock = stock - $2 WHERE id = $1", [r.id, r.quantity]);
    }
    await c.query("DELETE FROM cart_items WHERE user_id = $1", [req.user!.id]);
    return o;
  });
  res.status(201).location(`/orders/${o.id}`).json(order(o));
});

app.get("/orders", signedIn, async (req, res) => {
  const { rows } = await pool.query("SELECT * FROM orders WHERE user_id = $1 ORDER BY id DESC LIMIT 100", [req.user!.id]);
  res.json({ orders: rows.map(order) });
});

const own = "FROM orders WHERE id = $1 AND (user_id = $2 OR $3)";

app.get("/orders/:id", signedIn, async (req, res) => {
  const { rows: [o] } = await pool.query(`SELECT * ${own}`, [id(req.params.id as string), req.user!.id, req.user!.role === "admin"]);
  if (!o) throw new HttpError(404, "not found");
  const { rows } = await pool.query("SELECT product_id, quantity, price FROM order_items WHERE order_id = $1 ORDER BY product_id", [o.id]);
  res.json({ ...order(o), items: rows });
});

app.post("/orders/:id/cancel", signedIn, async (req, res) => {
  const o = await transaction(async (c) => {
    const { rows: [o] } = await c.query(`SELECT * ${own} FOR UPDATE`, [id(req.params.id as string), req.user!.id, req.user!.role === "admin"]);
    if (!o) throw new HttpError(404, "not found");
    if (o.status !== "placed") throw new HttpError(409, `the order is ${o.status}`);
    await c.query("UPDATE products p SET stock = stock + i.quantity FROM order_items i WHERE i.order_id = $1 AND p.id = i.product_id", [o.id]);
    const { rows: [n] } = await c.query("UPDATE orders SET status = 'cancelled' WHERE id = $1 RETURNING *", [o.id]);
    return n;
  });
  res.json(order(o));
});

app.use((_req, _res) => { throw new HttpError(404, "no such page"); });

app.use((err: any, _req: Request, res: Response, _next: NextFunction) => {
  if (err instanceof HttpError) { res.status(err.status).json({ error: err.message, fields: err.fields }); return; }
  if (err.type === "entity.parse.failed") { res.status(400).json({ error: "invalid JSON" }); return; }
  if (err.type === "entity.too.large") { res.status(413).json({ error: "too large" }); return; }
  if (err.status >= 400 && err.status < 500) { res.status(err.status).json({ error: "bad request" }); return; }
  console.error(JSON.stringify({ level: "error", msg: err.message }));
  res.status(500).json({ error: "internal" });
});

const server = app.listen(Number(process.env.PORT ?? 3000));
process.on("SIGTERM", () => server.close(() => pool.end().then(() => process.exit(0))));
