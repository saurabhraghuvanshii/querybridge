import { validate } from "../../../server/api.ts";

export function POST(request: Request): Promise<Response> {
  return validate(request);
}
