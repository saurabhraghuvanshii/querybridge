// Package audit records every attempt to execute a query: who, on what,
// under which policy, and how it ended. It never records query text, values
// or questions.
package audit

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Kind is what happened to an execution.
type Kind string

// An allowed attempt is Started before the query runs and Finished after. A
// refused one is only Refused.
const (
	Started  Kind = "started"
	Finished Kind = "finished"
	Refused  Kind = "refused"
)

// OutcomeOK is the outcome of a query that ran. Others are the reasons of
// adapter.ExecError (Finished) or API error codes (Refused).
const OutcomeOK = "ok"

// Event is one entry.
type Event struct {
	ExecutionID   string
	Kind          Kind
	RequestID     string
	Tenant        string
	ApplicationID string
	KeyID         string
	Subject       string
	Roles         []string
	// DatasourceID, PlanID and PolicyRevision are empty when a request was
	// refused before they were known.
	DatasourceID   string
	PlanID         string
	PolicyRevision int
	Outcome        string // empty for Started
	// Rows, Truncated and Duration are only recorded for Finished.
	Rows      int
	Truncated bool
	Duration  time.Duration
}

// Log stores events. Nothing changes or removes them.
type Log interface {
	Append(ctx context.Context, e Event) error
}

// NewExecutionID returns a random ID that connects the events of an attempt.
func NewExecutionID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "ex_" + hex.EncodeToString(b), nil
}

// PGLog stores events in the metadata database (qb_meta.execution_audit).
type PGLog struct{ pool *pgxpool.Pool }

// NewPGLog returns a PostgreSQL-backed Log.
func NewPGLog(pool *pgxpool.Pool) *PGLog { return &PGLog{pool: pool} }

// Append implements Log.
func (l *PGLog) Append(ctx context.Context, e Event) error {
	var rows, truncated, ms any
	if e.Kind == Finished {
		rows, truncated, ms = e.Rows, e.Truncated, e.Duration.Milliseconds()
	}
	if _, err := l.pool.Exec(ctx, `INSERT INTO qb_meta.execution_audit
	  (execution_id, event, request_id, tenant_id, application_id, key_id, subject, roles,
	   datasource_id, plan_id, policy_revision, outcome, row_count, truncated, duration_ms)
	  VALUES ($1, $2, $3, $4, $5, $6, $7, $8, nullif($9, ''), nullif($10, ''), nullif($11::integer, 0), nullif($12, ''), $13, $14, $15)`,
		e.ExecutionID, string(e.Kind), e.RequestID, e.Tenant, e.ApplicationID, e.KeyID, e.Subject, append([]string{}, e.Roles...),
		e.DatasourceID, e.PlanID, e.PolicyRevision, e.Outcome, rows, truncated, ms); err != nil {
		return fmt.Errorf("audit: append: %w", err)
	}
	return nil
}

// MemoryLog is a Log for tests.
type MemoryLog struct {
	mu     sync.Mutex
	events []Event
	err    error
}

// Append implements Log.
func (l *MemoryLog) Append(_ context.Context, e Event) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err != nil {
		return l.err
	}
	l.events = append(l.events, e)
	return nil
}

// Fail makes Append return err.
func (l *MemoryLog) Fail(err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.err = err
}

// Take returns the events so far and forgets them.
func (l *MemoryLog) Take() []Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.events
	l.events = nil
	return out
}
