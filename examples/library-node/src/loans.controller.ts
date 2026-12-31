import { BadRequestException, Body, ConflictException, Controller, Get, HttpCode, NotFoundException, Param, ParseIntPipe, Post, Req, UseGuards } from "@nestjs/common";
import { IsInt } from "class-validator";
import { MemberGuard } from "./common.js";
import { Database } from "./database.js";
import type { Member } from "./generated/client.js";

class NewLoan {
  @IsInt() bookId: number;
}

@Controller("loans")
@UseGuards(MemberGuard)
export class LoansController {
  constructor(private readonly db: Database) {}

  @Get() async mine(@Req() { member }: { member: Member }) {
    const loans = await this.db.loan.findMany({ where: { memberId: member.id }, include: { book: { select: { title: true, price: true } } }, orderBy: [{ returnedAt: { sort: "asc", nulls: "first" } }, { id: "desc" }] });
    const value = await this.db.book.aggregate({ _sum: { price: true }, where: { loans: { some: { memberId: member.id, returnedAt: null } } } });
    return { member: member.email, loans: loans.map(({ memberId, ...l }) => l), value: value._sum.price ?? 0 };
  }

  @Post() async take(@Req() { member }: { member: Member }, @Body() { bookId }: NewLoan) {
    return this.db.$transaction(async (tx) => {
      const [book] = await tx.$queryRaw<{ copies: number }[]>`SELECT copies FROM "Book" WHERE id = ${bookId} AND "deletedAt" IS NULL FOR UPDATE`;
      if (!book) throw new BadRequestException("There is no such book");
      const [lent, mine] = [await tx.loan.count({ where: { bookId, returnedAt: null } }), await tx.loan.count({ where: { memberId: member.id, returnedAt: null } })];
      if (lent >= book.copies) throw new ConflictException({ message: "No copy left", lent });
      if (member.level === "basic" && mine >= 2) throw new ConflictException({ message: "Too many loans", mine });
      return tx.loan.create({ data: { bookId, memberId: member.id }, select: { id: true, bookId: true, takenAt: true } });
    });
  }

  @Post(":id/return") @HttpCode(200) async giveBack(@Req() { member }: { member: Member }, @Param("id", ParseIntPipe) id: number) {
    const { count } = await this.db.loan.updateMany({ where: { id, memberId: member.id, returnedAt: null }, data: { returnedAt: new Date() } });
    if (count === 0) throw new NotFoundException();
    return this.db.loan.findUniqueOrThrow({ where: { id }, omit: { memberId: true } });
  }
}
