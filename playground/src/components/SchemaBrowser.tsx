import type { EffectiveSchema } from "@querybridge/sdk";
import { ErrorNote } from "./ErrorNote.tsx";
import type { Loaded } from "./usePlayground.ts";

export function SchemaBrowser({
  schema,
  userName,
}: {
  schema: Loaded<EffectiveSchema>;
  userName: string;
}) {
  return (
    <aside className="schema" aria-labelledby="schema-title">
      <h2 id="schema-title">What {userName} can query</h2>
      <Body schema={schema} />
    </aside>
  );
}

function Body({ schema }: { schema: Loaded<EffectiveSchema> }) {
  if (schema.status === "loading") return <p className="quiet">Loading the schema…</p>;
  if (schema.status === "failed") return <ErrorNote error={schema.error} />;
  const { resources, relationships, enums, policy, snapshot_version } = schema.value;
  return (
    <>
      <p className="quiet">
        {policy
          ? `Schema version ${snapshot_version}, restricted by access policy revision ${policy.revision}.`
          : `Schema version ${snapshot_version}. This datasource has no access policy.`}
      </p>
      {resources.length === 0 && (
        <p>Nothing. No rule of the access policy grants this user access.</p>
      )}
      {resources.map((r) => (
        <details key={r.id}>
          <summary>
            <code>{r.id}</code>{" "}
            <span className="quiet">
              {r.columns.length} column{r.columns.length === 1 ? "" : "s"}
            </span>
          </summary>
          {r.description && <p>{r.description}</p>}
          <dl>
            {r.columns.map((c) => (
              <div key={c.name}>
                <dt>
                  <code>{c.name}</code>
                </dt>
                <dd>
                  {c.category}
                  {c.array && " array"}
                  {c.nullable && ", may be null"}
                  {c.description && <span className="quiet"> {c.description}</span>}
                  {c.enum && (
                    <span className="quiet">
                      {" "}
                      One of {enums.find((e) => e.id === c.enum)?.values.join(", ")}.
                    </span>
                  )}
                </dd>
              </div>
            ))}
          </dl>
          {relationships
            .filter((rel) => rel.from.resource === r.id)
            .map((rel) => (
              <p key={rel.id} className="relation">
                {rel.from.columns.join(", ")} refers to <code>{rel.to.resource}</code>
              </p>
            ))}
        </details>
      ))}
    </>
  );
}
