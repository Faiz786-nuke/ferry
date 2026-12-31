import { randomBytes, scrypt, timingSafeEqual } from "node:crypto";
import { promisify } from "node:util";
import type { NextFunction, Request, Response } from "express";
import jwt from "jsonwebtoken";
import { HttpError } from "./errors";

const derive = promisify(scrypt) as (p: string, salt: string, n: number) => Promise<Buffer>;
const secret = process.env.JWT_SECRET;
if (!secret) throw new Error("JWT_SECRET is required");

export interface User { id: string; role: string }
declare global { namespace Express { interface Request { user?: User } } }

export async function hash(password: string): Promise<string> {
  const salt = randomBytes(8).toString("hex");
  return `${salt}:${(await derive(password, salt, 32)).toString("hex")}`;
}

export async function matches(password: string, stored: string): Promise<boolean> {
  const [salt, key] = stored.split(":");
  return timingSafeEqual(Buffer.from(key, "hex"), await derive(password, salt, 32));
}

export const sign = (u: User) => jwt.sign({ role: u.role }, secret, { subject: String(u.id), expiresIn: "1h", algorithm: "HS256" });

export function signedIn(req: Request, res: Response, next: NextFunction) {
  const [scheme, token] = (req.get("authorization") ?? "").split(" ");
  if (scheme.toLowerCase() !== "bearer" || !token) {
    res.set("WWW-Authenticate", "Bearer");
    throw new HttpError(401, "sign in first");
  }
  try {
    const p = jwt.verify(token, secret as string, { algorithms: ["HS256"] }) as jwt.JwtPayload;
    req.user = { id: p.sub as string, role: p.role };
  } catch {
    res.set("WWW-Authenticate", 'Bearer error="invalid_token"');
    throw new HttpError(401, "invalid token");
  }
  next();
}

export function admin(req: Request, _res: Response, next: NextFunction) {
  if (req.user?.role !== "admin") throw new HttpError(403, "not allowed");
  next();
}
