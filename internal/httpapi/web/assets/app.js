// Ferry's dashboard. Every page also works without this file, after a reload.
const $ = (sel, from = document) => from.querySelector(sel);
const $$ = (sel, from = document) => [...from.querySelectorAll(sel)];
const el = (name, attrs = {}, ...children) => {
  const svg = ["svg", "path", "line", "circle", "text", "g"].includes(name);
  const e = svg ? document.createElementNS("http://www.w3.org/2000/svg", name) : document.createElement(name);
  for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
  e.append(...children);
  return e;
};
const calm = matchMedia("(prefers-reduced-motion: reduce)");

for (const e of $$(".js")) e.hidden = false;

/* Theme */
for (const r of $$('input[name="theme"]')) {
  r.checked = r.value === (localStorage.getItem("theme") ?? "");
  r.addEventListener("change", () => {
    if (r.value) {
      localStorage.setItem("theme", r.value);
      document.documentElement.dataset.theme = r.value;
    } else {
      localStorage.removeItem("theme");
      delete document.documentElement.dataset.theme;
    }
  });
}

/* Panels: one at a time, closed by Escape or a click elsewhere */
const close = (p, refocus) => {
  p.open = false;
  if (refocus) $("summary", p).focus();
};
document.addEventListener("toggle", (e) => {
  if (e.target.matches?.(".pop") && e.target.open) for (const p of $$(".pop[open]")) if (p !== e.target) close(p);
}, true);
document.addEventListener("click", (e) => {
  for (const p of $$(".pop[open]")) if (!p.contains(e.target)) close(p);
});
document.addEventListener("keydown", (e) => {
  if (e.key === "Escape") for (const p of $$(".pop[open]")) close(p, true);
});

function toast(text) {
  const t = el("p", { class: "toast" }, text);
  $("#toasts").replaceChildren(t);
  setTimeout(() => t.remove(), 4000);
}

document.addEventListener("click", async (e) => {
  const b = e.target.closest("[data-copy]");
  if (!b) return;
  try {
    await navigator.clipboard.writeText(b.dataset.copy);
    toast("Copied");
  } catch {
    toast("Your browser didn't allow copying. Select the text instead.");
  }
});

/* Times: "2 min ago", with the exact time on hover */
function times(from) {
  for (const t of $$("time", from)) {
    t.title ||= t.textContent;
    const s = Math.max(0, (Date.now() - new Date(t.dateTime)) / 1000);
    const text = s < 10 ? "just now" : s < 60 ? `${Math.floor(s / 10) * 10} s ago` : s < 3600 ? `${Math.floor(s / 60)} min ago` : s < 86400 ? `${Math.floor(s / 3600)} h ago` : t.title;
    if (t.textContent !== text) t.textContent = text;
  }
}

/* Live updates */
const seen = new Map($$("[data-live]").map((e) => [e.id, e.innerHTML]));
const changed = [];

function count(e, from) {
  const to = parseInt(e.textContent, 10), start = performance.now();
  if (calm.matches || !Number.isFinite(from) || from === to) return;
  const step = (now) => {
    const p = Math.min(1, (now - start) / 700);
    e.textContent = `${Math.round(from + (to - from) * (1 - (1 - p) ** 3))}%`;
    if (p < 1 && e.isConnected) requestAnimationFrame(step);
  };
  step(start);
}

function update(html, force) {
  const next = new DOMParser().parseFromString(html, "text/html");
  for (const e of $$("[data-live]")) {
    const now = next.getElementById(e.id);
    if (!now || now.innerHTML === seen.get(e.id)) continue;
    // Never replace something the person is using.
    if (!force && (e.contains(document.activeElement) || $("details[open], .hit:hover", e))) continue;
    seen.set(e.id, now.innerHTML);
    const before = $$("[data-count]", e).map((c) => parseInt(c.textContent, 10));
    const scrolled = $$(".scroll", e).map((c) => c.scrollLeft);
    e.replaceChildren(...now.childNodes);
    $$(".scroll", e).forEach((c, i) => { c.scrollLeft = scrolled[i] || 0; });
    $$("[data-count]", e).forEach((c, i) => count(c, before[i]));
  }
  for (const f of changed) f();
  times(document);
}

if (seen.size) {
  const stale = (is) => { const s = $("#stale"); if (s) s.hidden = !is; };
  const tick = async () => {
    if (!document.hidden) {
      try {
        const res = await fetch(location.href, { headers: { Accept: "text/html" } });
        if (res.redirected || res.status === 401) return location.reload();
        if (res.ok) {
          update(await res.text());
          stale(false);
        }
      } catch {
        stale(true);
      }
    }
    setTimeout(tick, 2000);
  };
  setTimeout(tick, 2000);
  times(document);
}

/* Actions: done in place, with the result said out loud */
document.addEventListener("submit", async (e) => {
  const form = e.target;
  if (!form.matches("form.act")) return;
  e.preventDefault();
  const button = $("button", form), problem = $('[role="alert"]', form);
  if (button.getAttribute("aria-busy")) return;
  button.setAttribute("aria-busy", "true");
  problem.hidden = true;
  try {
    const res = await fetch(form.getAttribute("action"), { method: "POST", body: new URLSearchParams(new FormData(form)) });
    const html = await res.text();
    if (res.ok) {
      update(html, true);
      $("#actions summary")?.focus({ focusVisible: false });
      return toast(form.dataset.done);
    }
    const page = new DOMParser().parseFromString(html, "text/html");
    problem.textContent = [$("h1", page), $("#problem", page), ...$$("main li", page)].filter(Boolean).map((n) => n.textContent.trim()).join(". ") || "That didn't work. Reload the page and try again.";
  } catch {
    problem.textContent = "Can't reach Ferry. Nothing was sent. Check your connection and try again.";
  }
  problem.hidden = false;
  button.removeAttribute("aria-busy");
});

/* Steps: choose one to read what it means */
const phases = $("#phases");
if (phases) {
  let chosen = -1;
  const about = $("#about");
  const show = () => {
    const buttons = $$("button", phases);
    if (chosen >= buttons.length) chosen = -1;
    buttons.forEach((b, i) => b.setAttribute("aria-pressed", i === chosen));
    const now = $(".now button", phases), b = buttons[chosen] ?? now;
    if (!b) return;
    const name = el("strong", {}, `${b.dataset.name}: `);
    about.replaceChildren(el("p", {}, ...(b === now ? [] : [name]), b.dataset.help));
  };
  about.setAttribute("aria-live", "polite");
  phases.addEventListener("click", (e) => {
    const i = $$("button", phases).indexOf(e.target.closest("button"));
    if (i < 0) return;
    chosen = i === chosen ? -1 : i;
    show();
  });
  changed.push(show);
}

/* The flow: requests pass through Ferry and split in the real proportion */
const canvas = $(".flow canvas");
if (canvas) {
  const flow = canvas.parentElement, ctx = canvas.getContext("2d"), motion = $(".motion");
  const GATE = 420, GAP = 46;
  const color = (name) => { flow.style.color = `var(--${name})`; return getComputedStyle(flow).color; };
  let inks;
  const paint = () => { inks = { user: color("on-surface"), old: color("old"), new: color("new") }; flow.style.color = ""; };
  paint();
  let state, lanes, dots = [], owed = 0, share = 0, slot = 0, last = 0, width = 0, tall = 1, stopped = calm.matches || localStorage.getItem("motion") === "off";

  // A lane is the middle of a branch: y for each x after the gate.
  const lane = (y0, y1) => {
    const at = [];
    for (let i = 0; i <= 80; i++) {
      const t = i / 80, u = 1 - t;
      at.push([u ** 3 * 420 + 3 * u * u * t * 600 + 3 * u * t * t * 620 + t ** 3 * 800, u ** 3 * y0 + 3 * u * u * t * y0 + 3 * u * t * t * y1 + t ** 3 * y1]);
    }
    return (x) => {
      if (x >= 800) return y1;
      const i = Math.max(1, at.findIndex((p) => p[0] >= x)), [a, b] = [at[i - 1], at[i]];
      return a[1] + (b[1] - a[1]) * Math.min(1, Math.max(0, (x - a[0]) / (b[0] - a[0] || 1)));
    };
  };
  const read = () => {
    const d = $("#flow-state", flow).dataset;
    state = { mode: d.mode, weight: +d.weight, rate: +d.rate };
    const size = 60 * state.weight / 100;
    lanes = { old: lane(80 + (60 - size) / 2, 55), new: lane(140 - size / 2, 165), oldSize: 60 - size, newSize: size };
  };
  const add = (x) => {
    share += state.weight;
    const side = share >= 100 ? "new" : "old";
    if (share >= 100) share -= 100;
    slot = (slot + .618034) % 1; // spreads neighbours evenly over the width
    dots.push({ x, side, spread: slot * 2 - 1, speed: 195 + 50 * Math.random() });
  };
  // One dot for each request, up to 34 per second.
  const pace = () => Math.min(width < 500 ? 14 : 34, state.rate);
  const place = (d) => {
    const edge = (n) => Math.max(0, n / 2 - 5) * d.spread;
    const before = 110 + 24 * d.spread;
    if (d.x <= GATE) return before;
    const size = d.copy ? 14 : lanes[`${d.side}Size`];
    return lanes[d.side](d.x) + edge(size);
  };
  const draw = () => {
    const sx = width / 1000;
    ctx.clearRect(0, 0, width, 220 * tall);
    ctx.lineCap = "round";
    for (const d of dots) {
      const inside = Math.abs(d.x - GATE) * sx < (width < 500 ? 19 : 24);
      if (inside) continue;
      const y = place(d) * tall, back = place({ ...d, x: d.x - 12 / sx }) * tall;
      const waiting = state.mode === "hold" && d.x < GATE;
      ctx.globalAlpha = Math.min(1, d.x / 60, (1000 - d.x) / 60) * (d.copy ? .75 : 1);
      ctx.strokeStyle = ctx.fillStyle = d.x < GATE ? inks.user : inks[d.side];
      if (d.copy) {
        ctx.lineWidth = 1.5;
        ctx.beginPath();
        ctx.arc(d.x * sx, y, 2.5, 0, 7);
        ctx.stroke();
        continue;
      }
      const strength = ctx.globalAlpha, line = (length, alpha) => {
        ctx.globalAlpha = strength * alpha;
        ctx.beginPath();
        ctx.moveTo(d.x * sx - length, y + (waiting ? 0 : (back - y) * length / 12));
        ctx.lineTo(d.x * sx, y);
        ctx.stroke();
      };
      ctx.lineWidth = 2;
      if (waiting) line(3, 1);
      else { line(26, .3); line(9, 1); } // a head with a tail of light
    }
    ctx.globalAlpha = 1;
  };
  const move = (dt) => {
    owed += dt * pace();
    for (; owed >= 1; owed--) add(0);
    const hold = state.mode === "hold", copies = [];
    let queue = 0;
    for (const d of dots) {
      const from = d.x;
      let to = d.x + d.speed * dt * (width < 500 ? 1.4 : 1);
      if (hold && from < GATE - GAP) to = Math.max(from, Math.min(to, GATE - GAP - 2 - 5 * queue++));
      d.x = to;
      if (from < GATE && to >= GATE && state.mode === "compare" && !d.copy) copies.push({ ...d, side: "new", copy: true });
    }
    dots = dots.concat(copies).filter((d) => d.x < 1000).slice(-400);
  };
  const still = () => {
    dots = [];
    for (let i = 0, n = Math.min(width < 500 ? 24 : 48, state.rate * 2); i < n; i++) add(20 + i * 960 / n);
    if (state.mode === "compare") dots.push(...dots.filter((d) => d.x > GATE).map((d) => ({ ...d, side: "new", copy: true })));
    draw();
  };
  const frame = (now) => {
    if (stopped) return;
    const dt = Math.min(.05, (now - last) / 1000);
    last = now;
    move(dt);
    draw();
    requestAnimationFrame(frame);
  };
  const label = () => {
    $("span", motion).textContent = stopped ? "Play animation" : "Stop animation";
    $("path", motion).setAttribute("d", stopped ? "M7 5.5v13l11-6.5z" : "M8.5 5.5v13M15.5 5.5v13");
  };
  motion.addEventListener("click", () => {
    stopped = !stopped;
    localStorage.setItem("motion", stopped ? "off" : "on");
    label();
    last = performance.now();
    if (!stopped) requestAnimationFrame(frame);
  });
  new ResizeObserver(() => {
    const dpr = devicePixelRatio || 1;
    const first = !width;
    width = flow.clientWidth;
    canvas.width = width * dpr;
    tall = flow.clientHeight / 220; // everything is laid out 220 high
    canvas.height = flow.clientHeight * dpr;
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    if (first && !stopped) for (let i = 0; i < 6; i += .05) move(.05); // as if it had been running
    if (stopped) still(); else draw();
  }).observe(flow);
  read();
  label();
  const repaint = () => { paint(); draw(); };
  matchMedia("(prefers-color-scheme: dark)").addEventListener("change", repaint);
  $("#theme")?.addEventListener("change", repaint);
  changed.push(() => { read(); if (stopped) still(); });
  last = performance.now();
  requestAnimationFrame(frame);
}

/* The chart */
const chart = $("#chart");
if (chart) {
  const H = 190, TOP = 12, BOTTOM = 22, LEFT = 52, SPAN = 300, STEP = 5;
  const names = ["Old service", "New service"], keys = ["old", "new"];
  const metrics = [
    { col: 1, unit: (v) => `${v < 10 ? +v.toFixed(1) : Math.round(v)}`, label: "Requests per second", least: 4 },
    { col: 3, unit: (v) => `${+v.toFixed(2)}%`, label: "Failed requests", least: 1 },
    { col: 5, unit: (v) => (v >= 1000 ? `${+(v / 1000).toFixed(1)} s` : `${+v.toFixed(1)} ms`), label: "95% are faster than", least: 10 },
  ];
  const clock = new Intl.DateTimeFormat(undefined, { hour: "2-digit", minute: "2-digit", second: "2-digit" });
  let points = [], metric = 0, at = null, x, y;
  const box = el("div", { class: "plot" }), tip = el("div", { class: "tip", hidden: "" });
  chart.append(box, tip);
  chart.tabIndex = 0;
  chart.setAttribute("role", "img");

  const nice = (v) => { const p = 10 ** Math.floor(Math.log10(v)); return [1, 2, 4, 5, 10].map((n) => n * p).find((n) => n >= v); };
  const render = () => {
    const m = metrics[metric], w = chart.clientWidth;
    points = JSON.parse($("#points [data-points]").dataset.points);
    chart.setAttribute("aria-label", `${m.label}, last 5 minutes. The figures above are the current numbers.`);
    if (!points.length) {
      box.replaceChildren(el("p", { class: "empty" }, "The chart starts when a proxy reports traffic."));
      tip.hidden = true;
      return;
    }
    const end = Math.max(Math.floor(Date.now() / 1000 / STEP) * STEP - STEP, points.at(-1)[0]), top = nice(Math.max(m.least, ...points.flatMap((p) => [p[m.col] ?? 0, p[m.col + 1] ?? 0])));
    x = (t) => LEFT + (t - end + SPAN) / SPAN * (w - LEFT - 8);
    y = (v) => H - BOTTOM - v / top * (H - TOP - BOTTOM);
    const svg = el("svg", { viewBox: `0 0 ${w} ${H}`, "aria-hidden": "true" });
    for (const v of [0, top / 2, top]) {
      svg.append(el("line", { class: "grid", x1: LEFT, x2: w, y1: y(v), y2: y(v) }), el("text", { x: LEFT - 10, y: y(v) + 4, "text-anchor": "end" }, m.unit(v)));
    }
    for (const [ago, text] of [[300, "5 min ago"], [150, "2.5 min ago"], [0, "Now"]]) {
      svg.append(el("text", { x: ago === 300 ? LEFT : ago ? x(end - ago) : w - 8, y: H - 6, "text-anchor": ago === 300 ? "start" : ago ? "middle" : "end" }, text));
    }
    keys.forEach((key, i) => {
      let d = "", before = null;
      for (const p of points) {
        const v = p[m.col + i];
        if (v !== null && p[0] >= end - SPAN) d += `${before !== null && p[0] - before <= STEP * 2 ? "L" : "M"}${x(p[0]).toFixed(1)} ${y(v).toFixed(1)}`;
        before = v === null ? null : p[0];
      }
      svg.append(el("path", { class: `line ${key}`, d }));
    });
    svg.append(el("g", { class: "hover" }));
    box.replaceChildren(svg);
    point();
  };
  const point = () => {
    const g = $(".hover", box), m = metrics[metric], p = at !== null && points.length ? points.reduce((a, b) => (Math.abs(b[0] - at) < Math.abs(a[0] - at) ? b : a)) : null;
    tip.hidden = !p || !g;
    if (tip.hidden) return g?.replaceChildren();
    g.replaceChildren(el("line", { class: "cross", x1: x(p[0]), x2: x(p[0]), y1: TOP, y2: H - BOTTOM }));
    tip.replaceChildren(el("p", { class: "small" }, clock.format(p[0] * 1000)));
    keys.forEach((key, i) => {
      const v = p[m.col + i];
      if (v !== null) g.append(el("circle", { class: key, r: 4.5, cx: x(p[0]), cy: y(v) }));
      tip.append(el("p", {}, el("i", { class: `key ${key}` }), el("strong", {}, v === null ? "No data" : m.unit(v)), names[i]));
    });
    const left = x(p[0]) + 14;
    tip.style.left = `${left + tip.offsetWidth > chart.clientWidth ? Math.max(0, x(p[0]) - 14 - tip.offsetWidth) : left}px`;
  };
  chart.addEventListener("pointermove", (e) => {
    if (!x || !points.length) return;
    const r = chart.getBoundingClientRect(), end = points.at(-1)[0];
    at = end - SPAN + (e.clientX - r.left - LEFT) / (r.width - LEFT - 8) * SPAN;
    point();
  });
  const leave = () => { at = null; if (x) point(); };
  chart.addEventListener("pointerleave", leave);
  chart.addEventListener("blur", leave);
  chart.addEventListener("keydown", (e) => {
    if (!["ArrowLeft", "ArrowRight"].includes(e.key) || !points.length) return;
    e.preventDefault();
    const now = at === null ? points.length : points.findIndex((p) => p[0] >= at);
    at = points[Math.max(0, Math.min(points.length - 1, (now < 0 ? points.length - 1 : now) + (e.key === "ArrowLeft" ? -1 : 1)))][0];
    point();
  });
  for (const r of $$('input[name="metric"]')) r.addEventListener("change", () => { metric = +r.value; render(); });
  new ResizeObserver(render).observe(chart);
  changed.push(render);
}

/* Finding a migration */
const list = $("#migrations");
if (list) {
  const filter = () => {
    const show = $('input[name="show"]:checked').value, find = $("#find").value.trim().toLowerCase();
    let any = false;
    for (const li of list.children) {
      li.hidden = (show && li.dataset.group !== show) || !li.textContent.toLowerCase().includes(find);
      any ||= !li.hidden;
    }
    list.hidden = !any;
    $("#nothing").hidden = any;
  };
  $("#filter").addEventListener("change", filter);
  $("#find").addEventListener("input", filter);
  changed.push(filter);
}

/* The guided form writes the same configuration that JSON shows */
const guided = $("#guided");
if (guided) {
  const spec = $("#spec"), rows = $("#routes"), problem = $("#json-problem"), oldURL = $("#old-url"), newURL = $("#new-url"), unlisted = $("#unlisted");
  const mode = (name) => $(`#mode input[value="${name}"]`);
  let config = {};

  const write = () => {
    config.legacy = { ...config.legacy, url: oldURL.value.trim() };
    config.candidate = { ...config.candidate, url: newURL.value.trim() };
    config.routes = $$("li", rows).map((li) => ({ ...li.route, method: $("select", li).value, path: $("input", li).value.trim(), read_only: $('[type="checkbox"]', li).checked }));
    if (unlisted.checked) config.unlisted_stay_on_old = true; else delete config.unlisted_stay_on_old;
    spec.value = JSON.stringify(config, null, 2);
  };
  const number = () => $$("li", rows).forEach((li, i) => {
    $("select", li).setAttribute("aria-label", `Method of route ${i + 1}`);
    $("input", li).setAttribute("aria-label", `Path of route ${i + 1}`);
    $("button", li).setAttribute("aria-label", `Remove route ${i + 1}`);
    $("button", li).disabled = rows.children.length === 1;
  });
  const add = (route) => {
    const li = $("#route").content.firstElementChild.cloneNode(true), method = $("select", li), reads = $('[type="checkbox"]', li);
    li.route = route;
    if (![...method.options].some((o) => o.value === route.method)) method.append(el("option", {}, route.method ?? "GET"));
    method.value = route.method ?? "GET";
    $("input", li).value = route.path ?? "";
    reads.checked = !!route.read_only;
    const allowed = () => { reads.disabled = !["GET", "HEAD"].includes(method.value); if (reads.disabled) reads.checked = false; };
    method.addEventListener("change", allowed);
    allowed();
    $("button", li).addEventListener("click", () => { li.remove(); number(); write(); $("#add-route").focus(); });
    rows.append(li);
    number();
    return li;
  };
  const show = (name) => {
    problem.hidden = true;
    if (name === "guided") {
      try {
        const c = JSON.parse(spec.value);
        if (typeof c !== "object" || !c || !Array.isArray(c.routes ?? []) || (c.routes ?? []).some((r) => typeof r !== "object" || !r)) throw new Error("The routes must be a list of objects");
        config = c;
      } catch (e) {
        problem.textContent = `Fix the JSON first: ${e.message}`;
        problem.hidden = false;
        name = "json";
      }
    }
    if (name === "guided") {
      oldURL.value = config.legacy?.url ?? "";
      newURL.value = config.candidate?.url ?? "";
      unlisted.checked = !!config.unlisted_stay_on_old;
      rows.replaceChildren();
      for (const r of config.routes?.length ? config.routes : [{ method: "GET", read_only: true }]) add(r);
    }
    mode(name).checked = true;
    guided.hidden = name !== "guided";
    $("#json").hidden = name !== "json";
    for (const i of [oldURL, newURL]) i.required = name === "guided";
  };
  guided.addEventListener("input", write);
  guided.addEventListener("change", write);
  $("#mode").addEventListener("change", (e) => show(e.target.value));
  $("#add-route").addEventListener("click", () => { $("input", add({ method: "GET", read_only: true })).focus(); write(); });
  show($("#new [role=alert] li") ? "json" : "guided");
}
