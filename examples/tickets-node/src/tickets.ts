import { and, asc, count, desc, eq, gte, ilike, isNull, lt, or, sql, sum, type SQL } from "drizzle-orm";
import type { FastifyInstance } from "fastify";
import { db } from "./db.js";
import { comments, tickets } from "./schema.js";
import { Problem } from "./problem.js";

const fields = {
  title: { type: "string", minLength: 3, maxLength: 120 },
  body: { type: ["string", "null"], maxLength: 2000 },
  priority: { type: "string", enum: ["low", "normal", "high"] },
  labels: { type: "array", maxItems: 5, items: { type: "string", pattern: "^[a-z]{1,12}$" } },
  due: { type: ["string", "null"], format: "date" },
  cost: { type: ["number", "null"], minimum: 0, maximum: 99999 },
} as const;
const id = { type: "object", properties: { id: { type: "integer", minimum: 1 } } } as const;

type Fields = { title: string; body?: string | null; priority?: "low" | "normal" | "high"; labels?: string[]; due?: string | null; cost?: number | null };
const values = <T extends Partial<Fields>>({ cost, ...rest }: T) => ({ ...rest, ...(cost === undefined ? {} : { cost: cost === null ? null : cost.toFixed(2) }) });

export async function ticketRoutes(app: FastifyInstance) {
  app.get<{ Querystring: { status?: "open" | "waiting" | "closed"; q?: string; mine: boolean; after?: number; limit: number; sort: "new" | "due" } }>("/", {
    schema: {
      querystring: {
        type: "object",
        properties: {
          status: { type: "string", enum: ["open", "waiting", "closed"] }, q: { type: "string", maxLength: 50 }, mine: { type: "boolean", default: false },
          after: { type: "integer" }, limit: { type: "integer", minimum: 1, maximum: 100, default: 20 }, sort: { type: "string", enum: ["new", "due"], default: "new" },
        },
      },
    },
  }, async (req) => {
    const { status, q, mine, after, limit, sort } = req.query;
    const where: (SQL | undefined)[] = [];
    if (status) where.push(eq(tickets.status, status));
    if (q) where.push(or(ilike(tickets.title, `%${q}%`), ilike(tickets.body, `%${q}%`)));
    if (mine || req.person.role === "user") where.push(eq(tickets.authorId, req.person.id));
    if (after !== undefined) where.push(lt(tickets.id, after));
    const rows = await db.query.tickets.findMany({
      columns: { authorId: false, body: false },
      with: { author: { columns: { name: true } }, comments: { columns: { id: true } } },
      where: and(...where),
      orderBy: sort === "due" ? [asc(tickets.due), desc(tickets.id)] : [desc(tickets.id)],
      limit: limit + 1,
    });
    const more = rows.length > limit;
    return {
      tickets: rows.slice(0, limit).map(({ author, comments, ...t }) => ({ ...t, author: author.name, comments: comments.length })),
      next: more && sort === "new" ? rows[limit - 1].id : null,
    };
  });

  app.get("/stats", async (req) => {
    if (req.person.role !== "agent") throw new Problem(403, "agents only");
    const rows = await db.select({ priority: tickets.priority, tickets: count(), cost: sum(tickets.cost), late: sql<number>`count(*) filter (where ${tickets.due} < '2026-06-01')`.mapWith(Number) })
      .from(tickets).groupBy(tickets.priority).having(gte(count(), 1)).orderBy(desc(tickets.priority));
    return Object.fromEntries(rows.map(({ priority, ...r }) => [priority, r]));
  });

  app.post<{ Body: Fields }>("/", { schema: { body: { type: "object", required: ["title"], additionalProperties: false, properties: fields } } }, async (req, reply) => {
    const [made] = await db.insert(tickets).values({ ...values(req.body), authorId: req.person.id }).returning();
    return reply.code(201).header("location", `/v1/tickets/${made.id}`).send(made);
  });

  const visible = async (id: number, person: { id: number; role: string }) => {
    const found = await db.query.tickets.findFirst({
      where: eq(tickets.id, id),
      with: { author: { columns: { id: true, name: true } }, comments: { columns: { ticketId: false, authorId: false }, with: { author: { columns: { name: true } } }, orderBy: asc(comments.id) } },
    });
    if (!found || (person.role === "user" && found.authorId !== person.id)) throw new Problem(404, "no such ticket", { id });
    return found;
  };

  app.get<{ Params: { id: number } }>("/:id", { schema: { params: id } }, async (req, reply) => {
    const found = await visible(req.params.id, req.person);
    reply.header("etag", `"v${found.version}"`);
    if (req.headers["if-none-match"] === `"v${found.version}"`) return reply.code(304).send();
    return found;
  });

  app.patch<{ Params: { id: number }; Body: Partial<Fields> & { status?: "open" | "waiting" | "closed"; version: number } }>("/:id", {
    schema: {
      params: id,
      body: { type: "object", required: ["version"], minProperties: 2, additionalProperties: false, properties: { ...fields, status: { type: "string", enum: ["open", "waiting", "closed"] }, version: { type: "integer" } } },
    },
  }, async (req) => {
    const { version, ...changes } = req.body;
    const old = await visible(req.params.id, req.person);
    if (old.status === "closed" && changes.status === undefined) throw new Problem(409, "ticket is closed");
    if (changes.status && req.person.role !== "agent") throw new Problem(403, "agents only");
    const [now] = await db.update(tickets).set({ ...values(changes), version: sql`${tickets.version} + 1` })
      .where(and(eq(tickets.id, old.id), eq(tickets.version, version))).returning();
    if (!now) throw new Problem(409, "ticket has changed", { version: old.version });
    return now;
  });

  app.post<{ Params: { id: number }; Body: { text: string; close?: boolean } }>("/:id/comments", {
    schema: { params: id, body: { type: "object", required: ["text"], properties: { text: { type: "string", minLength: 1, maxLength: 1000 }, close: { type: "boolean" } } } },
  }, async (req, reply) => {
    const ticket = await visible(req.params.id, req.person);
    const made = await db.transaction(async (tx) => {
      const [comment] = await tx.insert(comments).values({ ticketId: ticket.id, authorId: req.person.id, text: req.body.text }).returning();
      if (req.body.close) {
        const closed = await tx.update(tickets).set({ status: "closed", version: ticket.version + 1 }).where(and(eq(tickets.id, ticket.id), or(eq(tickets.status, "open"), eq(tickets.status, "waiting")))).returning({ id: tickets.id });
        if (closed.length === 0) throw new Problem(409, "already closed");
      }
      return comment;
    });
    return reply.code(201).send(made);
  });

  app.delete<{ Params: { id: number } }>("/:id", { schema: { params: id } }, async (req, reply) => {
    if (req.person.role !== "agent") throw new Problem(403, "agents only");
    const gone = await db.delete(tickets).where(and(eq(tickets.id, req.params.id), isNull(tickets.body))).returning({ id: tickets.id });
    if (gone.length === 0) throw new Problem(404, "no such ticket", { id: req.params.id });
    return reply.code(204).send();
  });
}
