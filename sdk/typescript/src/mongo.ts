import type { CompiledQuery, QueryParameter } from "./types.js";

export interface MongoCommand {
  /** The database to run `command` on. */
  database: string;
  /** An `aggregate` command as MongoDB Extended JSON v2. */
  command: Record<string, unknown>;
}

/**
 * Binds the parameters of a compiled `mongodb` query and returns the command
 * to run:
 *
 *     const { database, command } = mongoCommand(response.query);
 *     await client.db(database).command(EJSON.deserialize(command));
 *
 * Do not fill in `let` yourself. MongoDB evaluates its values as
 * expressions, so user text such as "$email" would read a field; here every
 * value is wrapped in `$literal`.
 */
export function mongoCommand(query: CompiledQuery): MongoCommand {
  if (query.dialect !== "mongodb") {
    throw new TypeError(`expected a mongodb query, got ${query.dialect}`);
  }
  const { database, collection, pipeline } = JSON.parse(query.text) as {
    database?: unknown;
    collection?: unknown;
    pipeline?: unknown;
  };
  if (typeof database !== "string" || typeof collection !== "string" || !Array.isArray(pipeline)) {
    throw new TypeError("not a compiled mongodb query");
  }
  const bound: Record<string, unknown> = {};
  for (const p of query.parameters) {
    bound[`p${p.position}`] = { $literal: extended(p) };
  }
  return { database, command: { aggregate: collection, pipeline, let: bound, cursor: {} } };
}

function extended(p: QueryParameter): unknown {
  const { type, value } = p;
  if (type === "string" && typeof value === "string") return value;
  if (type === "bool" && typeof value === "boolean") return value;
  if (type === "decimal" && typeof value === "string") return { $numberDecimal: value };
  if (type === "date" && typeof value === "string") return { $date: value };
  if (type === "double" && typeof value === "number") return { $numberDouble: String(value) };
  if (type === "long" && typeof value === "number") {
    // JSON.parse has already rounded larger integers; binding one would
    // silently query for a different number.
    if (!Number.isSafeInteger(value)) {
      throw new RangeError(`parameter ${p.position} is too large for a JavaScript number`);
    }
    return { $numberLong: String(value) };
  }
  throw new TypeError(`parameter ${p.position} is not a ${type}`);
}
