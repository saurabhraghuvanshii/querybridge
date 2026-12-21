import { session } from "../../../server/api.ts";

export function GET(request: Request): Promise<Response> {
  return session(request);
}
