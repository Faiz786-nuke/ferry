// Passes connections into the closed network: "8080:app:8080" for each port.
const net = require("net");
for (const m of process.argv.slice(1)) {
  const [port, host, to] = m.split(":");
  net.createServer({ allowHalfOpen: true }, (c) => {
    const u = net.connect({ port: +to, host, allowHalfOpen: true });
    c.setNoDelay(true);
    u.setNoDelay(true);
    c.on("error", () => u.destroy());
    u.on("error", () => c.destroy());
    c.pipe(u);
    u.pipe(c);
  }).listen(+port);
}
