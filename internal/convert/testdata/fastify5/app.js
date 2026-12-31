// Each route answers with its own path, so the test can compare it with the
// route that Ferry expects.
const f = require("fastify")(process.env.LOOSE ? { routerOptions: { ignoreTrailingSlash: true, caseSensitive: false, ignoreDuplicateSlashes: true } } : {});
const own = async (q) => ({ route: q.routeOptions.url });
f.setNotFoundHandler((q, r) => r.code(404).send({ route: null }));
f.get("/", own);
f.get("/users/:id", own);
f.get("/users/me", own);
f.post("/users", own);
f.get("/users/:id/posts/:post", own);
f.get("/users/me/*", own);
f.get("/files/*", own);
f.get("/files/:name.json", own);
f.get("/years/:year(^\\d{4}$)", own);
f.get("/years/:other", own);
f.get("/near/:lat-:lng", own);
f.get("/maybe/:x?", own);
f.get("/a::b", own);
f.route({ method: ["PUT", "PATCH"], url: "/users/:id", handler: own });
f.register(async (g) => {
  g.get("/", own);
  g.get("/items/:id", own);
  g.register(async (h) => h.delete("/deep", own), { prefix: "/more" });
}, { prefix: "/api/v1" });
f.listen({ port: Number(process.env.PORT), host: "0.0.0.0" });
