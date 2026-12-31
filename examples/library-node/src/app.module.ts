import { Controller, Get, Module } from "@nestjs/common";
import { APP_FILTER, APP_INTERCEPTOR } from "@nestjs/core";
import { BooksController } from "./books.controller.js";
import { BooksService } from "./books.service.js";
import { DatabaseErrors, Wrap } from "./common.js";
import { LoansController } from "./loans.controller.js";
import { Database } from "./database.js";

@Controller("health")
class HealthController {
  @Get() get() { return { status: "ok" }; }
}

@Module({
  controllers: [HealthController, BooksController, LoansController],
  providers: [Database, BooksService, { provide: APP_FILTER, useClass: DatabaseErrors }, { provide: APP_INTERCEPTOR, useClass: Wrap }],
})
export class AppModule {}
