// NestJS without a compiler: decorators are functions. ADAPTER picks the server.
require("reflect-metadata");
const { Controller, Get, Post, Delete, Module, RequestMethod } = require("@nestjs/common");
const { NestFactory } = require("@nestjs/core");
const on = (type, name, ...decorators) => decorators.forEach((d) => d(type.prototype, name, Object.getOwnPropertyDescriptor(type.prototype, name)));
class Cats { list() { return []; } one() { return {}; } add() { return {}; } remove() { return {}; } }
on(Cats, "list", Get()); on(Cats, "one", Get(":id")); on(Cats, "add", Post()); on(Cats, "remove", Delete(":id/toys/:toy"));
Controller("cats")(Cats);
class Health { get() { return { ok: true }; } }
on(Health, "get", Get("health"));
Controller()(Health);
class App {}
Module({ controllers: [Cats, Health] })(App);
(async () => {
  const fast = process.env.ADAPTER === "fastify";
  const app = fast ? await NestFactory.create(App, new (require("@nestjs/platform-fastify").FastifyAdapter)()) : await NestFactory.create(App);
  app.setGlobalPrefix("api", { exclude: [{ path: "health", method: RequestMethod.GET }] });
  await app.listen(process.env.PORT, "0.0.0.0");
})();
