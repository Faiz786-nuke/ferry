import { relations } from "drizzle-orm";
import { bigint, boolean, date, index, integer, jsonb, numeric, pgEnum, pgTable, text, timestamp, uuid, varchar } from "drizzle-orm/pg-core";

export const priority = pgEnum("priority", ["low", "normal", "high"]);
export const status = pgEnum("status", ["open", "waiting", "closed"]);

export const people = pgTable("people", {
  id: integer().primaryKey().generatedAlwaysAsIdentity(),
  name: varchar({ length: 80 }).notNull(),
  role: text({ enum: ["user", "agent"] }).notNull(),
  keyHash: text("key_hash").notNull().unique(),
  active: boolean().notNull().default(true),
});

export const tickets = pgTable("tickets", {
  id: bigint({ mode: "number" }).primaryKey().generatedAlwaysAsIdentity(),
  ref: uuid().notNull().defaultRandom(),
  authorId: integer("author_id").notNull().references(() => people.id),
  title: varchar({ length: 120 }).notNull(),
  body: text(),
  priority: priority().notNull().default("normal"),
  status: status().notNull().default("open"),
  labels: jsonb().$type<string[]>().notNull().default([]),
  due: date(),
  cost: numeric({ precision: 10, scale: 2 }),
  version: integer().notNull().default(1),
  createdAt: timestamp("created_at", { withTimezone: true }).notNull().defaultNow(),
  updatedAt: timestamp("updated_at", { withTimezone: true }).notNull().defaultNow().$onUpdate(() => new Date()),
}, (t) => [index("tickets_author").on(t.authorId)]);

export const comments = pgTable("comments", {
  id: bigint({ mode: "number" }).primaryKey().generatedAlwaysAsIdentity(),
  ticketId: bigint("ticket_id", { mode: "number" }).notNull().references(() => tickets.id, { onDelete: "cascade" }),
  authorId: integer("author_id").notNull().references(() => people.id),
  text: text().notNull(),
  createdAt: timestamp("created_at", { withTimezone: true }).notNull().defaultNow(),
});

export const ticketsRelations = relations(tickets, ({ one, many }) => ({
  author: one(people, { fields: [tickets.authorId], references: [people.id] }),
  comments: many(comments),
}));
export const commentsRelations = relations(comments, ({ one }) => ({
  ticket: one(tickets, { fields: [comments.ticketId], references: [tickets.id] }),
  author: one(people, { fields: [comments.authorId], references: [people.id] }),
}));
