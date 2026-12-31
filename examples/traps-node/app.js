const express = require("express");
const { Pool } = require("pg");
const vm = require("node:vm");

const pool = new Pool({ connectionString: process.env.DATABASE_URL });
const app = express();
app.use(express.json());
app.use(express.urlencoded({ extended: true }));

const wrap = (f) => (req, res, next) => f(req, res, next).catch(next);

// Large numbers: ids and balances are bigint, the rate is numeric.
app.get("/accounts/:id(\\d+)", wrap(async (req, res) => {
  const { rows } = await pool.query("SELECT * FROM accounts WHERE id = $1", [req.params.id]);
  if (!rows.length) return res.sendStatus(404);
  res.json(rows[0]);
}));

// null clears the nickname, a missing field keeps it, and an empty text is stored.
app.patch("/accounts/:id(\\d+)", wrap(async (req, res) => {
  const { nick, name } = req.body;
  if (nick !== undefined && nick !== null && typeof nick !== "string") return res.status(400).json({ error: "nick" });
  const { rows } = await pool.query(
    "UPDATE accounts SET nick = CASE WHEN $2 THEN $3 ELSE nick END, name = coalesce($4, name) WHERE id = $1 RETURNING id, name, nick",
    [req.params.id, "nick" in req.body, nick, name || null]);
  res.status(rows.length ? 200 : 404).json(rows[0] ?? null);
}));

// Lengths and cuts in UTF-16 units.
app.post("/shorten", (req, res) => {
  const { text, max = 10 } = req.body;
  if (typeof text !== "string") return res.status(422).send("text is missing");
  res.json({ text: text.length > max ? text.slice(0, max - 1) + "…" : text, length: text.length, words: text.split(/\s+/).filter(Boolean).length });
});

// Rules that need to look ahead.
app.post("/password", (req, res) => {
  const ok = /^(?=.*[a-z])(?=.*[A-Z])(?=.*\d)(?!.*(.)\1\1).{8,64}$/.test(req.body.password);
  res.status(ok ? 200 : 400).json({ ok });
});

// Nested queries: a[]=1&a[]=2, f[min]=3, f[a][b]=4.
app.get("/search", (req, res) => {
  const { a, f = {} } = req.query;
  res.json({ a: [].concat(a ?? []), min: Number(f.min) || 0, given: Object.keys(req.query).sort() });
});

// Truthiness decides what is a discount.
app.post("/price", (req, res) => {
  const { price, discount, codes } = req.body;
  let total = price;
  if (discount) total -= price * (discount / 100);
  if (codes) total -= 1;
  res.json({ total: +total.toFixed(2), free: !total, raw: total });
});

// Text goes into HTML and JSON without surprises.
app.get("/hello", (req, res) => {
  const name = String(req.query.name || "you").replace(/[&<>"']/g, (c) => `&#${c.charCodeAt(0)};`);
  if (req.accepts(["html", "json"]) === "json") return res.json({ hello: req.query.name ?? null });
  res.send(`<p>Hello, ${name}!</p>`);
});

// Returns the votes in the order they were first cast.   (It doesn't: see the sort.)
app.get("/votes", wrap(async (_req, res) => {
  const { rows } = await pool.query("SELECT option, n FROM votes");
  res.json(Object.fromEntries(rows.sort((a, b) => b.n - a.n || (a.option < b.option ? -1 : 1)).map((r) => [r.option, r.n])));
}));

// Counts in memory and in the database. Requests run at the same time.
const counts = {};
app.post("/votes/:option", wrap(async (req, res) => {
  const o = req.params.option.toLowerCase();
  counts[o] = (counts[o] || 0) + 1;
  await pool.query("INSERT INTO votes VALUES ($1, 1) ON CONFLICT (option) DO UPDATE SET n = votes.n + 1", [o]);
  res.status(201).json({ option: o, sinceStart: counts[o] });
}));

// Dates, with the month from the server's calendar.
app.get("/dates/:day", (req, res) => {
  const d = new Date(req.params.day);
  if (isNaN(d)) return res.status(400).json({ error: "not a date" });
  res.json({ iso: d, day: d.getUTCDay(), next: new Date(d.getTime() + 864e5).toISOString().slice(0, 10), ms: d.getTime() });
});

// Redirects and cookies.
app.get("/go", (req, res) => {
  res.cookie("seen", req.query.to || "home", { httpOnly: true, maxAge: 60000, sameSite: "lax" });
  res.redirect(req.query.to ? 302 : 301, "/hello?name=" + encodeURIComponent(req.query.to || "home"));
});

// Runs a formula that the client sends. This can't be converted.
app.post("/formula", (req, res) => {
  try { res.json({ result: vm.runInNewContext(String(req.body.formula), { ...req.body.values }, { timeout: 100 }) }); }
  catch (e) { res.status(400).json({ error: e.name }); }
});

app.listen(process.env.PORT || 3000);
