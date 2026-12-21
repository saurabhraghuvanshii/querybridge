import { readFile } from "node:fs/promises";
import path from "node:path";
import { QueryBridgeClient } from "@querybridge/sdk";

export type Env = Readonly<Record<string, string | undefined>>;

/** The playground's own setup is wrong. The message is shown and never contains the key. */
export class SetupError extends Error {}

/**
 * Builds the gateway client from server settings, read per request so that
 * a new key needs no restart:
 *   QB_GATEWAY_URL   default http://127.0.0.1:8080
 *   QB_API_KEY       the key, or
 *   QB_API_KEY_FILE  a file with it, default ../.local/dev-api-key
 */
export async function loadClient(env: Env): Promise<QueryBridgeClient> {
  const baseUrl = env.QB_GATEWAY_URL ?? "http://127.0.0.1:8080";
  const apiKey = env.QB_API_KEY ?? (await readKeyFile(env.QB_API_KEY_FILE));
  try {
    return new QueryBridgeClient({ baseUrl, apiKey, timeoutMs: 10_000 });
  } catch {
    throw new SetupError("QB_GATEWAY_URL or the API key is malformed.");
  }
}

async function readKeyFile(file: string | undefined): Promise<string> {
  // turbopackIgnore: the path is a runtime setting, not something to bundle.
  const target =
    file ?? path.join(/*turbopackIgnore: true*/ process.cwd(), "../.local/dev-api-key");
  let text = "";
  try {
    text = (await readFile(/*turbopackIgnore: true*/ target, "utf8")).trim();
  } catch {
    // Reported below; the path may say more about the machine than the browser needs.
  }
  if (text === "") {
    throw new SetupError("The playground has no API key. Run `make dev-keys`, or set QB_API_KEY.");
  }
  return text;
}
