/**
 * Requests must come from this playground's own pages. The server holds an
 * API key, so any other site the user has open could otherwise spend it.
 */

const LOOPBACK = new Set(["127.0.0.1", "localhost", "[::1]"]);

/**
 * Only loopback names are served. A DNS rebinding attack reaches the
 * loopback port under the attacker's own name, which is still in Host.
 */
export function isLocalHost(host: string | null): boolean {
  if (host === null) return false;
  const match = /^(\[[0-9a-f:]+\]|[^:]+)(?::\d{1,5})?$/i.exec(host);
  return match?.[1] !== undefined && LOOPBACK.has(match[1].toLowerCase());
}

/** Why the request is refused, or undefined when it is one of ours. */
export function refusal(request: Request): string | undefined {
  const { headers, method } = request;
  const host = headers.get("host");
  if (!isLocalHost(host)) return "The playground only answers on 127.0.0.1 and localhost.";
  const site = headers.get("sec-fetch-site");
  if (site !== null && site !== "same-origin" && site !== "none") {
    return "Requests from other sites are refused.";
  }
  if (method === "GET") return undefined;
  if (headers.get("origin") !== `http://${host}`) return "Requests from other sites are refused.";
  if (!headers.get("content-type")?.toLowerCase().startsWith("application/json")) {
    return "The request must be JSON.";
  }
  return undefined;
}

/** `dev` allows what Next.js needs for hot reloading. */
export function contentSecurityPolicy(nonce: string, dev: boolean): string {
  return [
    "default-src 'none'",
    `script-src 'nonce-${nonce}' 'strict-dynamic'${dev ? " 'unsafe-eval'" : ""}`,
    dev ? "style-src 'self' 'unsafe-inline'" : "style-src 'self'",
    "font-src 'self'",
    "img-src 'self'",
    "connect-src 'self'",
    "form-action 'none'",
    "frame-ancestors 'none'",
    "base-uri 'none'",
  ].join("; ");
}
