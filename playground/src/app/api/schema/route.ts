import { schema } from "../../../server/api.ts";

export function GET(request: Request): Promise<Response> {
  return schema(request);
}
