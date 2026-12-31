import { Pool, PoolClient } from "pg";

export const pool = new Pool({ connectionString: process.env.DATABASE_URL, max: 10 });
pool.on("error", (e) => console.error(JSON.stringify({ level: "error", msg: e.message })));

export async function transaction<T>(work: (c: PoolClient) => Promise<T>): Promise<T> {
  const c = await pool.connect();
  let broken: Error | undefined;
  try {
    await c.query("BEGIN");
    const out = await work(c);
    await c.query("COMMIT");
    return out;
  } catch (e) {
    await c.query("ROLLBACK").catch((x: Error) => { broken = x; });
    throw e;
  } finally {
    c.release(broken);
  }
}
