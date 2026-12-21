import type { ReactNode } from "react";
import type { ErrorBody } from "../lib/contract.ts";

export function ErrorNote({ error, children }: { error: ErrorBody; children?: ReactNode }) {
  return (
    <div className="error" role="alert">
      <p>{error.message}</p>
      {error.details.length > 0 && (
        <ul>
          {error.details.map((d) => (
            <li key={d.field + d.reason}>
              <code>{d.field}</code>: {d.reason}
            </li>
          ))}
        </ul>
      )}
      <p className="quiet">
        Code <code>{error.code}</code>
        {error.request_id && (
          <>
            , request <code>{error.request_id}</code>
          </>
        )}
      </p>
      {children}
    </div>
  );
}
