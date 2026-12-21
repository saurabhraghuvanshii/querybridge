import type { CompiledQuery } from "@querybridge/sdk";

export interface QueryPart {
  text: string;
  parameter: boolean;
}

const PLACEHOLDER: Record<string, RegExp> = {
  postgresql: /(\$\d+)/,
  mongodb: /(\$\$p\d+)/,
  "efl/1": /(:\d+)/,
};

const CLAUSE = /(?= (?:FROM|LEFT JOIN|WHERE|GROUP BY|HAVING|ORDER BY|LIMIT|OFFSET) )/;

/**
 * Splits a query into lines and marks its placeholders, for display. Joined
 * together, the parts are the original text.
 */
export function splitQuery({ dialect, text }: CompiledQuery): QueryPart[][] {
  const lines = dialect === "postgresql" ? text.split(CLAUSE) : [text];
  const placeholder = PLACEHOLDER[dialect];
  return lines.map((line) => {
    const parts = placeholder ? line.split(placeholder) : [line];
    // split() with a group puts the matches at the odd positions.
    return parts.map((t, i) => ({ text: t, parameter: i % 2 === 1 })).filter((p) => p.text !== "");
  });
}
