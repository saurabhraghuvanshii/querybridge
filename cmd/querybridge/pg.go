package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/saurabhraghuvanshii/querybridge/internal/config"
	"github.com/saurabhraghuvanshii/querybridge/internal/introspect"
	"github.com/saurabhraghuvanshii/querybridge/internal/pgguard"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// errRoleUnsafe is returned (exit status 1) after the report was printed.
var errRoleUnsafe = errors.New("pg check-role: the role is not safe to use")

// runPG dispatches `querybridge pg <subcommand>`.
func runPG(ctx context.Context, args []string, lookup config.Lookup, stdout, stderr io.Writer) error {
	if len(args) > 0 {
		switch args[0] {
		case "check-role":
			return runCheckRole(ctx, args[1:], lookup, stdout, stderr)
		case "rls":
			return runRLS(args[1:], stdout, stderr)
		}
	}
	_, _ = fmt.Fprintln(stderr, "usage: querybridge pg check-role -schema name [-strict] [-dsn-env NAME | -dsn-file path]\n"+
		"       querybridge pg rls -snapshot snapshot.json -tenant-column column -role role")
	return errors.New("pg: unknown or missing subcommand")
}

// runCheckRole connects like introspect does and reports what the role
// could do besides reading its tenant's rows.
func runCheckRole(ctx context.Context, args []string, lookup config.Lookup, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("querybridge pg check-role", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var schemas listFlag
	fs.Var(&schemas, "schema", "schema whose tables must have row-level security (repeatable, required)")
	strict := fs.Bool("strict", false, "also fail when row-level security does not restrict the role to a tenant")
	dsnEnv := fs.String("dsn-env", envIntrospectDSN, "environment variable holding the PostgreSQL DSN")
	dsnFile := fs.String("dsn-file", "", "file holding the PostgreSQL DSN (instead of -dsn-env)")
	timeout := fs.Duration("timeout", 30*time.Second, "overall timeout")
	if err := fs.Parse(args); err != nil {
		return err
	}
	opts := introspect.Options{Schemas: schemas}
	if err := introspect.ValidateOptions(&opts); err != nil || fs.NArg() > 0 {
		return errors.New("pg check-role: requires one or more -schema names and no other arguments")
	}
	dsn, err := readDSN(lookup, *dsnEnv, *dsnFile)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	conn, err := introspect.Connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	var report pgguard.Report
	err = pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		report, err = pgguard.CheckRole(ctx, tx, opts.Schemas)
		return err
	})
	if err != nil {
		return err
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(struct {
		Safe bool `json:"safe"`
		pgguard.Report
	}{report.Safe(), report}); err != nil {
		return err
	}
	if !report.Safe() || *strict && len(report.Findings) > 0 {
		return errRoleUnsafe
	}
	return nil
}

func runRLS(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("querybridge pg rls", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("snapshot", "", "schema snapshot file (qb.schema/v1), required")
	column := fs.String("tenant-column", "", "column that holds the tenant ID, required")
	role := fs.String("role", "", "role that runs the gateway's queries, required")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *path == "" || *column == "" || *role == "" || fs.NArg() > 0 {
		return errors.New("pg rls: requires -snapshot, -tenant-column and -role")
	}
	var snap schema.Snapshot
	if err := decodeFile(*path, maxSnapshotFileBytes, &snap); err != nil {
		return fmt.Errorf("pg rls: snapshot: %w", err)
	}
	if err := schema.Normalize(&snap); err != nil {
		return fmt.Errorf("pg rls: snapshot: %w", err)
	}
	sql, err := pgguard.RLS(snap, *column, *role)
	if err != nil {
		return err
	}
	_, err = io.WriteString(stdout, sql)
	return err
}
