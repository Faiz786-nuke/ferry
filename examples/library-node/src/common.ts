import { type ArgumentsHost, type CallHandler, type CanActivate, Catch, type ExceptionFilter, type ExecutionContext, Injectable, type NestInterceptor, SetMetadata, UnauthorizedException } from "@nestjs/common";
import { Reflector } from "@nestjs/core";
import type { Response } from "express";
import { map } from "rxjs";
import { Database } from "./database.js";
import { type Member, Prisma } from "./generated/client.js";

// Every successful answer is wrapped, except the health check.
@Injectable()
export class Wrap implements NestInterceptor {
  intercept(ctx: ExecutionContext, next: CallHandler) {
    if (ctx.switchToHttp().getRequest().path === "/health") return next.handle();
    return next.handle().pipe(map((data) => (data === undefined ? undefined : { data })));
  }
}

@Catch(Prisma.PrismaClientKnownRequestError)
export class DatabaseErrors implements ExceptionFilter {
  catch(e: Prisma.PrismaClientKnownRequestError, host: ArgumentsHost) {
    const res = host.switchToHttp().getResponse<Response>();
    if (e.code === "P2002") return res.status(409).json({ message: "Already exists" });
    if (e.code === "P2025") return res.status(404).json({ message: "Not found" });
    return res.status(500).json({ message: "Database error" });
  }
}

export const GoldOnly = () => SetMetadata("gold", true);

@Injectable()
export class MemberGuard implements CanActivate {
  constructor(private readonly db: Database, private readonly reflector: Reflector) {}
  async canActivate(ctx: ExecutionContext) {
    const req = ctx.switchToHttp().getRequest();
    const email = req.headers["x-member"];
    const member: Member | null = email ? await this.db.member.findUnique({ where: { email: String(email).toLowerCase() } }) : null;
    if (!member) throw new UnauthorizedException("Say who you are");
    req.member = member;
    return member.level === "gold" || !this.reflector.getAllAndOverride<boolean>("gold", [ctx.getHandler(), ctx.getClass()]);
  }
}
