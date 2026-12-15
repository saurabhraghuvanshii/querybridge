package introspect

import (
	"context"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// enums loads labels for enum types used by visible columns and replaces the
// "oid:N" placeholders in column.Enum with enum IDs. Enums with unsupported
// names degrade their columns to category "other".
func (i *run) enums(ctx context.Context, oids []uint32, rels []*relInfo) ([]schema.Enum, error) {
	ids := map[string]string{} // placeholder -> enum ID ("" if unsupported)
	var out []schema.Enum
	if len(oids) > 0 {
		rows, err := i.tx.Query(ctx, `SELECT t.oid, n.nspname, t.typname,
		    array_agg(e.enumlabel::text ORDER BY e.enumsortorder)
		  FROM pg_type t
		  JOIN pg_namespace n ON n.oid = t.typnamespace
		  JOIN pg_enum e ON e.enumtypid = t.oid
		  WHERE t.oid = ANY($1)
		  GROUP BY t.oid, n.nspname, t.typname`, oids)
		if err != nil {
			return nil, fmt.Errorf("introspect: enums: %w", redact(err))
		}
		defer rows.Close()
		for rows.Next() {
			var (
				oid       uint32
				nsp, name string
				labels    []string
			)
			if err := rows.Scan(&oid, &nsp, &name, &labels); err != nil {
				return nil, fmt.Errorf("introspect: enums: %w", redact(err))
			}
			key := "oid:" + strconv.FormatUint(uint64(oid), 10)
			if !schema.ValidIdentifier(nsp) || !schema.ValidIdentifier(name) || len(labels) > schema.MaxEnumValues {
				i.omittedNames++
				ids[key] = ""
				continue
			}
			e := schema.Enum{Schema: nsp, Name: name, Values: labels}
			ids[key] = schema.ResourceID(nsp, name)
			out = append(out, e)
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("introspect: enums: %w", redact(err))
		}
	}
	for _, r := range rels {
		for c := range r.res.Columns {
			col := &r.res.Columns[c]
			if col.Enum == "" {
				continue
			}
			if id := ids[col.Enum]; id != "" {
				col.Enum = id
			} else {
				col.Enum, col.Category = "", schema.CategoryOther
			}
		}
	}
	return out, nil
}

// names maps attnums to visible column names; ok is false when any attnum is
// not visible (or is 0, an expression).
func names(ri *relInfo, attnums []int16) ([]string, bool) {
	out := make([]string, 0, len(attnums))
	for _, n := range attnums {
		name, ok := ri.attnames[n]
		if !ok {
			return nil, false
		}
		out = append(out, name)
	}
	return out, true
}

func (i *run) constraints(ctx context.Context, oids []uint32, byOID map[uint32]*relInfo) ([]schema.Relationship, error) {
	rows, err := i.tx.Query(ctx, `SELECT con.conrelid, con.conname, con.contype::text,
	    coalesce(con.conkey, '{}'::int2[]), con.confrelid, coalesce(con.confkey, '{}'::int2[]),
	    CASE WHEN con.contype = 'c' THEN pg_get_constraintdef(con.oid, true) ELSE '' END
	  FROM pg_constraint con
	  WHERE con.conrelid = ANY($1) AND con.contype IN ('p', 'u', 'f', 'c')
	  ORDER BY con.conrelid, con.conname`, oids)
	if err != nil {
		return nil, fmt.Errorf("introspect: constraints: %w", redact(err))
	}
	type row struct {
		relid, frelid  uint32
		name, typ, def string
		keys, fkeys    []int16
	}
	collected, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
		var x row
		err := r.Scan(&x.relid, &x.name, &x.typ, &x.keys, &x.frelid, &x.fkeys, &x.def)
		return x, err
	})
	if err != nil {
		return nil, fmt.Errorf("introspect: constraints: %w", redact(err))
	}
	var rels []schema.Relationship
	for _, c := range collected {
		ri := byOID[c.relid]
		if ri == nil {
			continue
		}
		if !schema.ValidIdentifier(c.name) {
			i.omittedNames++
			continue
		}
		cols, ok := names(ri, c.keys)
		if !ok {
			i.omittedConstraints++
			continue
		}
		switch c.typ {
		case "p":
			ri.res.PrimaryKey = &schema.Key{Name: c.name, Columns: cols}
		case "u":
			ri.res.UniqueKeys = append(ri.res.UniqueKeys, schema.Key{Name: c.name, Columns: cols})
		case "c":
			ri.res.Checks = append(ri.res.Checks, schema.Check{Name: c.name, Columns: cols,
				Expression: schema.Truncate(c.def, schema.MaxExpression)})
		case "f":
			target := byOID[c.frelid]
			if target == nil {
				i.omittedConstraints++
				continue
			}
			tcols, ok := names(target, c.fkeys)
			if !ok {
				i.omittedConstraints++
				continue
			}
			rels = append(rels, schema.Relationship{
				Name: c.name,
				From: schema.Endpoint{Resource: ri.res.Schema + "." + ri.res.Name, Columns: cols},
				To:   schema.Endpoint{Resource: target.res.Schema + "." + target.res.Name, Columns: tcols},
			})
		}
	}
	return rels, nil
}

func (i *run) indexes(ctx context.Context, oids []uint32, byOID map[uint32]*relInfo) error {
	rows, err := i.tx.Query(ctx, `SELECT x.indrelid, ic.relname, x.indisunique,
	    x.indkey::int2[], x.indnkeyatts, x.indpred IS NOT NULL, am.amname
	  FROM pg_index x
	  JOIN pg_class ic ON ic.oid = x.indexrelid
	  JOIN pg_am am ON am.oid = ic.relam
	  WHERE x.indrelid = ANY($1)
	  ORDER BY x.indrelid, ic.relname`, oids)
	if err != nil {
		return fmt.Errorf("introspect: indexes: %w", redact(err))
	}
	defer rows.Close()
	for rows.Next() {
		var (
			relid           uint32
			name, method    string
			unique, partial bool
			keys            []int16
			nkey            int16
		)
		if err := rows.Scan(&relid, &name, &unique, &keys, &nkey, &partial, &method); err != nil {
			return fmt.Errorf("introspect: indexes: %w", redact(err))
		}
		ri := byOID[relid]
		if ri == nil {
			continue
		}
		if !schema.ValidIdentifier(name) || !schema.ValidIdentifier(method) {
			i.omittedNames++
			continue
		}
		if int(nkey) < len(keys) { // drop INCLUDE (non-key) columns
			keys = keys[:max(nkey, 0)]
		}
		var plain []int16
		hasExpr := false
		for _, k := range keys {
			if k == 0 {
				hasExpr = true
				continue
			}
			plain = append(plain, k)
		}
		cols, ok := names(ri, plain)
		if !ok {
			i.omittedConstraints++
			continue
		}
		ri.res.Indexes = append(ri.res.Indexes, schema.Index{Name: name, Columns: cols, Unique: unique,
			Partial: partial, HasExpressions: hasExpr, Method: method})
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("introspect: indexes: %w", redact(err))
	}
	return nil
}
