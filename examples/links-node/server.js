"use strict";
const fastify = require("fastify");
const knex = require("knex");

const db = knex({ client: "pg", connection: process.env.DATABASE_URL, pool: { min: 0, max: 8 } });
db.client.pool.on("error", () => {});
const app = fastify({ bodyLimit: 4096, ajv: { customOptions: { allErrors: false } } });

const link = {
  type: "object",
  required: ["code", "url"],
  additionalProperties: false, // Fastify removes them without an error
  properties: {
    code: { type: "string", minLength: 2, maxLength: 20, pattern: "^[a-z0-9-]+$" },
    url: { type: "string", maxLength: 500 },
    weight: { type: ["number", "null"], minimum: 0, exclusiveMaximum: 1000 },
    active: { type: "boolean", default: true },
    options: { type: "object" },
    tags: { type: "array", maxItems: 3, uniqueItems: true, items: { type: "string", minLength: 1, maxLength: 30 } },
  },
};
const answer = {
  type: "object",
  properties: {
    id: { type: "integer" }, code: { type: "string" }, url: { type: "string" }, clicks: { type: "integer" }, weight: { type: "number", nullable: true },
    active: { type: "boolean" }, tags: { type: "array", items: { type: "string" } }, options: { type: "object", additionalProperties: true },
  },
};
const byId = { type: "object", properties: { id: { type: "integer", minimum: 1, maximum: 2147483647 } } };

const full = async (q, where) => {
  const row = await q("links").where(where).first();
  if (!row) return null;
  row.tags = (await q("tags").where({ link_id: row.id }).orderBy("name")).map((t) => t.name);
  return row;
};
const missing = () => Object.assign(new Error("No such link"), { statusCode: 404 });

app.get("/health", async () => ({ status: "up" }));

app.register(async (api) => {
  api.get("/", {
    schema: {
      querystring: {
        type: "object",
        properties: { tag: { type: "string" }, search: { type: "string" }, limit: { type: "integer", minimum: 1, maximum: 50, default: 10 }, page: { type: "integer", minimum: 1, default: 1 }, active: { type: "boolean" } },
      },
      response: { 200: { type: "object", properties: { total: { type: "integer" }, links: { type: "array", items: answer } } } },
    },
  }, async (req) => {
    const { tag, search, limit, page, active } = req.query;
    const found = db("links").modify((q) => {
      if (tag) q.whereIn("id", db("tags").select("link_id").where("name", tag));
      if (search) q.whereILike("url", `%${search}%`);
      if (active !== undefined) q.where({ active });
    });
    const [{ count }] = await found.clone().count();
    const rows = await found.orderBy([{ column: "clicks", order: "desc" }, "id"]).limit(limit).offset((page - 1) * limit);
    const tags = await db("tags").whereIn("link_id", rows.map((r) => r.id)).orderBy("name");
    return { total: count, links: rows.map((r) => ({ ...r, tags: tags.filter((t) => t.link_id === r.id).map((t) => t.name) })) };
  });

  api.post("/", { schema: { body: link, response: { 201: answer } } }, async (req, reply) => {
    const { tags = [], ...values } = req.body;
    try {
      const made = await db.transaction(async (trx) => {
        const [{ id }] = await trx("links").insert(values).returning("id");
        if (tags.length) await trx("tags").insert(tags.map((name) => ({ link_id: id, name })));
        return full(trx, { id });
      });
      return reply.code(201).header("location", `/links/${made.id}`).send(made);
    } catch (e) {
      if (e.code === "23505") return reply.code(409).send({ error: "code is taken", code: values.code });
      throw e;
    }
  });

  api.get("/:id", { schema: { params: byId, response: { 200: answer } } }, async (req) => {
    const row = await full(db, { id: req.params.id });
    if (!row) throw missing();
    return row;
  });

  api.delete("/:id", { schema: { params: byId } }, async (req, reply) => {
    if (!(await db("links").where({ id: req.params.id }).del())) throw missing();
    return reply.code(204).send();
  });
}, { prefix: "/links" });

app.get("/go/:code", async (req, reply) => {
  const [row] = await db("links").where({ code: req.params.code, active: true }).increment("clicks", 1).returning("url");
  if (!row) return reply.callNotFound();
  return reply.redirect(302, row.url);
});

app.listen({ port: Number(process.env.PORT ?? 3000), host: "0.0.0.0" });
process.on("SIGTERM", () => app.close().then(() => db.destroy()));
