import type { ExecuteResponse } from "../lib/contract.ts";

export function Results({ result, simulated }: { result: ExecuteResponse; simulated: boolean }) {
  const { columns, rows, row_count, truncated, duration_ms } = result;
  return (
    <>
      <p>
        {row_count} row{row_count === 1 ? "" : "s"} in {Math.round(duration_ms)} ms.
        {truncated && (
          <strong> The result was cut off. There are more rows than shown here.</strong>
        )}
        {simulated && " The rows are real, but the query comes from a simulated answer."}
      </p>
      {rows.length === 0 ? (
        <p>No row matches these filters.</p>
      ) : (
        // biome-ignore lint/a11y/noNoninteractiveTabindex: lets keyboard users scroll the table
        <section className="scroll" tabIndex={0} aria-label="Result rows">
          <table>
            <thead>
              <tr>
                {columns.map((c) => (
                  <th scope="col" key={c.name}>
                    {c.name}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody>
              {rows.map((row, i) => (
                // biome-ignore lint/suspicious/noArrayIndexKey: rows have no key and never move
                <tr key={i}>
                  {columns.map((c, j) => (
                    <td key={c.name} className={isNumeric(c.category) ? "number" : undefined}>
                      <Cell value={row[j]} />
                    </td>
                  ))}
                </tr>
              ))}
            </tbody>
          </table>
        </section>
      )}
    </>
  );
}

function isNumeric(category: string): boolean {
  return category === "integer" || category === "decimal" || category === "float";
}

function Cell({ value }: { value: unknown }) {
  if (value === null || value === undefined) return <em className="quiet">null</em>;
  return typeof value === "object" ? JSON.stringify(value) : String(value);
}
