import "reflect-metadata";
import { UnprocessableEntityException, ValidationPipe } from "@nestjs/common";
import { NestFactory } from "@nestjs/core";
import type { NestExpressApplication } from "@nestjs/platform-express";
import { AppModule } from "./app.module.js";

const app = await NestFactory.create<NestExpressApplication>(AppModule, { logger: ["error"] });
app.setGlobalPrefix("api", { exclude: ["health"] });
app.useBodyParser("json", { limit: "10kb" });
app.useGlobalPipes(new ValidationPipe({
  whitelist: true, forbidNonWhitelisted: true, transform: true,
  exceptionFactory: (errors) => new UnprocessableEntityException({
    message: "Check the input", problems: Object.fromEntries(errors.map((e) => [e.property, Object.keys(e.constraints ?? {}).sort()])),
  }),
}));
app.enableShutdownHooks();
await app.listen(process.env.PORT ?? 3000, "0.0.0.0");
