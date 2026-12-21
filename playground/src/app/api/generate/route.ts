import { generate } from "../../../server/api.ts";

export function POST(request: Request): Promise<Response> {
  return generate(request);
}
