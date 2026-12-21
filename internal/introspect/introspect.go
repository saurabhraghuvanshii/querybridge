// Package introspect discovers a PostgreSQL schema and produces a
// normalized schema.Snapshot.
//
// Discovery is permission-scoped: it reports only schemas the connecting
// role has USAGE on, relations it can SELECT from (at least one column) and
// columns it can SELECT. Keys, indexes, checks and foreign keys are kept only
// when every column they reference is visible; omissions are reported as
// counts, never by name, so the snapshot does not reveal objects the role
// cannot read. Comments of invisible objects are never read into the
// snapshot.
//
// All catalog queries are parameterized and run in a read-only transaction
// with a statement timeout and search_path pinned to pg_catalog.
package introspect

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// Errors.
var (
	// ErrInvalidOptions: no schemas were requested, or a name is not allowed.
	ErrInvalidOptions = errors.New("introspect: invalid options")
	// ErrNothingVisible: the role can read no relation in the requested schemas.
	ErrNothingVisible = errors.New("introspect: no readable tables or views in the requested schemas")
)

// reservedSchemas are never introspected.
var reservedSchemas = []string{"pg_catalog", "information_schema", "pg_toast"}

// Options control discovery.
type Options struct {
	// Schemas to introspect (required, explicit allowlist).
	Schemas []string
	// StatementTimeout per catalog query (default 10s).
	StatementTimeout time.Duration
}

// ValidateOptions checks and normalizes opts.
func ValidateOptions(opts *Options) error {
	if len(opts.Schemas) == 0 || len(opts.Schemas) > schema.MaxSchemas {
		return fmt.Errorf("%w: 1-%d schemas required", ErrInvalidOptions, schema.MaxSchemas)
	}
	for _, s := range opts.Schemas {
		if !schema.ValidIdentifier(s) || slices.Contains(reservedSchemas, s) || strings.HasPrefix(s, "pg_") {
			return fmt.Errorf("%w: schema %q is not allowed", ErrInvalidOptions, s)
		}
	}
	slices.Sort(opts.Schemas)
	opts.Schemas = slices.Compact(opts.Schemas)
	if opts.StatementTimeout <= 0 {
		opts.StatementTimeout = 10 * time.Second
	}
	return nil
}

// Discover connects with dsn, introspects in a read-only transaction and
// returns a normalized snapshot. Errors never contain the DSN.
func Discover(ctx context.Context, dsn string, opts Options) (schema.Snapshot, error) {
	if err := ValidateOptions(&opts); err != nil {
		return schema.Snapshot{}, err
	}
	conn, err := Connect(ctx, dsn)
	if err != nil {
		return schema.Snapshot{}, err
	}
	defer func() { _ = conn.Close(context.Background()) }()
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return schema.Snapshot{}, fmt.Errorf("introspect: begin: %w", redact(err))
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	return Run(ctx, tx, opts)
}

// Connect opens a connection for reading the catalog. Its errors never
// contain connection details.
func Connect(ctx context.Context, dsn string) (*pgx.Conn, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, errors.New("introspect: invalid connection string")
	}
	if cfg.ConnectTimeout == 0 || cfg.ConnectTimeout > 10*time.Second {
		cfg.ConnectTimeout = 10 * time.Second
	}
	cfg.RuntimeParams["application_name"] = "querybridge-introspect"
	cfg.RuntimeParams["default_transaction_read_only"] = "on"
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("introspect: connect: %w", redact(err))
	}
	return conn, nil
}

// redact drops connection details from pgx errors (which can include host
// and user) and keeps only the SQLSTATE when present.
func redact(err error) error {
	var pgErr interface{ SQLState() string }
	if errors.As(err, &pgErr) {
		return fmt.Errorf("database error (SQLSTATE %s)", pgErr.SQLState())
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return err
	}
	return errors.New("connection failed")
}

// Run introspects using tx, which must be a read-only transaction.
func Run(ctx context.Context, tx pgx.Tx, opts Options) (schema.Snapshot, error) {
	if err := ValidateOptions(&opts); err != nil {
		return schema.Snapshot{}, err
	}
	i := &run{tx: tx, opts: opts}
	snap, err := i.do(ctx)
	if err != nil {
		return schema.Snapshot{}, err
	}
	if err := schema.Normalize(&snap); err != nil {
		return schema.Snapshot{}, fmt.Errorf("introspect: produced invalid snapshot: %w", err)
	}
	return snap, nil
}

type run struct {
	tx   pgx.Tx
	opts Options

	omittedConstraints int
	omittedNames       int
}

type relInfo struct {
	oid      uint32
	res      *schema.Resource
	attnames map[int16]string // visible columns only
}

func (i *run) do(ctx context.Context) (schema.Snapshot, error) {
	if _, err := i.tx.Exec(ctx, `SELECT set_config('statement_timeout', $1, true), set_config('search_path', 'pg_catalog', true)`,
		strconv.FormatInt(i.opts.StatementTimeout.Milliseconds(), 10)); err != nil {
		return schema.Snapshot{}, fmt.Errorf("introspect: configure session: %w", redact(err))
	}
	snap := schema.Snapshot{Format: schema.FormatV1, Source: &schema.Source{Schemas: i.opts.Schemas}}
	var version string
	if err := i.tx.QueryRow(ctx, `SELECT current_setting('server_version_num')`).Scan(&version); err == nil {
		if n, err := strconv.Atoi(version); err == nil {
			snap.Source.ServerVersion = strconv.Itoa(n / 10000)
		}
	}

	// Schemas the role can use. Missing and inaccessible schemas are reported
	// identically so existence is not revealed.
	rows, err := i.tx.Query(ctx, `SELECT n.nspname FROM pg_namespace n
	  WHERE n.nspname = ANY($1) AND has_schema_privilege(n.oid, 'USAGE')`, i.opts.Schemas)
	if err != nil {
		return snap, fmt.Errorf("introspect: schemas: %w", redact(err))
	}
	usable, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return snap, fmt.Errorf("introspect: schemas: %w", redact(err))
	}
	for _, s := range i.opts.Schemas {
		if !slices.Contains(usable, s) {
			snap.Warnings = append(snap.Warnings, fmt.Sprintf("schema %q was not found or is not accessible to the introspecting role", s))
		}
	}

	rels, err := i.relations(ctx, usable)
	if err != nil {
		return snap, err
	}
	if len(rels) == 0 {
		return snap, ErrNothingVisible
	}
	byOID := map[uint32]*relInfo{}
	oids := make([]uint32, 0, len(rels))
	for _, r := range rels {
		byOID[r.oid] = r
		oids = append(oids, r.oid)
	}
	enumOIDs, err := i.columns(ctx, oids, byOID)
	if err != nil {
		return snap, err
	}
	enums, err := i.enums(ctx, enumOIDs, rels)
	if err != nil {
		return snap, err
	}
	snap.Enums = enums
	rel, err := i.constraints(ctx, oids, byOID)
	if err != nil {
		return snap, err
	}
	snap.Relationships = rel
	if err := i.indexes(ctx, oids, byOID); err != nil {
		return snap, err
	}
	for _, r := range rels {
		snap.Resources = append(snap.Resources, *r.res)
	}
	if i.omittedConstraints > 0 {
		snap.Warnings = append(snap.Warnings, fmt.Sprintf(
			"%d constraint(s), index(es) or relationship(s) omitted because they reference tables or columns the introspecting role cannot read",
			i.omittedConstraints))
	}
	if i.omittedNames > 0 {
		snap.Warnings = append(snap.Warnings, fmt.Sprintf(
			"%d object(s) skipped because their names are not supported (dots, control characters or longer than 63 bytes)",
			i.omittedNames))
	}
	return snap, nil
}

var relKinds = map[string]schema.ResourceKind{
	"r": schema.KindTable, "p": schema.KindPartitionedTable, "v": schema.KindView,
	"m": schema.KindMaterializedView, "f": schema.KindForeignTable,
}

func (i *run) relations(ctx context.Context, schemas []string) ([]*relInfo, error) {
	if len(schemas) == 0 {
		return nil, nil
	}
	rows, err := i.tx.Query(ctx, `SELECT c.oid, n.nspname, c.relname, c.relkind::text,
	    coalesce(obj_description(c.oid, 'pg_class'), '')
	  FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
	  WHERE n.nspname = ANY($1)
	    AND c.relkind IN ('r', 'p', 'v', 'm', 'f')
	    AND NOT c.relispartition
	    AND has_any_column_privilege(c.oid, 'SELECT')
	  ORDER BY n.nspname, c.relname`, schemas)
	if err != nil {
		return nil, fmt.Errorf("introspect: relations: %w", redact(err))
	}
	defer rows.Close()
	var out []*relInfo
	for rows.Next() {
		var (
			oid                    uint32
			nsp, name, kind, descr string
		)
		if err := rows.Scan(&oid, &nsp, &name, &kind, &descr); err != nil {
			return nil, fmt.Errorf("introspect: relations: %w", redact(err))
		}
		if !schema.ValidIdentifier(nsp) || !schema.ValidIdentifier(name) {
			i.omittedNames++
			continue
		}
		out = append(out, &relInfo{oid: oid, attnames: map[int16]string{}, res: &schema.Resource{
			Schema: nsp, Name: name, Kind: relKinds[kind], Description: schema.Truncate(descr, schema.MaxDescription),
		}})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("introspect: relations: %w", redact(err))
	}
	return out, nil
}

// typeInfo is a resolved column type.
type typeInfo struct {
	category schema.Category
	array    bool
	enumOID  uint32
}

func (i *run) columns(ctx context.Context, oids []uint32, byOID map[uint32]*relInfo) ([]uint32, error) {
	// Types are resolved in SQL: domains to their base type (recursively)
	// and arrays to their element type.
	rows, err := i.tx.Query(ctx, `WITH RECURSIVE cols AS (
	    SELECT a.attrelid, a.attnum, a.attname, format_type(a.atttypid, a.atttypmod) AS type_name,
	      a.attnotnull, a.atthasdef, a.attgenerated <> '' AS generated,
	      coalesce(col_description(a.attrelid, a.attnum), '') AS descr, a.atttypid
	    FROM pg_attribute a
	    WHERE a.attrelid = ANY($1) AND a.attnum > 0 AND NOT a.attisdropped
	      AND has_column_privilege(a.attrelid, a.attnum, 'SELECT')
	  ), base(start_oid, oid, depth) AS (
	    SELECT DISTINCT atttypid, atttypid, 0 FROM cols
	    UNION ALL
	    SELECT b.start_oid, t.typbasetype, b.depth + 1 FROM base b JOIN pg_type t ON t.oid = b.oid
	    WHERE t.typtype = 'd' AND b.depth < 10
	  ), resolved AS (
	    SELECT DISTINCT ON (b.start_oid) b.start_oid, t.oid AS base_oid, t.typcategory = 'A' AND t.typelem <> 0 AS is_array,
	      CASE WHEN t.typcategory = 'A' AND t.typelem <> 0 THEN t.typelem ELSE t.oid END AS elem_oid
	    FROM base b JOIN pg_type t ON t.oid = b.oid
	    ORDER BY b.start_oid, b.depth DESC
	  )
	  SELECT c.attrelid, c.attnum, c.attname, c.type_name, c.attnotnull, c.atthasdef, c.generated, c.descr,
	    r.is_array, et.oid, et.typname, et.typtype::text
	  FROM cols c
	  JOIN resolved r ON r.start_oid = c.atttypid
	  JOIN pg_type et ON et.oid = r.elem_oid
	  ORDER BY c.attrelid, c.attnum`, oids)
	if err != nil {
		return nil, fmt.Errorf("introspect: columns: %w", redact(err))
	}
	defer rows.Close()
	var enumOIDs []uint32
	for rows.Next() {
		var (
			relid                         uint32
			attnum                        int16
			name, typeName, descr         string
			notNull, hasDef, gen, isArray bool
			elemOID                       uint32
			elemName, elemType            string
		)
		if err := rows.Scan(&relid, &attnum, &name, &typeName, &notNull, &hasDef, &gen, &descr,
			&isArray, &elemOID, &elemName, &elemType); err != nil {
			return nil, fmt.Errorf("introspect: columns: %w", redact(err))
		}
		ri := byOID[relid]
		if ri == nil {
			continue
		}
		if !schema.ValidIdentifier(name) {
			i.omittedNames++
			continue
		}
		ti := classify(elemName, elemType, isArray, elemOID)
		col := schema.Column{
			Name: name, Position: int(attnum), Type: schema.Truncate(typeName, schema.MaxTypeName),
			Category: ti.category, Array: ti.array, Nullable: !notNull, HasDefault: hasDef, Generated: gen,
			Description: schema.Truncate(descr, schema.MaxDescription),
		}
		if ti.enumOID != 0 {
			col.Enum = "oid:" + strconv.FormatUint(uint64(ti.enumOID), 10) // resolved in enums()
			if !slices.Contains(enumOIDs, ti.enumOID) {
				enumOIDs = append(enumOIDs, ti.enumOID)
			}
		}
		ri.res.Columns = append(ri.res.Columns, col)
		ri.attnames[attnum] = name
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("introspect: columns: %w", redact(err))
	}
	return enumOIDs, nil
}

// classify maps a (domain-resolved, array-unwrapped) type to a category.
func classify(name, typtype string, array bool, oid uint32) typeInfo {
	ti := typeInfo{array: array}
	if typtype == "e" {
		ti.category, ti.enumOID = schema.CategoryEnum, oid
		return ti
	}
	switch name {
	case "int2", "int4", "int8":
		ti.category = schema.CategoryInteger
	case "numeric":
		ti.category = schema.CategoryDecimal
	case "float4", "float8":
		ti.category = schema.CategoryFloat
	case "text", "varchar", "bpchar", "name", "citext":
		ti.category = schema.CategoryText
	case "bool":
		ti.category = schema.CategoryBoolean
	case "date":
		ti.category = schema.CategoryDate
	case "timestamp":
		ti.category = schema.CategoryTimestamp
	case "timestamptz":
		ti.category = schema.CategoryTimestampTZ
	case "time", "timetz":
		ti.category = schema.CategoryTime
	case "interval":
		ti.category = schema.CategoryInterval
	case "uuid":
		ti.category = schema.CategoryUUID
	case "json", "jsonb":
		ti.category = schema.CategoryJSON
	case "bytea":
		ti.category = schema.CategoryBinary
	default:
		ti.category = schema.CategoryOther
	}
	return ti
}
