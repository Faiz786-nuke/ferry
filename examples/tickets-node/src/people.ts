import { eq } from "drizzle-orm";
import { db } from "./db.js";
import { people } from "./schema.js";

export type Person = typeof people.$inferSelect;

export const caller = async (keyHash: string): Promise<Person | undefined> =>
  (await db.select().from(people).where(eq(people.keyHash, keyHash)).limit(1))[0];
