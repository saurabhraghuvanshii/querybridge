package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/adapter/builtin"
	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
)

// irCompileOutput is printed by `querybridge ir compile`.
type irCompileOutput struct {
	Valid    bool             `json:"valid"`
	Issues   []ir.Issue       `json:"issues"`
	Warnings []ir.Issue       `json:"warnings"`
	Query    *irCompiledQuery `json:"query,omitempty"`
}

type irCompiledQuery struct {
	Dialect    string           `json:"dialect"`
	Text       string           `json:"text"`
	Parameters []adapter.Param  `json:"parameters"`
	Columns    []adapter.Column `json:"columns"`
}

// runIRCompile compiles a qb.ir/v1 document offline with one adapter, the
// same way the gateway does. It connects to nothing.
func runIRCompile(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("querybridge ir compile", flag.ContinueOnError)
	kind := fs.String("adapter", "", "datasource kind to compile for, required (list them with: querybridge adapters)")
	column := fs.String("tenant-column", "", "tenant column; requires -tenant")
	tenant := fs.String("tenant", "", "tenant to restrict the query to; requires -tenant-column")
	now := fs.String("now", "", "evaluation time for relative values, RFC 3339 (default: current time)")
	in, err := parseIRArgs(fs, args, stdin, stderr)
	if err != nil {
		return err
	}
	if (*column == "") != (*tenant == "") {
		return errors.New("ir compile: -tenant-column and -tenant must be used together")
	}
	req := adapter.Request{Now: time.Now()}
	if *now != "" {
		if req.Now, err = time.Parse(time.RFC3339, *now); err != nil {
			return errors.New("ir compile: -now must be an RFC 3339 time")
		}
	}
	if *column != "" {
		req.Tenant = &adapter.TenantScope{Column: *column, Value: *tenant}
	}
	adapters, err := builtin.New(nil, nil)
	if err != nil {
		return err
	}
	if adapters.Get(*kind) == nil {
		return fmt.Errorf("ir compile: -adapter must be one of %v", adapters.Kinds())
	}

	q, res := ir.Check(in.raw, ir.NewCatalog(&in.eff))
	out := irCompileOutput{Issues: res.Issues, Warnings: res.Warnings}
	if res.Valid {
		req.Query = q
		if req.Schema, err = adapter.NewSchema(&in.snap, &in.eff); err != nil {
			return err
		}
		c, issues, err := adapters.Compile(context.Background(), *kind, req)
		if err != nil {
			return fmt.Errorf("ir compile: %w", err)
		}
		if c != nil {
			out.Valid = true
			out.Query = &irCompiledQuery{Dialect: c.Dialect, Text: c.Text, Parameters: c.Params, Columns: c.Columns}
			if out.Query.Parameters == nil {
				out.Query.Parameters = []adapter.Param{}
			}
		} else {
			out.Issues = issues
		}
	}
	if err := printJSON(stdout, out); err != nil {
		return err
	}
	if !out.Valid {
		return errIRInvalid
	}
	return nil
}

// runAdapters prints the manifests of the adapters in this binary.
func runAdapters(args []string, stdout, stderr io.Writer) error {
	if len(args) > 0 {
		_, _ = fmt.Fprintln(stderr, "usage: querybridge adapters")
		return errors.New("adapters: takes no arguments")
	}
	adapters, err := builtin.New(nil, nil)
	if err != nil {
		return err
	}
	return printJSON(stdout, adapters.Manifests())
}
