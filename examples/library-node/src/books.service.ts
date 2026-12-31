import { ConflictException, Injectable, NotFoundException } from "@nestjs/common";
import type { BookQuery, ChangedBook, NewBook } from "./books.dto.js";
import { Database } from "./database.js";
import type { Prisma } from "./generated/client.js";

const size = 5;
const details = { author: { select: { name: true } }, _count: { select: { loans: { where: { returnedAt: null } } } } } satisfies Prisma.BookInclude;
type Row = Prisma.BookGetPayload<{ include: typeof details }>;

const shown = ({ authorId, deletedAt, author, _count, published, ...b }: Row) => ({
  ...b, author: author.name, published: published?.toISOString().slice(0, 10) ?? null, available: Math.max(0, b.copies - _count.loans),
});

@Injectable()
export class BooksService {
  constructor(private readonly db: Database) {}

  async list({ search, topic, page, sort, free }: BookQuery) {
    const where: Prisma.BookWhereInput = {
      deletedAt: null,
      ...(search && { OR: [{ title: { contains: search, mode: "insensitive" } }, { author: { name: { startsWith: search } } }] }),
      ...(topic && { topics: { has: topic } }),
      ...(free && { loans: { none: { returnedAt: null } } }),
    };
    const [total, rows] = await this.db.$transaction([
      this.db.book.count({ where }),
      this.db.book.findMany({ where, include: details, orderBy: [{ [sort]: "asc" }, { id: "asc" }], skip: (page - 1) * size, take: size }),
    ]);
    return { total, pages: Math.ceil(total / size), books: rows.map(shown) };
  }

  async one(id: number) {
    const row = await this.db.book.findFirst({ where: { id, deletedAt: null }, include: details });
    if (!row) throw new NotFoundException(`Book ${id} not found`);
    return shown(row);
  }

  async add({ author, published, ...b }: NewBook) {
    const row = await this.db.book.create({
      data: { ...b, published: published ? new Date(published.slice(0, 10)) : null, author: { connectOrCreate: { where: { name: author }, create: { name: author } } } },
      include: details,
    });
    return shown(row);
  }

  async change(id: number, data: ChangedBook) {
    await this.one(id);
    return shown(await this.db.book.update({ where: { id }, data, include: details }));
  }

  async remove(id: number) {
    const book = await this.one(id);
    if (book.available !== book.copies) throw new ConflictException("Some copies are lent");
    await this.db.book.update({ where: { id }, data: { deletedAt: new Date() } });
  }
}
