package adapter

import (
	"context"
	"encoding/json"
)

// Executor is implemented by adapters whose compiled queries the gateway can
// run itself. Queries of other kinds are only returned to the caller.
//
// Implementations must be safe for concurrent use, only read, stop the query
// in the target system when ctx is done, and bound time, rows and memory.
// Failures are returned as *ExecError.
type Executor interface {
	Execute(ctx context.Context, e Execution) (*Result, error)
}

// Execution is one authorized query. Only query.Planner.Authorize makes
// them, from IR; there is no way to put text from a client into one.
type Execution struct {
	// Tenant and Subject come from the authenticated principal.
	Tenant, Subject string
	// CredentialRef is the datasource's, in Tenant's namespace.
	CredentialRef string
	// Schemas are the database schemas the datasource exposes.
	Schemas []string
	Text    string
	Params  []Param
	Columns []Column
}

// Result holds the rows of a query. Each is a JSON array with one value per
// column; docs/api/README.md describes how values are encoded.
type Result struct {
	Rows []json.RawMessage
	// Truncated: the executor's row or byte cap left rows out.
	Truncated bool
}

// Reasons of an ExecError.
const (
	ExecBusy       = "busy"        // a concurrency or connection limit was reached
	ExecTimeout    = "timeout"     // a deadline passed
	ExecCanceled   = "canceled"    // the caller went away or the gateway stops
	ExecCredential = "credential"  // the credential reference has no usable secret
	ExecUnsafeRole = "unsafe_role" // the database role has more rights than it should
	ExecFailed     = "failed"      // anything else
)

// ExecError is a failed execution. Detail is for the operator's log. It must
// not contain messages of the target system, which can quote data.
type ExecError struct {
	Reason string
	Detail string
}

func (e *ExecError) Error() string {
	if e.Detail == "" {
		return "execution: " + e.Reason
	}
	return "execution: " + e.Reason + ": " + e.Detail
}
