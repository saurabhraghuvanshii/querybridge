package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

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
	if len(args) > 0 {
		switch args[0] {
		case "validate":
			return runIRValidate(args[1:], stdin, stdout, stderr)
		case "compile":
			return runIRCompile(args[1:], stdin, stdout, stderr)
		}
	}
	_, _ = fmt.Fprintln(stderr, "usage: querybridge ir validate -schema snapshot.json [-overrides overrides.json] <ir.json | ->\n"+
		"       querybridge ir compile -adapter kind -schema snapshot.json [-overrides overrides.json]\n"+
		"           [-tenant-column column -tenant id] [-now RFC3339] <ir.json | ->")
	return errors.New("ir: unknown or missing subcommand")
}

// irInput is what both subcommands read.
type irInput struct {
	snap schema.Snapshot
	eff  schema.Effective
	raw  []byte
}

// parseIRArgs registers the common flags on fs, parses args and loads the
// schema and the IR document.
func parseIRArgs(fs *flag.FlagSet, args []string, stdin io.Reader, stderr io.Writer) (*irInput, error) {
	name := strings.TrimPrefix(fs.Name(), "querybridge ")
	fs.SetOutput(stderr)
	snapPath := fs.String("schema", "", "schema snapshot file (qb.schema/v1), required")
	ovPath := fs.String("overrides", "", "schema overrides file (optional)")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if *snapPath == "" || fs.NArg() != 1 {
		return nil, errors.New(name + ": requires -schema and exactly one IR file (or - for stdin)")
	}

	in := &irInput{}
	if err := decodeFile(*snapPath, maxSnapshotFileBytes, &in.snap); err != nil {
		return nil, fmt.Errorf("%s: schema: %w", name, err)
	}
	if err := schema.Normalize(&in.snap); err != nil {
		return nil, fmt.Errorf("%s: schema: %w", name, err)
	}
	var ov schema.Overrides
	if *ovPath != "" {
		if err := decodeFile(*ovPath, maxOverridesFileBytes, &ov); err != nil {
			return nil, fmt.Errorf("%s: overrides: %w", name, err)
		}
	}
	if err := schema.ValidateOverrides(&ov); err != nil {
		return nil, fmt.Errorf("%s: overrides: %w", name, err)
	}
	in.eff = schema.Merge(in.snap, ov, 0, 0)
	for _, p := range in.eff.Issues {
		_, _ = fmt.Fprintf(stderr, "warning: overrides %s: %s\n", p.Path, p.Reason)
	}

	src := stdin
	if file := fs.Arg(0); file != "-" {
		f, err := os.Open(file)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		defer f.Close()
		src = f
	}
	// Read one byte past the limit so oversized documents get too_large.
	var err error
	if in.raw, err = io.ReadAll(io.LimitReader(src, ir.MaxBytes+1)); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return in, nil
}

// runIRValidate validates a qb.ir/v1 document offline against a schema
// snapshot (for example from `querybridge introspect -out`) and optional
// overrides. Nothing is sent anywhere.
func runIRValidate(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	in, err := parseIRArgs(flag.NewFlagSet("querybridge ir validate", flag.ContinueOnError), args, stdin, stderr)
	if err != nil {
		return err
	}
	q, res := ir.Check(in.raw, ir.NewCatalog(&in.eff))
	out := irValidateOutput{Valid: res.Valid, Issues: res.Issues, Warnings: res.Warnings,
		SnapshotSHA256: in.eff.SnapshotSHA256, EffectiveSHA256: in.eff.EffectiveSHA256}
	if res.Valid {
		if out.IR, err = ir.Marshal(q); err != nil {
			return err
		}
	}
	if err := printJSON(stdout, out); err != nil {
		return err
	}
	if !res.Valid {
		return errIRInvalid
	}
	return nil
}

// printJSON writes v indented, without escaping < and > in query text.
func printJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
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
