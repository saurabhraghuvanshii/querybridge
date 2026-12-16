package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// Input size caps for `querybridge ir validate`.
const (
	maxSnapshotFileBytes  = 16 << 20
	maxOverridesFileBytes = 1 << 20
)

// errIRInvalid is returned (exit status 1) after the result has been printed.
var errIRInvalid = errors.New("ir: document is invalid")

// irValidateOutput is printed by `querybridge ir validate`.
type irValidateOutput struct {
	Valid           bool            `json:"valid"`
	Issues          []ir.Issue      `json:"issues"`
	Warnings        []ir.Issue      `json:"warnings"`
	IR              json.RawMessage `json:"ir,omitempty"` // canonical form, when valid
	SnapshotSHA256  string          `json:"snapshot_sha256"`
	EffectiveSHA256 string          `json:"effective_sha256"`
}

// runIR dispatches `querybridge ir <subcommand>`.
func runIR(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] != "validate" {
		_, _ = fmt.Fprintln(stderr, "usage: querybridge ir validate -schema snapshot.json [-overrides overrides.json] <ir.json | ->")
		return errors.New("ir: unknown or missing subcommand")
	}
	return runIRValidate(args[1:], stdin, stdout, stderr)
}

// runIRValidate validates a qb.ir/v1 document offline against a schema
// snapshot (for example from `querybridge introspect -out`) and optional
// overrides. Nothing is sent anywhere.
func runIRValidate(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("querybridge ir validate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	snapPath := fs.String("schema", "", "schema snapshot file (qb.schema/v1), required")
	ovPath := fs.String("overrides", "", "schema overrides file (optional)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *snapPath == "" || fs.NArg() != 1 {
		return errors.New("ir validate: requires -schema and exactly one IR file (or - for stdin)")
	}

	var snap schema.Snapshot
	if err := decodeFile(*snapPath, maxSnapshotFileBytes, &snap); err != nil {
		return fmt.Errorf("ir validate: schema: %w", err)
	}
	if err := schema.Normalize(&snap); err != nil {
		return fmt.Errorf("ir validate: schema: %w", err)
	}
	var ov schema.Overrides
	if *ovPath != "" {
		if err := decodeFile(*ovPath, maxOverridesFileBytes, &ov); err != nil {
			return fmt.Errorf("ir validate: overrides: %w", err)
		}
	}
	if err := schema.ValidateOverrides(&ov); err != nil {
		return fmt.Errorf("ir validate: overrides: %w", err)
	}
	eff := schema.Merge(snap, ov, 0, 0)
	for _, p := range eff.Issues {
		_, _ = fmt.Fprintf(stderr, "warning: overrides %s: %s\n", p.Path, p.Reason)
	}

	var src io.Reader = stdin
	if name := fs.Arg(0); name != "-" {
		f, err := os.Open(name)
		if err != nil {
			return fmt.Errorf("ir validate: %w", err)
		}
		defer f.Close()
		src = f
	}
	// Read one byte past the limit so oversized documents get too_large.
	raw, err := io.ReadAll(io.LimitReader(src, ir.MaxBytes+1))
	if err != nil {
		return fmt.Errorf("ir validate: %w", err)
	}

	q, res := ir.Check(raw, ir.NewCatalog(&eff))
	out := irValidateOutput{Valid: res.Valid, Issues: res.Issues, Warnings: res.Warnings,
		SnapshotSHA256: eff.SnapshotSHA256, EffectiveSHA256: eff.EffectiveSHA256}
	if res.Valid {
		if out.IR, err = ir.Marshal(q); err != nil {
			return err
		}
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(out); err != nil {
		return err
	}
	if !res.Valid {
		return errIRInvalid
	}
	return nil
}

// decodeFile strictly decodes one JSON document of at most limit bytes.
func decodeFile(path string, limit int64, v any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return err
	}
	if int64(len(raw)) > limit {
		return fmt.Errorf("file is larger than %d bytes", limit)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	if dec.More() {
		return errors.New("invalid JSON: unexpected data after the document")
	}
	return nil
}
