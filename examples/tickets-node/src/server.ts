import { createHash } from "node:crypto";
import Fastify, { type FastifyRequest } from "fastify";
import { pool } from "./db.js";
import { caller, type Person } from "./people.js";
import { Problem } from "./problem.js";
import { ticketRoutes } from "./tickets.js";

declare module "fastify" {
  interface FastifyRequest { person: Person }
}

const app = Fastify({ bodyLimit: 8192, routerOptions: { ignoreTrailingSlash: true } });


app.setErrorHandler((err: Error & { statusCode?: number; validation?: { instancePath: string; keyword: string }[]; validationContext?: string }, _req, reply) => {
  if (err.validation) {
    return reply.code(422).send({ title: "invalid", in: err.validationContext, fields: err.validation.map((v) => `${v.instancePath || "/"} ${v.keyword}`) });
  }
  if (err instanceof Problem) return reply.code(err.statusCode).type("application/problem+json").send(JSON.stringify({ title: err.title, ...err.extra }));
  const code = err.statusCode ?? 500;
  return reply.code(code).send({ title: code < 500 ? err.message : "internal" });
});
app.setNotFoundHandler((req, reply) => reply.code(404).send({ title: `nothing at ${req.method} ${req.url.split("?")[0]}` }));

app.decorateRequest("person");
const authenticate = async (req: FastifyRequest) => {
  const key = req.headers["x-api-key"];
  if (typeof key !== "string" || key === "") throw new Problem(401, "missing key");
  const person = await caller(createHash("sha256").update(key).digest("hex"));
  if (!person) throw new Problem(401, "unknown key");
  if (!person.active) throw new Problem(403, "key is disabled");
  req.person = person;
};

app.get("/health", async () => ({ ok: true, uptime: "yes" }));
app.register(async (secured) => {
  secured.addHook("onRequest", authenticate);
  secured.get("/me", async (req) => ({ id: req.person.id, name: req.person.name, role: req.person.role }));
  await secured.register(ticketRoutes, { prefix: "/tickets" });
}, { prefix: "/v1" });

await app.listen({ port: Number(process.env.PORT ?? 3000), host: "0.0.0.0" });
process.on("SIGTERM", async () => { await app.close(); await pool.end(); });
