// Measures what the proxy adds: the same request, directly and through Ferry.
import http from "k6/http";
import { check } from "k6";

const rate = Number(__ENV.RATE || 1000);
const scenario = (exec, startTime) => ({ executor: "constant-arrival-rate", exec, rate, timeUnit: "1s", duration: "20s", startTime, preAllocatedVUs: 100, maxVUs: 500 });
export const options = {
  summaryTrendStats: ["med", "p(95)", "p(99)", "max"],
  scenarios: { warm: { ...scenario("proxied", "0s"), duration: "4s" }, direct: scenario("direct", "5s"), proxied: scenario("proxied", "26s") },
  thresholds: { "http_req_duration{scenario:direct}": ["p(99)<1000"], "http_req_duration{scenario:proxied}": ["p(99)<1000"], checks: ["rate==1"], dropped_iterations: ["count==0"] },
};
const get = (base) => check(http.get(`${base}/healthz`, { headers: { "X-User": `u${__ITER}` } }), { ok: (r) => r.status === 200 });
export function direct() { get(__ENV.DIRECT); }
export function proxied() { get(__ENV.PROXY); }

export function handleSummary(data) {
  const v = (s) => data.metrics[`http_req_duration{scenario:${s}}`].values;
  const d = v("direct"), p = v("proxied");
  const added = p["p(99)"] - d["p(99)"];
  const line = (n, x) => `${n.padEnd(12)} median ${x.med.toFixed(2)} ms   p95 ${x["p(95)"].toFixed(2)} ms   p99 ${x["p(99)"].toFixed(2)} ms`;
  const fails = data.metrics.checks.values.fails, dropped = data.metrics.dropped_iterations?.values.count ?? 0;
  const ok = added < 5 && fails === 0 && dropped === 0;
  return { stdout: `${line("direct", d)}\n${line("with Ferry", p)}\nFerry adds ${added.toFixed(2)} ms at p99 at ${rate} requests/s. Failed: ${fails}. Not sent: ${dropped}.\n${ok ? "PASS" : "FAIL"}\n` };
}
