export class Problem extends Error {
  constructor(readonly statusCode: number, readonly title: string, readonly extra: object = {}) { super(title); }
}
