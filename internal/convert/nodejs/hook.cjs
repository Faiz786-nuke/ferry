// Loaded before the old service, inside the sandbox. It answers questions that
// the source alone can't: which routes exist, and which code and which SQL a
// request ran.
"use strict";
const http = require("node:http");
const path = require("node:path");
const { createRequire } = require("node:module");
const { pathToFileURL } = require("node:url");

const root = process.cwd();
const own = pathToFileURL(root).href + "/";
const session = new (require("node:inspector").Session)();
session.connect();
const ask = (method, params) => {
  let out, err;
  session.post(method, params, (e, r) => { err = e; out = r; }); // answers before it returns
  if (err) throw new Error(err.message);
  return out;
};
ask("Profiler.enable");
ask("Profiler.startPreciseCoverage", { callCount: true, detailed: true });

// The service's own copy of a package, or the one that a framework brings.
const load = (name, ...parents) => {
  for (const from of [null, ...parents]) {
    try {
      let req = createRequire(path.join(root, "x.js"));
      if (from) req = createRequire(req.resolve(from));
      return { mod: req(name), version: version(req, name) };
    } catch (e) {
      if (e.code !== "MODULE_NOT_FOUND" && e.code !== "ERR_PACKAGE_PATH_NOT_EXPORTED") throw e;
    }
  }
};
const version = (req, name) => {
  for (const dir of req.resolve.paths(name)) {
    try { return JSON.parse(require("node:fs").readFileSync(path.join(dir, name, "package.json"))).version; } catch { /* the next folder */ }
  }
};

// Prisma, Drizzle and Knex write the SQL themselves. All of it passes here.
const sql = new Set();
const watched = new Set();
for (const from of ["@prisma/adapter-pg", "drizzle-orm", "knex"]) {
  const proto = (load("pg", from))?.mod.Client.prototype;
  if (!proto || watched.has(proto)) continue;
  watched.add(proto);
  const { query } = proto;
  proto.query = function (q) {
    const text = typeof q === "string" ? q : q?.text;
    if (typeof text === "string") sql.add(text);
    return query.apply(this, arguments);
  };
}

// Fastify announces each new instance, and each route that is added to it.
const fastifies = [];
let fastify = null;
require("node:diagnostics_channel").subscribe("fastify.initialization", ({ fastify: f }) => {
  fastify = f.version;
  const it = { app: f, conf: { ...f.initialConfig, ...f.initialConfig.routerOptions }, routes: [] };
  fastifies.push(it);
  f.addHook("onRoute", (r) => {
    for (const method of [r.method].flat()) it.routes.push({ method, path: r.url, prefix: r.prefix, handler: r.handler });
  });
});
// Fastify prefers fixed text over parameters and parameters over *, whatever
// the order of the routes. Returns the parts of a path, and a regular expression.
const quote = (s) => s.replace(/[\\^$.*+?()[\]{}|\/]/g, "\\$&");
const parts = (p) => {
  const out = [];
  for (let i = 0; i < p.length;) {
    if (p.startsWith("::", i)) { out.push([0, ":"]); i += 2; continue; }
    if (p[i] === "*") { out.push([3, "(.*)"]); i++; continue; }
    if (p[i] !== ":") { out.push([0, quote(p[i])]); i++; continue; }
    let end = i + 1;
    while (end < p.length && !"/-.(:*".includes(p[end])) end++;
    let re = null;
    if (p[end] === "(") {
      const from = end;
      for (let depth = 0; end < p.length;) {
        if (p[end] === "\\") { end += 2; continue; }
        if (p[end] === "[") { while (end < p.length && p[end] !== "]") end += p[end] === "\\" ? 2 : 1; }
        depth += p[end] === "(" ? 1 : p[end] === ")" ? -1 : 0;
        end++;
        if (depth === 0) break;
      }
      re = p.slice(from + 1, end - 1).replace(/^\^/, "").replace(/\$$/, "");
    }
    out.push(re === null ? [2, end === p.length || p[end] === "/" ? "([^/]*)" : "([^/]*?)"] : [1, "(" + re + ")"]);
    i = end;
  }
  return out;
};
const before = (a, b) => {
  for (let i = 0; i < Math.min(a.length, b.length); i++) if (a[i][0] !== b[i][0]) return a[i][0] - b[i][0];
  return b.length - a.length;
};
const fastifyRoutes = () => fastifies.flatMap(({ app, conf, routes }) => {
  const kept = [];
  for (const r of routes) {
    const twin = (x) => x.method === r.method && x.handler === r.handler;
    const announced = (method, path) => routes.some((x) => x.method === method && x.path === path);
    if (r.method === "HEAD" && (announced("GET", r.path) || announced("GET", r.path.replace(/(?<=.)\/$/, "")))) continue;
    r.slash = r.path === r.prefix && !/[*?]|\/$/.test(r.path) && app.hasRoute?.({ method: r.method, url: r.path + "/" }) && !announced(r.method, r.path + "/"); // it adds "/api/" to "/api" in silence
    if (r.path.endsWith("/") && r.path !== "/" && kept.some((x) => twin(x) && x.path + "/" === r.path && (x.slash = true))) continue;
    const optional = r.path.match(/^(.*\/):\w+(\(.*\))?\?$/); // the last parameter can be left out
    kept.push({ ...r, parts: parts(optional ? r.path.slice(0, -1) : r.path), without: optional && optional[1] });
  }
  const trim = conf.ignoreTrailingSlash ? { trim: conf.ignoreDuplicateSlashes ? "all" : "one" } : {}; // done before any route is tried
  for (const r of trim.trim ? kept : []) if (r.path !== "/" && r.path.endsWith("/")) r.parts.pop();
  kept.sort((a, b) => before(a.parts, b.parts));
  return kept.map((r) => {
    let re = r.parts.map((p) => p[1]).join("");
    if (r.without) re = `(?:${re}|${quote(r.without).replace(/(?<=.)\\\/$/, "")}\\/?)`;
    if (r.slash && r.path !== "/") re = re.replace(/(?<=.)\\\/$/, "") + "\\/?";
    if (conf.ignoreDuplicateSlashes) re = re.replaceAll("\\/", "\\/+").replaceAll("\\/+?", "\\/*");
    return { method: r.method, path: r.path, match: (conf.caseSensitive === false ? "(?i)" : "") + "^" + re + "$", ...trim };
  });
});

// Express 4 and 5 both add routes with route() and nested routers with use().
const routers = new Map(); // router -> [{ path, route } | { path, child }]
const list = (r) => routers.get(r) ?? routers.set(r, []).get(r);
let apps = [], express = null;
const found = load("express", "@nestjs/platform-express");
if (found) {
  const mod = found.mod;
  express = found.version;
  const proto = typeof mod.Router.use === "function" ? mod.Router : mod.Router.prototype;
  const { route, use } = proto;
  proto.route = function (p) {
    const r = route.apply(this, arguments);
    // NestJS adds routes for its own 404 answers. They aren't the service's.
    if (!new Error().stack.includes(".setNotFoundHandler ")) list(this).push({ path: p, route: r });
    return r;
  };
  proto.use = function (p, ...rest) {
    const at = typeof p === "string" || p instanceof RegExp || Array.isArray(p) && typeof p[0] !== "function" ? p : "/";
    for (const h of [p, ...rest].flat(9)) if (typeof h === "function") list(this).push({ path: at, child: h });
    return use.apply(this, arguments);
  };
  const { use: appUse } = mod.application;
  mod.application.use = function (p, ...rest) { // a mounted app is wrapped before the router sees it
    const at = typeof p === "string" ? p : "/";
    for (const h of [p, ...rest].flat(9)) if (h?.handle && h?.set) list(this).push({ path: at, child: h });
    return appUse.apply(this, arguments);
  };
  const { init } = mod.application;
  mod.application.init = function () { apps.push(this); return init.apply(this, arguments); };
}

const join = (a, b) => (a + "/" + b).replace(/\/{2,}/g, "/").replace(/(.)\/$/, "$1");
const isApp = (x) => typeof x.handle === "function" && typeof x.set === "function";
const routerOf = (app) => { // Express 4 keeps it in _router and throws on app.router
  if (app._router) return app._router;
  try { return app.router; } catch { return undefined; }
};
const entries = (x) => [...(routers.get(x) ?? []), ...(isApp(x) ? routers.get(routerOf(x)) ?? [] : [])];
const walk = (x, prefix, out, seen) => {
  if (seen.has(x)) return;
  for (const e of entries(x)) {
    for (const p of [e.path].flat()) {
      if (!e.route) {
        walk(e.child, typeof p === "string" ? join(prefix, p) : prefix + String(p), out, new Set([...seen, x]));
        continue;
      }
      const methods = Object.keys(e.route.methods).map((m) => (m === "_all" ? "*" : m.toUpperCase()));
      for (const method of methods.length > 20 ? ["*"] : methods) out.push(typeof p === "string" ? { method, path: join(prefix, p) } : { method, pattern: String(p) });
    }
  }
};

const routes = () => {
  const mounted = new Set([...routers.values()].flat().map((e) => e.child).filter(Boolean));
  const out = [];
  for (const a of apps) if (!mounted.has(a)) walk(a, "/", out, new Set());
  // A package can be installed and not used, so go by what the service made.
  const uses = [fastifies.length > 0 && `Fastify ${fastify}`, apps.length > 0 && `Express ${express}`].filter(Boolean);
  return { framework: uses.join(" and "), routes: [...fastifyRoutes(), ...out] };
};

const files = new Set();
const coverage = () => ask("Profiler.takePreciseCoverage").result
  .filter((s) => s.url.startsWith(own) && !s.url.includes("/node_modules/"))
  .map((s) => ({ file: decodeURIComponent(s.url.slice(own.length)), functions: s.functions.map((f) => f.ranges.map((r) => [r.startOffset, r.endOffset, r.count])) }))
  .map((s) => (files.add(s.file), s));

// The files that really run. With a build step they aren't the ones people edit.
const sources = () => {
  const fs = require("node:fs"), out = {};
  for (const file of files) {
    const read = (f) => { try { return fs.readFileSync(decodeURIComponent(new URL(own).pathname) + f, "utf8"); } catch { return ""; } };
    out[file] = { text: read(file), map: read(file + ".map") };
  }
  return out;
};

const queries = () => {
  const out = [...sql];
  sql.clear();
  return out;
};

const answers = { routes, coverage, sources, queries };
const emit = http.Server.prototype.emit;
http.Server.prototype.emit = function (event, req, res) {
  if (event === "request" && req.url.startsWith("/__ferry/")) {
    const out = answers[req.url.slice("/__ferry/".length)]?.();
    res.writeHead(out ? 200 : 404, { "Content-Type": "application/json" });
    res.end(JSON.stringify(out));
    return true;
  }
  return emit.apply(this, arguments);
};
