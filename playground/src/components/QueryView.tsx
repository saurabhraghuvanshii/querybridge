import type { CompiledQuery } from "@querybridge/sdk";
import { hasInexactNumber } from "../lib/draft.ts";
import { splitQuery } from "../lib/query-text.ts";

/** The compiled query exactly as the gateway returned it; only its layout is ours. */
export function QueryView({ query }: { query: CompiledQuery }) {
  return (
    <>
      <pre className="query" data-testid="query">
        <code>
          {splitQuery(query).map((line, i) => (
            // biome-ignore lint/suspicious/noArrayIndexKey: the text never changes in place
            <span className="query-line" key={i}>
              {line.map((part, j) =>
                part.parameter ? (
                  // biome-ignore lint/suspicious/noArrayIndexKey: see above
                  <mark key={j}>{part.text}</mark>
                ) : (
                  part.text
                ),
              )}
            </span>
          ))}
        </code>
      </pre>
      {query.parameters.length > 0 && (
        <table className="parameters">
          <caption>Parameters, bound separately from the text</caption>
          <thead>
            <tr>
              <th scope="col">No.</th>
              <th scope="col">Value</th>
              <th scope="col">Type</th>
            </tr>
          </thead>
          <tbody>
            {query.parameters.map((p) => (
              <tr key={p.position}>
                <td>{p.position}</td>
                <td>
                  <code>
                    {hasInexactNumber(p.value) ? "about " : ""}
                    {JSON.stringify(p.value)}
                  </code>
                </td>
                <td>
                  <code>{p.type}</code>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </>
  );
}
