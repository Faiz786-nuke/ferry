import { HttpError } from "./errors";

type Rule = (v: unknown) => string | undefined;

export const rules = {
  text: (min: number, max: number): Rule => (v) =>
    typeof v !== "string" ? "must be a text" : v.trim().length < min ? `needs at least ${min} characters` : v.length > max ? `can have at most ${max} characters` : undefined,
  email: ((v) => (typeof v === "string" && v.length <= 254 && /^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(v) ? undefined : "must be an email address")) as Rule,
  whole: (min: number, max: number): Rule => (v) =>
    typeof v === "number" && Number.isInteger(v) && v >= min && v <= max ? undefined : `must be a whole number from ${min} to ${max}`,
  money: ((v) => (typeof v === "number" && v >= 0 && v < 1e8 && Math.abs(v * 100 - Math.round(v * 100)) < 1e-6 ? undefined : "must be an amount with two decimals")) as Rule,
  tags: ((v) => (Array.isArray(v) && v.length <= 10 && v.every((t) => typeof t === "string" && /^[a-z0-9-]{1,20}$/.test(t)) ? undefined : "must be a list of up to 10 short words")) as Rule,
};

/** Checks the body. Unknown fields are ignored, and null counts as missing unless the field is nullable. */
export function check(body: unknown, required: Record<string, Rule>, optional: Record<string, Rule> = {}, nullable: string[] = []): Record<string, any> {
  if (typeof body !== "object" || body === null || Array.isArray(body)) throw new HttpError(400, "send a JSON object");
  const input = body as Record<string, unknown>;
  const fields: Record<string, string> = {};
  const out: Record<string, unknown> = {};
  for (const [name, rule] of [...Object.entries(required), ...Object.entries(optional)]) {
    const v = input[name];
    if (v === null && nullable.includes(name)) { out[name] = null; continue; }
    if (v === undefined || v === null) {
      if (name in required) fields[name] = "is required";
      continue;
    }
    const problem = rule(v);
    if (problem) fields[name] = problem;
    else out[name] = v;
  }
  if (Object.keys(fields).length > 0) throw new HttpError(422, "invalid fields", fields);
  return out;
}

export function id(v: string): string {
  if (!/^[1-9]\d{0,17}$/.test(v)) throw new HttpError(404, "not found");
  return v;
}
