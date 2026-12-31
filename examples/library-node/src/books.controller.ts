import { Body, Controller, Delete, Get, HttpCode, Param, ParseIntPipe, Patch, Post, Query, UseGuards } from "@nestjs/common";
import { BookQuery, ChangedBook, NewBook } from "./books.dto.js";
import { BooksService } from "./books.service.js";
import { GoldOnly, MemberGuard } from "./common.js";

@Controller("books")
export class BooksController {
  constructor(private readonly books: BooksService) {}

  @Get() list(@Query() query: BookQuery) { return this.books.list(query); }
  @Get(":id") one(@Param("id", ParseIntPipe) id: number) { return this.books.one(id); }
  @Post() @UseGuards(MemberGuard) @GoldOnly() add(@Body() book: NewBook) { return this.books.add(book); }
  @Patch(":id") @UseGuards(MemberGuard) @GoldOnly() change(@Param("id", ParseIntPipe) id: number, @Body() data: ChangedBook) { return this.books.change(id, data); }
  @Delete(":id") @HttpCode(204) @UseGuards(MemberGuard) @GoldOnly() remove(@Param("id", ParseIntPipe) id: number) { return this.books.remove(id); }
}
