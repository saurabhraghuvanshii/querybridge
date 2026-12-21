// Package pgexec runs compiled queries on PostgreSQL datasources.
//
// Every query runs in its own read-only transaction that carries the tenant
// (pgguard.ReadTx), as a role that was checked before (pgguard.CheckRole).
// Time, rows, bytes, concurrency and connections are bounded. Cancelling the
// context cancels the statement in the database.
//
// A connection pool belongs to one credential reference of one tenant, so
// tenants never share a connection.
package pgexec

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/credentials"
	"github.com/saurabhraghuvanshii/querybridge/internal/pgguard"
	"github.com/saurabhraghuvanshii/querybridge/internal/telemetry"
)

const (
	connectTimeout  = 10 * time.Second
	maxConnIdleTime = 5 * time.Minute
	maxConnLifetime = 30 * time.Minute
	// A role's privileges can change while its pool is in use.
	roleCheckInterval = 5 * time.Minute
	// messageSlack is what a message may exceed MaxBytes by: the protocol
	// spends more bytes than JSON on short values.
	messageSlack = 64 << 10
)

// Config holds the limits. All are required.
type Config struct {
	// Timeout bounds a whole execution, connecting included.
	Timeout, StatementTimeout, LockTimeout time.Duration
	// MaxConcurrent and MaxPerTenant bound executions; more are refused.
	// MaxPerTenant is also the size of each pool.
	MaxConcurrent, MaxPerTenant int
	MaxPools                    int
	// MaxRows and MaxBytes (of the encoded rows) truncate a result.
	MaxRows, MaxBytes int
	// RequireRLS refuses roles that row-level security does not restrict to
	// one tenant, not only those that can write.
	RequireRLS bool
}

type poolKey struct{ tenant, ref string }

type pool struct {
	*pgxpool.Pool
	dsn      string
	active   int
	lastUsed time.Time
	retired  bool                 // no longer in Executor.pools; closed by its last user
	checked  map[string]time.Time // when the role was last found safe, by schemas
}

// Executor implements adapter.Executor. Create it with New.
type Executor struct {
	resolver credentials.Resolver
	cfg      Config
	logger   *slog.Logger
	ctx      context.Context // done when the executor is closed
	stop     context.CancelFunc
	open     sync.WaitGroup // pools that are not closed yet

	mu        sync.Mutex // guards the fields below and those of every pool
	running   int
	perTenant map[string]int
	pools     map[poolKey]*pool
}

// New returns an Executor. It connects to nothing yet.
func New(r credentials.Resolver, cfg Config, logger *slog.Logger) *Executor {
	ctx, stop := context.WithCancel(context.Background())
	return &Executor{resolver: r, cfg: cfg, logger: logger, ctx: ctx, stop: stop,
		perTenant: map[string]int{}, pools: map[poolKey]*pool{}}
}

// Close cancels running queries and closes every connection.
func (e *Executor) Close() {
	e.stop()
	e.mu.Lock()
	for k := range e.pools {
		e.retire(k)
	}
	e.mu.Unlock()
	e.open.Wait()
}

// Execute implements adapter.Executor.
func (e *Executor) Execute(ctx context.Context, x adapter.Execution) (*adapter.Result, error) {
	if !e.enter(x.Tenant) {
		return nil, &adapter.ExecError{Reason: adapter.ExecBusy, Detail: "concurrency limit"}
	}
	defer e.leave(x.Tenant)
	ctx, cancel := context.WithTimeout(ctx, e.cfg.Timeout)
	defer cancel()
	defer context.AfterFunc(e.ctx, cancel)()

	p, err := e.acquire(poolKey{x.Tenant, x.CredentialRef})
	if err != nil {
		return nil, err
	}
	defer e.release(p)
	res, err := e.run(ctx, p, x)
	if err != nil {
		return nil, classify(ctx, err)
	}
	return res, nil
}

func (e *Executor) enter(tenant string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.running >= e.cfg.MaxConcurrent || e.perTenant[tenant] >= e.cfg.MaxPerTenant {
		return false
	}
	e.running++
	e.perTenant[tenant]++
	return true
}

func (e *Executor) leave(tenant string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.running--
	if e.perTenant[tenant]--; e.perTenant[tenant] == 0 {
		delete(e.perTenant, tenant)
	}
}

// Usage returns the execution slots in use and their number.
func (e *Executor) Usage() (inUse, limit int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.running, e.cfg.MaxConcurrent
}

// PoolStats adds up all pools. Max is the most connections that all of them
// together may have.
func (e *Executor) PoolStats() telemetry.PoolStats {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out telemetry.PoolStats
	for _, p := range e.pools {
		st := p.Stat()
		out.InUse += int64(st.AcquiredConns())
		out.Idle += int64(st.IdleConns())
	}
	out.Max = int64(e.cfg.MaxPools * e.cfg.MaxPerTenant)
	return out
}

// acquire returns the pool for k. The secret is read every time: when it was
// replaced, so is the pool, and when it is gone nothing runs any more.
func (e *Executor) acquire(k poolKey) (*pool, error) {
	dsn, err := e.resolver.Resolve(k.tenant, k.ref)
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.ctx.Err() != nil {
		return nil, &adapter.ExecError{Reason: adapter.ExecCanceled}
	}
	p := e.pools[k]
	if p != nil && (err != nil || p.dsn != dsn) {
		e.retire(k)
		p = nil
	}
	if err != nil {
		return nil, &adapter.ExecError{Reason: adapter.ExecCredential, Detail: err.Error()}
	}
	if p == nil {
		if len(e.pools) >= e.cfg.MaxPools && !e.evict() {
			return nil, &adapter.ExecError{Reason: adapter.ExecBusy, Detail: "pool limit"}
		}
		if p, err = e.newPool(dsn); err != nil {
			return nil, err
		}
		e.pools[k] = p
	}
	p.active++
	return p, nil
}

func (e *Executor) release(p *pool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	p.active--
	p.lastUsed = time.Now()
	if p.retired && p.active == 0 {
		e.close(p)
	}
}

// retire removes a pool. Queries that use it still finish.
func (e *Executor) retire(k poolKey) {
	p := e.pools[k]
	delete(e.pools, k)
	p.retired = true
	if p.active == 0 {
		e.close(p)
	}
}

func (e *Executor) close(p *pool) {
	go func() {
		defer e.open.Done()
		p.Close()
	}()
}

// evict retires the pool that has been unused for longest, if any is unused.
func (e *Executor) evict() bool {
	var oldest *poolKey
	for k, p := range e.pools {
		if p.active == 0 && (oldest == nil || p.lastUsed.Before(e.pools[*oldest].lastUsed)) {
			oldest = &k
		}
	}
	if oldest == nil {
		return false
	}
	e.retire(*oldest)
	return true
}

func (e *Executor) newPool(dsn string) (*pool, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil { // err may quote the DSN
		return nil, &adapter.ExecError{Reason: adapter.ExecCredential, Detail: "invalid connection string"}
	}
	cfg.MaxConns = int32(e.cfg.MaxPerTenant)
	cfg.MinConns, cfg.MinIdleConns = 0, 0
	cfg.MaxConnIdleTime, cfg.MaxConnLifetime = maxConnIdleTime, maxConnLifetime
	if c := cfg.ConnConfig; c.ConnectTimeout == 0 || c.ConnectTimeout > connectTimeout {
		c.ConnectTimeout = connectTimeout
	}
	cfg.ConnConfig.RuntimeParams["application_name"] = "querybridge-execute"
	// The byte cap only applies once a row has been read. This keeps a huge
	// value from being read at all.
	cfg.ConnConfig.BuildFrontend = func(r io.Reader, w io.Writer) *pgproto3.Frontend {
		f := pgproto3.NewFrontend(r, w)
		f.SetMaxBodyLen(e.cfg.MaxBytes + messageSlack)
		return f
	}
	db, err := pgxpool.NewWithConfig(e.ctx, cfg)
	if err != nil {
		return nil, &adapter.ExecError{Reason: adapter.ExecFailed, Detail: "create pool"}
	}
	e.open.Add(1)
	return &pool{Pool: db, dsn: dsn, checked: map[string]time.Time{}}, nil
}

// outputSettings fix how PostgreSQL writes values, whatever the server, the
// database or the role are set to.
const outputSettings = `SELECT set_config('DateStyle', 'ISO, YMD', true), set_config('TimeZone', 'UTC', true),
  set_config('IntervalStyle', 'iso_8601', true), set_config('extra_float_digits', '1', true),
  set_config('bytea_output', 'hex', true), set_config('client_encoding', 'UTF8', true)`

func (e *Executor) run(ctx context.Context, p *pool, x adapter.Execution) (*adapter.Result, error) {
	params, err := encodeParams(x.Params)
	if err != nil {
		return nil, err
	}
	scope := pgguard.Scope{Tenant: x.Tenant, Subject: x.Subject,
		StatementTimeout: e.cfg.StatementTimeout, LockTimeout: e.cfg.LockTimeout}
	if err := e.checkRole(ctx, p, scope, x.Schemas); err != nil {
		return nil, err
	}
	res := &adapter.Result{Rows: []json.RawMessage{}}
	err = pgguard.ReadTx(ctx, p, scope, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, outputSettings); err != nil {
			return err
		}
		return e.read(ctx, tx.Conn().PgConn(), x, params, res)
	})
	return res, err
}

func (e *Executor) checkRole(ctx context.Context, p *pool, scope pgguard.Scope, schemas []string) error {
	key := strings.Join(schemas, "\x00")
	e.mu.Lock()
	last, ok := p.checked[key]
	e.mu.Unlock()
	if ok && time.Since(last) < roleCheckInterval {
		return nil
	}
	var r pgguard.Report
	if err := pgguard.ReadTx(ctx, p, scope, func(tx pgx.Tx) (err error) {
		r, err = pgguard.CheckRole(ctx, tx, schemas)
		return err
	}); err != nil {
		return err
	}
	var codes []string
	for _, f := range r.Findings {
		if !slices.Contains(codes, f.Code) {
			codes = append(codes, f.Code)
		}
	}
	if !r.Safe() || e.cfg.RequireRLS && len(r.Findings) > 0 {
		return &adapter.ExecError{Reason: adapter.ExecUnsafeRole,
			Detail: strings.Join(codes, ", ") + "; see querybridge pg check-role"}
	}
	if len(codes) > 0 {
		e.logger.WarnContext(ctx, "row-level security does not fully restrict the execution role; only the gateway keeps tenants apart",
			"findings", codes)
	}
	e.mu.Lock()
	p.checked[key] = time.Now()
	e.mu.Unlock()
	return nil
}

// read runs the query and adds its rows to res. The extended protocol takes
// one statement and sends parameters apart from it.
func (e *Executor) read(ctx context.Context, conn *pgconn.PgConn, x adapter.Execution, params [][]byte, res *adapter.Result) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	rr := conn.ExecParams(ctx, x.Text, params, nil, nil, nil) // text results
	size := 0
	for rr.NextRow() {
		var row []byte
		var err error
		if len(res.Rows) == e.cfg.MaxRows {
			res.Truncated = true
		} else if row, err = encodeRow(x.Columns, rr.Values()); err == nil {
			size += len(row) + 1
			res.Truncated = size > e.cfg.MaxBytes
		}
		if err != nil || res.Truncated {
			// Do not read the rest. This gives up the connection.
			cancel()
			_, _ = rr.Close()
			return err
		}
		res.Rows = append(res.Rows, row)
	}
	_, err := rr.Close()
	var tooLong *pgproto3.ExceededMaxBodyLenErr
	if errors.As(err, &tooLong) {
		res.Truncated = true
		return nil
	}
	return err
}

// classify hides everything about err but its SQLSTATE: messages can contain
// values, and those of the driver contain the host and user.
func classify(ctx context.Context, err error) error {
	var ee *adapter.ExecError
	if errors.As(err, &ee) {
		return ee
	}
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return &adapter.ExecError{Reason: adapter.ExecTimeout, Detail: "total deadline"}
	case ctx.Err() != nil:
		return &adapter.ExecError{Reason: adapter.ExecCanceled}
	}
	var pe *pgconn.PgError
	if !errors.As(err, &pe) {
		return &adapter.ExecError{Reason: adapter.ExecFailed, Detail: "no answer from the database"}
	}
	out := &adapter.ExecError{Reason: adapter.ExecFailed, Detail: "SQLSTATE " + pe.Code}
	switch pe.Code {
	case "57014", "55P03": // statement_timeout, lock_timeout
		out.Reason = adapter.ExecTimeout
	case "53300": // too_many_connections
		out.Reason = adapter.ExecBusy
	}
	return out
}
