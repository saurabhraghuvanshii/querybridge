import { type NextRequest, NextResponse } from "next/server";
import { contentSecurityPolicy, isLocalHost } from "./server/guard.ts";

/** Host check and security headers for everything. The API routes check requests again themselves. */
export function proxy(request: NextRequest): NextResponse {
  if (!isLocalHost(request.headers.get("host"))) {
    return new NextResponse("The playground only answers on 127.0.0.1 and localhost.\n", {
      status: 403,
    });
  }
  const nonce = Buffer.from(crypto.randomUUID()).toString("base64");
  const csp = contentSecurityPolicy(nonce, process.env.NODE_ENV === "development");
  // Next.js reads the nonce for its own scripts from the request header.
  const headers = new Headers(request.headers);
  headers.set("Content-Security-Policy", csp);
  const response = NextResponse.next({ request: { headers } });
  response.headers.set("Content-Security-Policy", csp);
  response.headers.set("X-Content-Type-Options", "nosniff");
  response.headers.set("Referrer-Policy", "no-referrer");
  response.headers.set("Cross-Origin-Opener-Policy", "same-origin");
  response.headers.set("Cross-Origin-Resource-Policy", "same-origin");
  return response;
}
